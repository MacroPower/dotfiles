package review

import (
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
)

const (
	// defaultLimit is the count of tasks that run at the same time.
	defaultLimit = 5

	// defaultRounds is the count of review rounds per launch.
	defaultRounds = 2

	// floorHelp is the help of the --disk-floor-gb flag.
	floorHelp = "each action names a low disk when fewer than `N` GB of the disk of the home directory are free"
)

// setupInit adds the flags of the init command.
func setupInit(fs *flag.FlagSet) func(*run, []string) error {
	var epics list

	dir := fs.String("run", "", "the directory of the new run. When `DIR` holds an earlier run, the run takes the"+
		" next free directory beside it, such as DIR-2")
	project := fs.String("project", "", "the `KEY` of the aven project of the repository, not the prefix of its refs")
	limit := countFlag(fs, "limit", defaultLimit, fmt.Sprintf(
		"run `N` tasks at the same time. The default is %d", defaultLimit))
	pass := countFlag(fs, "pass", 1, "review each open task that has passed fewer than `N` reviews. The default is 1")
	rounds := countFlag(fs, "rounds", defaultRounds, fmt.Sprintf(
		"cap each launch at `N` review rounds. The default is %d", defaultRounds))
	base := fs.String("base", "", "the `BRANCH` that the agents verify against. The default is the branch of the main"+
		" checkout")
	manual := fs.Bool("manual", false, "review only the tasks of the add command")
	status := choiceFlag(fs, "status", openStatuses, "review only tasks of this `STATUS`")
	priority := choiceFlag(fs, "priority", priorities, "review only tasks of this `PRIORITY`")
	label := fs.String("label", "", "review only tasks that carry this `LABEL`")
	models := modelFlag(fs)
	floor := fs.Int(
		"disk-floor-gb",
		defaultDiskFloor,
		fmt.Sprintf("%s. The default is %d", floorHelp, defaultDiskFloor),
	)

	fs.Var(&epics, "epic", "review only the children of the epic `REF`. Repeat the flag to review the children of"+
		" several epics")

	return func(r *run, _ []string) error {
		cfg := config{
			Repo:    r.repo,
			Project: *project,
			Base:    *base,
			Limit:   *limit,
			Pass:    *pass,
			Rounds:  *rounds,
			Manual:  *manual,
			Filters: filters{Status: status.value, Priority: priority.value, Label: *label, Epic: epics},
			Models:  map[string]string{},

			DiskFloorGB: floor,
		}
		models.apply(cfg.Models)

		return r.init(*dir, &cfg)
	}
}

// init starts a run with a config. Its dir is the wanted run directory.
func (r *run) init(dir string, cfg *config) error {
	loaded, err := r.earlier()
	if err != nil {
		return err
	}

	err = r.skill.Load(loaded, runs.Session())
	if err != nil {
		return fmt.Errorf("finding the version of the skill: %w", err)
	}

	err = r.checkConfig(cfg)
	if err != nil {
		return err
	}

	r.dir, err = freeDir(dir)
	if err != nil {
		return err
	}

	r.st = &state{
		Config:  *cfg,
		Session: runs.Session(),
		Loaded:  loaded,
		Tasks:   map[string]*task{},
		Asks:    []*ask{},
		NextAsk: 1,
	}

	err = os.MkdirAll(filepath.Join(r.dir, "tasks"), 0o755)
	if err != nil {
		return fmt.Errorf("creating the run directory: %w", err)
	}

	err = r.st.save(r.dir)
	if err != nil {
		return err
	}

	for _, name := range []string{"rules.md", "notes.md"} {
		err = appendFile(filepath.Join(r.dir, name), "")
		if err != nil {
			return err
		}
	}

	err = r.records.Write(r.repo, r.dir)
	if err != nil {
		return fmt.Errorf("init cannot record the run in %s: %w", r.records.File(r.repo), err)
	}

	return r.printStatus()
}

// earlier checks that the earlier run of the repository has ended, and it
// returns the version of the skill text that each session loaded. A
// session can run commands on the earlier run first, such as status, so
// the new run keeps the versions that the earlier run recorded.
func (r *run) earlier() (map[string]string, error) {
	dir, err := r.find()
	if err != nil {
		// Without an earlier run, init has nothing to check.
		return map[string]string{}, nil //nolint:nilerr // see the comment
	}

	unlock, err := lock(dir)
	if err != nil {
		return nil, err
	}

	defer unlock()

	st, err := loadState(dir)
	if err != nil {
		return nil, err
	}

	busy, waiting := len(st.inState(unsettledStates...)), len(st.find("", nil, unsettledAsks...))
	if busy+waiting > 0 {
		return nil, fmt.Errorf(
			"the run at %s holds %s and %s. Continue that run. To end it first, run defer for its asks and"+
				" `set <ref> noted --note '<reason>'` for each unfinished task",
			dir, counted(busy, "unfinished task"), counted(waiting, "unsettled ask"),
		)
	}

	return st.Loaded, nil
}

// counted returns a count and its noun.
func counted(n int, noun string) string {
	if n != 1 {
		noun += "s"
	}

	return fmt.Sprintf("%d %s", n, noun)
}

// checkConfig checks the values that the config names, and it completes
// the base branch and the refs of the epics.
func (r *run) checkConfig(cfg *config) error {
	err := r.checkProject(cfg.Project)
	if err != nil {
		return err
	}

	if cfg.Filters.Label != "" {
		labels, err := r.labels()
		if err != nil {
			return err
		}

		if !slices.Contains(labels, cfg.Filters.Label) {
			return fmt.Errorf(
				"aven does not know the label %s. `aven label list` prints each label", cfg.Filters.Label,
			)
		}
	}

	cfg.Filters.Epic, err = r.epicRefs(cfg.Filters.Epic)
	if err != nil {
		return err
	}

	if cfg.Base == "" {
		cfg.Base, err = r.exec("git", "symbolic-ref", "--short", "-q", "HEAD")
		if err != nil {
			return fmt.Errorf("the main checkout has no branch checked out. Pass --base <branch>: %w", err)
		}
	}

	_, err = r.exec("git", "rev-parse", "--verify", "-q", cfg.Base+"^{commit}")

	return err
}

// freeDir returns the directory of a new run. A directory that holds an
// earlier run keeps the task directories of that run. So the new run takes
// the next free directory beside it.
func freeDir(want string) (string, error) {
	want, err := resolve(want)
	if err != nil {
		return "", err
	}

	dir := want
	for n := 2; exists(filepath.Join(dir, "state.json")) || exists(filepath.Join(dir, "tasks")); n++ {
		dir = fmt.Sprintf("%s-%d", want, n)
	}

	return dir, nil
}

// resolve returns the absolute path of a file that might not exist, with
// the links of its existing parents resolved.
func resolve(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("finding the run directory: %w", err)
	}

	var rest []string

	for dir := path; ; dir = filepath.Dir(dir) {
		resolved, err := filepath.EvalSymlinks(dir)
		if err == nil {
			return filepath.Join(append([]string{resolved}, rest...)...), nil
		}

		if dir == filepath.Dir(dir) {
			return path, nil
		}

		rest = append([]string{filepath.Base(dir)}, rest...)
	}
}

// appendFile appends a text to a file, which it creates when the file does
// not exist.
func appendFile(file, text string) error {
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("opening the file: %w", err)
	}

	_, err = f.WriteString(text)

	closed := f.Close()
	if err == nil {
		err = closed
	}

	if err != nil {
		return fmt.Errorf("writing %s: %w", file, err)
	}

	return nil
}

// setupConfig adds the flags of the config command.
func setupConfig(fs *flag.FlagSet) func(*run, []string) error {
	limit := countFlag(fs, "limit", 0, "run `N` tasks at the same time")
	rounds := countFlag(fs, "rounds", 0, "cap each launch at `N` review rounds")
	models := modelFlag(fs)
	floor := fs.Int("disk-floor-gb", 0, floorHelp)

	return func(r *run, _ []string) error {
		return r.change(true, func() error {
			cfg := &r.st.Config

			fs.Visit(func(f *flag.Flag) {
				switch f.Name {
				case "limit":
					cfg.Limit = *limit
				case "rounds":
					cfg.Rounds = *rounds
				case "disk-floor-gb":
					cfg.DiskFloorGB = floor
				}
			})

			if cfg.Models == nil {
				cfg.Models = map[string]string{}
			}

			models.apply(cfg.Models)

			return r.printStatus()
		})
	}
}

// status prints the run. A session starts with this command, so the
// command records the version of the skill text that the session loaded.
// It does not claim the run.
func (r *run) status([]string) error {
	return r.change(false, r.printStatus)
}

// pause records that the run is paused.
//
// Another session can have started the inflight tasks, and status tells
// the caller to continue them as long as that session holds the run. So
// pause and resume leave the session in the state unchanged, and they
// print the action of status.
func (r *run) pause([]string) error {
	return r.change(false, func() error {
		r.st.Paused = true
		r.printf("paused the run")

		return r.printAction(r.statusAction)
	})
}

// resume ends the pause of the run, if it has one.
func (r *run) resume([]string) error {
	return r.change(false, func() error {
		if r.st.Paused {
			r.printf("resumed the run")
		} else {
			r.printf("the run is not paused")
		}

		r.st.Paused = false

		return r.printAction(r.statusAction)
	})
}

// span returns a duration in seconds as hours and minutes.
func span(seconds float64) string {
	minutes := int(seconds) / 60
	if minutes >= 60 {
		return fmt.Sprintf("%dh%02dm", minutes/60, minutes%60)
	}

	return fmt.Sprintf("%dm", minutes)
}

// printStatus prints the run and its action.
func (r *run) printStatus() error {
	r.printConfig()

	err := r.printTasks()
	if err != nil {
		return err
	}

	r.printAsks()

	ended, err := r.ended()
	if err != nil {
		return err
	}

	if ended {
		r.printf("ended: every task is settled, every ask is settled, and the queue is empty")

		return nil
	}

	return r.printAction(r.statusAction)
}

// printConfig prints the settings of the run, its session, and what stops
// its launches.
func (r *run) printConfig() {
	st := r.st
	cfg := &st.Config

	queue := "every open task"
	if cfg.Manual {
		queue = "manual"
	}

	r.printf("run=%s", r.dir)
	r.printf(
		"project: %s  base: %s  pass: %d  limit: %d  rounds: %d  queue: %s",
		cfg.Project, cfg.Base, cfg.Pass, cfg.Limit, cfg.Rounds, queue,
	)
	r.printf("filters: %s", cfg.Filters.String())

	models := make([]string, 0, len(cfg.Models))
	for _, role := range slices.Sorted(maps.Keys(cfg.Models)) {
		models = append(models, role+"="+cfg.Models[role])
	}

	if len(models) == 0 {
		models = []string{noneSet}
	}

	r.printf("models: %s", strings.Join(models, " "))

	session := st.Session
	if session == "" {
		session = "not recorded"
	}

	if st.elsewhere() {
		session += " (another session)"
	}

	r.printf("session: %s", session)

	if st.Paused {
		r.printf("paused: next does not start a task until resume")
	}

	if st.ExpiredLogin != nil {
		r.printf("expired login: %s", st.ExpiredLogin.Text)
	}

	if st.UsageLimit != nil {
		model := st.UsageLimit.Model
		if model == "" {
			model = "unknown"
		}

		r.printf("usage limit: %s model=%s", st.UsageLimit.Text, model)
	}
}

// printTasks prints each task of the run.
func (r *run) printTasks() error {
	counts := make([]string, 0, len(taskStates))
	for _, state := range taskStates {
		counts = append(counts, fmt.Sprintf("%s=%d", state, len(r.st.inState(state))))
	}

	r.printf("tasks: %s", strings.Join(counts, " "))

	for _, state := range taskStates {
		for _, ref := range r.st.byPriority(r.st.inState(state)) {
			t := r.st.Tasks[ref]
			ran, wait := "", ""

			if state == stateInflight {
				ran = " " + span(now()-t.StartedAt)
			}

			if state == stateInflight && t.Stopped {
				ran += " (waits for next)"
			}

			if state == statePending {
				after, err := r.blocker(ref)
				if err != nil {
					return err
				}

				if after != "" {
					wait = " (waits for " + after + ")"
				}
			}

			r.printf("%s %s%s %s%s", state, ref, ran, quoted(t.Title), wait)
		}
	}

	return nil
}

// printAsks prints each unsettled ask. The user can overturn each answer of
// the orchestrator, so printAsks lists those answers too, after the
// context of the orchestrator drops them.
func (r *run) printAsks() {
	for _, a := range r.st.find("", nil, unsettledAsks...) {
		file := ""
		if a.Kind == askIssue {
			file = " description=" + a.Data.File
		}

		r.printf("ask %s %s %s %s: %s%s", a.ID, a.State, a.Kind, a.Ref, a.line(), file)
	}

	for _, a := range r.st.Asks {
		if a.By == byOrchestrator {
			r.printf(
				"ask %s answered by the orchestrator %s: %s answer=%s",
				a.ID, a.Ref, quoted(clip(a.Data.Question, clipLine)), quoted(clip(a.Outcome, clipLine)),
			)
		}
	}
}
