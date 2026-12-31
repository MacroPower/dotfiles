package closer

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/cli"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
)

// miscEpic is the title of the epic of each project that holds its
// standalone tasks.
const miscEpic = "Miscellaneous"

// entryID matches the ID of an entry, which is the first letter of its
// list and its number in that list.
var entryID = regexp.MustCompile(`^[DdFf][1-9]\d*$`)

// setupFile adds the flags of the file command.
func setupFile(fs *flag.FlagSet) func(*run, []string) error {
	var labels cli.List

	epic := ""

	fs.Func(
		"epic",
		"the open `EPIC` of each new task. The default of a follow-up is the open epic of REF. The default of"+
			" a defect, and of a follow-up of a REF without an open epic in its project, is the "+miscEpic+" epic of the"+
			" project",
		func(text string) error {
			epic = text

			return checkText(text, "the ref of an epic")
		},
	)
	fs.Func("label", "a `LABEL` of each new task in addition to its type. Repeat the flag for more labels. The command"+
		" creates each label that aven does not know", func(text string) error {
		labels = append(labels, text)

		return checkText(text, "the name of a label")
	})

	return func(r *run, args []string) error {
		for _, id := range args[2:] {
			if !entryID.MatchString(id) {
				return fmt.Errorf(
					"%w: give D1 for the first entry of defects or F1 for the first entry of followups in place of %q",
					cli.ErrUsage, id,
				)
			}
		}

		err := r.current()
		if err != nil {
			return err
		}

		f := &filer{run: r, ref: args[0], epic: epic, labels: labels}

		return f.file(args[1], args[2:])
	}
}

// filer is one file command.
type filer struct {
	*run

	// ref is the task that reported the entries.
	ref string

	// project is the aven project of that task.
	project string

	// epic is the value of the --epic flag.
	epic   string
	labels []string
}

// filing is an entry that the command files.
type filing struct {
	id    string
	epic  string
	entry newTask
}

// key returns the key under which the state records the task of an entry.
// The same ID can name another entry in the result of a later launch, so
// the key comes from the content of the entry.
//
// A run can continue from a state file that the Python version of the
// command wrote. So the key is the hash of the JSON text that Python writes
// for the content, which holds only ASCII characters.
func (e *newTask) key() (string, error) {
	var text strings.Builder

	for n, part := range []string{e.Title, e.Type, e.Description} {
		quoted, err := runs.Encode(part, "")
		if err != nil {
			return "", fmt.Errorf("encoding the entry: %w", err)
		}

		if n > 0 {
			text.WriteString(", ")
		}

		for _, char := range quoted {
			// Python escapes the delete character, and Go does not.
			if char < 0x7f {
				text.WriteRune(char)

				continue
			}

			for _, unit := range utf16.Encode([]rune{char}) {
				fmt.Fprintf(&text, `\u%04x`, unit)
			}
		}
	}

	digest := sha256.Sum256([]byte("[" + text.String() + "]"))

	return hex.EncodeToString(digest[:])[:16], nil
}

// file creates one aven task per named entry of a result.
//
// The command checks the entries and the epic before it creates a task. The
// state records the ref of each task that the command creates, so a second
// call after a failed aven command finishes that task. A call for an entry
// that has a task files nothing, and a relaunch of the task that reported
// the entry does not change that. When the caller deleted the task of an
// entry, the command files the entry again. The command does not look for
// duplicates, because two results can report one defect in different words.
func (f *filer) file(result string, ids []string) error {
	entries, err := f.entries(result, ids)
	if err != nil {
		return err
	}

	return f.change(func() error {
		filings, err := f.plan(entries)
		if err != nil || len(filings) == 0 {
			return err
		}

		err = f.createLabels(filings)
		if err != nil {
			return err
		}

		for _, one := range filings {
			err = f.fileEntry(one)
			if err != nil {
				return err
			}
		}

		return nil
	})
}

// entries returns the named entries of the result in a file. Each filing
// has no epic yet.
func (f *filer) entries(file string, ids []string) ([]*filing, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("%s does not exist. Pass the path that step printed in the file field: %w", file, err)
	}

	var res result

	err = json.Unmarshal(data, &res)

	var syntax *json.SyntaxError

	if errors.As(err, &syntax) {
		return nil, fmt.Errorf("%s does not hold JSON: %w", file, err)
	}

	if err != nil || res.Ref != f.ref {
		return nil, fmt.Errorf("%s does not hold the result of a launch of %s", file, f.ref)
	}

	var found []*filing

	for _, id := range ids {
		id = strings.ToUpper(id)

		if slices.ContainsFunc(found, func(one *filing) bool { return one.id == id }) {
			continue
		}

		field, listed := "defects", res.Defects
		if id[0] == 'F' {
			field, listed = "followups", res.Followups
		}

		// The pattern of the IDs admits only a number.
		n, err := strconv.Atoi(id[1:])
		if err != nil || n > len(listed) {
			return nil, fmt.Errorf(
				"the result of %s has no entry %s, because its %s list has the length %d. The command filed nothing",
				f.ref, id, field, len(listed),
			)
		}

		found = append(found, &filing{id: id, entry: listed[n-1]})
	}

	return found, nil
}

// plan returns the entries that need a task, with their epics. It prints a
// line for each entry whose task an earlier call finished.
//
// A follow-up continues the work of the task that reported it, so it takes
// the open epic of that task. Every other entry takes the epic that holds
// the standalone tasks of the project.
func (f *filer) plan(entries []*filing) ([]*filing, error) {
	t, err := f.st.held(f.ref)
	if err != nil {
		return nil, err
	}

	reporter, err := f.show(f.ref)
	if err != nil {
		return nil, err
	}

	f.project = reporter.Project

	if f.epic != "" {
		f.epic, err = f.openEpic(f.epic)
		if err != nil {
			return nil, err
		}
	}

	own, err := f.ownEpic(reporter)
	if err != nil {
		return nil, err
	}

	var (
		filings []*filing
		misc    string
	)

	for _, one := range entries {
		done, err := f.filed(t, one)
		if err != nil {
			return nil, err
		}

		if done {
			continue
		}

		one.epic = f.epic
		if one.epic == "" && one.id[0] == 'F' {
			one.epic = own
		}

		if one.epic == "" {
			if misc == "" {
				misc, err = f.miscEpic()
				if err != nil {
					return nil, err
				}
			}

			one.epic = misc
		}

		filings = append(filings, one)
	}

	return filings, nil
}

// filed reports whether an earlier call finished the task of an entry. It
// drops the record of a task that the caller deleted.
func (f *filer) filed(t *task, one *filing) (bool, error) {
	key, err := one.entry.key()
	if err != nil {
		return false, err
	}

	made := t.Filed[key]
	if made == nil {
		return false, nil
	}

	filed, err := f.show(made.Ref)
	if err != nil {
		return false, err
	}

	if filed.Deleted {
		delete(t.Filed, key)

		return false, nil
	}

	if made.Done {
		f.printf("KEPT %s, which an earlier call filed for %s", made.Ref, one.id)
	}

	return made.Done, nil
}

// openEpic returns the ref of an open epic of the project, as aven prints
// it. aven checks the epic only when it links a task, and the new task
// exists by then.
func (f *filer) openEpic(ref string) (string, error) {
	t, err := f.show(ref)
	if err != nil {
		return "", err
	}

	if !t.IsEpic || !t.open() {
		return "", fmt.Errorf("%s is not an open epic. Pass the ref of an open epic with --epic", ref)
	}

	if t.Project != f.project {
		return "", fmt.Errorf(
			"the epic %s belongs to the project %s, and the command files tasks in the project %s. Pass an epic of that"+
				" project with --epic",
			t.Ref,
			t.Project,
			f.project,
		)
	}

	return t.Ref, nil
}

// ownEpic returns the open epic of the task that reported the entries, or
// an empty text. aven refuses to link a task to an epic of another project.
// The reporting task can be in such an epic, because aven lets a task move
// to another project.
func (f *filer) ownEpic(reporter *avenTask) (string, error) {
	parent := reporter.EpicParent
	if parent == nil || !parent.Open {
		return "", nil
	}

	epic, err := f.show(parent.Ref)
	if err != nil || epic.Project != f.project {
		return "", err
	}

	return parent.Ref, nil
}

// miscEpic returns the ref of the open epic that holds the standalone
// tasks of the project.
func (f *filer) miscEpic() (string, error) {
	rows, err := avenJSON[[]*avenTask](f.run, "list", "--epics", "--json", "--project", f.project)
	if err != nil {
		return "", err
	}

	fix := fmt.Sprintf("File it with `aven add --project %s %s --epic`", f.project, miscEpic)
	named := false

	for _, t := range rows {
		if t.Title != miscEpic || t.Deleted {
			continue
		}

		if t.open() {
			return t.Ref, nil
		}

		if !named {
			named = true
			fix = fmt.Sprintf("Reopen it with `aven edit %s --status inbox`", t.Ref)
		}
	}

	return "", fmt.Errorf(
		"the project %s has no open %s epic. %s, and run the command again, or pass --epic with the ref of another epic",
		f.project,
		miscEpic,
		fix,
	)
}

// createLabels creates each label of the entries that aven does not know.
func (f *filer) createLabels(filings []*filing) error {
	known, err := f.run.labels()
	if err != nil {
		return err
	}

	needed := slices.Clone(f.labels)
	for _, one := range filings {
		needed = append(needed, one.entry.Type)
	}

	slices.Sort(needed)

	for _, label := range slices.Compact(needed) {
		if slices.Contains(known, label) {
			continue
		}

		_, err = f.aven("label", "create", label)
		if err != nil {
			return err
		}
	}

	return nil
}

// fileEntry creates the task of one entry, adds it to its epic, and links
// it to the task that reported the entry.
//
// The function saves the ref of the new task before the next aven command.
// When a later command fails, the next call continues with that task. aven
// accepts a link that exists already, so the call can repeat the link. A
// task that has an epic keeps it.
func (f *filer) fileEntry(one *filing) error {
	made, err := f.create(one)
	if err != nil {
		return err
	}

	t, err := f.show(made.Ref)
	if err != nil {
		return err
	}

	if t.EpicParent == nil {
		_, err = f.aven("epic", addArg, made.Ref, one.epic)
		if err != nil {
			return err
		}

		t.EpicParent = &epicParent{Ref: one.epic}
	}

	_, err = f.aven("related", addArg, made.Ref, f.ref)
	if err != nil {
		return err
	}

	skipped := ""
	if why := leftOut(f.st.Config.Filters, t); len(why) > 0 {
		skipped = fmt.Sprintf(" The queue filters of the run leave it out: %s.", strings.Join(why, ", and "))
	}

	kind := "defect"
	if one.id[0] == 'F' {
		kind = "follow-up"
	}

	title, err := runs.Encode(one.entry.Title, "")
	if err != nil {
		return fmt.Errorf("encoding the title: %w", err)
	}

	epic := t.EpicParent.Ref

	err = runs.AppendFile(filepath.Join(f.dir, runNotes), fmt.Sprintf(
		"- Filed %s (%s, epic %s), %s, for a %s that %s reported.%s\n",
		made.Ref, one.entry.Type, epic, title, kind, f.ref, skipped,
	))
	if err != nil {
		return fmt.Errorf("adding a line to %s: %w", runNotes, err)
	}

	made.Done = true

	err = f.st.save(f.dir)
	if err != nil {
		return err
	}

	f.printf("FILED %s for %s type=%s epic=%s %s.%s", made.Ref, one.id, one.entry.Type, epic, title, skipped)

	return nil
}

// create creates the aven task of an entry, unless an earlier call created
// it. The task gets the type of the entry and the labels of the command.
//
// The task also gets the status backlog, which the default queue filters
// leave out, so the run does not take the tasks that it files.
func (f *filer) create(one *filing) (*filedTask, error) {
	t := f.st.Tasks[f.ref]

	key, err := one.entry.key()
	if err != nil {
		return nil, err
	}

	if made := t.Filed[key]; made != nil {
		return made, nil
	}

	args := []string{addArg, "--project", f.project, "--status", statusBacklog}
	for _, label := range unique(append([]string{one.entry.Type}, f.labels...)) {
		args = append(args, "--label", label)
	}

	printed, err := f.avenText(one.entry.Description, append(args, "--description-stdin", "--", one.entry.Title)...)
	if err != nil {
		return nil, err
	}

	ref := createdRef.FindStringSubmatch(printed)
	if ref == nil {
		return nil, fmt.Errorf("aven add printed no ref of the task for %s:\n%s", one.id, printed)
	}

	if t.Filed == nil {
		t.Filed = map[string]*filedTask{}
	}

	t.Filed[key] = &filedTask{Ref: ref[1]}

	return t.Filed[key], f.st.save(f.dir)
}
