package closer

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/proc"
)

// The dimensions of the queue filters.
const (
	dimStatus   = "status"
	dimPriority = "priority"
	dimLabel    = "label"
	dimEpic     = "epic"
)

const (
	// noneSet stands for an empty setting in an output.
	noneSet = "none"

	statusBacklog = "backlog"
	statusActive  = "active"
	statusTodo    = "todo"
	statusDone    = "done"
)

var (
	// openStatuses lists the statuses of an open aven task.
	openStatuses = []string{"inbox", statusBacklog, statusTodo, statusActive}

	// priorities lists the priorities of aven, from low to high.
	priorities = []string{noneSet, "low", "medium", "high", "urgent"}

	// dimensions lists the dimensions of the queue filters in the order of
	// every output.
	dimensions = []string{dimStatus, dimPriority, dimLabel, dimEpic}

	// dimValues holds the values that the flags of a dimension take. The
	// queue holds only open tasks, so the status flags take only an open
	// status. The label flags take each label that aven knows, and the epic
	// flags take the ref of each epic. So those two dimensions list no
	// values.
	dimValues = map[string][]string{dimStatus: openStatuses, dimPriority: priorities}
)

// filter holds the queue filters of one dimension.
type filter struct {
	// Min lets in only the tasks of its priority or higher.
	Min string `json:"min,omitempty"`

	// Only lets in only the tasks that carry one of its values, and Skip
	// leaves out each task that carries one of its values.
	Only []string `json:"only,omitempty"`
	Skip []string `json:"skip,omitempty"`
}

// empty reports whether no flag set the filter.
func (f *filter) empty() bool {
	return f.Min == "" && len(f.Only)+len(f.Skip) == 0
}

// reasons returns why the filter leaves out a task. carried holds what the
// task carries in the dimension: its status, its priority, each of its
// labels, or its epic. It is empty for a task without a label or an epic.
func (f *filter) reasons(dim string, carried []string) []string {
	var found []string

	shares := func(value string) bool { return slices.Contains(carried, value) }
	either := strings.Join(f.Only, " or ")
	held := strings.Join(carried, " ")

	if len(f.Only) > 0 && !slices.ContainsFunc(f.Only, shares) {
		switch dim {
		case dimLabel:
			found = append(found, "it carries no label "+either)
		case dimEpic:
			found = append(found, "it is not a child of the epic "+either)
		default:
			found = append(found, fmt.Sprintf("its %s %s is not %s", dim, held, either))
		}
	}

	skipped := slices.DeleteFunc(slices.Clone(f.Skip), func(value string) bool { return !shares(value) })
	if len(skipped) > 0 {
		found = append(found, fmt.Sprintf("the run skips the %s %s", dim, strings.Join(skipped, " and ")))
	}

	least := slices.Index(priorities, f.Min)
	if f.Min != "" && !slices.ContainsFunc(carried, func(value string) bool {
		return slices.Index(priorities, value) >= least
	}) {
		found = append(found, fmt.Sprintf("its priority %s is lower than %s", held, f.Min))
	}

	return found
}

// leftOut returns why the queue filters leave out an aven task, with one
// reason per filter that the task fails.
func leftOut(filters map[string]*filter, t *avenTask) []string {
	var reasons []string

	for _, dim := range dimensions {
		if f := filters[dim]; f != nil {
			reasons = append(reasons, f.reasons(dim, t.carried(dim))...)
		}
	}

	return reasons
}

// filtersText returns the queue filters as the flags of init that set
// them. The text is empty without a filter.
func filtersText(filters map[string]*filter) string {
	var flags []string

	for _, dim := range dimensions {
		f := filters[dim]
		if f == nil {
			continue
		}

		for _, value := range f.Only {
			flags = append(flags, "--"+dim+" "+proc.Quote(value))
		}

		if f.Min != "" {
			flags = append(flags, "--min-"+dim+" "+f.Min)
		}

		for _, value := range f.Skip {
			flags = append(flags, "--skip-"+dim+" "+proc.Quote(value))
		}
	}

	return strings.Join(flags, " ")
}

// filterChange holds the values of the filter flags of init or config.
type filterChange struct {
	// set holds the flags by dimension.
	set map[string]*filter

	// clear holds the --any flags by dimension.
	clear map[string]*bool
}

// apply returns the queue filters after the flags. The flags of a dimension
// replace every filter of that dimension, and the --any flag of config
// removes them. Each other dimension keeps its filters.
//
// The function refuses the flags of a dimension that let no task into the
// queue, such as --status todo --skip-status todo, because the run then
// closes no task.
func (c *filterChange) apply(held map[string]*filter) (map[string]*filter, error) {
	filters := maps.Clone(held)

	for _, dim := range dimensions {
		named := &filter{Min: c.set[dim].Min, Only: unique(c.set[dim].Only), Skip: unique(c.set[dim].Skip)}
		text := filtersText(map[string]*filter{dim: named})

		if remove := c.clear[dim]; remove != nil && *remove {
			if !named.empty() {
				return nil, fmt.Errorf(
					"--any-%s removes the %s filters of the run, and %s sets them. Pass one or the other",
					dim,
					dim,
					text,
				)
			}

			delete(filters, dim)

			continue
		}

		if named.empty() {
			continue
		}

		if !named.letsIn(dim) {
			return nil, fmt.Errorf("the %s filters %s let no task into the queue", dim, text)
		}

		filters[dim] = named
	}

	return filters, nil
}

// letsIn reports whether any task passes the filter. A task carries one
// status and one priority, any set of labels, and at most one epic. A task
// with no label, or with one label of --label, passes the label filters
// whenever any task does. The same holds for the epic filters.
func (f *filter) letsIn(dim string) bool {
	tries := dimValues[dim]
	if tries == nil {
		tries = f.Only
	}

	if len(tries) == 0 {
		return len(f.reasons(dim, nil)) == 0
	}

	return slices.ContainsFunc(tries, func(value string) bool { return len(f.reasons(dim, []string{value})) == 0 })
}

// unique returns the values without a repeated one, in their order.
func unique(values []string) []string {
	found := make([]string, 0, len(values))

	for _, value := range values {
		if !slices.Contains(found, value) {
			found = append(found, value)
		}
	}

	return found
}

// check checks the labels and the epics that the flags name.
//
// The queue filters apply each label themselves, so a misspelled
// --skip-label skips no task, and a misspelled --label lets no task in. For
// the same reason, the function refuses a ref that names no epic. aven also
// takes a ref in lowercase or without its prefix. So the function replaces
// each value of the epic flags with the ref that aven prints. It asks aven
// only when a flag names a label or an epic.
func (c *filterChange) check(r *run) error {
	for _, refs := range [][]string{c.set[dimEpic].Only, c.set[dimEpic].Skip} {
		for n, ref := range refs {
			t, err := r.show(ref)
			if err != nil {
				return err
			}

			if !t.IsEpic {
				return fmt.Errorf("%s is not an epic. `aven list --epics` prints the epics of the project", t.Ref)
			}

			refs[n] = t.Ref
		}
	}

	named := unique(slices.Concat(c.set[dimLabel].Only, c.set[dimLabel].Skip))
	if len(named) == 0 {
		return nil
	}

	known, err := r.labels()
	if err != nil {
		return err
	}

	unknown := slices.DeleteFunc(named, func(label string) bool { return slices.Contains(known, label) })
	if len(unknown) > 0 {
		return fmt.Errorf(
			"aven knows no label %s. The labels of aven are %s. Name a label that aven knows",
			strings.Join(unknown, " "), cmp.Or(strings.Join(known, " "), noneSet),
		)
	}

	return nil
}
