package closer

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// globRule says how a shared glob matches a file. The help of each
// --shared flag prints the rule, and so does the warning about a glob that
// matches no file.
const globRule = "A shared glob matches \"/\" plus the path of a file relative to the repository, and \"*\" also" +
	" matches \"/\". So /README.md matches the README.md at the root of the repository, */README.md matches the" +
	" README.md of every directory, and README.md matches no file."

// defaultShared lists the shared globs with which each run starts. Files
// that match a shared glob hold no lock, so two running tasks may both edit
// them.
var defaultShared = []string{
	"*_test.*", "*/test_*", "*.test.*", "*.spec.*", "*/tests/*", "*/testdata/*", "*/__tests__/*",
}

// repoFile is a file of one repository. The repository of the run has an
// empty name, so one path in two repositories gives two files.
type repoFile struct {
	repo string //nolint:unused // a part of the key
	path string
}

// files returns the files that the triage row of the task names.
func (t *task) files() []repoFile {
	found := make([]repoFile, 0, len(t.Files))

	for _, path := range t.Files {
		found = append(found, repoFile{path: path})
	}

	for name, entry := range t.Repos {
		for _, path := range entry.Files {
			found = append(found, repoFile{repo: name, path: path})
		}
	}

	return found
}

// compileGlob returns the pattern of a shared glob, by the rule in
// [globRule]. A question mark matches one character, and brackets hold a
// set of characters that an exclamation mark negates.
func compileGlob(glob string) (*regexp.Regexp, error) {
	var out strings.Builder

	for n := 0; n < len(glob); n++ {
		switch glob[n] {
		case '*':
			out.WriteString(".*")
		case '?':
			out.WriteString(".")
		case '[':
			set, rest, closed := cutSet(glob[n+1:])
			if !closed {
				out.WriteString(`\[`)

				continue
			}

			out.WriteString(set)

			n = len(glob) - len(rest) - 1

		default:
			// A byte of a character outside ASCII is not a pattern of its own.
			end := n + 1
			for end < len(glob) && !strings.ContainsRune("*?[", rune(glob[end])) {
				end++
			}

			out.WriteString(regexp.QuoteMeta(glob[n:end]))

			n = end - 1
		}
	}

	pattern, err := regexp.Compile(`(?s)^` + out.String() + `$`)
	if err != nil {
		return nil, fmt.Errorf("the shared glob %s: %w", glob, err)
	}

	return pattern, nil
}

// cutSet returns the pattern of a set of characters and the text after its
// closing bracket. text starts after the opening bracket. A closing bracket
// that comes first belongs to the set.
func cutSet(text string) (string, string, bool) {
	body, negated := strings.CutPrefix(text, "!")
	if body == "" {
		return "", "", false
	}

	end := strings.IndexByte(body[1:], ']')
	if end < 0 {
		return "", "", false
	}

	set := strings.NewReplacer(`\`, `\\`, "[", `\[`, "]", `\]`, "^", `\^`).Replace(body[:end+1])
	if negated {
		set = "^" + set
	}

	return "[" + set + "]", body[end+2:], true
}

// globs matches files against the shared globs of a run.
type globs []*regexp.Regexp

// compileGlobs returns the patterns of shared globs.
func compileGlobs(shared []string) (globs, error) {
	found := make(globs, 0, len(shared))

	for _, glob := range shared {
		pattern, err := compileGlob(glob)
		if err != nil {
			return nil, err
		}

		found = append(found, pattern)
	}

	return found, nil
}

// match reports whether a glob matches a file.
func (g globs) match(file repoFile) bool {
	return slices.ContainsFunc(g, func(glob *regexp.Regexp) bool { return glob.MatchString("/" + file.path) })
}

// locks returns the files of a task that no other running task may edit.
func (g globs) locks(t *task) []repoFile {
	return slices.DeleteFunc(t.files(), g.match)
}

// unmatched returns the globs that a --shared flag added and that match no
// file of any task. Such a glob shares no file, so two tasks that edit one
// file still wait for each other. The result leaves out the default globs,
// because most runs hold no file for some of them. A run without a task has
// no file to match, so the result is empty.
func (st *state) unmatched() ([]string, error) {
	var unused []string

	if len(st.Tasks) == 0 {
		return nil, nil
	}

	for _, glob := range st.Config.Shared {
		if slices.Contains(defaultShared, glob) {
			continue
		}

		one, err := compileGlobs([]string{glob})
		if err != nil {
			return nil, err
		}

		used := false
		for _, t := range st.Tasks {
			used = used || slices.ContainsFunc(t.files(), one.match)
		}

		if !used {
			unused = append(unused, glob)
		}
	}

	return unused, nil
}

// warnUnmatched prints a warning for each shared glob that matches no file.
func (r *run) warnUnmatched(unused []string) {
	for _, glob := range unused {
		r.out.Errorf("warning: the shared glob %s matches no file of any task", glob)
	}

	if len(unused) > 0 {
		r.out.Errorf("%s To replace a glob, run config --unshared OLD --shared NEW.", globRule)
	}
}

// byRank sorts pending tasks by the order in which they start. A task
// marked last comes after every other task, and the highest priority comes
// first.
func (st *state) byRank(refs []string) []string {
	rank := func(ref string) int {
		t := st.Tasks[ref]

		// An unknown priority has the index -1, so it comes after none.
		n := -slices.Index(priorities, t.Priority)
		if t.Last {
			n += 2 * len(priorities)
		}

		return n
	}

	slices.SortFunc(refs, func(a, b string) int { return cmp.Or(rank(a)-rank(b), strings.Compare(a, b)) })

	return refs
}

// pick returns the pending tasks that can start now, one per free slot.
//
// A task waits for each task of its after list, and it waits while another
// task holds a lock on one of its files. A task marked last waits for every
// other task and runs alone.
func (st *state) pick() ([]string, error) {
	shared, err := compileGlobs(st.Config.Shared)
	if err != nil {
		return nil, err
	}

	held := map[repoFile]bool{}
	hold := func(t *task) {
		for _, file := range shared.locks(t) {
			held[file] = true
		}
	}

	lastBusy := false

	for _, ref := range st.refs(lockingStates...) {
		hold(st.Tasks[ref])

		lastBusy = lastBusy || st.Tasks[ref].Last
	}

	othersOpen := slices.ContainsFunc(
		st.refs(unfinishedStates...),
		func(ref string) bool { return !st.Tasks[ref].Last },
	)
	free := st.Config.Limit - len(st.refs(stateInflight))

	var chosen []string

	for _, ref := range st.byRank(st.refs(statePending)) {
		t := st.Tasks[ref]

		if len(chosen) >= free {
			break
		}

		if len(st.blockers(t)) > 0 || (t.Last && (othersOpen || lastBusy)) ||
			slices.ContainsFunc(shared.locks(t), func(file repoFile) bool { return held[file] }) {
			continue
		}

		hold(t)

		lastBusy = lastBusy || t.Last

		chosen = append(chosen, ref)
	}

	return chosen, nil
}

// stuck returns the line that names a pending task that waits for a noted
// task, or an empty text. A noted task does not settle, so a pending task
// that comes after it never starts.
func (st *state) stuck(ref string) string {
	t := st.Tasks[ref]
	if t.State != statePending {
		return ""
	}

	noted := slices.DeleteFunc(st.blockers(t), func(blocker string) bool {
		return st.Tasks[blocker].State != stateNoted
	})
	if len(noted) == 0 {
		return ""
	}

	return fmt.Sprintf("stuck %s waits for noted %s | %s", ref, strings.Join(noted, " "), t.Title)
}
