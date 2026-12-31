package closer

import (
	"cmp"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/cli"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/proc"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
)

const (
	// defaultLimit is the count of tasks that run at the same time.
	defaultLimit = 5

	// defaultRounds is the count of review rounds before the final cycle.
	defaultRounds = 2

	// defaultStepTimeout is the step timeout in seconds. The --step-timeout
	// flag gives a run whose healthy steps take longer a higher one.
	defaultStepTimeout = 3600

	// defaultDiskFloor is the disk floor in GB.
	defaultDiskFloor = 30

	// defaultMemoryFloor is the memory floor in percent. A check that
	// evaluates the hosts of this repository requires 11 GB, which is 40% of
	// the 28 GB that the terrarium VM gives the commands.
	defaultMemoryFloor = 40

	// defaultInterval is the time in seconds between two measurements of
	// the watch command.
	defaultInterval = 60
)

// initOptions holds the flags of the init command.
type initOptions struct {
	filters *filterChange
	repos   *repoChange
	models  *cli.Models

	// want is the directory of the --run flag.
	want string
	cfg  config

	// force replaces a run that the session continues.
	force bool
}

// starter is one init command.
type starter struct {
	*run

	// st is the state of the new run.
	st *state

	// fresh holds the open aven blockers of the pending tasks that the
	// earlier run has not started. The after list of a task lacks each
	// blocker that aven recorded after the triage of the task.
	fresh map[string][]string

	// stay names the tasks that remain in the earlier run, and waited names
	// the tasks that move only because a task that moves waits for them.
	stay   map[string]bool
	waited map[string]bool

	// old is the run that the new run replaces.
	old namedRun

	// rejected holds the pending tasks of the earlier run that the queue
	// filters of the new run keep out.
	rejected []refusal

	// added names the tasks whose pull request branch the new run records.
	added []string

	// unchecked holds a text per check that the command did not run.
	unchecked []string

	initOptions

	// takes says whether the new run takes the unfinished tasks of the
	// earlier run.
	takes bool
}

// init starts a run.
//
// The program decides whether the session continues the run that this host
// records, as [run.newRunReason] says. Only --force replaces a run that the
// session continues. A run that the session does not continue can hold
// unfinished tasks. The new run takes them, and --force leaves them.
//
// The new run takes its config from the flags. It does not take the config,
// the rules.md, or the notes.md of an earlier run.
func (r *run) init(options *initOptions) error {
	s := &starter{run: r, initOptions: *options, stay: map[string]bool{}, waited: map[string]bool{}}

	err := s.checkEarlier()
	if err != nil {
		return err
	}

	err = s.checkOptions()
	if err != nil {
		return err
	}

	err = s.checkTakeover()
	if err != nil {
		return err
	}

	r.dir, err = freeDir(s.want, s.force)
	if err != nil {
		return err
	}

	err = s.create()
	if err != nil {
		return err
	}

	s.report()

	return nil
}

// checkEarlier refuses to replace a run that the session continues.
func (s *starter) checkEarlier() error {
	var err error

	s.old, err = s.named()
	if err != nil || s.old.st == nil || s.force {
		return err
	}

	why, err := s.newRunReason(s.old.st)

	switch {
	case err != nil || why != "":
		return err
	case len(s.old.st.Tasks) > 0:
		return fmt.Errorf(
			"the run at %s has not ended, and this session continues it. Pass --force to replace it with an empty run,"+
				" which leaves its unfinished tasks in that run", s.old.dir,
		)

	default:
		return fmt.Errorf(
			"the run at %s holds no task yet, and this session continues it. Change its config with the config command,"+
				" or pass --force to replace it, such as with another target. The config command keeps the target of the"+
				" run",
			s.old.dir,
		)
	}
}

// checkOptions checks the flags, and it completes the state of the new
// run.
func (s *starter) checkOptions() error {
	err := s.filters.check(s.run)
	if err != nil {
		return err
	}

	cfg := s.cfg
	cfg.Repo = s.repo
	cfg.Repos = map[string]*otherRepo{}
	cfg.Models = map[string]string{}
	s.models.Apply(cfg.Models)

	// The file command creates each task as backlog, so this default keeps the
	// tasks that the run files out of the run.
	cfg.Filters, err = s.filters.apply(map[string]*filter{dimStatus: {Skip: []string{statusBacklog}}})
	if err != nil {
		return err
	}

	base, pr := baseOf(cfg.Target)
	cfg.Base = base

	if pr {
		err = s.checkProposals(&cfg)
	} else {
		err = s.checkCheckout(&cfg)
	}

	if err != nil {
		return err
	}

	version, err := s.version()
	if err != nil {
		return err
	}

	s.st = &state{
		Config: cfg, Tasks: map[string]*task{}, Left: map[string]*leftWork{},
		Skill: version, Session: runs.Session(), Loaded: map[string]string{},
	}

	unchecked, err := s.repos.apply(s.run, s.st)
	if err != nil {
		return err
	}

	s.unchecked = append(s.unchecked, unchecked...)

	if s.old.st != nil {
		// A session can run commands on the earlier run first, such as
		// status. So the new run keeps the versions of the skill text that
		// the earlier run recorded.
		maps.Copy(s.st.Loaded, s.old.st.Loaded)
	}

	err = s.skill.Load(s.st.Loaded, runs.Session())
	if err != nil {
		return fmt.Errorf("finding the version of the skill: %w", err)
	}

	return nil
}

// checkProposals checks the base branch of a run whose landings propose
// pull requests. Each task branch starts from the local base branch. So
// each pull request carries the commits of that branch that the remote
// lacks, and the function refuses such a branch.
func (s *starter) checkProposals(cfg *config) error {
	target, base := cfg.Target, cfg.Base

	found, err := branchExists(s.repo, base)
	if err != nil {
		return err
	}

	if !found {
		return fmt.Errorf(
			"the target %s proposes each task as a pull request against the branch %s, and the repository has no branch"+
				" %s. Name the base branch of the pull requests with --target %s:BRANCH",
			target,
			base,
			base,
			targetPR,
		)
	}

	remote, commits, err := unpushed(s.repo, base)
	if err != nil {
		return err
	}

	if remote == "" {
		s.unchecked = append(s.unchecked, fmt.Sprintf(
			"init did not compare %s with a remote branch, because %s follows no remote branch. Each pull request carries"+
				" the commits of the local branch %s that the remote lacks",
			base,
			base,
			base,
		))
	}

	if len(commits) > 0 {
		return fmt.Errorf(
			"the target %s proposes each task as a pull request against the branch %s, and each task branch starts from"+
				" the local branch %s. That branch holds %s that its upstream branch %s lacks, so each pull request"+
				" carries them:\n%s\nPush %s, or fetch %s when the remote holds those commits already. Then run init"+
				" again",
			target,
			base,
			base,
			counted(len(commits), "commit"),
			remote,
			firstLines(commits),
			base,
			remote,
		)
	}

	return nil
}

// checkCheckout checks the main checkout for a run whose landings commit.
// Every landing commits on the base branch in the main checkout, where the
// commit hooks run. A landing fails with the result NOTBASE or DIRTY when
// the main checkout has another branch checked out or holds uncommitted
// changes.
func (s *starter) checkCheckout(cfg *config) error {
	base := cfg.Base

	current, err := git(s.repo, "branch", "--show-current")
	if err != nil {
		return err
	}

	if current != base {
		has := "has a detached HEAD"
		if current != "" {
			has = "has " + current + " checked out"
		}

		return fmt.Errorf(
			"the target of the run is the branch %s, but the main checkout %s. Every landing commits on the target in the"+
				" main checkout. Check out %s there, or name another branch with --target",
			base,
			has,
			base,
		)
	}

	dirty, err := uncommitted(s.repo)
	if err != nil {
		return err
	}

	if dirty != "" {
		return fmt.Errorf(
			"the target of the run is the branch %s, and the main checkout holds uncommitted changes. Every landing"+
				" commits on the target in the main checkout, and it fails with the result DIRTY while the main checkout"+
				" holds such changes:\n%s\nCommit or remove them, and run init again",
			base, firstLines(strings.Split(dirty, "\n")),
		)
	}

	return nil
}

// checkTakeover decides which tasks of the earlier run the new run takes.
// It refuses a target or a set of repositories that the tasks do not fit.
func (s *starter) checkTakeover() error {
	if s.old.st == nil {
		return nil
	}

	s.takes = !s.force && !s.old.st.ended()
	if !s.takes {
		var err error

		s.st.Left, s.added, err = s.leftBranches(s.old.st, slices.Sorted(maps.Keys(s.old.st.Tasks)))

		return err
	}

	was, target := &s.old.st.Config, s.st.Config.Target

	if why := was.moveRefusal(target); why != "" {
		named := cmp.Or(was.Target, was.Base)

		return fmt.Errorf(
			"the run at %s has unfinished tasks of the target %s, and %s. Name the target %s to move those tasks to the"+
				" new run, or pass --force to start an empty run without them",
			s.old.dir,
			named,
			why,
			named,
		)
	}

	if why, fix := s.old.st.reposRefusal(s.st.Config.Repos); why != "" {
		return fmt.Errorf(
			"the run at %s has unfinished tasks that change other repositories, and %s. To move the tasks to the new"+
				" run, %s. To start an empty run without them, pass --force", s.old.dir, why, fix,
		)
	}

	return s.judge()
}

// judge applies the queue filters of the new run to the pending tasks that
// the earlier run has not started.
//
// The start of a task sets its aven status to active, so the filters cannot
// judge a started task. The function also judges the open aven blockers of
// each such task that the earlier run does not hold, as the triage command
// does for a task that joins. It asks aven before init takes the landing
// lock of the earlier run, so a failed aven command ends init before it
// changes anything.
func (s *starter) judge() error {
	held := s.old.st
	judged := slices.DeleteFunc(held.refs(statePending), func(ref string) bool { return owns(s.old.dir, ref) })
	s.fresh = map[string][]string{}

	outside := map[string][]string{}

	for _, ref := range judged {
		deps, err := s.dependencies(ref)
		if err != nil {
			return err
		}

		s.fresh[ref] = deps
		outside[ref] = slices.DeleteFunc(slices.Clone(deps), func(b string) bool { return held.Tasks[b] != nil })
	}

	// A chain of blockers ends at each task of the earlier run that init
	// does not judge. Such a task moves whatever the filters, or it landed
	// or closed. The chain continues through each pending task that init
	// judges, because such a task can remain in the earlier run.
	others := slices.DeleteFunc(slices.Collect(maps.Keys(held.Tasks)), func(ref string) bool {
		return slices.Contains(judged, ref)
	})

	var err error

	s.rejected, err = (&screen{
		r: s.run, filters: s.st.Config.Filters, outside: outside, judged: judged, skip: others,
	}).refusals(judged)

	return err
}

// freeDir returns the directory that a new run takes.
//
// Each run takes a directory of its own, so a new run starts without the
// rules.md, the notes.md, and the task directories of an earlier run. A
// directory that holds state.json or the tasks directory is the directory
// of an earlier run. The new run then takes the next free directory beside
// it, such as DIR-2. With force, the wanted directory is free when it holds
// the tasks directory and no state.json. Force frees no other directory,
// because the caller named only the wanted directory.
func freeDir(want string, force bool) (string, error) {
	want, err := runs.Resolve(want)
	if err != nil {
		return "", fmt.Errorf("finding the run directory: %w", err)
	}

	dir := want
	for n := 2; exists(filepath.Join(dir, stateFile)) ||
		(isDir(filepath.Join(dir, tasksDir)) && (!force || dir != want)); n++ {
		dir = fmt.Sprintf("%s-%d", want, n)
	}

	return dir, nil
}

// create creates the run directory with its state, and it records the run.
//
// It comes after each step that can fail, and a failed init removes each
// directory that it created. So a failed init leaves no tasks directory,
// which a retry counts as the directory of an earlier run. A failed init
// leaves the record of the repository as it was, unless [starter.takeOver]
// cannot record the earlier run again. Its error then gives the shell
// command that does.
func (s *starter) create() error {
	var made []string

	for _, dir := range []string{s.dir, filepath.Join(s.dir, tasksDir), filepath.Join(s.dir, logsDir)} {
		if exists(dir) {
			continue
		}

		err := os.MkdirAll(dir, 0o755)
		if err != nil {
			return fmt.Errorf("creating the run directory: %w", err)
		}

		made = append(made, dir)
	}

	var err error

	if s.takes {
		err = s.takeOver()
	} else {
		err = s.record()
	}

	if err == nil {
		return nil
	}

	_ = os.Remove(filepath.Join(s.dir, stateFile)) //nolint:errcheck // best effort

	slices.Reverse(made)

	for _, dir := range made {
		_ = os.Remove(dir) //nolint:errcheck // a directory that holds a file remains
	}

	return err
}

// record writes the state of the new run and records the run for the
// repository.
func (s *starter) record() error {
	err := s.st.save(s.dir)
	if err != nil {
		return err
	}

	err = s.records.Write(s.repo, s.dir)
	if err != nil {
		return fmt.Errorf("init cannot record the run in %s: %w", s.records.File(s.repo), err)
	}

	return nil
}

// remaining decides which pending tasks remain in the earlier run.
//
// A task that the queue filters of the new run leave out remains when it is
// still pending and the earlier run has not started it. A started task
// holds the work of the batch, so it moves whatever the filters. A task
// also moves when a task that moves waits for it, so that it lands before
// that task. The next command waits only for the tasks that the run holds.
func (s *starter) remaining(old *state) {
	unfinished, noted := old.moving()

	for _, one := range s.rejected {
		if t := old.Tasks[one.ref]; t != nil && t.State == statePending && !owns(s.old.dir, one.ref) {
			s.stay[one.ref] = true
		}
	}

	for changed := true; changed; {
		changed = false

		for _, ref := range append(slices.Clone(unfinished), noted...) {
			if s.stay[ref] {
				continue
			}

			for _, after := range slices.Concat(old.Tasks[ref].After, s.fresh[ref]) {
				if s.stay[after] {
					delete(s.stay, after)

					s.waited[after] = true
					changed = true
				}
			}
		}
	}
}

// takeOver writes the state of a new run that takes the unfinished tasks of
// the earlier run.
//
// The function moves the entry of each unfinished task and of each noted
// task to the new state, except the tasks of [starter.remaining]. It also
// moves the directory of each task to the new run directory. The directory
// records that a run created the branch and the worktree of the task, as
// [owns] says. So the new run resumes that work, and the earlier run keeps
// its landed and closed tasks. A task that remains has no task directory,
// so a later run that takes it counts its branch and its worktree as the
// work of an earlier run.
//
// The new state names the earlier run first under replaces, and then each
// run that the earlier run names there. It also takes the usage limit and
// the expired login that the earlier run records, because each of them
// stops the launches of every run.
//
// The function holds the landing lock of the earlier run, and it refuses to
// move the tasks while a landing of that run holds the lock. A landing
// reads the message of its task from the directory of the task, so a move
// during the landing breaks it. When a step fails, the function moves each
// directory back and records the earlier run again.
func (s *starter) takeOver() error {
	var (
		moved   []string
		refused error
		named   bool
	)

	err := func() error {
		unlock, free, err := runs.TryLock(filepath.Join(s.old.dir, landLock))
		if err != nil {
			return err //nolint:wrapcheck // the caller adds the context
		}

		defer unlock()

		if !free {
			refused = fmt.Errorf(
				"a landing of the run at %s is running, so another session still continues that run. Init moves the"+
					" unfinished tasks of that run only after that session stops", s.old.dir,
			)

			return refused
		}

		earlier := &run{out: s.out, repo: s.repo, records: s.records, skill: s.skill, synced: s.synced, dir: s.old.dir}

		return earlier.edit(func() error {
			old := earlier.st

			s.remaining(old)

			s.st.Left, s.added, refused = s.leftBranches(old, slices.Sorted(maps.Keys(s.stay)))
			if refused != nil {
				return refused
			}

			moved, err = s.move(old)
			if err != nil {
				return err
			}

			s.st.Replaces = append([]string{s.old.dir}, old.Replaces...)
			s.st.Stops = old.Stops

			// An error here ends the function before edit saves the state of
			// the earlier run, so that state keeps each task.
			err = s.record()
			named = err == nil

			return err
		})
	}()
	if err == nil || refused != nil {
		return err
	}

	return s.moveBack(moved, named, err)
}

// move moves the tasks to the new state and their directories to the new
// run directory. It returns the ref of each directory that it moved.
func (s *starter) move(old *state) ([]string, error) {
	var moved []string

	unfinished, noted := old.moving()

	for _, ref := range append(unfinished, noted...) {
		if s.stay[ref] {
			continue
		}

		if owns(s.old.dir, ref) {
			err := os.Rename(filepath.Join(s.old.dir, tasksDir, ref), s.taskDir(ref))
			if err != nil {
				return moved, fmt.Errorf("moving the directory of %s: %w", ref, err)
			}

			moved = append(moved, ref)
		}

		t := old.Tasks[ref]
		delete(old.Tasks, ref)

		// The launch of the task names the directory of the earlier run, so
		// only the args command starts the task again.
		t.Stopped = false
		t.After = unique(slices.Concat(t.After, s.fresh[ref]))
		s.st.Tasks[ref] = t
	}

	return moved, nil
}

// moveBack restores the earlier run after a step of [starter.takeOver]
// failed. named says whether the record of the repository names the new
// run.
func (s *starter) moveBack(moved []string, named bool, cause error) error {
	for _, ref := range moved {
		err := os.Rename(s.taskDir(ref), filepath.Join(s.old.dir, tasksDir, ref))
		if err != nil {
			cause = fmt.Errorf("%w, and the directory of %s stays in %s: %w", cause, ref, s.dir, err)
		}
	}

	lost := ""

	if named {
		err := s.records.Write(s.repo, s.old.dir)
		if err != nil {
			lost = s.restoreCommand(err)
		}
	}

	return fmt.Errorf(
		"init cannot move the unfinished tasks of the run at %s to a new run: %w. Those tasks stay in that run.%s Remove"+
			" the cause and run init again, or pass --force to start an empty run without those tasks",
		s.old.dir,
		cause,
		lost,
	)
}

// restoreCommand returns the text that gives the shell command that records
// the earlier run again. cause kept init from the record.
func (s *starter) restoreCommand(cause error) string {
	file := s.records.File(s.repo)

	text, err := s.records.Text(s.repo, s.old.dir)
	if err != nil {
		return fmt.Sprintf(" Init also cannot record that run again in %s (%v).", file, cause)
	}

	return fmt.Sprintf(
		" Init also cannot record that run again in %s (%v), so run printf '%%s\\n' %s > %s before init.",
		file, cause, proc.Quote(strings.TrimSuffix(text, "\n")), proc.Quote(file),
	)
}

// report prints what the command did.
func (s *starter) report() {
	switch {
	case s.old.st != nil:
		s.printf("replaced the run at %s", s.old.dir)
		s.reportLeft()

	case s.old.dir != "":
		s.printf("replaced a run that init cannot read, because %s", s.old.cause)
	}

	if unfinished := s.st.refs(unfinishedStates...); len(unfinished) > 0 {
		s.printf("moved %s of that run to the new run:", counted(len(unfinished), "unfinished task"))

		named := make([]string, 0, len(unfinished))
		for _, ref := range unfinished {
			named = append(named, fmt.Sprintf("%s (%s)", ref, s.st.Tasks[ref].State))
		}

		s.printf("%s", strings.Join(named, " "))
	}

	if noted := s.st.refs(stateNoted); len(noted) > 0 {
		s.printf(
			"moved %s of that run to the new run:\n%s",
			counted(len(noted), "noted task"),
			strings.Join(noted, " "),
		)
	}

	rejected := func(refs map[string]bool) string {
		return lines(slices.DeleteFunc(slices.Clone(s.rejected), func(one refusal) bool { return !refs[one.ref] }))
	}

	if n := len(s.waited); n > 0 {
		why := "a moved task waits for it"
		if n > 1 {
			why = "moved tasks wait for them"
		}

		s.printf(
			"moved %s that the queue filters leave out, because %s:\n%s",
			counted(n, "pending task"),
			why,
			rejected(s.waited),
		)
	}

	if n := len(s.stay); n > 0 {
		s.printf(
			"left %s that the queue filters leave out in that run:\n%s",
			counted(n, "pending task"),
			rejected(s.stay),
		)
	}

	for _, text := range s.unchecked {
		s.printf("%s", text)
	}

	cfg := &s.st.Config
	s.printf("run=%s repo=%s target=%s base=%s limit=%d", s.dir, s.repo, cfg.Target, cfg.Base, cfg.Limit)
}

// reportLeft prints each pull request branch that the new run records.
func (s *starter) reportLeft() {
	if len(s.added) == 0 {
		return
	}

	s.printf("left %s with the branch of a pull request in that run:", counted(len(s.added), "task"))

	opened := func(pr string) string {
		if pr == "" {
			return ""
		}

		return " pr=" + pr
	}

	for _, ref := range s.added {
		entry := s.st.Left[ref]
		if entry.Branch != "" {
			s.printf("%s %s%s", ref, entry.Branch, opened(entry.PR))
		}

		for _, name := range slices.Sorted(maps.Keys(entry.Repos)) {
			other := entry.Repos[name]
			s.printf("%s %s repo=%s%s", ref, other.Branch, other.Path, opened(other.PR))
		}
	}
}

// leftBranches returns the pull request branches that a new run counts as
// leftover work, by ref, and the refs that it adds for the state st.
//
// The new run replaces the run of st, and refs names the tasks that remain
// in that run. The branch of a task that a landing proposed as a pull
// request has another name than [taskBranch], so the leftover command
// cannot find that branch by its name. So the new run records the branch of
// each such task whose state is neither landed nor closed, with the address
// of its pull request. It also keeps each branch that st records the same
// way. The record holds only the branches that exist.
//
// A landing also proposes the task in each other repository that the task
// changes. The entry records each branch of such a pull request that has
// not merged.
func (r *run) leftBranches(st *state, refs []string) (map[string]*leftWork, []string, error) {
	left, added := map[string]*leftWork{}, []string{}

	for _, ref := range slices.Sorted(maps.Keys(st.Left)) {
		kept, err := r.stillLeft(st, st.Left[ref])
		if err != nil {
			return nil, nil, err
		}

		if kept != nil {
			left[ref] = kept
		}
	}

	for _, ref := range refs {
		t := st.Tasks[ref]
		if t.inState(settledStates...) {
			continue
		}

		entry := &leftWork{Branch: t.Branch, PR: t.PR, Repos: map[string]*leftBranch{}}

		for name, other := range t.Repos {
			if held := st.Config.Repos[name]; held != nil && other.Branch != "" && other.Merged == "" {
				entry.Repos[name] = &leftBranch{Path: held.Path, Base: held.Base, Branch: other.Branch, PR: other.PR}
			}
		}

		kept, err := r.stillLeft(st, entry)
		if err != nil {
			return nil, nil, err
		}

		if kept != nil {
			left[ref] = kept
			added = append(added, ref)
		}
	}

	return left, added, nil
}

// stillLeft returns the branches of an entry that still exist, or nil when
// none does.
func (r *run) stillLeft(st *state, entry *leftWork) (*leftWork, error) {
	has := func(main, base, branch string) (bool, error) {
		if branch == "" || !isDir(main) {
			return false, nil
		}

		clone, err := r.clone(main, base)
		if err != nil {
			return false, err
		}

		return branchExists(clone, branch)
	}

	kept := &leftWork{Repos: map[string]*leftBranch{}}

	found, err := has(r.repo, st.Config.Base, entry.Branch)
	if err != nil {
		return nil, err
	}

	if found {
		kept.Branch, kept.PR = entry.Branch, entry.PR
	}

	for name, other := range entry.Repos {
		found, err := has(other.Path, other.Base, other.Branch)
		if err != nil {
			return nil, err
		}

		if found {
			kept.Repos[name] = other
		}
	}

	if kept.Branch == "" && len(kept.Repos) == 0 {
		return nil, nil //nolint:nilnil // the comment names the case
	}

	return kept, nil
}
