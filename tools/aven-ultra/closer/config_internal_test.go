package closer

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/launch"
)

const (
	// toolGlob is the shared glob of the run of [fixture.flaggedRun], and
	// toolFile is a file that it covers.
	toolGlob = "*/tools/mcp/*"
	toolFile = "tools/mcp/render.go"
)

// flaggedRun starts a run that sets each config value that a flag can
// change.
func (f *fixture) flaggedRun() {
	f.t.Helper()
	f.labels("wontfix")
	f.init(
		"--limit", "8", "--model", "reviewer=opus", "--check", "sh check.sh", "--health", "docker version",
		"--step-timeout", "90", "--shared", toolGlob, "--skip-label", "wontfix",
	)
}

// changeConfig runs the config command and returns the new config. The
// command must print that config and leave the tasks alone.
func (f *fixture) changeConfig(flags ...string) config {
	f.t.Helper()

	var printed config

	tasks := f.state().Tasks
	out := f.cmd(append([]string{"config"}, flags...)...)
	require.NoError(f.t, json.Unmarshal([]byte(out), &printed), out)

	after := f.state()
	assert.Equal(f.t, after.Config, printed)
	assert.Equal(f.t, tasks, after.Tasks)

	return after.Config
}

// assertConfigRefuses checks that the config command refuses the flags and
// changes nothing.
func (f *fixture) assertConfigRefuses(want string, flags ...string) {
	f.t.Helper()

	before := f.read(f.run, stateFile)
	assert.Contains(f.t, f.refused(append([]string{"config", "--limit", "10"}, flags...)...), want)
	assert.Equal(f.t, before, f.read(f.run, stateFile))
}

func TestConfigChangesNamedValues(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		want  func(cfg *config)
		flags []string
	}{
		"no flag":  {want: func(*config) {}},
		"--limit":  {flags: []string{"--limit", "10"}, want: func(cfg *config) { cfg.Limit = 10 }},
		"--rounds": {flags: []string{"--rounds", "4"}, want: func(cfg *config) { cfg.Rounds = 4 }},
		"--check":  {flags: []string{"--check", "sh other.sh"}, want: func(cfg *config) { cfg.Check = "sh other.sh" }},
		"an empty --check": {
			flags: []string{"--check", ""}, want: func(cfg *config) { cfg.Check = "" },
		},
		"--health": {flags: []string{"--health", "true"}, want: func(cfg *config) { cfg.Health = "true" }},
		"an empty --health": {
			flags: []string{"--health", ""}, want: func(cfg *config) { cfg.Health = "" },
		},
		"--step-timeout": {
			flags: []string{"--step-timeout", "120.5"}, want: func(cfg *config) { cfg.StepTimeout = 120.5 },
		},
		"--disk-floor-gb": {
			flags: []string{"--disk-floor-gb", "12.5"}, want: func(cfg *config) { cfg.DiskFloorGB = 12.5 },
		},
		"--model adds a role": {
			flags: []string{"--model", "implementer=fable"},
			want:  func(cfg *config) { cfg.Models["implementer"] = "fable" },
		},
		"--model changes a role": {
			flags: []string{"--model", "reviewer=fable"},
			want:  func(cfg *config) { cfg.Models["reviewer"] = "fable" },
		},
		"an empty --model removes a role": {
			flags: []string{"--model", "reviewer="},
			want:  func(cfg *config) { cfg.Models = map[string]string{} },
		},
		"an empty --model of a role without a model": {
			flags: []string{"--model", "fixer="}, want: func(*config) {},
		},
		"the last --model of a role": {
			flags: []string{"--model", "fixer=", "--model", "fixer=fable"},
			want:  func(cfg *config) { cfg.Models["fixer"] = "fable" },
		},
		"--shared adds a glob": {
			flags: []string{"--shared", "*/main.go"},
			want:  func(cfg *config) { cfg.Shared = append(cfg.Shared, "*/main.go") },
		},
		"--shared keeps one copy of a glob": {
			flags: []string{"--shared", toolGlob}, want: func(*config) {},
		},
		"--unshared removes a default glob": {
			flags: []string{"--unshared", "*/tests/*"},
			want: func(cfg *config) {
				cfg.Shared = slices.DeleteFunc(cfg.Shared, func(glob string) bool { return glob == "*/tests/*" })
			},
		},
		"several flags": {
			flags: []string{"--limit", "10", "--shared", "*/main.go", "--unshared", toolGlob},
			want: func(cfg *config) {
				cfg.Limit, cfg.Shared = 10, append(slices.Clone(defaultShared), "*/main.go")
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.flaggedRun()
			f.setTasks(map[string]string{ref: statePending})

			want := f.state().Config
			tc.want(&want)
			assert.Equal(t, want, f.changeConfig(tc.flags...))
		})
	}
}

func TestInitAndConfigRefuseBadFlags(t *testing.T) {
	t.Parallel()

	const (
		seconds = "greater than 0"
		model   = "not ROLE=MODEL with a role out of implementer, sync, reviewer, fixer, narrow, default,"
		absent  = "absent does not exist"
		percent = "between 0 and 100"
		floor   = "give PATH=N"
	)

	tests := map[string]struct {
		flag string
		want string
	}{
		"a step timeout of 0":            {flag: "--step-timeout=0", want: seconds},
		"a negative step timeout":        {flag: "--step-timeout=-1", want: seconds},
		"an infinite step timeout":       {flag: "--step-timeout=inf", want: seconds},
		"a step timeout without a value": {flag: "--step-timeout=nan", want: seconds},
		"no model":                       {flag: "--model=reviewer", want: model},
		"no role":                        {flag: "--model==opus", want: model},
		"an unknown role":                {flag: "--model=review=opus", want: model},
		"a role in capitals":             {flag: "--model=Reviewer=opus", want: model},
		"a model of two words":           {flag: "--model=reviewer=claude opus", want: model},
		"a model ID":                     {flag: "--model=reviewer=claude-opus-5-5", want: model},
		"an absent disk path":            {flag: "--disk-path=absent", want: absent},
		"a floor of an absent path":      {flag: "--disk-floor-percent=absent=25", want: absent},
		"a floor without a path":         {flag: "--disk-floor-percent=25", want: floor},
		"a floor with an empty path":     {flag: "--disk-floor-percent==25", want: floor},
		"more than 100 percent":          {flag: "--disk-floor-percent=.=100.5", want: percent},
		"less than 0 percent":            {flag: "--disk-floor-percent=.=-1", want: percent},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			assert.Contains(t, f.refused("init", "--run", f.run, tc.flag), tc.want)
			assert.False(t, has(f.run))

			f.init()
			f.assertConfigRefuses(tc.want, tc.flag)
		})
	}
}

func TestConfigRefusesToRemoveAbsentValue(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.init()
	f.assertConfigRefuses("no shared glob */absent/*", "--unshared", "*/absent/*")
	f.assertConfigRefuses("no disk path "+filepath.Join(f.repo, "absent"), "--no-disk-path", "absent")
}

func TestNextFollowsSharedGlobs(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		flags []string
		want  []string
	}{
		"the run keeps the glob":  {want: []string{otherRef, ref}},
		"config removes the glob": {flags: []string{"--unshared", toolGlob}, want: []string{otherRef}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.flaggedRun()
			f.triage(
				map[string]any{"ref": ref, "files": []string{toolFile}},
				map[string]any{"ref": otherRef, "files": []string{toolFile}},
			)
			f.changeConfig(tc.flags...)
			assert.Equal(t, tc.want, f.next())
		})
	}
}

func TestModelFlagsNameModelOfEachRole(t *testing.T) {
	t.Parallel()

	// every returns the models of a run whose default covers every role
	// that the changes leave out.
	every := func(model string, changes ...string) map[string]string {
		found := map[string]string{}
		for _, role := range roles {
			found[role] = model
		}

		for change := range slices.Chunk(changes, 2) {
			found[change[0]] = change[1]
		}

		return found
	}

	both := []string{"implementer=fable", "default=opus"}

	tests := map[string]struct {
		want   map[string]string
		init   []string
		config []string
	}{
		"no flag": {want: map[string]string{}},
		"one role": {
			init: []string{"implementer=fable"},
			want: map[string]string{"implementer": "fable"},
		},
		"the default":            {init: []string{"default=opus"}, want: every("opus")},
		"a role and the default": {init: both, want: every("opus", "implementer", "fable")},
		"the default comes first": {
			init: []string{"default=opus", "narrow=fable"}, want: every("opus", "narrow", "fable"),
		},
		"an empty model":        {init: []string{"reviewer="}, want: map[string]string{}},
		"spaces around a model": {init: []string{"reviewer= opus "}, want: map[string]string{"reviewer": "opus"}},
		"config adds a role": {
			init: both, config: []string{"fixer=fable"}, want: every("opus", "implementer", "fable", "fixer", "fable"),
		},
		"a role without its model takes the default": {
			init: both, config: []string{"implementer="}, want: every("opus"),
		},
		"a new default leaves the other models": {
			init: both, config: []string{"default=haiku"}, want: every("haiku", "implementer", "fable"),
		},
		"config removes the default": {
			init: both, config: []string{"default="}, want: map[string]string{"implementer": "fable"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			flags := func(models []string) []string {
				found := []string{}
				for _, model := range models {
					found = append(found, "--model", model)
				}

				return found
			}

			f := newFixture(t)
			f.init(flags(tc.init)...)

			if tc.config != nil {
				f.changeConfig(flags(tc.config)...)
			}

			assert.Equal(t, tc.want, launch.RoleModels(f.state().Config.Models, roles))
		})
	}
}

func TestAgentsRunOnModelOfTheirRole(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	agent := f.running("--model", "implementer=opus", "--model", "fixer=opus").agent
	assert.Equal(t, "opus", agent.Model)

	agent = f.one(f.ended(agent, nil, "")).agent
	assert.Equal(t, "impl "+ref+" retry", agent.Description)
	assert.Equal(t, "opus", agent.Model)

	agent = f.one(f.ended(agent, implementation{
		Status: statusImplemented, Summary: "s", Notes: "n", Defects: []newTask{},
	}, "")).agent
	assert.Empty(t, agent.Model)

	// A new model applies to the next agent of a running launch.
	f.changeConfig("--model", "fixer=fable")

	agent = f.one(f.ended(agent, review{Verdict: "changes", ImprovesBase: true, Findings: []finding{{
		Severity: "major", Location: "a.go:1", Problem: "p", Evidence: "e", Fix: "f",
	}}}, "")).agent
	assert.Equal(t, "fix "+ref+" r1", agent.Description)
	assert.Equal(t, "fable", agent.Model)

	// A relaunch of a task with a commit starts at a reviewer.
	f.commit(ref)
	f.changeConfig("--model", "default=haiku")
	assert.Equal(t, "haiku", f.one(f.cmd("args", ref)).agent.Model)
}

func TestHelpExplainsValues(t *testing.T) {
	t.Parallel()

	const (
		glob = "/README.md matches the README.md at the root of the repository"
		role = "ROLE is one of implementer, sync, reviewer, fixer, narrow, or default"
	)

	tests := map[string][]string{
		"init":   {"--model ROLE=MODEL", role, "follow the session model", glob},
		"config": {"--model ROLE=MODEL", role, "follow the session model", glob},
		"untriaged": {
			"untriaged [FILTER...]", "Each FILTER is an argument of aven list", "The queue filters of the run let each",
			"refuses a --status, --priority, --label, or --epic FILTER",
		},
	}
	for command, want := range tests {
		t.Run(command, func(t *testing.T) {
			t.Parallel()

			// The help also works outside a repository.
			f := newFixture(t)
			cmd := f.command(command, "--help")
			cmd.Dir = f.tmp

			out := f.finish(cmd)
			require.Zero(t, out.status, out.stderr)

			for _, text := range want {
				assert.Contains(t, strings.Join(strings.Fields(out.stdout), " "), text)
			}
		})
	}
}
