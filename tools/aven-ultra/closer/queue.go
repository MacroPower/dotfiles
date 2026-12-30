package closer

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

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
// A task waits for each task of its after list. A task marked last waits
// for every other task and runs alone. The files of a task do not make it
// wait, because the caller resolves an easy conflict at the landing.
func (st *state) pick() []string {
	lastBusy := slices.ContainsFunc(st.refs(busyStates...), func(ref string) bool { return st.Tasks[ref].Last })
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

		if len(st.blockers(t)) > 0 || (t.Last && (othersOpen || lastBusy)) {
			continue
		}

		lastBusy = lastBusy || t.Last

		chosen = append(chosen, ref)
	}

	return chosen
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
