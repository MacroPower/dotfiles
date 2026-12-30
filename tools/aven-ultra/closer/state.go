package closer

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/launch"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
)

// The states of a task in a run.
const (
	statePending  = "pending"
	stateInflight = "inflight"

	// stateApproved is the state of a task that waits for its landing.
	stateApproved = "approved"

	// stateProposed is the state of a task that waits for its pull request
	// to merge.
	stateProposed = "proposed"
	stateLanded   = "landed"

	// stateNoted is the state of a task that ended without a landing. It
	// is still open in aven.
	stateNoted  = "noted"
	stateClosed = "closed"
)

// The files of a run directory and of a task directory. The assignments
// name the files of the task directory.
const (
	stateFile   = "state.json"
	tasksDir    = "tasks"
	logsDir     = "logs"
	scratchDir  = "scratch"
	runNotes    = "notes.md"
	taskFile    = "task.md"
	historyFile = "history.md"
	summaryFile = "summary.txt"
	notesFile   = "notes.txt"
)

var (
	// states lists the states of a task in the order of the status command.
	states = []string{
		statePending, stateInflight, stateApproved, stateProposed, stateLanded, stateNoted, stateClosed,
	}

	// settledStates lists the states that let the next task start.
	settledStates = []string{stateLanded, stateClosed}

	// unfinishedStates lists the states that keep a run from its end.
	unfinishedStates = []string{statePending, stateInflight, stateApproved, stateProposed}

	// busyStates lists the states of a started task whose change can still
	// reach the base branch.
	busyStates = []string{stateInflight, stateApproved, stateProposed}

	// errState reports a state file that is not the state of a run.
	errState = errors.New("the file holds no config or no tasks")
)

// state is the content of the state.json file of a run. A run can continue
// from the file of an earlier version of the program, which can lack a
// field.
type state struct {
	Tasks map[string]*task `json:"tasks"`

	// Loaded maps each session to the version of the skill text that it
	// loaded.
	Loaded map[string]string `json:"loaded"`

	// Left records the pull request branches of tasks that remain in an
	// earlier run, by ref.
	Left map[string]*leftWork `json:"left"`

	launch.Stops

	// Skill is the version of the skill text that created the run.
	Skill string `json:"skill,omitempty"`

	// Session is the session of the init command, and then of each later
	// command that changed the run.
	Session string `json:"session"`

	// Replaces names each run directory from which the batch of this run
	// continues, the latest first.
	Replaces []string `json:"replaces,omitempty"`

	// Landings holds each landing that ran a timed step.
	Landings []landingRecord `json:"landings,omitempty"`
	Config   config          `json:"config"`
}

// config holds the settings of a run.
type config struct {
	// Repos holds the other repositories of the run, by name.
	Repos map[string]*otherRepo `json:"repos"`

	// Models maps a role to its model.
	Models map[string]string `json:"models"`

	// Filters holds the queue filters, by dimension.
	Filters map[string]*filter `json:"filters"`

	// DiskFloorPercent maps a disk path to the percent floor of its file
	// system.
	DiskFloorPercent map[string]float64 `json:"diskFloorPercent"`

	// Repo is the path of the main checkout.
	Repo string `json:"repo"`

	// Target is where the tasks land, as the --target flag gives it. It is
	// empty in the state of a run whose landings commit and that recorded
	// no target.
	Target string `json:"target,omitempty"`
	Base   string `json:"base"`

	// Check is the full check of the repository.
	Check string `json:"check"`

	// Health is a fast command that fails when a service is down.
	Health string `json:"health"`

	// DiskPaths holds the paths whose file systems the run watches. Without
	// a list, the run watches the default paths.
	DiskPaths []string `json:"diskPaths"`

	// Limit is the count of tasks that run at the same time.
	Limit int `json:"limit"`

	// Rounds is the count of review rounds before the final cycle.
	Rounds int `json:"rounds"`

	// StepTimeout is in seconds. It is 0 in the state of a run that did not
	// record it.
	StepTimeout float64 `json:"stepTimeout"`
	DiskFloorGB float64 `json:"diskFloorGb"`

	// MemoryFloorPercent is the percent of the memory of the shared slice
	// that a landing requires for its next step. A landing does not wait
	// for memory when it is 0.
	MemoryFloorPercent float64 `json:"memoryFloorPercent"`
}

// otherRepo is another repository of a run.
type otherRepo struct {
	// Path is the main checkout.
	Path  string `json:"path"`
	Base  string `json:"base"`
	Check string `json:"check"`
}

// landingRecord holds the time of each timed step of a landing.
type landingRecord struct {
	Times  map[string]float64 `json:"times"`
	Ref    string             `json:"ref"`
	Result string             `json:"result"`
}

// proposalRecord is what a task records about its branch and its pull
// request in one repository.
type proposalRecord struct {
	// Branch is the name that a landing gave the branch when it proposed
	// the task. It is empty before the first such landing.
	Branch string `json:"branch,omitempty"`

	// PR is the address of the pull request.
	PR string `json:"pr,omitempty"`

	// Pushed says whether the opened command recorded the push of the
	// branch after its latest landing.
	Pushed bool `json:"pushed,omitempty"`
}

// task is one task of a run.
type task struct {
	// Repos holds the other repositories that the task changes, by name.
	Repos map[string]*taskRepo `json:"repos,omitempty"`

	// Failures counts the failed landings by their reason.
	Failures map[string]int `json:"failures,omitempty"`

	// Filed maps the key of each entry that the file command filed to its
	// task.
	Filed map[string]*filedTask `json:"filed,omitempty"`

	proposalRecord

	Title    string `json:"title"`
	Priority string `json:"priority"`
	State    string `json:"state"`

	// Commit is the commit that a landing added to the base branch.
	Commit string `json:"commit,omitempty"`

	// Files holds the files that the task edits, relative to the
	// repository. The caller compares them to find the tasks that depend on
	// each other. They do not make a task wait.
	Files []string `json:"files"`

	// After holds the refs of the tasks that must settle first.
	After []string `json:"after"`

	// Flags holds the remarks that the status command prints.
	Flags []string `json:"flags"`

	// StartedAt is the time of the last start in seconds since the epoch.
	StartedAt float64 `json:"startedAt"`

	// Repairs is how many times the args command relaunched the task after
	// an unconverged result.
	Repairs int `json:"repairs,omitempty"`

	// Last marks a task that runs alone after every other task.
	Last bool `json:"last"`

	// Stopped says whether the agent of the task waits for the end of a
	// usage limit or for a login.
	Stopped bool `json:"stopped,omitempty"`

	// Emptied says that the branch of the repository of the run holds no
	// change, although an earlier landing proposed the task there.
	Emptied bool `json:"emptied,omitempty"`
}

// taskRepo is one other repository of a task.
type taskRepo struct {
	proposalRecord

	// Merged is the commit of the base branch at the time when the run
	// recorded the merge of the pull request. It is empty before that.
	Merged string   `json:"merged,omitempty"`
	Files  []string `json:"files"`
}

// filedTask is the aven task of one entry of a result.
type filedTask struct {
	Ref string `json:"ref"`

	// Done is false while an aven command that finishes the task has not
	// passed.
	Done bool `json:"done"`
}

// leftWork is the pull request branches of one task of an earlier run.
type leftWork struct {
	// Repos holds the branches in other repositories, by name.
	Repos  map[string]*leftBranch `json:"repos,omitempty"`
	Branch string                 `json:"branch,omitempty"`
	PR     string                 `json:"pr,omitempty"`
}

// leftBranch is a pull request branch in another repository. The new run
// might not hold that repository, so the record holds its facts.
type leftBranch struct {
	Path   string `json:"path"`
	Base   string `json:"base"`
	Branch string `json:"branch"`
	PR     string `json:"pr,omitempty"`
}

// inState reports whether the task is in one of the states.
func (t *task) inState(states ...string) bool {
	return slices.Contains(states, t.State)
}

// refs returns the refs of the tasks in one of the states, sorted.
func (st *state) refs(states ...string) []string {
	found := []string{}

	for _, ref := range slices.Sorted(maps.Keys(st.Tasks)) {
		if st.Tasks[ref].inState(states...) {
			found = append(found, ref)
		}
	}

	return found
}

// held returns the task of a ref.
func (st *state) held(ref string) (*task, error) {
	t, ok := st.Tasks[ref]
	if !ok {
		return nil, fmt.Errorf("unknown task %s", ref)
	}

	return t, nil
}

// ended reports whether the run holds no unfinished task.
func (st *state) ended() bool {
	return len(st.refs(unfinishedStates...)) == 0
}

// moving returns the unfinished tasks and the noted tasks that a new run
// takes from this run. A run that has ended gives no task.
//
// A noted task is still open in aven. So the untriaged command of the new
// run lists each noted task that the new run does not hold and that its
// queue filters let in, and a triage starts that task again. A pending
// task that waits for a noted task that the new run does not hold also
// starts, because next waits only for the tasks that the run holds.
func (st *state) moving() ([]string, []string) {
	unfinished := st.refs(unfinishedStates...)
	if len(unfinished) == 0 {
		return nil, nil
	}

	return unfinished, st.refs(stateNoted)
}

// blockers returns the tasks that must settle before a task starts.
func (st *state) blockers(t *task) []string {
	return slices.DeleteFunc(slices.Clone(t.After), func(ref string) bool {
		blocker, ok := st.Tasks[ref]

		return !ok || blocker.inState(settledStates...)
	})
}

// save writes the state file of a run directory. The caller holds the lock
// of the run.
func (st *state) save(dir string) error {
	text, err := runs.Encode(st, " ")
	if err != nil {
		return fmt.Errorf("encoding the state: %w", err)
	}

	err = runs.WriteFile(filepath.Join(dir, stateFile), text+"\n")
	if err != nil {
		return fmt.Errorf("writing %s: %w", stateFile, err)
	}

	return nil
}

// loadState reads the state file of a run directory.
func loadState(dir string) (*state, error) {
	data, err := os.ReadFile(filepath.Join(dir, stateFile))
	if err != nil {
		return nil, fmt.Errorf("reading the state of the run: %w", err)
	}

	// The state of a run that did not record a memory floor takes the
	// default, because 0 turns the wait off.
	st := state{Config: config{MemoryFloorPercent: defaultMemoryFloor}}

	err = json.Unmarshal(data, &st)
	if err == nil && (st.Tasks == nil || st.Config.Repo == "") {
		err = errState
	}

	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", filepath.Join(dir, stateFile), err)
	}

	for _, empty := range []*map[string]string{&st.Loaded, &st.Config.Models} {
		if *empty == nil {
			*empty = map[string]string{}
		}
	}

	if st.Config.Filters == nil {
		st.Config.Filters = map[string]*filter{}
	}

	if st.Config.Repos == nil {
		st.Config.Repos = map[string]*otherRepo{}
	}

	return &st, nil
}

// edit loads the state of the run under a lock, runs change, and saves the
// state. The state then also holds the version of the skill text that the
// session loaded.
//
// A change that returns an error leaves the state file as it is.
func (r *run) edit(change func() error) error {
	unlock, err := runs.Lock(filepath.Join(r.dir, "state.lock"))
	if err != nil {
		return fmt.Errorf("locking the run: %w", err)
	}

	defer unlock()

	st, err := loadState(r.dir)
	if err != nil {
		return err
	}

	err = r.skill.Load(st.Loaded, runs.Session())
	if err != nil {
		return fmt.Errorf("finding the version of the skill: %w", err)
	}

	r.st = st

	err = change()
	if err != nil {
		return err
	}

	return st.save(r.dir)
}

// change edits the state of the run for a command that changes the run. It
// refuses a run of another session that the session of this command does
// not continue, as [run.newRunReason] says. Otherwise it records the
// session of this command as the session of the run.
func (r *run) change(change func() error) error {
	return r.edit(func() error {
		if r.st.foreign() {
			why, err := r.newRunReason(r.st)
			if err != nil {
				return err
			}

			if why != "" {
				return fmt.Errorf(
					"this session does not continue the run at %s, because %s. Start a new run with init, as the setup"+
						" line of status says", r.dir, why,
				)
			}
		}

		if mine := runs.Session(); mine != "" {
			r.st.Session = mine
		}

		return change()
	})
}

// owns reports whether the branch and the worktree of a task are the work
// of the run in dir.
//
// The start of a task creates the directory of the task in the run
// directory before the branch and the worktree, and each run takes a run
// directory of its own. So a task branch or a task worktree whose task has
// no directory comes from an earlier run.
//
// With --force, the init command takes the directory of --run when that
// directory holds the tasks directory of an earlier run and no state.json.
// The run then owns the work of each task that has a directory there. The
// init command also moves the directory of each task that a new run takes
// from the run that it replaces. So the new run owns the work of those
// tasks.
func owns(dir, ref string) bool {
	return isDir(filepath.Join(dir, tasksDir, ref))
}

// taskDir returns the directory of a task in the run directory.
func (r *run) taskDir(ref string) string {
	return filepath.Join(r.dir, tasksDir, ref)
}

// exists reports whether a path exists, after its links.
func exists(path string) bool {
	_, err := os.Stat(path) //nolint:gosec // a path of the run

	return err == nil
}

// isDir reports whether a path is a directory.
func isDir(path string) bool {
	info, err := os.Stat(path) //nolint:gosec // a path of the run

	return err == nil && info.IsDir()
}

// now returns the time in seconds since the epoch.
func now() float64 {
	return float64(time.Now().UnixMicro()) / 1e6
}
