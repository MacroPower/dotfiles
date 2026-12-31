package review

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/launch"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
)

// The states of a task in a run.
const (
	statePending  = "pending"
	stateInflight = "inflight"

	// stateWaiting is the state of a task that waits for the user.
	stateWaiting = "waiting"

	// stateReviewed is the state of a task whose review passed.
	stateReviewed = "reviewed"

	stateClosed = "closed"

	// stateNoted is the state of a task whose review ended without an
	// approval or a close.
	stateNoted = "noted"
)

// The states of an [ask].
const (
	// askOpen is the state of an ask that waits for the user.
	askOpen = "open"

	// askAccepted is the state of an issue that the user accepted and that
	// has no task yet.
	askAccepted = "accepted"

	askSettled = "settled"
)

// The kinds of an [ask].
const (
	askQuestion = "question"
	askClose    = "close"
	askProposal = "proposal"
	askIssue    = "issue"
)

// noneSet stands for an empty setting in the output of the status command.
const noneSet = "none"

// defaultDiskFloor is the free space in GB that a run keeps on the disk
// when no flag names another floor.
const defaultDiskFloor = 30

var (
	// taskStates lists the states of a task in the order of the status
	// command.
	taskStates = []string{statePending, stateInflight, stateWaiting, stateReviewed, stateClosed, stateNoted}

	// unsettledStates lists the states of a task that the run has not
	// finished.
	unsettledStates = []string{statePending, stateInflight, stateWaiting}

	// ownKinds lists the kinds of the asks that end when their task leaves
	// the review.
	ownKinds = []string{askQuestion, askClose}

	// unsettledAsks lists the states of an ask that keeps a run from its
	// end.
	unsettledAsks = []string{askOpen, askAccepted}
)

// state is the content of the state.json file of a run.
type state struct {
	Tasks map[string]*task `json:"tasks"`

	// Loaded maps each session to the version of the skill text that it
	// loaded.
	Loaded map[string]string `json:"loaded"`

	launch.Stops

	// Session is the session that holds the run.
	Session string `json:"session"`

	// Batch holds the IDs of the asks that the asks command printed last.
	// The user is answering from then until no ask is open.
	Batch []string `json:"batch,omitempty"`

	Asks   []*ask `json:"asks"`
	Config config `json:"config"`

	// NextAsk is the number of the next ask.
	NextAsk int `json:"nextAsk"`

	// Paused keeps the run from starting a task.
	Paused bool `json:"paused,omitempty"`
}

// config holds the settings of a run.
type config struct {
	// Models maps a role to its model.
	Models map[string]string `json:"models"`

	// DiskFloorGB is the free space in GB that the run keeps on the disk.
	// It is nil in the state of a run that started without a floor.
	DiskFloorGB *int `json:"diskFloorGb,omitempty"`

	// Repo is the path of the main checkout.
	Repo    string  `json:"repo"`
	Project string  `json:"project"`
	Base    string  `json:"base"`
	Filters filters `json:"filters"`

	// Limit is the count of tasks that run at the same time.
	Limit int `json:"limit"`

	// Pass is the count of reviews that each task of the queue gets.
	Pass int `json:"pass"`

	// Rounds is the count of review rounds per launch.
	Rounds int `json:"rounds"`

	// Manual limits the run to the tasks of the add command.
	Manual bool `json:"manual"`
}

// diskFloor returns the free space in GB that the run keeps on the disk.
func (c *config) diskFloor() int {
	if c.DiskFloorGB == nil {
		return defaultDiskFloor
	}

	return *c.DiskFloorGB
}

// filters narrows the queue of a run. An empty filter takes every task.
type filters struct {
	Status   string   `json:"status"`
	Priority string   `json:"priority"`
	Label    string   `json:"label"`
	Epic     []string `json:"epic"`
}

// String returns the filters as flags of the init command.
func (f *filters) String() string {
	var flags []string

	for _, dim := range [][2]string{{fieldStatus, f.Status}, {"priority", f.Priority}, {"label", f.Label}} {
		if dim[1] != "" {
			flags = append(flags, "--"+dim[0]+" "+dim[1])
		}
	}

	for _, ref := range f.Epic {
		flags = append(flags, "--epic "+ref)
	}

	if len(flags) == 0 {
		return noneSet
	}

	return strings.Join(flags, " ")
}

// task is one task of a run.
type task struct {
	// Title is the title that aven last showed. [run.retitle] reads it again
	// before a command prints it.
	Title    string `json:"title"`
	Priority string `json:"priority"`
	State    string `json:"state"`

	// Answers holds the answers of the user that no launch has applied, and
	// the fixes that the reviews of other tasks handed to the task.
	Answers []*answer `json:"answers"`

	// Asked and Reported hold the questions and the titles of the issues of
	// the earlier launches. The agents of a later launch do not raise them
	// again.
	Asked    []string `json:"asked"`
	Reported []string `json:"reported"`

	// Changes lists each change that the review made to the task since
	// before.md.
	Changes []string `json:"changes,omitempty"`

	// Changelog is the note that lists the changes. It is nil until the
	// review of a task that it changed settles.
	Changelog *changelog `json:"changelog,omitempty"`

	// Applied names each aven write of the result that the step command
	// has finished, so a second call does not repeat one.
	Applied []string `json:"applied"`

	// StartedAt is the time of the last launch in seconds since the epoch.
	StartedAt float64 `json:"startedAt,omitempty"`

	// Count is the count of reviews that the task had passed at its first
	// launch of the run.
	Count int `json:"count"`

	// Round is the number of the next review round. The rounds of
	// history.md continue from one launch to the next.
	Round int `json:"round"`

	Launches int `json:"launches"`

	// Errors counts the errors after the last result. A launch that a usage
	// limit or an expired login stopped does not count.
	Errors int `json:"errors"`

	// Marked says whether the task carried the marker at its last launch.
	Marked bool `json:"marked"`

	// Full says whether the next launch gets the full count of rounds,
	// though it follows a launch of the run. The add command sets it, and
	// so does an error after an agent changed the task.
	Full bool `json:"full"`

	// Passed says whether the latest result of the task in the run was an
	// approval that still holds. An error keeps the approval only when the
	// task gets a relaunch and no agent of the launch changed the task.
	Passed bool `json:"passed"`

	// Stopped says whether the agent of the task waits for the end of a
	// usage limit or for a login.
	Stopped bool `json:"stopped,omitempty"`
}

// changelog is the note that lists what the review changed in a task.
type changelog struct {
	// ID is the ID of the note in aven.
	ID string `json:"id"`

	// Changes holds the changes that the note lists.
	Changes []string `json:"changes"`
}

// newTask returns a task that no launch has reviewed.
func newTask(title, priority string) *task {
	return &task{
		Title:    title,
		Priority: priority,
		State:    statePending,
		Round:    1,
		Answers:  []*answer{},
		Asked:    []string{},
		Reported: []string{},
		Applied:  []string{},
	}
}

// settled reports whether the run has finished with the task.
func (t *task) settled() bool {
	return !slices.Contains(unsettledStates, t.State)
}

// light reports whether the next launch of the task applies only fixes to
// an approved text.
//
// Such a launch runs one reviser, and the reviser asks for a reviewer only
// when a fix changes the work that the task describes. A task qualifies
// when its latest result was an approval and each of its answers is a fix
// from the review of another task. Any other answer, and the add command,
// bring the reviewer back. So does a light launch that ends in an error
// after its reviser finished, because the reviser asked for a reviewer.
func (t *task) light() bool {
	return t.Passed && !t.Full && len(t.Answers) > 0 && allFixes(t.Answers)
}

// unsent returns the answers that no launch has received.
func (t *task) unsent() []*answer {
	return slices.DeleteFunc(slices.Clone(t.Answers), func(a *answer) bool {
		return a.Sent
	})
}

// answer is an answer to a question about a task, or a fix that the
// review of another task handed to it.
type answer struct {
	Question string `json:"question"`
	Answer   string `json:"answer"`

	// From is the ref of the task whose review found the fix. It is empty
	// for an answer. Problem and Fix repeat the fix.
	From    string `json:"from,omitempty"`
	Problem string `json:"problem,omitempty"`
	Fix     string `json:"fix,omitempty"`

	// Reason says why the orchestrator gave the answer. It is empty for an
	// answer of the user.
	Reason string `json:"reason,omitempty"`

	// Sent says whether the running launch received the answer.
	Sent bool `json:"sent,omitempty"`

	// Full says whether the answer changes what the task covers. The
	// launch that applies it then gets the full count of rounds.
	Full bool `json:"full,omitempty"`

	// Noted says whether a note on the task records the answer.
	Noted bool `json:"noted,omitempty"`
}

// allFixes reports whether each answer is a fix from another review.
func allFixes(answers []*answer) bool {
	return !slices.ContainsFunc(answers, func(a *answer) bool {
		return a.From == ""
	})
}

// ask is one decision of the user.
type ask struct {
	Filed *filedTask `json:"filed,omitempty"`

	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Ref   string `json:"ref"`
	State string `json:"state"`

	// Outcome is the answer, or what ended the ask.
	Outcome string `json:"outcome,omitempty"`

	// Created is the ref of the task that covers an issue.
	Created string `json:"created,omitempty"`

	// By names who answered a question that the orchestrator settled, and
	// Reason says why the orchestrator did.
	By     string `json:"by,omitempty"`
	Reason string `json:"reason,omitempty"`

	// Notes holds the ref and the text of each note that follows from the
	// answer. A second call after an error does not write one again.
	Notes [][2]string `json:"notes,omitempty"`

	Data askData `json:"data"`

	// Noted says whether a note records that the ask ended without an
	// answer.
	Noted bool `json:"noted,omitempty"`

	// Unfinished marks the proposal of a launch that ended in an error.
	Unfinished bool `json:"unfinished,omitempty"`
}

// filedTask is a task that the file command created and did not finish.
type filedTask struct {
	Ref string `json:"ref"`

	// Type and Epic are those of the call that created the task.
	Type string `json:"type"`
	Epic string `json:"epic"`

	// IDs names each ask that the task covers.
	IDs []string `json:"ids"`
}

// askData holds what an [ask] decides. Each kind of ask uses fields of its
// own.
type askData struct {
	// Question, Header, and Options belong to a question.
	Question string `json:"question,omitempty"`
	Header   string `json:"header,omitempty"`

	// Kind, Evidence, and DuplicateOf belong to a close.
	Kind        string `json:"kind,omitempty"`
	Evidence    string `json:"evidence,omitempty"`
	DuplicateOf string `json:"duplicate_of,omitempty"`

	// Status, Priority, Project, and Reason belong to a proposal.
	Status   string `json:"status,omitempty"`
	Priority string `json:"priority,omitempty"`
	Project  string `json:"project,omitempty"`
	Reason   string `json:"reason,omitempty"`

	// Title, Type, Description, File, and Split belong to an issue. File
	// holds the description. Type is empty when the agent did not give a
	// type, and the orchestrator then picks one.
	Title       string `json:"title,omitempty"`
	Type        string `json:"type,omitempty"`
	Description string `json:"description,omitempty"`
	File        string `json:"file,omitempty"`

	Options []option `json:"options,omitempty"`

	Split bool `json:"split,omitempty"`
}

// closeAs returns the kind of a proposed close, with the surviving task of
// a duplicate.
func (d *askData) closeAs() string {
	return closeAs(d.Kind, d.DuplicateOf)
}

// proposal returns the fields that a proposal sets.
func (d *askData) proposal() string {
	var parts []string

	for _, field := range d.proposed() {
		parts = append(parts, field[0]+" "+field[1])
	}

	return strings.Join(parts, ", ")
}

// proposed returns the name and the value of each field that a proposal
// sets.
func (d *askData) proposed() [][2]string {
	return slices.DeleteFunc(
		[][2]string{{fieldStatus, d.Status}, {"priority", d.Priority}, {"project", d.Project}},
		func(field [2]string) bool { return field[1] == "" },
	)
}

// settle ends an ask with its outcome.
func (a *ask) settle(outcome string) {
	a.State = askSettled
	a.Outcome = outcome
}

// ids returns the ID of each ask.
func ids(asks []*ask) []string {
	found := make([]string, 0, len(asks))
	for _, a := range asks {
		found = append(found, a.ID)
	}

	return found
}

// inState returns the refs of the tasks in one of the states, sorted.
func (st *state) inState(states ...string) []string {
	var refs []string

	for ref, t := range st.Tasks {
		if slices.Contains(states, t.State) {
			refs = append(refs, ref)
		}
	}

	slices.Sort(refs)

	return refs
}

// byPriority sorts refs by the priority of their tasks, highest first.
func (st *state) byPriority(refs []string) []string {
	rank := func(ref string) int {
		n := slices.Index(priorities, st.Tasks[ref].Priority)
		if n < 0 {
			return len(priorities) - 1
		}

		return n
	}

	slices.SortFunc(refs, func(a, b string) int {
		if rank(a) != rank(b) {
			return rank(a) - rank(b)
		}

		return strings.Compare(a, b)
	})

	return refs
}

// stopped returns the inflight tasks whose agent waits for the end of a
// usage limit or for a login.
func (st *state) stopped() []string {
	return slices.DeleteFunc(st.inState(stateInflight), func(ref string) bool {
		return !st.Tasks[ref].Stopped
	})
}

// held returns the ref of a task of the run, as the state spells it.
func (st *state) held(ref string) (string, error) {
	for known := range st.Tasks {
		if strings.EqualFold(known, ref) {
			return known, nil
		}
	}

	return "", fmt.Errorf("the run does not hold %s. Add it with add %s", ref, ref)
}

// find returns the asks that match. An empty ref matches every task, and
// nil kinds match every kind.
func (st *state) find(ref string, kinds []string, states ...string) []*ask {
	var found []*ask

	for _, a := range st.Asks {
		if slices.Contains(states, a.State) && (ref == "" || a.Ref == ref) &&
			(kinds == nil || slices.Contains(kinds, a.Kind)) {
			found = append(found, a)
		}
	}

	return found
}

// open returns the open asks of the run.
func (st *state) open() []*ask {
	return st.find("", nil, askOpen)
}

// openOf returns the open asks of a task of the given kinds.
func (st *state) openOf(ref string, kinds ...string) []*ask {
	return st.find(ref, kinds, askOpen)
}

// ask returns the ask of an ID, which must be in one of the states.
func (st *state) ask(id string, states ...string) (*ask, error) {
	for _, a := range st.Asks {
		if !strings.EqualFold(a.ID, id) {
			continue
		}

		if !slices.Contains(states, a.State) {
			return nil, fmt.Errorf("the ask %s is %s, not %s", a.ID, a.State, strings.Join(states, " or "))
		}

		return a, nil
	}

	return nil, fmt.Errorf("the run does not hold the ask %s. status lists each ask", id)
}

// newAsk stores a decision of the user as an open ask.
func (st *state) newAsk(kind, ref string, data askData) *ask {
	if len(st.open()) == 0 {
		// The user has answered or deferred each earlier ask, so the user
		// is not answering this one yet.
		st.Batch = nil
	}

	a := &ask{ID: fmt.Sprintf("A%d", st.NextAsk), Kind: kind, Ref: ref, State: askOpen, Data: data}
	st.NextAsk++
	st.Asks = append(st.Asks, a)

	return a
}

// answering reports whether the user is answering the open asks of the
// run.
func (st *state) answering() bool {
	return len(st.Batch) > 0 && len(st.open()) > 0
}

// release returns a waiting task to pending after the last of its own
// asks.
func (st *state) release(ref string) {
	t := st.Tasks[ref]
	if t.State == stateWaiting && len(st.openOf(ref, ownKinds...)) == 0 {
		t.State = statePending
	}
}

// leave ends the asks of a task that leaves the review and remains open,
// and it returns them. The caller writes them into the task with
// [run.noteOpen] before the call, and reports them after it.
func (st *state) leave(ref, how string) []*ask {
	asks := st.openOf(ref, ownKinds...)
	for _, a := range asks {
		a.settle(how)
	}

	return asks
}

// fixesText returns the text of fixes.md, which lists each fix that no
// launch has applied.
//
// Before an agent reports a fault in the text of another task, it prints
// the section of that task. The command in prompts/issues.tmpl finds the
// section by its heading. Without the list, the reviews of several tasks
// report the same fault in other words.
func (st *state) fixesText() string {
	parts := []string{"# Queued fixes\n"}

	for _, ref := range st.inState(taskStates...) {
		var rows strings.Builder

		for _, a := range st.Tasks[ref].Answers {
			if a.From != "" {
				fmt.Fprintf(&rows, "- From the review of %s: %s\n  Change: %s\n", a.From, a.Problem, a.Fix)
			}
		}

		if rows.Len() > 0 {
			parts = append(parts, "## "+ref+"\n\n"+rows.String())
		}
	}

	if len(parts) == 1 {
		parts = append(parts, "No fix is queued.\n")
	}

	return strings.Join(parts, "\n")
}

// save writes the files of a run directory that hold the state.
func (st *state) save(dir string) error {
	text, err := runs.Encode(st, " ")
	if err != nil {
		return fmt.Errorf("encoding the state: %w", err)
	}

	err = runs.WriteFile(filepath.Join(dir, "state.json"), text+"\n")
	if err != nil {
		return fmt.Errorf("writing state.json: %w", err)
	}

	err = runs.WriteFile(filepath.Join(dir, "fixes.md"), st.fixesText())
	if err != nil {
		return fmt.Errorf("writing fixes.md: %w", err)
	}

	return nil
}

// loadState reads the state.json file of a run directory. The caller holds
// the lock of the run.
func loadState(dir string) (*state, error) {
	data, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		return nil, fmt.Errorf("reading the state of the run: %w", err)
	}

	var st state

	err = json.Unmarshal(data, &st)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", filepath.Join(dir, "state.json"), err)
	}

	if st.Loaded == nil {
		st.Loaded = map[string]string{}
	}

	return &st, nil
}

// lock takes the lock of a run directory.
func lock(dir string) (func(), error) {
	unlock, err := runs.Lock(filepath.Join(dir, "state.lock"))
	if err != nil {
		return nil, fmt.Errorf("locking the run: %w", err)
	}

	return unlock, nil
}

// edit loads the state of the run under a lock, runs change, and saves the
// state.
//
// With claim, the state then names the session of the command. After that,
// the status command does not tell the caller to continue the inflight
// tasks of an earlier session. With or without claim, the state records
// the version of the skill text that the session loaded.
//
// The state is saved when change returns an error, too. A command records
// each aven write that it finishes, and the record must outlive a later
// write that fails. So each command changes the state of a task only after
// its last write.
func (r *run) edit(claim bool, change func() error) error {
	unlock, err := lock(r.dir)
	if err != nil {
		return err
	}

	defer unlock()

	r.st, err = loadState(r.dir)
	if err != nil {
		return err
	}

	err = r.skill.Load(r.st.Loaded, runs.Session())
	if err != nil {
		return fmt.Errorf("finding the version of the skill: %w", err)
	}

	if claim {
		r.st.claim()
	}

	err = change()

	return errors.Join(err, r.st.save(r.dir))
}

// now returns the time in seconds since the epoch.
func now() float64 {
	return float64(time.Now().UnixMicro()) / 1e6
}
