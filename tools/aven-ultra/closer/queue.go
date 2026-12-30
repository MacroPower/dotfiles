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
// for every other task and runs alone, so no task starts while a started
// task marked last is busy. The files of a task do not make it wait, because
// the caller resolves an easy conflict at the landing.
func (st *state) pick() []string {
	if slices.ContainsFunc(st.refs(busyStates...), func(ref string) bool { return st.Tasks[ref].Last }) {
		return nil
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

		if len(st.blockers(t)) > 0 || (t.Last && othersOpen) {
			continue
		}

		chosen = append(chosen, ref)

		if t.Last {
			break
		}
	}

	return chosen
}

// waits returns the unsettled tasks that keep a pending task from its start.
// For a task marked last, they include each pending task without that mark.
// The result omits each started task that keeps the task from its start only
// because one of the two is marked last. A started task waits for none, so it
// is never part of a [state.cycle].
func (st *state) waits(ref string) []string {
	t := st.Tasks[ref]
	if t.State != statePending {
		return nil
	}

	found := st.blockers(t)
	if !t.Last {
		return found
	}

	for _, other := range st.refs(statePending) {
		if !st.Tasks[other].Last {
			found = append(found, other)
		}
	}

	return found
}

// cycle returns the refs of the shortest chain of [state.waits] from a
// pending task back to the same task, or none when no chain leads back to
// it. Each task of the chain waits for the next one, so none of them ever
// starts.
func (st *state) cycle(ref string) []string {
	// waiting maps each task of the search to the task that waits for it.
	waiting := map[string]string{}

	for queue := []string{ref}; len(queue) > 0; queue = queue[1:] {
		from := queue[0]

		for _, blocker := range st.waits(from) {
			if blocker == ref {
				refs := []string{ref}
				for at := from; at != ref; at = waiting[at] {
					refs = append(refs, at)
				}

				refs = append(refs, ref)
				slices.Reverse(refs)

				return refs
			}

			if _, ok := waiting[blocker]; !ok {
				waiting[blocker] = from
				queue = append(queue, blocker)
			}
		}
	}

	return nil
}

// lastRemedy tells the caller how to break a cycle that holds a task marked
// last. The mark can repeat an after entry of the task, and then only the
// removal of the entry of another task breaks the cycle. A change of the mark
// is the only remedy when aven records each after entry of the cycle.
const lastRemedy = "A task with last set to true also waits for each pending task without it, so the line remains when" +
	" you remove only its after entry for such a task. Remove the entry of another task of the line instead. When" +
	" neither the row of the task marked last nor aven names the next task of the line as its blocker, you can also" +
	" load its row with last set to false, or load the row of every other task of the line with last set to true."

// cycleText returns the text that names the tasks of a cycle in their
// order.
func cycleText(refs []string) string {
	return refs[0] + " waits for " + strings.Join(refs[1:], ", which waits for ")
}

// deadlock returns the line that names a pending task of a [state.cycle], or
// an empty text.
func (st *state) deadlock(ref string) string {
	refs := st.cycle(ref)
	if refs == nil {
		return ""
	}

	return fmt.Sprintf("stuck %s | %s", cycleText(refs), st.Tasks[ref].Title)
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
