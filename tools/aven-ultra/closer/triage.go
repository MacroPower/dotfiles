package closer

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
)

// errTriage reports a list of rows that the triage command refuses.
var errTriage = errors.New("the triage loads no task")

// refusal is a task that the queue filters keep from a run, with the
// reasons.
type refusal struct {
	ref string
	why []string
}

// line returns the line that gives the reasons.
func (r refusal) line() string {
	return r.ref + ": " + strings.Join(r.why, ", and ")
}

// lines returns one line per refusal.
func lines(refused []refusal) string {
	found := make([]string, 0, len(refused))
	for _, r := range refused {
		found = append(found, r.line())
	}

	return strings.Join(found, "\n")
}

// screen judges tasks by the queue filters of a run.
//
// The next command waits only for the tasks that the run holds. So a task
// starts before a blocker outside the run lands, and the screen refuses the
// task when the filters keep that blocker from the run. The filters keep a
// blocker from the run when they leave out the blocker, or a task on the
// chain of its own open aven blockers. The triage command refuses such a
// blocker, so it never joins the run.
type screen struct {
	r       *run
	filters map[string]*filter

	// outside holds the open aven blockers of each checked task, without
	// the blockers that the run holds.
	outside map[string][]string

	// shown and waits hold what aven answered.
	shown map[string][]string
	waits map[string][]string

	// judged names the checked tasks to which the filters apply. A task
	// that the run holds remains in the run, whatever the filters.
	judged []string

	// skip names the tasks that end a chain, such as a task that the run
	// holds.
	skip []string
}

// fails returns why the filters leave out a task.
func (s *screen) fails(ref string) ([]string, error) {
	if why, ok := s.shown[ref]; ok {
		return why, nil
	}

	t, err := s.r.show(ref)
	if err != nil {
		return nil, err
	}

	s.shown[ref] = leftOut(s.filters, t)

	return s.shown[ref], nil
}

// after returns the blockers of a task on a chain. The function reports
// false for a task that the filters leave out. At a checked task, the chain
// continues through the list of the task in outside.
func (s *screen) after(ref string) ([]string, bool, error) {
	list, checked := s.outside[ref]

	if !checked || slices.Contains(s.judged, ref) {
		why, err := s.fails(ref)
		if err != nil || len(why) > 0 {
			return nil, false, err
		}
	}

	if checked {
		return list, true, nil
	}

	if _, ok := s.waits[ref]; !ok {
		blockers, err := s.r.dependencies(ref)
		if err != nil {
			return nil, false, err
		}

		s.waits[ref] = slices.DeleteFunc(blockers, func(b string) bool { return slices.Contains(s.skip, b) })
	}

	return s.waits[ref], true, nil
}

// chain returns the refs from a task to a task that the filters leave out,
// or none when the filters let in each task that it waits for. The seen
// refs end the chain, so a cycle of blockers ends it too.
func (s *screen) chain(ref string, seen map[string]bool) ([]string, error) {
	seen[ref] = true

	after, passes, err := s.after(ref)
	if err != nil {
		return nil, err
	}

	if !passes {
		return []string{ref}, nil
	}

	for _, blocker := range after {
		if seen[blocker] {
			continue
		}

		found, err := s.chain(blocker, seen)
		if err != nil {
			return nil, err
		}

		if found != nil {
			return append([]string{ref}, found...), nil
		}
	}

	return nil, nil
}

// refusals returns each checked task that the filters keep from the run, in
// the order of refs. It gives the reasons of [leftOut] for a judged task,
// and one reason per blocker that the filters keep from the run.
func (s *screen) refusals(refs []string) ([]refusal, error) {
	s.shown, s.waits = map[string][]string{}, map[string][]string{}

	// The command asks aven about the judged tasks first.
	for _, ref := range refs {
		if slices.Contains(s.judged, ref) {
			_, err := s.fails(ref)
			if err != nil {
				return nil, err
			}
		}
	}

	var refused []refusal

	for _, ref := range refs {
		var why []string

		if slices.Contains(s.judged, ref) {
			why = slices.Clone(s.shown[ref])
		}

		for _, blocker := range s.outside[ref] {
			found, err := s.chain(blocker, map[string]bool{ref: true})
			if err != nil {
				return nil, err
			}

			if found != nil {
				why = append(why, fmt.Sprintf(
					"it waits for %s, which the queue filters leave out", strings.Join(found, ", which waits for "),
				))
			}
		}

		if len(why) > 0 {
			refused = append(refused, refusal{ref: ref, why: why})
		}
	}

	return refused, nil
}

// triageRow is one row of the list that the triage command takes.
type triageRow struct {
	// repos holds the decoded Repos.
	repos map[string][]string

	Ref      string `json:"ref"`
	Title    string `json:"title"`
	Priority string `json:"priority"`

	// Repos maps the name of each other repository that the task changes to
	// the files that the task edits there. The program checks its form
	// itself, so that the error names the row.
	Repos json.RawMessage `json:"repos"`

	// Files holds paths relative to the repository.
	Files []string `json:"files"`

	// After names the tasks that must land first.
	After []string `json:"after"`

	// Last marks a task that runs alone after the other tasks.
	Last bool `json:"last"`
}

// triage adds or updates tasks from a JSON list.
func (r *run) triage(args []string) error {
	data, err := os.ReadFile(args[0])
	if err != nil {
		return fmt.Errorf("reading the list: %w", err)
	}

	var rows []*triageRow

	err = json.Unmarshal(data, &rows)
	if err != nil {
		return fmt.Errorf("reading %s: %w", args[0], err)
	}

	err = checkRows(rows)
	if err != nil {
		return err
	}

	err = r.checkRowRepos(rows)
	if err != nil {
		return err
	}

	// A failed aven command ends the triage before it changes the state.
	deps := map[string][]string{}

	for _, row := range rows {
		deps[row.Ref], err = r.dependencies(row.Ref)
		if err != nil {
			return err
		}
	}

	err = r.checkJoining(rows, deps)
	if err != nil {
		return err
	}

	var added, updated int

	err = r.change(func() error {
		for _, row := range rows {
			if r.st.load(row, deps[row.Ref]) {
				added++
			} else {
				updated++
			}
		}

		return r.st.checkCycles(rows)
	})
	if err != nil {
		return err
	}

	r.printf("added=%d updated=%d", added, updated)

	if added+updated == 0 {
		return nil
	}

	return r.printAction("Run " + program + " next, which starts one task per free slot.")
}

// load adds the task of a row or updates it, and it reports whether it
// added the task. deps holds the open aven blockers of the task.
func (st *state) load(row *triageRow, deps []string) bool {
	t, held := st.Tasks[row.Ref]
	if !held {
		t = &task{State: statePending, Flags: []string{}}
		st.Tasks[row.Ref] = t
	}

	t.Title = row.Title
	t.Priority = cmp.Or(row.Priority, noneSet)
	t.Files = relative(row.Files, st.Config.Repo)
	t.After = unique(append(slices.Clone(row.After), deps...))
	t.Last = row.Last

	// A landing adds the branch, the pull request, and the push of the task
	// to the entry of a repository, and the triage keeps them.
	was := t.Repos
	t.Repos = map[string]*taskRepo{}

	for name, files := range row.repos {
		entry := was[name]
		if entry == nil {
			entry = &taskRepo{}
		}

		entry.Files = relative(files, st.Config.Repos[name].Path)
		t.Repos[name] = entry
	}

	return !held
}

// checkCycles refuses the loaded rows when one of their tasks is part of a
// [state.cycle]. It accepts rows outside a cycle that the run already
// holds, because they do not close it.
func (st *state) checkCycles(rows []*triageRow) error {
	var found, named []string

	for _, row := range rows {
		if slices.Contains(named, row.Ref) {
			continue
		}

		if refs := st.cycle(row.Ref); refs != nil {
			named = append(named, refs...)
			found = append(found, cycleText(refs))
		}
	}

	if len(found) == 0 {
		return nil
	}

	return fmt.Errorf(
		"%w\nThe tasks of each line wait for each other, so none of them can start. Remove one after entry per line that"+
			" aven does not record as a dependency. When the list has no row for the task of that entry, add one. %s",
		refuseRows(found),
		lastRemedy,
	)
}

// relative returns the sorted paths of files relative to a repository.
func relative(files []string, repo string) []string {
	found := make([]string, 0, len(files))
	for _, file := range files {
		found = append(found, strings.TrimPrefix(strings.TrimPrefix(file, repo+"/"), "./"))
	}

	slices.Sort(found)

	return slices.Compact(found)
}

// checkRows refuses the list when a row lacks a field that each task
// requires. The caller compares the lists of files to find the tasks that
// depend on each other, so a missing list hides a task from it. A task that
// edits no known file has an empty list.
func checkRows(rows []*triageRow) error {
	if rows == nil {
		return fmt.Errorf("%w. The file holds no list of rows", errTriage)
	}

	var found []string

	for n, row := range rows {
		name := fmt.Sprintf("row %d", n+1)

		if row == nil {
			found = append(found, name+": the row is null")

			continue
		}

		name = cmp.Or(row.Ref, name)

		if row.Ref == "" {
			found = append(found, name+": the row holds no ref")
		}

		if row.Title == "" {
			found = append(found, name+": the row holds no title")
		}

		if !validFiles(row.Files) {
			found = append(found, name+": the row holds no files list, which names each file that the task edits")
		}
	}

	return refuseRows(found)
}

// validFiles reports whether a decoded list of files names files. The
// decoder reads a missing list and null as nil, and it reads null in a list
// as an empty name.
func validFiles(files []string) bool {
	return files != nil && !slices.Contains(files, "")
}

// refuseRows returns an error with one line per reason to load no task. It
// returns nil without a reason.
func refuseRows(found []string) error {
	if len(found) == 0 {
		return nil
	}

	return fmt.Errorf("%w:\n%s", errTriage, strings.Join(found, "\n"))
}

// checkRowRepos checks the repos fields of the rows, and it decodes them.
//
// The run must hold each repository that a row names, and a run whose
// landings commit holds none. A row of a task that the run holds can drop a
// repository only while the task has no branch there, because the run then
// keeps no work of the task there.
func (r *run) checkRowRepos(rows []*triageRow) error {
	cfg := &r.st.Config

	var found []string

	for _, row := range rows {
		if len(row.Repos) > 0 {
			err := json.Unmarshal(row.Repos, &row.repos)
			valid := !slices.ContainsFunc(slices.Collect(maps.Values(row.repos)), func(files []string) bool {
				return !validFiles(files)
			})

			if err != nil || row.repos == nil || !valid {
				found = append(
					found, row.Ref+": the repos field maps the name of each other repository to a list of files",
				)

				continue
			}
		}

		unknown := slices.DeleteFunc(slices.Sorted(maps.Keys(row.repos)), func(name string) bool {
			return cfg.Repos[name] != nil
		})
		if len(unknown) > 0 {
			how := "Add each of them with config --repo NAME=BASE"
			if !cfg.proposes() {
				how = fmt.Sprintf("A run with the target %s takes no other repository", cfg.Base)
			}

			found = append(
				found, fmt.Sprintf("%s: the run holds no repository %s. %s", row.Ref, strings.Join(unknown, " "), how),
			)

			continue
		}

		dropped, err := r.droppedBranches(row)
		if err != nil {
			return err
		}

		found = append(found, dropped...)
	}

	return refuseRows(found)
}

// droppedBranches returns one line per repository that a row drops although
// the task has a branch there.
func (r *run) droppedBranches(row *triageRow) ([]string, error) {
	t := r.st.Tasks[row.Ref]
	if t == nil {
		return nil, nil
	}

	var found []string

	for _, name := range slices.Sorted(maps.Keys(t.Repos)) {
		held := r.st.Config.Repos[name]
		if _, kept := row.repos[name]; kept || held == nil {
			continue
		}

		// The branch lives in the work clone of the repository.
		clone, err := r.clone(held.Path, held.Base)
		if err != nil {
			return nil, err
		}

		branch := cmp.Or(t.Repos[name].Branch, taskBranch(row.Ref))

		has, err := branchExists(clone, branch)
		if err != nil {
			return nil, err
		}

		if has {
			found = append(found, fmt.Sprintf(
				"%s: the task has the branch %s in %s, so the row keeps the repository %s",
				row.Ref, branch, held.Path, name,
			))
		}
	}

	return found, nil
}

// checkJoining refuses the rows when the queue filters of the run keep one
// of their tasks from the run.
//
// The filters apply to each task that joins the run, such as a task that
// the run filed during the run. The function also refuses a task that joins
// when one of its blockers sits outside the run and the filters keep that
// blocker from the run, as [screen] says. It refuses a pending task that
// the run holds for such a blocker too, because next starts that task.
//
// A blocker that the run does not hold can have a row of its own. The
// function then judges that blocker as the task of its row, and it refuses
// each task that waits for a refused blocker, because that blocker does not
// join the run. The run keeps each task that it holds, so the function does
// not apply the filters to those tasks again.
func (r *run) checkJoining(rows []*triageRow, deps map[string][]string) error {
	filters := r.st.Config.Filters
	if len(filters) == 0 {
		return nil
	}

	s := &screen{r: r, filters: filters, outside: map[string][]string{}}

	var checked []string

	for ref := range r.st.Tasks {
		s.skip = append(s.skip, ref)
	}

	for _, row := range rows {
		held := r.st.Tasks[row.Ref]
		if slices.Contains(checked, row.Ref) || (held != nil && held.State != statePending) {
			continue
		}

		checked = append(checked, row.Ref)
		s.outside[row.Ref] = slices.DeleteFunc(
			slices.Clone(deps[row.Ref]), func(b string) bool { return r.st.Tasks[b] != nil },
		)

		if held == nil {
			s.judged = append(s.judged, row.Ref)
		}
	}

	refused, err := s.refusals(checked)
	if err != nil || len(refused) == 0 {
		return err
	}

	text := fmt.Sprintf(
		"the triage refuses %s of the list because of the queue filters of the run, %s, so it loads no task:\n%s\nRemove"+
			" the rows of those tasks, or change the filters with config",
		counted(len(refused), "task"),
		filtersText(filters),
		lines(refused),
	)

	var pending []string

	for _, one := range refused {
		if r.st.Tasks[one.ref] != nil {
			pending = append(pending, one.ref)
		}
	}

	if len(pending) > 0 {
		each := "it"
		if len(pending) > 1 {
			each = "each of them"
		}

		text += fmt.Sprintf(
			". The run holds %s, and next starts %s before its blocker lands. So also set %s to noted with set REF noted"+
				" --note TEXT, unless config lets the blocker in",
			strings.Join(pending, " "),
			each,
			each,
		)
	}

	return errors.New(text)
}

// takeLimit splits the --limit filter from the other filters of aven list.
// The limit is 0 without the filter.
func takeLimit(filters []string) ([]string, int, error) {
	const name = "--limit"

	rest, limit := []string{}, 0

	for n := 0; n < len(filters); n++ {
		value, joined := strings.CutPrefix(filters[n], name+"=")

		switch {
		case joined:
		case filters[n] != name:
			rest = append(rest, filters[n])

			continue

		default:
			n++

			value = ""
			if n < len(filters) {
				value = filters[n]
			}
		}

		count, err := strconv.ParseUint(value, 10, 31)
		if err != nil || count == 0 {
			return nil, 0, fmt.Errorf("--limit takes a whole number of at least 1, not %q", value)
		}

		limit = int(count)
	}

	return rest, limit, nil
}

// untriagedRow is one task that the untriaged command prints.
type untriagedRow struct {
	Ref      string `json:"ref"`
	Title    string `json:"title"`
	Priority string `json:"priority"`
}

// untriaged prints one triage row per open aven task that the run does not
// hold and that its queue filters let in. The list leaves out every epic.
//
// aven list takes one value of --status, --priority, and --label. It has no
// filter that leaves a value out and no filter for an epic. So the config
// of the run holds the filters of those dimensions, and the command applies
// them itself. It also applies --limit itself, after it drops the tasks
// that the run holds.
func (r *run) untriaged(args []string) error {
	filters, limit, err := takeLimit(args)
	if err != nil {
		return err
	}

	var named []string

	// aven refuses --open beside --all, --deleted, or --upcoming, and it
	// refuses a second --open. With one of those flags, the command itself
	// drops each closed or deleted task.
	command := []string{"list", "--json", "--open"}

	for _, arg := range filters {
		name, _, _ := strings.Cut(arg, "=")

		dim, isFlag := strings.CutPrefix(name, "--")
		if isFlag && slices.Contains(dimensions, dim) {
			named = append(named, name)
		}

		if slices.Contains([]string{"--open", "--all", "--deleted", "--upcoming"}, name) {
			command = command[:2]
		}
	}

	if len(named) > 0 {
		slices.Sort(named)

		named = slices.Compact(named)

		return fmt.Errorf(
			"untriaged takes no %s filter, because the queue filters of the run apply to each status, priority, label,"+
				" and epic. Set them with config, such as config %s VALUE, and run untriaged without them",
			strings.Join(named, " or "), named[0],
		)
	}

	listed, err := avenJSON[[]*avenTask](r, append(command, filters...)...)
	if err != nil {
		return err
	}

	// The run can change while aven answers.
	r.st, err = loadState(r.dir)
	if err != nil {
		return err
	}

	rows := []untriagedRow{}

	for _, t := range listed {
		if t.open() && !t.IsEpic && r.st.Tasks[t.Ref] == nil && len(leftOut(r.st.Config.Filters, t)) == 0 &&
			(limit == 0 || len(rows) < limit) {
			rows = append(rows, untriagedRow{Ref: t.Ref, Title: t.Title, Priority: t.Priority})
		}
	}

	return r.printJSON(rows)
}
