package closer

import (
	"embed"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/launch"
)

var (
	// pythonRun holds the files of a run that the Python program of the skill
	// started, before the port to Go. @tmp@ stands for the directory of the
	// test, and @work:NAME@ for the directory of the work clone of a
	// repository. In that run:
	//
	//   - APP-0001 changes two repositories. A usage limit stopped its first
	//     reviewer, and the orchestrator filed a defect that its implementer
	//     found.
	//   - APP-0002 failed one landing. The next landing proposed it, and the
	//     orchestrator recorded its pull request.
	//   - APP-0003 waits for APP-0001, and APP-0006 comes last.
	//   - APP-0004 is noted, and APP-0005 is closed.
	//   - APP-0009 came from the run that this run replaced.
	//
	//go:embed testdata/python-run.json
	pythonRun string

	// pythonLaunches holds the assignments that the Python program wrote.
	// launches.json holds the input and the results of each launch, and
	// assignments holds the assignment of each of its agents in their order.
	// The directory of the task was "task". The golden files name the
	// commands of this program in place of the scripts, and they follow each
	// change of a template since the port.
	//
	//go:embed testdata/launches.json testdata/assignments
	pythonLaunches embed.FS

	// workDir matches the placeholder of a work directory in [pythonRun].
	workDir = regexp.MustCompile(`@work:(\w+)@`)
)

// adoptPythonRun puts the files of [pythonRun] into the run directory of
// the fixture. It first starts the same tasks, so that their branches and
// their worktrees exist. It returns the state file.
func (f *fixture) adoptPythonRun() string {
	f.t.Helper()
	f.otherRepo()
	f.init("--target", "pr", "--repo", otherName+"=main")
	f.triage(
		map[string]any{"ref": "APP-0001", "repos": map[string]any{otherName: []string{}}},
		row("APP-0002"), row("APP-0009"),
	)
	require.Len(f.t, f.next(), 3)
	f.commit("APP-0001")

	text := strings.ReplaceAll(pythonRun, "@tmp@/first", f.run)
	text = strings.ReplaceAll(text, "@tmp@", f.tmp)
	text = workDir.ReplaceAllStringFunc(text, func(match string) string {
		return f.workOf(workDir.FindStringSubmatch(match)[1])
	})

	var files map[string]json.RawMessage

	require.NoError(f.t, json.Unmarshal([]byte(text), &files))
	f.write(string(files["launch.json"]), f.taskDir("APP-0001"), "launch.json")
	f.write(string(files[stateFile]), f.run, stateFile)

	return string(files[stateFile])
}

func TestStateKeepsEachFieldOfPythonRun(t *testing.T) {
	t.Parallel()

	f := newGitFixture(t)

	var want map[string]any

	require.NoError(t, json.Unmarshal([]byte(f.adoptPythonRun()), &want))

	// The program has no shared globs, so it drops those of the run.
	cfg, ok := want["config"].(map[string]any)
	require.True(t, ok)
	require.Contains(t, cfg, "shared")
	delete(cfg, "shared")

	f.edit(func(*state) {})

	// The Python program did not have a memory floor, so the edit adds the
	// default.
	f.dropKeys("config.memoryFloorPercent")

	got := map[string]any{}
	f.decode(&got, f.run, stateFile)
	assert.Equal(t, want, got)
}

func TestSessionContinuesPythonRun(t *testing.T) {
	t.Parallel()

	f := newGitFixture(t)
	f.adoptPythonRun()

	f.session = "python-2"

	assert.Equal(t, []string{limitText + " model=" + modelID}, f.status("usage limit"))
	assert.Equal(t, []string{"continue this run"}, f.status("setup"))

	// The launch continues at the agent that the limit stopped.
	started := f.launches(f.cmd("next", "--usage-reset"))
	require.NotEmpty(t, started)
	assert.Equal(t, "review APP-0001 r1", started[0].agent.Description)
	assert.Equal(t, "opus", started[0].agent.Model)
	assert.Contains(t, started[0].agent.Prompt, "/agents/1-2.md")

	// The key of the entry is the one that the Python program recorded, so
	// the command does not file the defect a second time.
	result := f.encode(map[string]any{"ref": "APP-0001", "defects": []any{map[string]string{
		"title": "Defect <b> & \"c\" \u2026", "type": "fix", "description": "first\n\n## Observed\n\u00e9\n",
	}}, "followups": []any{}}, f.tmp, "result.json")
	f.call("file", "APP-0001", result, "D1")
	assert.Empty(t, f.ran("add"))
}

func TestInitMovesUnfinishedTasksOfPythonRun(t *testing.T) {
	t.Parallel()

	f := newGitFixture(t)
	f.adoptPythonRun()

	before := f.state()
	first := f.run
	moved := []string{"APP-0001", "APP-0002", "APP-0003", "APP-0004", "APP-0006", "APP-0009"}

	later := *f.in("go")
	later.run = filepath.Join(f.tmp, "second")

	out := later.init("--target", "pr", "--repo", otherName+"=main")
	assert.Contains(t, out, "replaced the run at "+first+"\n")
	assert.Contains(t, out, "moved 5 unfinished tasks of that run to the new run:\n"+
		"APP-0001 (inflight) APP-0002 (proposed) APP-0003 (pending) APP-0006 (pending) APP-0009 (inflight)\n"+
		"moved 1 noted task of that run to the new run:\nAPP-0004\n")

	// A new run relaunches each task, so no agent waits for the limit.
	before.Tasks["APP-0001"].Stopped = false

	after := later.state()
	assert.Equal(t, moved, slices.Sorted(maps.Keys(after.Tasks)))

	for _, ref := range moved {
		assert.Equal(t, before.Tasks[ref], after.Tasks[ref])
	}

	assert.Equal(t, before.UsageLimit, after.UsageLimit)
	assert.Equal(t, []string{first, filepath.Join(f.tmp, "zero")}, after.Replaces)
	assert.Equal(t, map[string]string{"APP-0005": stateClosed}, f.states())

	// The new run continues the work of a started task as its own.
	later.cmd("next", "--usage-reset")

	relaunched := later.one(later.cmd("args", "APP-0001")).Task
	assert.Equal(t, f.worktree("APP-0001"), relaunched.Worktree)
	assert.Equal(t, later.taskDir("APP-0001"), relaunched.Dir)
	require.Len(t, relaunched.Repos, 1)
	assert.Equal(t, 1, relaunched.Resume.Round)
}

func TestAssignmentsOfPythonLaunches(t *testing.T) {
	t.Parallel()

	data, err := pythonLaunches.ReadFile("testdata/launches.json")
	require.NoError(t, err)

	var given []struct {
		Name    string            `json:"name"`
		Results []json.RawMessage `json:"results"`
		Input   launchInput       `json:"input"`
	}

	require.NoError(t, json.Unmarshal(data, &given))

	for _, tc := range given {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			require.NoError(t, launch.Begin(dir, tc.Input))

			// Each agent of the launch ends with the next result, and the
			// last agent does not end.
			for n := range len(tc.Results) + 1 {
				held, err := launch.Open(dir, closeTask)
				require.NoError(t, err)

				_, err = held.Agent(nil)
				require.NoError(t, err)

				agent := filepath.Join(dir, "agents", fmt.Sprintf("1-%d", n+1))

				got, err := os.ReadFile(agent + ".md")
				require.NoError(t, err)

				want, err := pythonLaunches.ReadFile(fmt.Sprintf("testdata/assignments/%s-%d.golden", tc.Name, n+1))
				require.NoError(t, err)
				assert.Equal(t, string(want), strings.ReplaceAll(string(got), dir+"/", "task/"))

				if n < len(tc.Results) {
					require.NoError(t, os.WriteFile(agent+".json", tc.Results[n], 0o644))

					ended, err := held.Finish()
					require.NoError(t, err)
					require.True(t, ended)
				}
			}
		})
	}
}
