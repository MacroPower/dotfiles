package closer

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/launch"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
)

const (
	// recentLandings is how many landings the status command prints with
	// their times.
	recentLandings = 5

	// slowMargin is how many seconds longer than its median a timed step of
	// a landing takes before the landing prints a SLOW line. The step also
	// takes more than twice its median.
	slowMargin = 60
)

// timedSteps lists the steps of a landing whose time the run records, in
// the order in which a landing runs them. The commit step runs the commit
// hooks.
var timedSteps = []string{stepCheck, stepCommit}

// span returns a time span in seconds as text, such as 42s or 11m50s.
func span(seconds float64) string {
	s := int(math.RoundToEven(seconds))
	if s < 60 {
		return fmt.Sprintf("%ds", s)
	}

	return fmt.Sprintf("%dm%02ds", s/60, s%60)
}

// medians returns the median time of each timed step over the landings that
// ran each of their steps. A failed landing can stop a step early, so its
// times do not count.
func medians(landings []landingRecord) map[string]float64 {
	found := map[string]float64{}

	for _, step := range timedSteps {
		var times []float64

		for _, entry := range landings {
			if took, ok := entry.Times[step]; ok && passedCode(entry.Result) {
				times = append(times, took)
			}
		}

		if len(times) == 0 {
			continue
		}

		slices.Sort(times)

		found[step] = (times[(len(times)-1)/2] + times[len(times)/2]) / 2
	}

	return found
}

// timesText returns the time of each timed step of a landing. Each time
// comes with the median of its step when typical holds one.
func timesText(times, typical map[string]float64) string {
	var parts []string

	for _, step := range timedSteps {
		took, ok := times[step]
		if !ok {
			continue
		}

		part := step + "=" + span(took)
		if median, ok := typical[step]; ok {
			part += fmt.Sprintf(" (median %s)", span(median))
		}

		parts = append(parts, part)
	}

	return strings.Join(parts, " ")
}

// slowSteps returns the timed steps of a landing that took much longer than
// their medians.
func slowSteps(times, typical map[string]float64) []string {
	return slices.DeleteFunc(slices.Clone(timedSteps), func(step string) bool {
		median, ok := typical[step]

		return !ok || times[step] <= 2*median || times[step] <= median+slowMargin
	})
}

// stepTimeout returns how long in seconds a timed step of a landing runs
// before the landing stops it.
func (c *config) stepTimeout() float64 {
	return cmp.Or(c.StepTimeout, defaultStepTimeout)
}

// status prints the run and its next action.
//
// The command does not record its session as the session of the run. A
// session starts with this command, and [run.printAction] records the
// version of the skill text that the session loaded.
func (r *run) status([]string) error {
	err := r.printOrigin()
	if err != nil {
		return err
	}

	r.printConfig()

	st := r.st
	if st.ended() {
		r.printf("ended: %s", endedText)
	}

	err = r.printTasks()
	if err != nil {
		return err
	}

	if typical := medians(st.Landings); len(typical) > 0 {
		r.printf("median landing: %s", timesText(typical, nil))
	}

	for _, entry := range st.Landings[max(0, len(st.Landings)-recentLandings):] {
		r.printf("landing %s %s: %s", entry.Ref, entry.Result, timesText(entry.Times, nil))
	}

	for _, d := range r.disks() {
		r.printf("disk %s", d.text)
	}

	action, err := r.runAction()
	if err != nil {
		return err
	}

	return r.printAction(action)
}

// printOrigin prints where the run comes from, what stops its launches, and
// whether this session continues it.
func (r *run) printOrigin() error {
	st := r.st

	version, err := r.version()
	if err != nil {
		return err
	}

	made := st.Skill

	switch made {
	case version:
	case "":
		made = "not recorded, and this command comes from version " + version
	default:
		made += ", and this command comes from another version, " + version
	}

	ran, mine := st.Session, runs.Session()

	switch {
	case ran == "":
		ran = "not recorded"
	case mine == "":
		ran += ", and this command runs outside a session"
	case ran != mine:
		ran += ", and this command runs in another session, " + mine
	}

	setup, err := r.setupText()
	if err != nil {
		return err
	}

	r.printf("run=%s\nskill: %s\nsession: %s", r.dir, made, ran)

	if login := st.ExpiredLogin; login != nil {
		r.printf("expired login: %s", login.Text)
	}

	if limit := st.UsageLimit; limit != nil {
		r.printf("usage limit: %s model=%s", limit.Text, cmp.Or(limit.Model, "unknown"))
	}

	r.printf("setup: %s", setup)

	// The batch of the run continues from each run that it replaces, so the
	// final report also covers the landed tasks and the notes.md of each of
	// them.
	for _, dir := range st.Replaces {
		earlier, err := loadState(dir)
		if err != nil {
			r.printf("earlier run: %s, whose %s this command cannot read (%v)", dir, stateFile, err)
		} else {
			r.printf("earlier run: %s, which keeps %s", dir, counted(len(earlier.refs(stateLanded)), "landed task"))
		}
	}

	return nil
}

// setupText returns the decision of [run.newRunReason] in words.
func (r *run) setupText() (string, error) {
	why, err := r.newRunReason(r.st)
	if err != nil {
		return "", err
	}

	if why == "" {
		// The status command prints its ended line for a run without a task,
		// so the text says why the session continues that run.
		if len(r.st.Tasks) == 0 {
			return "continue this run, which holds no task yet", nil
		}

		return "continue this run", nil
	}

	text := "start a new run with init, because " + why

	unfinished, noted := r.st.moving()
	if len(unfinished) > 0 {
		text += ". init moves its " + counted(len(unfinished), "unfinished task")
		if len(noted) > 0 {
			text += " and its " + counted(len(noted), "noted task")
		}

		text += " to the new run"
	}

	return text, nil
}

// printConfig prints the settings of the run.
func (r *run) printConfig() {
	cfg := &r.st.Config

	target := cfg.Base
	if cfg.proposes() {
		target = fmt.Sprintf("%s, with a pull request against %s for each task", cfg.Target, cfg.Base)
	}

	r.printf("target: %s", target)

	if len(cfg.Repos) == 0 {
		r.printf("repos: none")
	}

	for _, name := range slices.Sorted(maps.Keys(cfg.Repos)) {
		held := cfg.Repos[name]
		r.printf("repo %s: %s, base %s, check %s", name, held.Path, held.Base, cmp.Or(held.Check, noneSet))
	}

	counts := make([]string, 0, len(states))
	for _, state := range states {
		counts = append(counts, fmt.Sprintf("%s=%d", state, len(r.st.refs(state))))
	}

	r.printf("%s limit=%d", strings.Join(counts, " "), cfg.Limit)
	r.printf("filters: %s", cmp.Or(filtersText(cfg.Filters), noneSet))

	var models []string

	for _, role := range append(slices.Clone(roles), launch.DefaultRole) {
		if model, ok := cfg.Models[role]; ok {
			models = append(models, role+"="+model)
		}
	}

	r.printf("models: %s", cmp.Or(strings.Join(models, " "), noneSet))
	r.printf("check: %s", cmp.Or(cfg.Check, noneSet))
	r.printf("health: %s", cmp.Or(cfg.Health, noneSet))
	r.printf("step timeout: %s", span(cfg.stepTimeout()))
	r.printf("memory floor: %.6g%%", cfg.MemoryFloorPercent)
}

// printTasks prints each task that waits for something, and then each
// remark.
func (r *run) printTasks() error {
	refs := slices.Sorted(maps.Keys(r.st.Tasks))

	for _, ref := range refs {
		t := r.st.Tasks[ref]

		switch t.State {
		case stateInflight:
			why := ""
			if t.Stopped {
				why = " waits for next"
			}

			r.printf("inflight %s %.1fh%s | %s", ref, (now()-t.StartedAt)/3600, why, t.Title)

		case stateApproved:
			r.printf("approved %s waits for landing | %s", ref, t.Title)
		case stateProposed:
			err := r.printProposed(ref, t)
			if err != nil {
				return err
			}

		default:
			if line := cmp.Or(r.st.deadlock(ref), r.st.stuck(ref)); line != "" {
				r.printf("%s", line)
			}
		}
	}

	for _, ref := range refs {
		for _, remark := range r.st.Tasks[ref].Flags {
			r.printf("flag %s %s: %s", ref, r.st.Tasks[ref].State, remark)
		}
	}

	return nil
}

// printProposed prints one line per pull request for which a proposed task
// waits.
func (r *run) printProposed(ref string, t *task) error {
	places, err := r.places(t, ref)
	if err != nil {
		return err
	}

	for _, p := range places {
		if !p.proposed() {
			continue
		}

		var waits string

		url := p.record.PR

		switch {
		// A landing can leave out the branch of the repository of the run,
		// which then holds no change. The line repeats the steps of the
		// action of that landing, so a new session finds them.
		case p.name == "" && t.Emptied:
			shut := "Close an open pull request of " + p.branch
			if url != "" {
				shut = fmt.Sprintf("Close its pull request %s when it is open", url)
			}

			waits = fmt.Sprintf(
				"holds no change on %s. %s, and push nothing to %s. After the other pull requests merge, run merged %s,"+
					" which lands the task",
				p.branch,
				shut,
				p.branch,
				ref,
			)

		case url == "":
			waits = fmt.Sprintf("waits for the push of %s and its pull request", p.branch)
		case p.record.Pushed:
			waits = "waits for the merge of " + url
		default:
			waits = fmt.Sprintf("waits for the push of %s to the pull request %s", p.branch, url)
		}

		where := ""
		if p.name != "" {
			where = " in " + p.name
		}

		r.printf("proposed %s%s %s | %s", ref, where, waits, t.Title)
	}

	return nil
}

// waitsForPush reports whether one of the tasks is proposed and waits for
// the push of a branch. A landing can leave out the branch of the
// repository of the run, which then holds no change and does not wait for a
// push.
func (r *run) waitsForPush(refs []string) (bool, error) {
	for _, ref := range refs {
		t := r.st.Tasks[ref]
		if t.State != stateProposed {
			continue
		}

		places, err := r.places(t, ref)
		if err != nil {
			return false, err
		}

		if slices.ContainsFunc(places, func(p *place) bool {
			return p.proposed() && !p.record.Pushed && (p.name != "" || !t.Emptied)
		}) {
			return true, nil
		}
	}

	return false, nil
}

// runAction returns what the caller does next, from the state of the run.
//
// The program cannot see whether an agent or a landing of a task runs. So
// the text names each task that waits for one, and the caller knows which
// of them it started.
func (r *run) runAction() (string, error) {
	st := r.st

	why, err := r.newRunReason(st)
	if err != nil {
		return "", err
	}

	setup := r.skill.Reference("setup.md")

	switch {
	case why != "" && len(st.Tasks) > 0 && st.ended():
		return fmt.Sprintf(
			"The run has ended. When you have not reported it yet, write the report as %s says. To work on the queue again,"+
				" start a new run as %s says.",
			r.skill.Reference("report.md"),
			setup,
		), nil

	case why != "":
		return fmt.Sprintf("Start a new run as %s says.", setup), nil
	case len(st.Tasks) == 0:
		return fmt.Sprintf(
			"Finish the setup of this run as %s says, with the config command in place of init.",
			setup,
		), nil

	case st.foreign():
		return fmt.Sprintf(
			"Another session ran this run. Continue it as %s says.", r.skill.Reference(resumeSteps),
		), nil
	}

	steps, err := r.steps()

	return strings.Join(steps, " "), err
}

// steps returns the steps of the caller for a run that its session
// continues.
func (r *run) steps() ([]string, error) {
	st := r.st
	pulls := r.skill.Reference("pull-requests.md")

	var steps []string

	push, err := r.waitsForPush(st.refs(stateProposed))
	if err != nil {
		return nil, err
	}

	if push {
		steps = append(steps, fmt.Sprintf(
			"Push the branch of each proposed line that waits for a push, and open its pull request, as %s says.",
			pulls,
		))
	}

	if len(st.refs(stateApproved)) > 0 {
		steps = append(steps, fmt.Sprintf(
			"Land each approved task that no landing takes yet, with %s land <ref> --next in a background Bash call.",
			program,
		))
	}

	picked := st.pick()
	stop, inflight := r.stopAction(), len(st.refs(stateInflight))

	switch {
	case stop != "" && (inflight > 0 || len(picked) > 0):
		steps = append(steps, stop)
	case len(picked) > 0 || len(st.stoppedTasks()) > 0:
		steps = append(steps, "Run "+program+" next, because a task can start.")
	case inflight > 0 || len(st.refs(stateApproved)) > 0:
		steps = append(steps, "End the turn, because each agent and each landing wakes you when it ends.")
	case len(st.refs(stateProposed)) > 0:
		steps = append(steps, fmt.Sprintf(
			"Give the user the proposed lines of %s status, and end the turn. When a pull request merges, take the merge"+
				" steps of %s.",
			program,
			pulls,
		))

	case slices.ContainsFunc(st.refs(statePending), func(ref string) bool { return st.cycle(ref) != nil }):
		steps = append(steps, fmt.Sprintf(
			"No pending task can start. The tasks of a stuck line of %s status that ends with its first task wait for each"+
				" other. Load the row of one of them again with %s triage, without its after entry for the next task of the"+
				" line. Choose an entry that aven does not record, because triage adds each open dependency of aven. %s",
			program,
			program,
			lastRemedy,
		))

	default:
		steps = append(steps, fmt.Sprintf(
			"No pending task can start. Note each task of a stuck line of %s status with %s set <ref> noted --note"+
				" '<reason>'.", program, program,
		))
	}

	return steps, nil
}
