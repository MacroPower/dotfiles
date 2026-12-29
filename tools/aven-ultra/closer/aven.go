package closer

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/proc"
)

// createdRef matches the ref in the output of aven add.
var createdRef = regexp.MustCompile(`^created (\S+)`)

// avenTask is a task as aven list and aven show print it.
type avenTask struct {
	EpicParent *epicParent `json:"epic_parent"`

	Ref      string   `json:"ref"`
	Title    string   `json:"title"`
	Project  string   `json:"project"`
	Status   string   `json:"status"`
	Priority string   `json:"priority"`
	Labels   []string `json:"labels"`
	Deleted  bool     `json:"deleted"`
	IsEpic   bool     `json:"is_epic"`
}

// epicParent is the epic that holds a task.
type epicParent struct {
	Ref  string `json:"ref"`
	Open bool   `json:"open"`
}

// open reports whether the task is open.
func (t *avenTask) open() bool {
	return !t.Deleted && slices.Contains(openStatuses, t.Status)
}

// carried returns what the task carries in a dimension of the queue
// filters.
func (t *avenTask) carried(dim string) []string {
	switch dim {
	case dimStatus:
		return []string{t.Status}
	case dimPriority:
		return []string{t.Priority}
	case dimLabel:
		return t.Labels
	default:
		if t.EpicParent == nil {
			return nil
		}

		return []string{t.EpicParent.Ref}
	}
}

// aven runs an aven command that must pass in the main checkout.
func (r *run) aven(args ...string) (string, error) {
	return proc.Text(r.repo, "aven", args...) //nolint:wrapcheck // the error names the command
}

// avenText runs an aven command that reads a text on its standard input, so
// aven reads no part of the text as an option.
func (r *run) avenText(text string, args ...string) (string, error) {
	out, err := proc.Run(r.repo, text, "aven", args...)

	return out.Stdout, err //nolint:wrapcheck // the error names the command
}

// avenJSON runs an aven command and decodes the JSON text that it prints.
func avenJSON[T any](r *run, args ...string) (T, error) {
	var value T

	out, err := r.aven(args...)
	if err != nil {
		return value, err
	}

	err = json.Unmarshal([]byte(out), &value)
	if err != nil {
		return value, fmt.Errorf("reading the output of %s: %w", proc.Join(append([]string{"aven"}, args...)...), err)
	}

	return value, nil
}

// note adds a note to an aven task.
func (r *run) note(ref, text string) error {
	_, err := r.avenText(text, "note", ref, "--stdin")

	return err
}

// setStatus sets the status of an aven task.
func (r *run) setStatus(ref, status string) error {
	_, err := r.aven("edit", ref, "--status", status)

	return err
}

// show returns an aven task.
func (r *run) show(ref string) (*avenTask, error) {
	t, err := avenJSON[avenTask](r, "show", ref, "--json")

	return &t, err
}

// labels returns each label that aven knows.
func (r *run) labels() ([]string, error) {
	return avenJSON[[]string](r, "label", "list", "--json")
}

// dependencies returns the refs of the open tasks that aven records as
// blockers of a task.
func (r *run) dependencies(ref string) ([]string, error) {
	type blocker struct {
		Ref        string `json:"ref"`
		Unresolved bool   `json:"unresolved"`
	}

	listed, err := avenJSON[struct {
		DependsOn []blocker `json:"depends_on"`
	}](r, "dep", "list", ref, "--json")

	refs := []string{}

	for _, b := range listed.DependsOn {
		if b.Unresolved {
			refs = append(refs, b.Ref)
		}
	}

	return refs, err
}
