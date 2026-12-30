package closer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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
// real git starts several more processes per command. So a test takes the
// stub of git with [newFixture], unless its behavior depends on a commit, a
// branch, or a worktree. Such a test takes [newGitFixture], which copies
// the repository of a template that the test binary builds one time.
//
// The test process itself must not read a variable or a relative path
// outside [TestMain]. So it must not call t.Setenv, t.Chdir, os.Getwd,
// os.Getenv, filepath.Abs of a relative path, exec.LookPath, or
// exec.Command("git"). go test repeats a package when a variable that its
// tests read has another value, and PATH and PWD differ between worktrees.
// A test sets a variable of the commands in the env field of its fixture,
// and it runs git with [fixture.git].

const (
	// ref is the task of most tests, and otherRef is a second one.
	ref      = "APP-7KQ9"
	otherRef = "APP-0002"

	// note is the note of the set command for a state that requires one.
	note = "the reason for the state"

	// modelID is the model that the transcript of a test names.
	modelID = "claude-fable-5-2"

	// limitText is the error of an agent that a usage limit stopped, and
	// loginText is that of an expired login, as Claude Code 2.1 writes
	// them.
	limitText = "You've hit your Fable limit \u00b7 resets Dec 24, 8am (America/New_York)"
	loginText = "Login expired \u00b7 Please run /login"

	// pullURL is the address of a pull request.
	pullURL = "https://github.com/example/app/pull/7"

	// otherName is the name of the other repository of [fixture.otherRepo].
	otherName = "x"
)

var (
	// templateDir is the directory of the template repository.
	templateDir string

	loadTemplate = sync.OnceValues(buildTemplate)

	// commandName matches a command that an output names. The first
	// character keeps it from a text such as "the land command of aven-ultra
	// close updates the branch".
	commandName = regexp.MustCompile("(?:^|[^f] |[`(])aven-ultra close ([a-z]+)")
)

// buildTemplate builds a repository with one empty commit on main, whose
// message is "init".
func buildTemplate() (string, error) {
	dir := filepath.Join(templateDir, "repo")

	_, err := runGit(templateDir, "init", "-q", "-b", "main", dir)
	if err == nil {
		_, err = runGit(dir, "commit", "-q", "--allow-empty", "-m", "init")
	}

	return dir, err
}

// runGit runs git in dir and returns its output without the white space
// around it. The output of a failed command is in the error.
func runGit(dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(context.Background(), gitPath, args...) //nolint:gosec // the path from TestMain
	cmd.Dir = dir
	cmd.Env = gitEnv()
	cmd.Env = append(cmd.Env, "PATH="+systemPath)

	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %v: %w: %s", args, err, out)
	}

	return strings.TrimSpace(string(out)), nil
}

// gitEnv returns the variables that keep the git files of the developer and
// of the machine from the git commands of a test, and that name the author
// of each commit.
func gitEnv() []string {
	return []string{
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "XDG_CONFIG_HOME=" + os.DevNull,
		"GIT_ATTR_NOSYSTEM=1", "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
	}
}

// fixture is a repository on main with the stub of aven.
type fixture struct {
	t *testing.T

	// env holds variables of each command. An empty value leaves out a
	// variable that the fixture sets by default.
	env map[string]string

	// tmp holds every other directory of the test. Its path has no link, because
	// the commands print resolved paths.
	tmp  string
	repo string

	// run is the directory of the run.
	run string

	// config is the config directory of Claude Code. It holds a small skill,
	// and [fixture.changeSkill] gives that skill another version.
	config string

	// home is the home directory of the commands.
	home string

	// session is the session of the commands. It is empty for commands that
	// run outside a session.
	session string

	// stubGit says whether the commands run the stub of git.
	stubGit bool
}

// newFixture returns a fixture with the stub of git.
func newFixture(t *testing.T) *fixture {
	t.Helper()

	f := makeFixture(t)
	f.stubGit = true

	require.NoError(t, os.Symlink(testBinary, filepath.Join(f.tmp, "bin", "git")))
	require.NoError(t, os.Mkdir(f.repo, 0o755))

	return f
}

// newGitFixture returns a fixture with a copy of the template repository.
func newGitFixture(t *testing.T) *fixture {
	t.Helper()

	f := makeFixture(t)
	copyTemplate(t, f.repo)

	return f
}

func copyTemplate(t *testing.T, dir string) {
	t.Helper()

	template, err := loadTemplate()
	require.NoError(t, err)
	require.NoError(t, os.CopyFS(dir, os.DirFS(template)))
}

func makeFixture(t *testing.T) *fixture {
	t.Helper()

	tmp, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	f := &fixture{
		t:      t,
		env:    map[string]string{},
		tmp:    tmp,
		repo:   filepath.Join(tmp, "repo"),
		run:    filepath.Join(tmp, "run"),
		config: filepath.Join(tmp, "config"),
		home:   filepath.Join(tmp, "home"),
	}

	for _, dir := range []string{"bin", "home", "repos"} {
		require.NoError(t, os.Mkdir(filepath.Join(tmp, dir), 0o755))
	}

	require.NoError(t, os.Symlink(testBinary, filepath.Join(tmp, "bin", "aven")))
	f.write("The skill.\n", f.skillFile("SKILL.md"))
	f.write("The landing.\n", f.skillFile("references/landing.md"))
	f.writeDB(&avenDB{Tasks: map[string]*stubTask{}, Fail: map[string]bool{}})

	return f
}

// Files

func (f *fixture) read(path ...string) string {
	f.t.Helper()

	data, err := os.ReadFile(filepath.Join(path...))
	require.NoError(f.t, err)

	return string(data)
}

// write writes a file and returns its path.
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

// encode writes a value as JSON to a file and returns its path.
func (f *fixture) encode(value any, path ...string) string {
	f.t.Helper()

	data, err := json.Marshal(value)
	require.NoError(f.t, err)

	return f.write(string(data), path...)
}

// refuseWrites keeps each command from a write in a directory until the
// test calls the returned function or ends. It skips the test under root.
func (f *fixture) refuseWrites(dir string) func() {
	f.t.Helper()

	if root {
		f.t.Skip("root writes a directory that it cannot write")
	}

	require.NoError(f.t, os.Chmod(dir, 0o555))

	restore := func() { _ = os.Chmod(dir, 0o755) } //nolint:errcheck // the directory can be gone
	f.t.Cleanup(restore)

	return restore
}

// skillFile returns the path of a file of the skill, as the commands print
// it, such as SKILL.md or references/landing.md.
func (f *fixture) skillFile(name string) string {
	return filepath.Join(f.config, "skills", skillName, name)
}

// reference returns the path of a file in the references directory of the
// skill, as the commands print it.
func (f *fixture) reference(name string) string {
	return f.skillFile("references/" + name)
}

// changeSkill gives the skill another version. It adds a line to a file of
// the skill, such as SKILL.md or references/landing.md.
func (f *fixture) changeSkill(name string) {
	f.t.Helper()
	f.write(f.read(f.skillFile(name))+"Another line.\n", f.skillFile(name))
}

// version returns the version of the text of the skill.
func (f *fixture) version() string {
	f.t.Helper()

	// Find reads a variable, so the test reads the version from a run.
	dir, err := os.MkdirTemp(f.tmp, "version-")
	require.NoError(f.t, err)

	other := *f
	other.repo, other.run = filepath.Join(dir, "version"), filepath.Join(dir, "run")
	copyTemplate(f.t, other.repo)
	other.init()

	return other.state().Skill
}

// runsDir returns the directory of the records of the skill.
func (f *fixture) runsDir() string {
	return filepath.Join(f.tmp, "runs", skillName)
}

// record returns the file that records the run of the repository, or an
// empty text when no file does.
func (f *fixture) record() string {
	f.t.Helper()

	files, err := filepath.Glob(filepath.Join(f.runsDir(), "repo-*.json"))
	require.NoError(f.t, err)

	if len(files) == 0 {
		return ""
	}

	require.Len(f.t, files, 1)

	return files[0]
}

// workOf returns the directory that holds the work clone of a repository of
// the fixture. It is the only directory whose name starts with the name of
// the repository, such as repo or x.
func (f *fixture) workOf(name string) string {
	f.t.Helper()

	dirs, err := filepath.Glob(filepath.Join(f.runsDir(), "work", name+"-*"))
	require.NoError(f.t, err)
	require.Len(f.t, dirs, 1)

	return dirs[0]
}

// clone returns the work clone of the repository.
func (f *fixture) clone() string {
	f.t.Helper()

	return filepath.Join(f.workOf("repo"), "repo.git")
}

// worktree returns the worktree of a task in the repository.
func (f *fixture) worktree(ref string) string {
	f.t.Helper()

	return filepath.Join(f.workOf("repo"), "t-"+ref)
}

// taskDir returns the directory of a task in the run directory.
func (f *fixture) taskDir(ref string) string {
	return filepath.Join(f.run, "tasks", ref)
}

// git

// git runs a git command that must pass, and it returns its output.
func (f *fixture) git(dir string, args ...string) string {
	f.t.Helper()

	out, err := runGit(dir, args...)
	require.NoError(f.t, err)

	return out
}

// branches returns the local branches of a repository.
func (f *fixture) branches(repo string) []string {
	f.t.Helper()

	return strings.Fields(f.git(repo, "for-each-ref", "--format=%(refname:lstrip=2)", "refs/heads"))
}

// commit adds an empty commit to the branch of a task. The args command
// resumes a task at a review round only when its branch holds a commit.
func (f *fixture) commit(ref string) {
	f.t.Helper()

	if f.stubGit {
		require.NoError(f.t, stubCommit(f.clone(), "task/"+ref))

		return
	}

	f.git(f.worktree(ref), "commit", "-q", "--no-verify", "--allow-empty", "-m", "wip")
}

// commitFile commits one file in a checkout, without the commit hooks.
func (f *fixture) commitFile(dir, name, text, message string) {
	f.t.Helper()
	f.write(text, dir, name)
	f.git(dir, "add", "-A")
	f.git(dir, "commit", "-q", "--no-verify", "-m", message)
}

// otherRepo creates the repository otherName in the repos directory of the
// commands, and it returns its main checkout.
func (f *fixture) otherRepo() string {
	f.t.Helper()

	dir := filepath.Join(f.tmp, "repos", otherName)
	copyTemplate(f.t, dir)

	return dir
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

// aven adds a task to the stub or replaces it. Each empty field takes the
// value of an open task without a label.
func (f *fixture) aven(ref string, t *stubTask) {
	f.t.Helper()

	db := f.db()
	db.Tasks[ref] = t
	f.writeDB(db)
}

// labels sets the labels that aven knows.
func (f *fixture) labels(names ...string) {
	f.t.Helper()

	db := f.db()
	db.Labels = names
	f.writeDB(db)
}

// fail makes each call of an aven command fail, such as "note", or
// "edit APP-0001" for one task. pass ends that.
func (f *fixture) fail(command string) {
	f.t.Helper()

	db := f.db()
	db.Fail[command] = true
	f.writeDB(db)
}

func (f *fixture) pass(command string) {
	f.t.Helper()

	db := f.db()
	delete(db.Fail, command)
	f.writeDB(db)
}

// ran returns the arguments of each aven command of one name that passed.
func (f *fixture) ran(command string) [][]string {
	f.t.Helper()

	return slices.DeleteFunc(f.db().Log, func(args []string) bool { return args[0] != command })
}

// edits returns the ref and the new status of each aven edit command, such
// as "APP-0001 done".
func (f *fixture) edits() []string {
	f.t.Helper()

	edits := []string{}
	for _, args := range f.ran("edit") {
		edits = append(edits, args[1]+" "+args[3])
	}

	return edits
}

// notes returns the notes of an aven task.
func (f *fixture) notes(ref string) []string {
	f.t.Helper()

	t := f.db().Tasks[ref]
	if t == nil {
		return nil
	}

	return t.Notes
}

// Commands

// output is what a command wrote.
type output struct {
	stdout string
	stderr string
	status int
}

// command returns a command of the program.
func (f *fixture) command(args ...string) *exec.Cmd {
	f.t.Helper()

	env := map[string]string{
		commandEnv:      "1",
		avenDBEnv:       filepath.Join(f.tmp, "aven.json"),
		runs.SessionID:  f.session,
		runs.Dir:        filepath.Join(f.tmp, "runs"),
		skill.ConfigDir: f.config,
		reposDir:        filepath.Join(f.tmp, "repos"),
		"HOME":          f.home,

		// The directory holds no file until [landingFixture.useMemory] fills
		// it, so the memory of the host does not make a landing wait.
		memoryRootEnv: filepath.Join(f.tmp, "root"),
		memoryPollEnv: "20ms",

		"PATH": filepath.Join(f.tmp, "bin") + string(os.PathListSeparator) + systemPath,

		// A step of a landing can run the test binary.
		"TEST_BINARY": testBinary,
	}
	maps.Copy(env, f.env)

	cmd := exec.CommandContext(f.t.Context(), testBinary, args...)
	cmd.Dir = f.repo
	cmd.Env = gitEnv()

	for name, value := range env {
		if value != "" {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}

	return cmd
}

// exec runs a command of the program.
func (f *fixture) exec(args ...string) output {
	f.t.Helper()

	return f.finish(f.command(args...))
}

// finish runs a command and returns what it wrote.
func (f *fixture) finish(cmd *exec.Cmd) output {
	f.t.Helper()

	var stdout, stderr bytes.Buffer

	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()

	var exit *exec.ExitError

	if !errors.As(err, &exit) {
		require.NoError(f.t, err)
	}

	for _, named := range commandName.FindAllStringSubmatch(stdout.String()+stderr.String(), -1) {
		assert.Contains(f.t, newProgram().Names(), named[1])
	}

	return output{stdout: stdout.String(), stderr: stderr.String(), status: cmd.ProcessState.ExitCode()}
}

// call runs a command that must pass.
func (f *fixture) call(args ...string) output {
	f.t.Helper()

	out := f.exec(args...)
	require.Zero(f.t, out.status, "%v: %s%s", args, out.stdout, out.stderr)

	return out
}

// cmd runs a command that must pass, and it returns its stdout.
func (f *fixture) cmd(args ...string) string {
	f.t.Helper()

	return f.call(args...).stdout
}

// refused runs a command that must fail with an error, and it returns the
// error.
func (f *fixture) refused(args ...string) string {
	f.t.Helper()

	out := f.exec(args...)
	require.Equal(f.t, 1, out.status, "%v: %s%s", args, out.stdout, out.stderr)
	require.True(f.t, strings.HasPrefix(out.stderr, "aven-ultra: "), out.stderr)

	return out.stderr
}

// in returns the fixture with another session for its commands. Both
// fixtures share every file.
func (f *fixture) in(session string) *fixture {
	other := *f
	other.session = session

	return &other
}

// init starts a run in f.run.
func (f *fixture) init(flags ...string) string {
	f.t.Helper()

	return f.cmd(append([]string{"init", "--run", f.run}, flags...)...)
}

// triage adds one task per row to the run. It fills the title and the files
// of a row that lacks them.
func (f *fixture) triage(rows ...map[string]any) {
	f.t.Helper()
	f.call("triage", f.rows(rows...))
}

// rows writes a list of triage rows and returns its path.
func (f *fixture) rows(rows ...map[string]any) string {
	f.t.Helper()

	list := []map[string]any{}

	for _, row := range rows {
		full := map[string]any{"title": "t", "files": []string{}}
		maps.Copy(full, row)

		list = append(list, full)
	}

	return f.encode(list, f.tmp, "rows.json")
}

// addOther adds the task otherRef to the run, with the fields of a row.
func (f *fixture) addOther(fields map[string]any) {
	f.t.Helper()

	other := row(otherRef)
	maps.Copy(other, fields)
	f.triage(map[string]any{"ref": ref, "files": []string{changedFile}}, other)
}

// row returns a triage row of a ref.
func row(ref string) map[string]any {
	return map[string]any{"ref": ref}
}

// set sets the state of a task, with a note where the state requires one.
func (f *fixture) set(ref, state string) string {
	f.t.Helper()

	args := []string{"set", ref, state}
	if slices.Contains(notingStates, state) {
		args = append(args, "--note", note)
	}

	return f.cmd(args...)
}

// running starts a run with one running task. The flags go to init.
func (f *fixture) running(flags ...string) launched {
	f.t.Helper()
	f.init(flags...)
	f.triage(row(ref))

	found := f.launches(f.cmd("next"))
	require.Len(f.t, found, 1)

	return found[0]
}

// status returns what the status command prints after a key and a colon,
// one text per line.
func (f *fixture) status(key string) []string {
	f.t.Helper()

	return prefixed(f.cmd("status"), key+": ")
}

// prefixed returns the rest of each line that starts with a prefix.
func prefixed(text, prefix string) []string {
	found := []string{}

	for line := range strings.Lines(text) {
		if rest, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), prefix); ok {
			found = append(found, rest)
		}
	}

	return found
}

// action returns the only ACTION line of an output.
func (f *fixture) action(out string) string {
	f.t.Helper()

	found := prefixed(out, "ACTION ")
	require.Len(f.t, found, 1, out)

	return found[0]
}

// State

func (f *fixture) state() *state {
	f.t.Helper()

	st, err := loadState(f.run)
	require.NoError(f.t, err)

	return st
}

// task returns a task of the run.
func (f *fixture) task(ref string) *task {
	f.t.Helper()
	require.Contains(f.t, f.state().Tasks, ref)

	return f.state().Tasks[ref]
}

// edit changes the state of the run by hand.
func (f *fixture) edit(change func(st *state)) {
	f.t.Helper()

	st := f.state()
	change(st)
	require.NoError(f.t, st.save(f.run))
}

// dropKeys removes keys from the state file of the run, such as "session"
// or "config.target". A run can continue from the file of an earlier
// version of the program, which lacks them.
func (f *fixture) dropKeys(keys ...string) {
	f.t.Helper()

	var st map[string]any

	f.decode(&st, f.run, stateFile)

	for _, key := range keys {
		at := st
		parts := strings.Split(key, ".")

		for _, part := range parts[:len(parts)-1] {
			next, ok := at[part].(map[string]any)
			require.True(f.t, ok, key)

			at = next
		}

		delete(at, parts[len(parts)-1])
	}

	f.encode(st, f.run, stateFile)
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

// Launches

// launched is a launch that a command printed.
type launched struct {
	launchInput

	agent launch.AgentInput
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

// held returns the launch of an agent, whose input lies in the directory of
// the task.
func (f *fixture) held(agent launch.AgentInput) launched {
	f.t.Helper()

	var record struct {
		Input launchInput `json:"input"`
	}

	f.decode(&record, filepath.Dir(resultFile(f.t, agent)), "../launch.json")

	return launched{launchInput: record.Input, agent: agent}
}

// launches returns the launch of each agent of a list that the next command
// printed, or that a landing with --next printed after its RESULT line.
func (f *fixture) launches(out string) []launched {
	f.t.Helper()

	agents := f.agents(out)

	found := make([]launched, 0, len(agents))
	for _, agent := range agents {
		found = append(found, f.held(agent))
	}

	return found
}

// agents returns each agent of a printed list.
func (f *fixture) agents(out string) []launch.AgentInput {
	f.t.Helper()

	var agents []launch.AgentInput

	require.NoError(f.t, json.Unmarshal([]byte(out), &agents), out)

	return agents
}

// one returns the launch of the agent that the args or the step command
// printed.
func (f *fixture) one(out string) launched {
	f.t.Helper()

	var agent launch.AgentInput

	require.NoError(f.t, json.Unmarshal([]byte(object(out)), &agent), out)

	return f.held(agent)
}

// object returns the JSON object that a command printed above its ACTION
// line.
func object(out string) string {
	text, _, _ := strings.Cut(out, "\nACTION ")

	return text
}

// next runs the next command and returns the refs of the tasks that it
// started.
func (f *fixture) next(flags ...string) []string {
	f.t.Helper()

	return f.refsOf(f.cmd(append([]string{"next"}, flags...)...))
}

// refsOf returns the refs of the tasks of a list of agents.
func (f *fixture) refsOf(list string) []string {
	f.t.Helper()

	refs := []string{}

	for _, agent := range f.agents(list) {
		refs = append(refs, f.held(agent).Task.Ref)
	}

	return refs
}

// transcript writes the transcript of an agent and returns its path.
// failure is the API error that ended the agent, or an empty text for an
// agent that finished.
func (f *fixture) transcript(agent launch.AgentInput, failure string) string {
	f.t.Helper()

	rows := []any{
		map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": agent.Prompt}},
		map[string]any{"type": "assistant", "message": map[string]any{"model": modelID, "content": []any{
			map[string]any{"type": "text", "text": "done"},
		}}},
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

// ended ends an agent with a result, with an API error, or with nothing,
// and it returns what the step command printed.
func (f *fixture) ended(agent launch.AgentInput, value any, failure string) string {
	f.t.Helper()

	if value != nil {
		f.encode(value, resultFile(f.t, agent))
	}

	return f.cmd("step", f.held(agent).Task.Ref, f.transcript(agent, failure))
}
