package skill_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/review"
)

// These tests check that the text of the aven-ultrareview skill agrees with
// the commands of the program. testdata holds a link to the skill, because
// go test tracks only the files inside the module.
//
// The commit hook exports each file with a new modification time, so go
// test repeats every package whose tests open a file. This package keeps
// these tests apart from the slower tests of the commands.

const (
	installed = "testdata/aven-ultrareview"
	sources   = "../review"

	// maxSkill is the most bytes of SKILL.md. Claude Code keeps the first
	// 5,000 tokens of a skill through a compaction. A token of this prose
	// takes more than 3.2 bytes, so a SKILL.md of this size survives whole.
	maxSkill = 16_000
)

// read returns the text of a file of the skill. It skips the test when the
// skill does not exist, because the Nix build holds only the module.
func read(t *testing.T, name string) string {
	t.Helper()

	_, err := os.Stat(installed)
	if errors.Is(err, fs.ErrNotExist) {
		t.Skip("the skill does not exist beside the module")
	}

	data, err := os.ReadFile(filepath.Join(installed, name))
	require.NoError(t, err)

	return string(data)
}

// prose returns the text of a reference file on one line.
func prose(t *testing.T, name string) string {
	t.Helper()

	return strings.Join(strings.Fields(read(t, filepath.Join("references", name))), " ")
}

// references returns the name of each reference file.
func references(t *testing.T) []string {
	t.Helper()
	read(t, "SKILL.md")

	entries, err := os.ReadDir(filepath.Join(installed, "references"))
	require.NoError(t, err)

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}

	return names
}

// help returns what a command prints with --help.
func help(t *testing.T, args ...string) string {
	t.Helper()

	var stdout, stderr strings.Builder

	require.NoError(t, review.Run(append(args, "--help"), &stdout, &stderr))

	return stdout.String()
}

// commands returns the name of each command.
func commands(t *testing.T) []string {
	t.Helper()

	names := matches(`(?m)^  ([a-z]+) `, help(t))
	require.NotEmpty(t, names)

	return names
}

// matches returns the first group of each match.
func matches(pattern, text string) []string {
	var found []string

	for _, match := range regexp.MustCompile(pattern).FindAllStringSubmatch(text, -1) {
		found = append(found, match[1])
	}

	return found
}

func TestSkillSurvivesCompaction(t *testing.T) {
	t.Parallel()

	assert.LessOrEqual(t, len(read(t, "SKILL.md")), maxSkill)
}

func TestSkillListsReferenceFiles(t *testing.T) {
	t.Parallel()

	files := references(t)
	assert.ElementsMatch(t, files, matches("(?m)^\\| `([a-z-]+\\.md)` \\|", read(t, "SKILL.md")))

	var code strings.Builder

	paths, err := filepath.Glob(filepath.Join(sources, "*.go"))
	require.NoError(t, err)

	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}

		data, err := os.ReadFile(path)
		require.NoError(t, err)
		code.Write(data)
	}

	named := matches(`\.Reference\("([^"]+)"\)`, code.String())
	assert.NotEmpty(t, named)
	assert.Subset(t, files, named)

	// printAction names the pause of the run, so a line that another
	// function prints tells the caller to go on during a pause.
	assert.Len(t, matches(`("ACTION)`, code.String()), 1)
}

func TestSkillAndProgramNameSameCommands(t *testing.T) {
	t.Parallel()

	known := commands(t)
	main := read(t, "SKILL.md")

	for _, command := range known {
		assert.Regexp(t, "`(aven-ultra review )?"+command+"\\b", main)
	}

	for _, name := range references(t) {
		main += read(t, filepath.Join("references", name))
	}

	named := matches(`aven-ultra\s+review\s+([a-z]+)`, main)
	assert.NotEmpty(t, named)
	assert.Subset(t, known, named)
}

func TestSkillNamesAgentTypeAndNoWorkflow(t *testing.T) {
	t.Parallel()

	// The agents run through the Agent tool. The Workflow tool relays the
	// messages of the user to its agents, so its rules must not return with
	// an edit.
	main := read(t, "SKILL.md")
	assert.Contains(t, main, "`aven-worker`")
	assert.NotContains(t, main, "Workflow")

	for _, name := range references(t) {
		assert.NotContains(t, read(t, filepath.Join("references", name)), "Workflow", name)
	}

	prompts, err := filepath.Glob(filepath.Join(sources, "prompts", "*.tmpl"))
	require.NoError(t, err)
	assert.NotEmpty(t, prompts)

	for _, path := range prompts {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.NotContains(t, string(data), "Workflow", path)
	}
}

func TestSkillAndProgramCapLaunchAtSameRounds(t *testing.T) {
	t.Parallel()

	rounds := matches(`caps each launch at (\d+) review\s+rounds`, read(t, "SKILL.md"))
	require.Len(t, rounds, 1)
	assert.Contains(t, help(t, "init"), "Cap each launch at N review rounds. The default is "+rounds[0]+".")
}

func TestSkillTellsOrchestratorToTakeEachAction(t *testing.T) {
	t.Parallel()

	main := read(t, "SKILL.md")
	assert.Contains(t, main, "`ACTION`")
	assert.Contains(t, main, "disable-model-invocation: true")
}

func TestReferences(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		file string
		want []string
	}{
		"the openings of the notes": {
			file: "questions.md", want: []string{"Review decision:", "Orchestrator answer:", "AskUserQuestion"},
		},
		"the check of a usage limit": {
			file: "resume.md", want: []string{
				"## Usage limits", "run `aven-ultra review next --usage-reset`",
				"the model that the `usage limit` line names",
			},
		},
		"an expired login": {
			file: "resume.md", want: []string{
				"## Expired login", "Ask the user to run `/login`", "run `aven-ultra review next --signed-in`",
			},
		},
		"an interrupted run": {
			file: "resume.md", want: []string{"run `aven-ultra review step <ref>` for each inflight task"},
		},
		// Tasks filed before plain titles keep their Conventional Commits
		// titles and do not carry a type label. rules.md must exempt them, or
		// every review reports their titles, and the reviser retitles and
		// relabels them.
		"the old title form of existing tasks": {
			file: "setup.md", want: []string{
				"a task with a Conventional Commits title and no type label keeps its old form",
				"Reviewers do not report its title or its missing type label as a finding, and revisers do not retitle or" +
					" relabel it.",
			},
		},
		// The assignments send each agent to the database, which holds only
		// the calls up to the last run of claude-audit.
		"the load of the past calls": {
			file: "setup.md", want: []string{
				"Run `claude-audit` in a Bash call with `run_in_background: true`, and wait for its completion notification" +
					" before the first `aven-ultra review next`.",
			},
		},
		"the repeated flag": {
			file: "issues.md", want: []string{"one `--issue` flag per id"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			text := prose(t, tc.file)
			for _, want := range tc.want {
				assert.Contains(t, text, want)
			}
		})
	}
}
