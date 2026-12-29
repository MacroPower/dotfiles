package review

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/proc"
)

const (
	// marker is the metadata key that counts the reviews that a task has
	// passed.
	marker = "review"

	// miscEpic is the title of the epic of each project that holds its
	// standalone tasks. The track-issue skill tells every agent to use
	// this exact title.
	miscEpic = "Miscellaneous"

	statusActive   = "active"
	statusCanceled = "canceled"

	// fieldStatus is the name of the status, as a field and as a flag.
	fieldStatus = "status"
)

var (
	// openStatuses lists the statuses of an open aven task.
	openStatuses = []string{"inbox", "backlog", "todo", statusActive}

	// queuedStatuses lists the statuses of the queue of a run without a
	// status filter. An active task has an implementer, so the queue
	// leaves it out.
	queuedStatuses = []string{"inbox", "backlog", "todo"}

	// priorities lists the priorities of aven, highest first.
	priorities = []string{"urgent", "high", "medium", "low", "none"}

	// closeStatuses maps each kind of a close to the status that it sets.
	closeStatuses = map[string]string{
		kindFixed:     "done",
		kindDuplicate: statusCanceled,
		kindInvalid:   statusCanceled,
		kindWontfix:   statusCanceled,
	}

	digits        = regexp.MustCompile(`^\d+$`)
	projectPrefix = regexp.MustCompile(`\bprefix=(\S+)`)
	createdRef    = regexp.MustCompile(`^created (\S+)`)
)

// avenRow is a task as aven list prints it.
type avenRow struct {
	EpicParent *struct {
		Ref string `json:"ref"`
	} `json:"epic_parent"`

	Ref      string `json:"ref"`
	Title    string `json:"title"`
	Project  string `json:"project"`
	Status   string `json:"status"`
	Priority string `json:"priority"`
	Deleted  bool   `json:"deleted"`
	IsEpic   bool   `json:"is_epic"`
}

// avenTask is a task as aven show --full prints it. It is the zero value
// when aven does not know the task.
type avenTask struct {
	Metadata     map[string]any `json:"metadata"`
	Description  string         `json:"description"`
	Dependencies struct {
		DependsOn []avenRef `json:"depends_on"`
		Blocks    []avenRef `json:"blocks"`
	} `json:"dependencies"`
	Task avenRow `json:"task"`
}

// avenRef names a linked task.
type avenRef struct {
	Ref string `json:"ref"`
}

// known reports whether aven knows the task.
func (t *avenTask) known() bool {
	return t.Task.Ref != ""
}

// exists reports whether aven knows the task and nobody deleted it.
func (t *avenTask) exists() bool {
	return t.known() && !t.Task.Deleted
}

// open reports whether the task is open.
func (t *avenTask) open() bool {
	return t.exists() && slices.Contains(openStatuses, t.Task.Status)
}

// marked reports whether the task carries the review marker.
func (t *avenTask) marked() bool {
	_, ok := t.Metadata[marker]

	return ok
}

// count returns the count of reviews that the marker of the task records.
// A task without the marker has the count 0, and so does a marker whose
// value is not a number.
func (t *avenTask) count() int {
	value := fmt.Sprint(t.Metadata[marker])
	if !digits.MatchString(value) {
		return 0
	}

	n, err := strconv.Atoi(value)
	if err != nil {
		return 0
	}

	return n
}

// movedTo returns the project that a task of the run moved to, or an empty
// text.
//
// aven finds a task by the part of its ref after the prefix. So the ref
// that the run holds still names a task after the move, though the prefix
// of the task changed. The text is empty for a deleted task and for a task
// that aven does not know.
func (r *run) movedTo(full *avenTask) string {
	if !full.exists() || full.Task.Project == r.st.Config.Project {
		return ""
	}

	return full.Task.Project
}

// exec runs a program in the main checkout and returns its output without
// the white space around it.
func (r *run) exec(name string, args ...string) (string, error) {
	return execIn(r.repo, name, args...)
}

// execIn runs a program in dir and returns its output without the white
// space around it.
func execIn(dir, name string, args ...string) (string, error) {
	out, err := proc.Run(dir, "", name, args...)
	if err != nil {
		return "", err //nolint:wrapcheck // the error names the command
	}

	return strings.TrimSpace(out.Stdout), nil
}

// tryIn runs a program in dir and reports whether it succeeded. The error
// is set only when the program cannot start.
func tryIn(dir, name string, args ...string) (proc.Output, bool, error) {
	out, err := proc.Run(dir, "", name, args...)

	var exit *proc.ExitError

	if errors.As(err, &exit) {
		return out, false, nil
	}

	if err != nil {
		return out, false, err //nolint:wrapcheck // the error names the command
	}

	return out, true, nil
}

// aven runs an aven command and returns its output.
func (r *run) aven(args ...string) (string, error) {
	return r.exec("aven", args...)
}

// note adds a note to a task. aven reads the text on its standard input,
// so it does not read a part of the text as an option.
func (r *run) note(ref, text string) error {
	_, err := proc.Run(r.repo, text, "aven", "note", ref, "--stdin")

	return err //nolint:wrapcheck // the error names the command
}

// show returns a task as aven shows it.
func (r *run) show(ref string) (*avenTask, error) {
	out, ok, err := tryIn(r.repo, "aven", "show", ref, "--full", "--json")
	if err != nil || !ok {
		return &avenTask{}, err
	}

	var full avenTask

	err = json.Unmarshal([]byte(out.Stdout), &full)
	if err != nil {
		return nil, fmt.Errorf("reading the output of aven show %s: %w", ref, err)
	}

	return &full, nil
}

// list returns the tasks that aven list prints for the given flags.
func (r *run) list(project string, flags ...string) ([]avenRow, error) {
	out, err := r.aven(append([]string{"list", "--json", "--project", project}, flags...)...)
	if err != nil {
		return nil, err
	}

	var rows []avenRow

	err = json.Unmarshal([]byte(out), &rows)
	if err != nil {
		return nil, fmt.Errorf("reading the output of aven list: %w", err)
	}

	return rows, nil
}

// checkProject checks that aven knows the key of a project. aven project
// list prints one line per project, with the key first and the prefix of
// its refs after it.
func (r *run) checkProject(key string) error {
	out, err := r.aven("project", "list")
	if err != nil {
		return err
	}

	var owner string

	for line := range strings.Lines(out) {
		name, _, _ := strings.Cut(strings.TrimSpace(line), " ")
		if name == key {
			return nil
		}

		prefix := projectPrefix.FindStringSubmatch(line)
		if owner == "" && prefix != nil && strings.EqualFold(prefix[1], key) {
			owner = name
		}
	}

	if owner != "" {
		return fmt.Errorf(
			"--project takes the key of a project, and %s is the prefix of the refs of %s. Pass --project %s",
			key, owner, owner,
		)
	}

	return fmt.Errorf("aven does not know the project %s. `aven project list` prints each key", key)
}

// labels returns the name of each label of aven.
func (r *run) labels() ([]string, error) {
	out, err := r.aven("label", "list")
	if err != nil {
		return nil, err
	}

	var names []string

	for line := range strings.Lines(out) {
		name, _, _ := strings.Cut(strings.TrimSpace(line), " ")
		if name != "" {
			names = append(names, name)
		}
	}

	return names, nil
}

// epicRefs returns the ref of each epic of the --epic flags, as aven
// prints it. aven also takes a ref in lowercase or without its prefix. The
// queue compares each ref with the epic that aven prints for a task.
func (r *run) epicRefs(refs []string) ([]string, error) {
	found := []string{}

	for _, ref := range refs {
		full, err := r.show(ref)
		if err != nil {
			return nil, err
		}

		if !full.known() {
			return nil, unknownTask(ref)
		}

		if !full.Task.IsEpic {
			return nil, fmt.Errorf(
				"%s is not an epic. `aven list --epics` prints the epics of the project", full.Task.Ref,
			)
		}

		if !slices.Contains(found, full.Task.Ref) {
			found = append(found, full.Task.Ref)
		}
	}

	return found, nil
}

// unknownTask reports a ref that aven does not know.
func unknownTask(ref string) error {
	return fmt.Errorf("aven does not know the task %s", ref)
}
