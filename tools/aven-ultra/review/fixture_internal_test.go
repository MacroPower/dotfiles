package review

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/launch"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/skill"
)

// Each test runs the commands of the program in processes of its own, and
// one test runs many commands. A process start is slow on some hosts, and
// real git starts several more processes per command. So most tests put
// the stub of git on PATH. Use [newGitFixture] only for a behavior that
// depends on the work clone or on a worktree.
//
// The test process itself must not read a variable or a relative path
// outside [TestMain], because go test repeats a package when a variable
// that its tests read has another value. So a test starts git by the path
// in gitPath.

const (
	// modelID is the model that the transcript of a test names.
	modelID = "claude-fable-5-2"

	// limitText is the error of an agent that a usage limit stopped, and
	// loginText is that of an expired login, as Claude Code 2.1 writes
	// them.
	limitText = "You've hit your Fable limit \u00b7 resets Dec 24, 8am (America/New_York)"
	loginText = "Login expired \u00b7 Please run /login"

	// unanswered is the note of [retryQuestion] when it ends without an
	// answer.
	unanswered = "Review decision: the review asked a question that the user has not answered." +
		" Should the client retry? Options: Retry; Fail"

	// staleNote is the note of [staleTitle] from the review of APP-0002.
	staleNote = "The review of APP-0002 found a fault in the text of this task: The title is stale.\n\n" +
		"Apply this fix: Retitle it."
)

var (
	// templateDir is the directory of the template repository.
	templateDir string

	loadTemplate = sync.OnceValues(buildTemplate)

	// commandName matches a command that an output names.
	commandName = regexp.MustCompile(`aven-ultra review ([a-z]+)`)
)

// retryQuestion returns a question of the agents.
func retryQuestion() question {
	return question{
		Header:   "Retry",
		Question: "Should the client retry?",
		Options: []option{
			{Label: "Retry", Description: "Retry three times."},
			{Label: "Fail", Description: "Fail at once."},
		},
	}
}

// overlapQuestion returns a question about a second task that covers a part
// of APP-0001. Its first option closes the second task.
func overlapQuestion() question {
	return question{
		Header:   "Overlap",
		Question: "APP-0002 holds a part of APP-0001. Which task keeps it?",
		Options: []option{
			{
				Label:       "Close APP-0002",
				Description: "APP-0001 covers every part of it.",
				Closes:      []taskClose{{Ref: "APP-0002", Kind: kindDuplicate, DuplicateOf: "APP-0001"}},
			},
			{Label: "Keep both", Description: "APP-0001 drops the part."},
		},
	}
}

// docsIssue returns an issue with the given title, or with a default one.
func docsIssue(title string) issue {
	if title == "" {
		title = "Docs name a removed flag"
	}

	return issue{Title: title, Type: "docs", Description: "## Observed\nx"}
}

// splitIssue returns a second change of the task under review.
func splitIssue(title string) issue {
	i := docsIssue(title)
	i.Split = true

	return i
}

// majorFinding returns a finding that buys another round.
func majorFinding() finding {
	return finding{Severity: "major", Location: "Proposed solution", Problem: "p", Evidence: "e", Fix: "f"}
}

// minorFinding returns a fault of form.
func minorFinding() finding {
	f := majorFinding()
	f.Severity = severityMinor

	return f
}

// staleTitle returns a fix to APP-0001.
func staleTitle() fix {
	return fix{Ref: "APP-0001", Problem: "The title is stale.", Fix: "Retitle it."}
}

// approved returns the result of a review that passed.
func approved(issues ...issue) result {
	return result{Status: statusApproved, Issues: issues}
}

// approvedWith returns the result of a review that passed and that found
// faults in other tasks.
func approvedWith(fixes ...fix) result {
	return result{Status: statusApproved, Fixes: fixes}
}

// asking returns the result of a review with questions for the user.
func asking(questions ...question) result {
	return result{Status: statusNeedsUser, Questions: questions}
}

// closing returns the result of a review that proposes a close.
func closing(kind, evidence, duplicateOf string) result {
	return result{
		Status: statusClose,
		Close:  &closeProposal{Kind: kind, Evidence: evidence, DuplicateOf: duplicateOf},
	}
}

// buildTemplate builds a repository with one commit on main.
func buildTemplate() (string, error) {
	dir := filepath.Join(templateDir, "repo")

	err := os.Mkdir(dir, 0o755)
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "f"), []byte("x\n"), 0o644)
	}

	for _, args := range [][]string{{"init", "-q", "-b", "main", "."}, {"add", "f"}, {"commit", "-q", "-m", "first"}} {
		if err == nil {
			err = git(dir, args...)
		}
	}

	return dir, err
}

// git runs git in dir.
func git(dir string, args ...string) error {
	cmd := exec.CommandContext(
		context.Background(),
		gitPath,
		append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	cmd.Dir = dir

	cmd.Env = append(gitEnv(), "PATH="+systemPath)

	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("git %v: %w: %s", args, err, out)
	}

	return nil
}

// gitEnv returns the variables that keep the git files of the developer
// and of the machine from the git commands of a test.
func gitEnv() []string {
	return []string{
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "XDG_CONFIG_HOME=" + os.DevNull,
		"GIT_ATTR_NOSYSTEM=1",
	}
}

// fixture is a repository on main with the stub of aven, which holds the
// projects app and other.
type fixture struct {
	t *testing.T

	// tmp holds every other directory of the test.
	tmp  string
	repo string

	// run is the directory of the run.
	run string

	// bin comes first on PATH.
	bin string

	// config is the config directory of Claude Code.
	config string

	// session is the session of the commands.
	session string

	// noRuns leaves out the variable that names the directory of the run
	// records.
	noRuns bool

	// noConfig leaves out the variable that names the config directory of
	// Claude Code.
	noConfig bool
}

// newFixture returns a fixture with the stub of git.
func newFixture(t *testing.T) *fixture {
	t.Helper()

	f := makeFixture(t)
	require.NoError(t, os.Symlink(testBinary, filepath.Join(f.bin, "git")))
	require.NoError(t, os.Mkdir(f.repo, 0o755))

	return f
}

// newGitFixture returns a fixture with a copy of the template repository.
func newGitFixture(t *testing.T) *fixture {
	t.Helper()

	f := makeFixture(t)

	template, err := loadTemplate()
	require.NoError(t, err)
	require.NoError(t, os.CopyFS(f.repo, os.DirFS(template)))

	return f
}

func makeFixture(t *testing.T) *fixture {
	t.Helper()

	// The commands print resolved paths.
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	f := &fixture{
		t:      t,
		tmp:    tmp,
		repo:   filepath.Join(tmp, "repo"),
		run:    filepath.Join(tmp, "run"),
		bin:    filepath.Join(tmp, "bin"),
		config: filepath.Join(tmp, "config"),
	}

	require.NoError(t, os.Mkdir(f.bin, 0o755))
	require.NoError(t, os.Symlink(testBinary, filepath.Join(f.bin, "aven")))
	f.writeDB(&avenDB{
		Projects: map[string]string{"app": "APP", "other": "OTH"},
		Labels:   []string{"bug", "docs"},
		Tasks:    map[string]*stubTask{},
	})

	return f
}

// started returns a fixture whose run holds the given tasks as inflight.
func started(t *testing.T, refs ...string) *fixture {
	t.Helper()

	f := newFixture(t)
	f.start(refs...)

	return f
}

// start adds tasks to the stub and starts a run that holds them as
// inflight.
func (f *fixture) start(refs ...string) {
	f.t.Helper()

	for _, ref := range refs {
		f.task(ref)
	}

	f.init()
	f.launch()
}

// Files

func (f *fixture) read(path ...string) string {
	f.t.Helper()

	data, err := os.ReadFile(filepath.Join(path...))
	require.NoError(f.t, err)

	return string(data)
}

func (f *fixture) write(text string, path ...string) string {
	f.t.Helper()

	file := filepath.Join(path...)
	require.NoError(f.t, os.MkdirAll(filepath.Dir(file), 0o755))
	require.NoError(f.t, os.WriteFile(file, []byte(text), 0o644))

	return file
}

func (f *fixture) decode(value any, path ...string) {
	f.t.Helper()
	require.NoError(f.t, json.Unmarshal([]byte(f.read(path...)), value))
}

func (f *fixture) encode(value any, path ...string) string {
	f.t.Helper()

	data, err := json.Marshal(value)
	require.NoError(f.t, err)

	return f.write(string(data), path...)
}

// reference returns the path of a file in the references directory of the
// skill, as the commands print it.
func (f *fixture) reference(name string) string {
	return filepath.Join(f.config, "skills", skillName, "references", name)
}

// worktree returns the path of the worktree of a task.
func (f *fixture) worktree(ref string) string {
	return filepath.Join(f.run, "tasks", ref, "review-"+ref)
}

// record returns the file that records the run of the repository.
func (f *fixture) record() string {
	f.t.Helper()

	files, err := filepath.Glob(filepath.Join(f.tmp, "runs", skillName, "*.json"))
	require.NoError(f.t, err)
	require.Len(f.t, files, 1)

	return files[0]
}

// recordPath returns the file in which the program records the run of the
// repository.
func (f *fixture) recordPath() string {
	digest := sha256.Sum256([]byte(f.repo))

	return filepath.Join(f.tmp, "runs", skillName, "repo-"+hex.EncodeToString(digest[:])[:16]+".json")
}

// aven

func (f *fixture) db() *avenDB {
	f.t.Helper()

	var db avenDB

	f.decode(&db, f.tmp, "aven.json")

	return &db
}

func (f *fixture) writeDB(db *avenDB) {
	f.t.Helper()
	f.encode(db, f.tmp, "aven.json")
}

// task adds a task to the stub. Without fields, the task is open and
// plain.
func (f *fixture) task(ref string, fields ...stubTask) {
	f.t.Helper()

	t := stubTask{}
	if len(fields) > 0 {
		t = fields[0]
	}

	for field, value := range map[*string]string{
		&t.Title: "title of " + ref, &t.Project: "app", &t.Status: "todo", &t.Priority: "none",
		&t.Description: "description of " + ref,
	} {
		if *field == "" {
			*field = value
		}
	}

	if t.Metadata == nil {
		t.Metadata = map[string]string{}
	}

	db := f.db()
	db.Tasks[ref] = &t
	f.writeDB(db)
}

// change edits a task of the stub.
func (f *fixture) change(ref string, edit func(t *stubTask)) {
	f.t.Helper()

	db := f.db()
	edit(db.Tasks[ref])
	f.writeDB(db)
}

// move moves a task of the stub to the project other.
func (f *fixture) move(ref string) {
	f.t.Helper()

	db := f.db()
	db.move(ref, "other")
	f.writeDB(db)
}

// forget removes a task from the stub, so that aven does not know the ref.
func (f *fixture) forget(ref string) {
	f.t.Helper()

	db := f.db()
	delete(db.Tasks, ref)
	f.writeDB(db)
}

// shown returns a task of the stub.
func (f *fixture) shown(ref string) *stubTask {
	f.t.Helper()
	require.Contains(f.t, f.db().Tasks, ref)

	return f.db().Tasks[ref]
}

// notes returns the notes of a task of the stub.
func (f *fixture) notes(ref string) []string {
	f.t.Helper()

	return f.shown(ref).Notes
}

// lastNote returns the last note of a task of the stub.
func (f *fixture) lastNote(ref string) string {
	f.t.Helper()

	notes := f.notes(ref)
	require.NotEmpty(f.t, notes)

	return notes[len(notes)-1]
}

// ran returns the arguments of each aven command of one name.
func (f *fixture) ran(command string) [][]string {
	f.t.Helper()

	return slices.DeleteFunc(f.db().Log, func(args []string) bool { return args[0] != command })
}

// failNext makes the stub fail one command. command can hold a count of
// calls that pass first, such as "note 1".
func (f *fixture) failNext(command string) {
	f.t.Helper()
	f.write(command, f.tmp, "aven.fail")
}

// Commands

// output is what a command wrote.
type output struct {
	stdout string
	stderr string
	failed bool
}

// command returns a command with a value of commandEnv.
func (f *fixture) command(loop string, args ...string) *exec.Cmd {
	f.t.Helper()

	cmd := exec.CommandContext(f.t.Context(), testBinary, args...)
	cmd.Dir = f.repo
	cmd.Env = append(
		gitEnv(),
		commandEnv+"="+loop,
		avenDBEnv+"="+filepath.Join(f.tmp, "aven.json"),
		avenFailEnv+"="+filepath.Join(f.tmp, "aven.fail"),
		runs.SessionID+"="+f.session,
		"HOME="+f.tmp,
		"PATH="+f.bin+string(os.PathListSeparator)+systemPath,
	)

	if !f.noRuns {
		cmd.Env = append(cmd.Env, runs.Dir+"="+filepath.Join(f.tmp, "runs"))
	}

	if !f.noConfig {
		cmd.Env = append(cmd.Env, skill.ConfigDir+"="+f.config)
	}

	return cmd
}

// exec runs a command with a value of commandEnv.
func (f *fixture) exec(loop string, args ...string) output {
	f.t.Helper()

	var stdout, stderr bytes.Buffer

	cmd := f.command(loop, args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()

	var exit *exec.ExitError

	if !errors.As(err, &exit) {
		require.NoError(f.t, err)
	}

	for _, named := range commandName.FindAllStringSubmatch(stdout.String()+stderr.String(), -1) {
		assert.True(f.t, slices.ContainsFunc(table(), func(c command) bool { return c.name == named[1] }), named[0])
	}

	return output{stdout: stdout.String(), stderr: stderr.String(), failed: err != nil}
}

// call runs one command that must pass.
func (f *fixture) call(args ...string) output {
	f.t.Helper()

	out := f.exec(realLoop, args...)
	require.False(f.t, out.failed, out.stderr)

	return out
}

// cmd runs one command that must pass, and it returns its stdout.
func (f *fixture) cmd(args ...string) string {
	f.t.Helper()

	return f.call(args...).stdout
}

// refused runs one command that must fail, and it returns its error.
func (f *fixture) refused(args ...string) string {
	f.t.Helper()

	out := f.exec(realLoop, args...)
	require.True(f.t, out.failed, out.stdout)

	return out.stderr
}

// init starts a run. Without a floor, a low disk of the host does not
// change an action.
func (f *fixture) init(flags ...string) string {
	f.t.Helper()

	return f.cmd(append([]string{"init", "--run", f.run, "--project", "app", "--disk-floor-gb", "0"}, flags...)...)
}

// action returns the last ACTION line of an output.
func (f *fixture) action(out string) string {
	f.t.Helper()

	n := strings.LastIndex("\n"+out, "\nACTION ")
	require.GreaterOrEqual(f.t, n, 0, out)

	return strings.TrimSpace(out[n:])[len("ACTION "):]
}

// next returns the action of the status command.
func (f *fixture) next() string {
	f.t.Helper()

	return f.action(f.cmd("status"))
}

// State

func (f *fixture) state() *state {
	f.t.Helper()

	var st state

	f.decode(&st, f.run, "state.json")

	return &st
}

// edit changes the state of the run by hand.
func (f *fixture) edit(change func(st *state)) {
	f.t.Helper()

	st := f.state()
	change(st)
	f.encode(st, f.run, "state.json")
}

// states returns the state of each task of the run.
func (f *fixture) states() map[string]string {
	f.t.Helper()

	states := map[string]string{}
	for ref, t := range f.state().Tasks {
		states[ref] = t.State
	}

	return states
}

// asks returns the asks of the run in one of the states. The default is
// each open ask.
func (f *fixture) asks(states ...string) []*ask {
	f.t.Helper()

	if len(states) == 0 {
		states = []string{askOpen}
	}

	return f.state().find("", nil, states...)
}

// kinds returns the kind of each open ask.
func (f *fixture) kinds() []string {
	f.t.Helper()

	kinds := []string{}
	for _, a := range f.asks() {
		kinds = append(kinds, a.Kind)
	}

	return kinds
}

// Launches

// launched is a launch that a command printed.
type launched struct {
	launchInput

	agent launch.AgentInput
}

// light reports whether the launch applies only fixes to an approved text.
func (l *launched) light() bool {
	return l.Task.Resume != nil && l.Task.Resume.Light
}

// resultFile returns the file to which an agent writes its result.
func resultFile(t *testing.T, agent launch.AgentInput) string {
	t.Helper()

	path, ok := strings.CutPrefix(agent.Prompt, "Read the whole file ")
	require.True(t, ok, agent.Prompt)

	path, _, ok = strings.Cut(path, ".md, and carry out")
	require.True(t, ok, agent.Prompt)

	return path + ".json"
}

// launches returns the launch of each AGENT line of an output, which holds
// no other line than its action.
func (f *fixture) launches(out string) ([]launched, string) {
	f.t.Helper()

	var found []launched

	lines, _, _ := strings.Cut("\n"+out, "\nACTION ")
	for line := range strings.Lines(strings.TrimPrefix(lines, "\n")) {
		text, ok := strings.CutPrefix(line, "AGENT ")
		require.True(f.t, ok, out)

		var (
			l      launched
			record struct{ Input *launchInput }
		)

		require.NoError(f.t, json.Unmarshal([]byte(text), &l.agent))

		record.Input = &l.launchInput
		f.decode(&record, filepath.Dir(resultFile(f.t, l.agent)), "../launch.json")
		assert.Contains(f.t, l.agent.Description, l.Task.Ref)

		found = append(found, l)
	}

	return found, f.action(out)
}

// launch runs the next command and returns the launches that it started.
func (f *fixture) launch(flags ...string) []launched {
	f.t.Helper()

	found, _ := f.launches(f.cmd(append([]string{"next"}, flags...)...))

	return found
}

// launchOne runs the next command, which must start one launch.
func (f *fixture) launchOne(flags ...string) launched {
	f.t.Helper()

	return f.one(f.cmd(append([]string{"next"}, flags...)...))
}

// one returns the only launch of an output.
func (f *fixture) one(out string) launched {
	f.t.Helper()

	found, _ := f.launches(out)
	require.Len(f.t, found, 1, out)

	return found[0]
}

// refs returns the ref of the task of each launch.
func refs(found []launched) []string {
	names := []string{}
	for n := range found {
		names = append(names, found[n].Task.Ref)
	}

	return names
}

// written writes a result of the launch of a task to a file.
func (f *fixture) written(ref string, res result) string {
	f.t.Helper()

	res.Ref = ref
	if res.Rounds == 0 {
		res.Rounds = 1
	}

	if res.Summary == "" {
		res.Summary = "s"
	}

	file, err := os.CreateTemp(f.tmp, "result-*.json")
	require.NoError(f.t, err)
	require.NoError(f.t, file.Close())

	return f.encode(res, file.Name())
}

// apply runs step for a launch that ended with a result.
func (f *fixture) apply(ref string, res result) output {
	f.t.Helper()

	return f.exec(f.written(ref, res), "step", ref)
}

// result ends the launch of a task with a result, and applies it.
func (f *fixture) result(ref string, res result) string {
	f.t.Helper()

	out := f.apply(ref, res)
	require.False(f.t, out.failed, out.stderr)

	return out.stdout
}

// notApplied applies a result, which must fail, and it returns the error.
func (f *fixture) notApplied(ref string, res result) string {
	f.t.Helper()

	out := f.apply(ref, res)
	require.True(f.t, out.failed, out.stdout)

	return out.stderr
}

// transcript writes the transcript of an agent. failure is the API error
// that ended the agent, or an empty text for an agent that finished.
func (f *fixture) transcript(prompt, failure string) string {
	f.t.Helper()

	rows := []any{
		map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": prompt}},
		map[string]any{"type": "assistant", "message": map[string]any{"model": modelID, "content": []any{}}},
	}

	if failure != "" {
		rows = append(rows, map[string]any{
			"type": "assistant", "isApiErrorMessage": true, "message": map[string]any{
				"model": "<synthetic>", "content": []any{map[string]any{"type": "text", "text": failure}},
			},
		})
	}

	var text strings.Builder

	for _, row := range rows {
		require.NoError(f.t, json.NewEncoder(&text).Encode(row))
	}

	file, err := os.CreateTemp(f.tmp, "agent-*.output")
	require.NoError(f.t, err)
	require.NoError(f.t, file.Close())

	return f.write(text.String(), file.Name())
}

// ended ends an agent of APP-0001 with a result, with an API error, or with nothing,
// and it returns what step printed.
func (f *fixture) ended(agent launch.AgentInput, value any, failure string) string {
	f.t.Helper()

	if value != nil {
		f.encode(value, resultFile(f.t, agent))
	}

	return f.cmd("step", "APP-0001", f.transcript(agent.Prompt, failure))
}

// waiting returns the agent for which the launch of a task waits.
func (f *fixture) waiting(ref string) launch.AgentInput {
	f.t.Helper()

	return f.one(f.cmd("step", ref)).agent
}

// stopped ends the agent of the first launch of a task with the error of a
// usage limit or of an expired login.
func (f *fixture) stopped(ref, failure string) string {
	f.t.Helper()

	assignment := filepath.Join(f.run, "tasks", ref, "agents", "1-1.md")

	return f.cmd("step", ref, f.transcript("Read the whole file "+assignment+", and carry it out.", failure))
}

// has reports whether a path exists.
func has(path ...string) bool {
	_, err := os.Lstat(filepath.Join(path...))

	return !errors.Is(err, fs.ErrNotExist)
}
