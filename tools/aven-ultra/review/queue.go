package review

import (
	"iter"
	"slices"
	"strings"
)

// listed returns the tasks that pass the filters of the run. aven refuses
// --open beside --status, so a run with a status filter lists the tasks of
// that status alone. aven list has no filter for an epic, so listed applies
// that filter itself.
func (r *run) listed() ([]avenRow, error) {
	cfg := &r.st.Config

	flags := []string{"--open"}
	if cfg.Filters.Status != "" {
		flags = []string{"--status", cfg.Filters.Status}
	}

	if cfg.Filters.Priority != "" {
		flags = append(flags, "--priority", cfg.Filters.Priority)
	}

	if cfg.Filters.Label != "" {
		flags = append(flags, "--label", cfg.Filters.Label)
	}

	rows, err := r.list(cfg.Project, flags...)
	if err != nil || len(cfg.Filters.Epic) == 0 {
		return rows, err
	}

	return slices.DeleteFunc(rows, func(row avenRow) bool {
		return row.EpicParent == nil || !slices.Contains(cfg.Filters.Epic, row.EpicParent.Ref)
	}), nil
}

// unheld returns the tasks of the queue that the run does not hold. The
// queue of a run with --manual is empty. aven list does not print metadata,
// so unheld reads the count of each task from aven show.
func (r *run) unheld() ([]avenRow, error) {
	cfg := &r.st.Config
	if cfg.Manual {
		return nil, nil
	}

	statuses := queuedStatuses
	if cfg.Filters.Status != "" {
		statuses = []string{cfg.Filters.Status}
	}

	listed, err := r.listed()
	if err != nil {
		return nil, err
	}

	var rows []avenRow

	for _, row := range listed {
		if row.Deleted || row.IsEpic || !slices.Contains(statuses, row.Status) || r.st.Tasks[row.Ref] != nil {
			continue
		}

		full, err := r.show(row.Ref)
		if err != nil {
			return nil, err
		}

		if full.known() && full.count() < cfg.Pass {
			rows = append(rows, row)
		}
	}

	return rows, nil
}

// blocker returns the task of the run that keeps a pending task from
// starting, or an empty text when the task can start.
//
// The reviewers of a task can read each task that it links with a
// dependency. So a task waits while a task that depends on it is inflight,
// and while a task that it depends on is unsettled. A task that it depends
// on settles first, so its reviewers read the settled text.
//
// A pending task whose next launch is light does not hold back the tasks
// that depend on it. A review already approved its text, and fixes.md
// lists its queued fixes. The reviews of those tasks can hand it more
// fixes, and its light launch then applies all of them.
//
// aven refuses a cycle of dependencies. So each chain of waits ends at a
// task that can start, at an inflight task, or at a waiting task.
func (r *run) blocker(ref string) (string, error) {
	unsettled := r.st.inState(unsettledStates...)
	if len(unsettled) == 1 {
		return "", nil
	}

	full, err := r.show(ref)
	if err != nil {
		return "", err
	}

	// linked returns the unsettled task of a link.
	linked := func(link avenRef) (string, *task) {
		n := slices.IndexFunc(unsettled, func(known string) bool {
			return known != ref && strings.EqualFold(known, link.Ref)
		})
		if n < 0 {
			return "", nil
		}

		return unsettled[n], r.st.Tasks[unsettled[n]]
	}

	for _, link := range full.Dependencies.DependsOn {
		found, t := linked(link)
		if t != nil && (t.State != statePending || !t.light()) {
			return found, nil
		}
	}

	for _, link := range full.Dependencies.Blocks {
		found, t := linked(link)
		if t != nil && t.State == stateInflight {
			return found, nil
		}
	}

	return "", nil
}

// startable returns each pending task that can start, highest priority
// first. The tasks whose launch is light come last, whatever their
// priority. The reviews that run before them can hand them more fixes, and
// one launch then applies all of them.
//
// The sequence checks each task against the state at the moment that it
// reaches the task. So a caller that starts each task that it takes keeps
// a later task from starting beside a linked task.
func (r *run) startable() iter.Seq2[string, error] {
	return func(yield func(string, error) bool) {
		refs := r.st.byPriority(r.st.inState(statePending))

		slices.SortStableFunc(refs, func(a, b string) int {
			switch lightA, lightB := r.st.Tasks[a].light(), r.st.Tasks[b].light(); {
			case lightA == lightB:
				return 0
			case lightB:
				return -1
			default:
				return 1
			}
		})

		for _, ref := range refs {
			after, err := r.blocker(ref)
			if err != nil {
				yield("", err)

				return
			}

			if after == "" && !yield(ref, nil) {
				return
			}
		}
	}
}

// canStart reports whether a task can start in a free slot. While the run
// is paused, no task can start.
func (r *run) canStart() (bool, error) {
	if r.st.Paused || len(r.st.inState(stateInflight)) >= r.st.Config.Limit {
		return false, nil
	}

	for _, err := range r.startable() {
		return err == nil, err
	}

	rows, err := r.unheld()

	return len(rows) > 0, err
}

// sync settles each waiting or pending task that left the queue outside
// the run.
//
// A task that someone closed becomes closed. An open task that someone
// moved to another project becomes noted, because the run reviews only the
// tasks of its own project. Each such task that aven still shows gets a
// note for each answer that no launch applied. A close also ends the open
// questions of the task, and a move also ends its Close ask. The task gets
// a note for each of them, and a warning names each of them.
func (r *run) sync() error {
	for _, ref := range r.st.inState(statePending, stateWaiting) {
		full, err := r.show(ref)
		if err != nil {
			return err
		}

		if !full.open() {
			err = r.closedOutside(ref, full)
		} else if project := r.movedTo(full); project != "" {
			err = r.movedOutside(ref, project)
		}

		if err != nil {
			return err
		}
	}

	return nil
}

// retitle gives each task of the run the title that it has in aven.
//
// An agent or a user can change the title at any time, so each command that
// prints titles calls retitle first. One aven list gives the titles of most
// tasks. The list leaves out a deleted task, a task that is not available
// yet, and a task that moved to another project, so retitle reads each such
// task with aven show. A task that aven does not know keeps its last title.
func (r *run) retitle() error {
	if len(r.st.Tasks) == 0 {
		return nil
	}

	rows, err := r.list(r.st.Config.Project)
	if err != nil {
		return err
	}

	titles := make(map[string]string, len(rows))
	for _, row := range rows {
		titles[row.Ref] = row.Title
	}

	for ref, t := range r.st.Tasks {
		title, ok := titles[ref]
		if !ok {
			full, err := r.show(ref)
			if err != nil {
				return err
			}

			if !full.known() {
				continue
			}

			title = full.Task.Title
		}

		t.Title = title
	}

	return nil
}

// closedOutside settles a task that someone closed outside the run.
func (r *run) closedOutside(ref string, full *avenTask) error {
	questions := r.st.openOf(ref, askQuestion)

	if full.exists() {
		err := r.noteRest(ref)
		if err != nil {
			return err
		}

		for _, a := range questions {
			err = r.noteUnanswered(a)
			if err != nil {
				return err
			}
		}
	}

	r.warnEnded(questions, "closed outside the run")

	r.st.Tasks[ref].State = stateClosed

	for _, a := range r.st.openOf(ref, askQuestion, askClose, askProposal) {
		a.settle("the task closed outside the run")
	}

	return nil
}

// movedOutside settles a task that someone moved to another project
// outside the run.
func (r *run) movedOutside(ref, project string) error {
	err := r.noteRest(ref)
	if err != nil {
		return err
	}

	err = r.noteOpen(ref)
	if err != nil {
		return err
	}

	r.st.Tasks[ref].State = stateNoted
	r.warnf("%s moved to the project %s, so this run stops its review", ref, project)
	r.warnEnded(r.st.leave(ref, byMove), "moved to another project")

	return nil
}
