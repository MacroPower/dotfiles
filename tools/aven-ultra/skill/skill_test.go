package skill_test

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/closer"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/launch"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/review"
)

// These tests check that the text of the two skills agrees with the commands
// of the program. testdata holds a link to configs/claude, because go test
// tracks only the files inside the module.
//
// The commit hook exports each file with a new modification time, so go
// test repeats every package whose tests open a file. This package keeps
// these tests apart from the slower tests of the commands.

const (
	config = "testdata/claude"
	skills = config + "/skills"

	// maxSkill is the most bytes of SKILL.md. Claude Code keeps the first
	// 5,000 tokens of a skill through a compaction. A token of this prose
	// takes more than 3.2 bytes, so a SKILL.md of this size survives whole.
	maxSkill = 16_000

	// maxHelp is the most bytes of the help of a command group.
	maxHelp = 2_000
)

// group is the command group of one skill.
type group struct {
	run func(args []string, stdout, stderr io.Writer) error

	// skill is the name of the skill, and program is the start of each of
	// its commands.
	skill   string
	program string

	// sources is the directory of the package that holds the commands.
	sources string
}

var (
	closing = &group{
		skill: "aven-ultraclose", program: "aven-ultra close", sources: "../closer", run: closer.Run,
	}
	reviewing = &group{
		skill: "aven-ultrareview", program: "aven-ultra review", sources: "../review", run: review.Run,
	}
)

// each runs a test for each command group.
func each(t *testing.T, check func(t *testing.T, g *group)) {
	t.Helper()

	for _, g := range []*group{closing, reviewing} {
		t.Run(g.skill, func(t *testing.T) {
			t.Parallel()
			check(t, g)
		})
	}
}

// readConfig returns the text of a file of configs/claude. It skips the test
// when the link of testdata is broken, because the Nix build holds only the
// module.
func readConfig(t *testing.T, name string) string {
	t.Helper()

	_, err := os.Stat(config)
	if errors.Is(err, fs.ErrNotExist) {
		t.Skip("the skills do not exist beside the module")
	}

	data, err := os.ReadFile(filepath.Join(config, name))
	require.NoError(t, err)

	return string(data)
}

// read returns the text of a file of the skill.
func (g *group) read(t *testing.T, name string) string {
	t.Helper()

	return readConfig(t, filepath.Join("skills", g.skill, name))
}

// reference returns the text of a reference file.
func (g *group) reference(t *testing.T, name string) string {
	t.Helper()

	return g.read(t, filepath.Join("references", name))
}

// references returns the name of each reference file.
func (g *group) references(t *testing.T) []string {
	t.Helper()
	g.read(t, "SKILL.md")

	return names(t, filepath.Join(skills, g.skill, "references"))
}

// texts returns the text of SKILL.md and of each reference file, by name.
func (g *group) texts(t *testing.T) map[string]string {
	t.Helper()

	texts := map[string]string{"SKILL.md": g.read(t, "SKILL.md")}
	for _, name := range g.references(t) {
		texts[name] = g.reference(t, name)
	}

	return texts
}

// source returns the text of each source file and of each template of the
// commands, by name. It leaves out the tests.
func (g *group) source(t *testing.T) map[string]string {
	t.Helper()

	return sourceOf(t, g.sources, ".", "prompts", "schemas")
}

// allSource returns the texts of [group.source] and of the launch package,
// which also holds text that an agent or the orchestrator reads.
func (g *group) allSource(t *testing.T) map[string]string {
	t.Helper()

	texts := g.source(t)
	for name, text := range sourceOf(t, "../launch", ".") {
		texts[filepath.Join("launch", name)] = text
	}

	return texts
}

// sourceOf returns the text of each source file and of each template in the
// given directories of a package, by name. It leaves out the tests.
func sourceOf(t *testing.T, root string, dirs ...string) map[string]string {
	t.Helper()

	texts := map[string]string{}

	for _, dir := range dirs {
		for _, name := range names(t, filepath.Join(root, dir)) {
			ext := filepath.Ext(name)
			if strings.HasSuffix(name, "_test.go") || (ext != ".go" && ext != ".tmpl") {
				continue
			}

			data, err := os.ReadFile(filepath.Join(root, dir, name))
			require.NoError(t, err)

			texts[filepath.Join(dir, name)] = string(data)
		}
	}

	require.NotEmpty(t, texts)

	return texts
}

// help returns what a command prints with --help.
func (g *group) help(t *testing.T, args ...string) string {
	t.Helper()

	var stdout, stderr strings.Builder

	require.NoError(t, g.run(append(args, "--help"), &stdout, &stderr))

	return stdout.String()
}

// commands returns the name of each command.
func (g *group) commands(t *testing.T) []string {
	t.Helper()

	found := matches(`(?m)^  ([a-z]+) `, g.help(t))
	require.NotEmpty(t, found)

	return found
}

// names returns the name of each file and of each directory in a directory.
func names(t *testing.T, dir string) []string {
	t.Helper()

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)

	found := make([]string, 0, len(entries))
	for _, entry := range entries {
		found = append(found, entry.Name())
	}

	return found
}

// matches returns the first group of each match.
func matches(pattern, text string) []string {
	var found []string

	for _, match := range regexp.MustCompile(pattern).FindAllStringSubmatch(text, -1) {
		found = append(found, match[1])
	}

	return found
}

// flat returns a text on one line.
func flat(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// between returns the part of a text between two marks.
func between(t *testing.T, text, start, end string) string {
	t.Helper()

	_, text, ok := strings.Cut(text, start)
	require.True(t, ok, start)

	text, _, ok = strings.Cut(text, end)
	require.True(t, ok, end)

	return text
}

// section returns the text of a section of SKILL.md.
func (g *group) section(t *testing.T, name string) string {
	t.Helper()

	return between(t, g.read(t, "SKILL.md"), "\n## "+name+"\n", "\n## ")
}

func TestSkillSurvivesCompaction(t *testing.T) {
	t.Parallel()

	each(t, func(t *testing.T, g *group) {
		t.Helper()
		assert.LessOrEqual(t, len(g.read(t, "SKILL.md")), maxSkill)
	})
}

func TestSkillListsReferenceFiles(t *testing.T) {
	t.Parallel()

	each(t, func(t *testing.T, g *group) {
		t.Helper()

		files := g.references(t)
		assert.ElementsMatch(t, files, matches("(?m)^\\| `([a-z-]+\\.md)` \\|", g.read(t, "SKILL.md")))

		var named, prefixes []string

		for _, text := range g.source(t) {
			named = append(named, matches(`\.[rR]eference\("([^"]+)"\)`, text)...)
			prefixes = append(prefixes, matches(`("ACTION)`, text)...)
		}

		assert.NotEmpty(t, named)
		assert.Subset(t, files, named)

		// One place builds each ACTION line. It adds what every action must
		// say, such as the pause of a review or a change of the skill.
		assert.Len(t, prefixes, 1)
	})
}

func TestSkillAndProgramNameSameCommands(t *testing.T) {
	t.Parallel()

	each(t, func(t *testing.T, g *group) {
		t.Helper()

		// SKILL.md sends the orchestrator to the help of the group, so the
		// help enters the context of the orchestrator.
		assert.LessOrEqual(t, len(g.help(t)), maxHelp)

		known := g.commands(t)
		texts := g.texts(t)

		for _, command := range known {
			assert.Regexp(t, "`("+g.program+" )?"+command+"\\b", texts["SKILL.md"])
		}

		for name, text := range texts {
			named := matches(strings.ReplaceAll(g.program, " ", `\s+`)+`\s+([a-z]+)`, text)
			if name == "SKILL.md" {
				assert.NotEmpty(t, named)
			}

			assert.Subset(t, known, named, name)
		}
	})
}

func TestSkillNamesAgentTypeAndNoWorkflow(t *testing.T) {
	t.Parallel()

	each(t, func(t *testing.T, g *group) {
		t.Helper()

		// The agents run through the Agent tool. The Workflow tool relays the
		// messages of the user to its agents, so its rules must not return
		// with an edit.
		texts := g.texts(t)
		assert.Contains(t, texts["SKILL.md"], "`"+launch.AgentType+"`")

		maps.Copy(texts, g.allSource(t))

		for name, text := range texts {
			assert.NotContains(t, text, "Workflow", name)
		}
	})
}

func TestAgentTypeHasDefinition(t *testing.T) {
	t.Parallel()

	head, _, ok := strings.Cut(readConfig(t, "agents/"+launch.AgentType+".md"), "\n---\n")
	require.True(t, ok)
	assert.Contains(t, head, "\nname: "+launch.AgentType+"\n")

	// Each agent can start agents of its own.
	assert.NotContains(t, head, "disallowedTools")
}

func TestReviewSkillAndProgramCapLaunchAtSameRounds(t *testing.T) {
	t.Parallel()

	rounds := matches(`caps each launch at (\d+) review\s+rounds`, reviewing.read(t, "SKILL.md"))
	require.Len(t, rounds, 1)
	assert.Contains(
		t, reviewing.help(t, "init"), "Cap each launch at N review rounds. The default is "+rounds[0]+".",
	)
}

func TestCloseSkillAndProgramGiveTaskSameRounds(t *testing.T) {
	t.Parallel()

	rounds := matches(`caps each task at (\d+) review\s+rounds`, closing.read(t, "SKILL.md"))
	require.Len(t, rounds, 1)
	assert.Contains(
		t, closing.help(t, "init"),
		"Give each task N review rounds before its final cycle. The default is "+rounds[0]+".",
	)
}

func TestSkillTellsOrchestratorToTakeEachAction(t *testing.T) {
	t.Parallel()

	each(t, func(t *testing.T, g *group) {
		t.Helper()

		main := g.read(t, "SKILL.md")
		assert.Contains(t, main, "`ACTION`")
		assert.Contains(t, main, "disable-model-invocation: true")
	})

	// The program prints the action of each result, and SKILL.md does not
	// hold a table of those actions.
	assert.Contains(t, flat(closing.section(t, "Landing")), "Take the action that the `ACTION` line gives.")
	assert.Contains(t, flat(closing.section(t, "Loop")), "Then take the action that its `ACTION` line gives.")
}

func TestCloseSkillListsEachCommandThatPrintsAction(t *testing.T) {
	t.Parallel()

	// The list tells the orchestrator which output holds its next step.
	tools := flat(closing.section(t, "Tools"))
	listed := matches("`([a-z]+)`", "`status`"+between(t, tools, "The commands `status`", " prints one when"))
	assert.ElementsMatch(t, printers(t), listed)
}

// noImports leaves every import of a package without its types.
type noImports struct{}

// Import implements [types.Importer].
func (noImports) Import(string) (*types.Package, error) {
	return nil, errors.New("the check does not load imports")
}

// printers returns each close command whose function calls a function that
// prints an ACTION line, on any path.
func printers(t *testing.T) []string {
	t.Helper()

	var files []*ast.File

	fset := token.NewFileSet()

	for name, text := range closing.source(t) {
		if filepath.Ext(name) == ".go" {
			file, err := parser.ParseFile(fset, name, text, 0)
			require.NoError(t, err)

			files = append(files, file)
		}
	}

	// The names of the package itself resolve without its imports, and the
	// check reports an error for each import.
	info := &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}
	checker := types.Config{Importer: noImports{}, Error: func(error) {}}
	_, _ = checker.Check("closer", fset, files, info) //nolint:errcheck // see the comment above

	// used returns each function of the package that a part of a file names.
	used := func(part ast.Node) []*types.Func {
		var found []*types.Func

		ast.Inspect(part, func(node ast.Node) bool {
			if name, ok := node.(*ast.Ident); ok {
				if fn, ok := info.Uses[name].(*types.Func); ok {
					found = append(found, fn)
				}
			}

			return true
		})

		return found
	}

	calls := map[*types.Func][]*types.Func{}
	commands := map[string][]*types.Func{}

	for _, file := range files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}

			if self, ok := info.Defs[fn.Name].(*types.Func); ok {
				calls[self] = used(fn)
			}

			if fn.Name.Name == "table" {
				maps.Copy(commands, entries(fn, used))
			}
		}
	}

	require.ElementsMatch(t, closing.commands(t), slices.Collect(maps.Keys(commands)))

	found := []string{}

	for command, queue := range commands {
		seen := map[*types.Func]bool{}

		for len(queue) > 0 {
			fn := queue[0]
			queue = queue[1:]

			if !seen[fn] {
				seen[fn] = true
				queue = append(queue, calls[fn]...)
			}
		}

		if slices.ContainsFunc(slices.Collect(maps.Keys(seen)), func(fn *types.Func) bool {
			return fn.Name() == "printAction" || fn.Name() == "warnAction"
		}) {
			found = append(found, command)
		}
	}

	return found
}

// entries returns the functions that each entry of the table of the commands
// names, by the name of the command.
func entries(table *ast.FuncDecl, used func(part ast.Node) []*types.Func) map[string][]*types.Func {
	found := map[string][]*types.Func{}

	ast.Inspect(table, func(node ast.Node) bool {
		entry, ok := node.(*ast.CompositeLit)
		if !ok {
			return true
		}

		for _, field := range entry.Elts {
			pair, ok := field.(*ast.KeyValueExpr)
			if !ok {
				continue
			}

			key, isKey := pair.Key.(*ast.Ident)
			value, isValue := pair.Value.(*ast.BasicLit)

			if isKey && isValue && key.Name == "Name" {
				found[strings.Trim(value.Value, `"`)] = used(entry)
			}
		}

		return true
	})

	return found
}

func TestCloseSkillRunsNextAfterEachSetThatFreesWork(t *testing.T) {
	t.Parallel()

	// A task that leaves the states of a started task frees its slot, or it
	// lets a task marked last start. A task marked last that leaves these
	// states frees every other task. A settled task frees each task that
	// comes after it. Step 1 tells the orchestrator to skip next after each
	// action that it does not name. So the freed work waits for a wake that
	// might never come.
	started := []string{"inflight", "approved", "proposed"}
	states := strings.Split(between(t, closing.help(t, "set"), "STATE is one of ", ". "), ", ")
	assert.Subset(t, states, started)

	freeing := slices.DeleteFunc(states, func(state string) bool { return slices.Contains(started, state) })
	step := between(t, closing.section(t, "Loop"), "\n1. ", "\n2. ")
	assert.Subset(t, matches("`set <ref> ([a-z]+)`", step), freeing)
}

func TestLandingFileCoversEachResultThatNamesIt(t *testing.T) {
	t.Parallel()

	// The action of each of these results sends the orchestrator to the
	// file, because the program cannot tell what to do.
	landing := closing.reference(t, "landing.md")
	for _, code := range []string{
		"CHECKFAIL", "CHECKTIMEOUT", "COMMITFAIL", "COMMITTIMEOUT", "CONFLICT", "LOWMEMORY",
	} {
		assert.Contains(t, landing, "`"+code+"`")
	}
}

func TestNewTasksTakeTypesOfTrackIssueSkill(t *testing.T) {
	t.Parallel()

	// The orchestrator files each defect and each follow-up as that skill
	// says, and the type becomes a label of the task.
	title := readConfig(t, "skills/track-issue/SKILL.md")
	listed := matches("`([a-z]+)`", between(t, title, "Pick the type from", ":"))
	require.Contains(t, listed, "fix")

	enum := between(t, closing.source(t)["schemas/task.tmpl"], `"enum": [`, "]")
	assert.Equal(t, listed, matches(`"([a-z]+)"`, enum))
}

func TestCloseSourcesNameNoOtherSkill(t *testing.T) {
	t.Parallel()

	// The skills of a session change apart from this skill. So the text and
	// the program tell an agent to search its session for the skills that
	// cover a piece of work. A source names a skill when the name stands
	// right before the word skill, or in the first code span after that word
	// in its sentence. Elsewhere the same word can name something else, such
	// as a state or a command.
	texts := closing.texts(t)
	maps.Copy(texts, closing.allSource(t))

	breaks := regexp.MustCompile("[\"`]\\s*\\+\\s*[\"`]|\\n\\s*//")
	word := `\b[Ss]kills?\b`

	for _, name := range names(t, skills) {
		info, err := os.Stat(filepath.Join(skills, name))
		require.NoError(t, err)

		if !info.IsDir() || name == closing.skill {
			continue
		}

		quoted := regexp.QuoteMeta(name)
		named := regexp.MustCompile(strings.Join([]string{
			"`" + quoted + "`\\s+" + word,
			`(?:^|[^\w-])` + quoted + `\s+` + word,
			word + "[^.`]*`" + quoted + "`",
		}, "|"))

		for file, text := range texts {
			assert.Empty(t, named.FindString(flat(breaks.ReplaceAllString(text, " "))), file)
		}
	}
}

func TestReferences(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		group *group
		file  string
		want  []string
	}{
		"the openings of the notes": {
			group: reviewing,
			file:  "questions.md",
			want:  []string{"Review decision:", "Orchestrator answer:", "AskUserQuestion"},
		},
		"the check of a usage limit": {
			group: reviewing, file: "resume.md", want: []string{
				"## Usage limits", "run `aven-ultra review next --usage-reset`",
				"the model that the `usage limit` line names",
			},
		},
		"an expired login": {
			group: reviewing, file: "resume.md", want: []string{
				"## Expired login", "Ask the user to run `/login`", "run `aven-ultra review next --signed-in`",
			},
		},
		"an interrupted run": {
			group: reviewing,
			file:  "resume.md",
			want:  []string{"run `aven-ultra review step <ref>` for each inflight task"},
		},
		// A run can wait for days between two sessions, and setup.md covers only
		// a new run. The agents of step and of next read both sources.
		"the rules and the past calls of a continued run": {
			group: reviewing, file: "resume.md", want: []string{
				"Then take the steps of the Rules and past calls section, even when no task is inflight.",
				"before the first `aven-ultra review step` or `aven-ultra review next` of the new session: 1. Read `rules.md`",
				"Rewrite each rule that is false",
				"Run `claude-audit` in a Bash call with `run_in_background: true`, and wait for its completion notification.",
			},
		},
		// Tasks filed before plain titles keep their Conventional Commits
		// titles and do not carry a type label. rules.md must exempt them, or
		// every review reports their titles, and the reviser retitles and
		// relabels them.
		"the old title form of existing tasks": {
			group: reviewing, file: "setup.md", want: []string{
				"a task with a Conventional Commits title and no type label keeps its old form",
				"Reviewers do not report its title or its missing type label as a finding, and revisers do not retitle or" +
					" relabel it.",
			},
		},
		// The assignments send each agent to the database, which holds only
		// the calls up to the last run of claude-audit.
		"the load of the past calls": {
			group: reviewing, file: "setup.md", want: []string{
				"Run `claude-audit` in a Bash call with `run_in_background: true`, and wait for its completion notification" +
					" before the first `aven-ultra review next`.",
			},
		},
		"the check of a usage limit in a close run": {
			group: closing, file: "resume.md", want: []string{
				"## Usage limits", "run `aven-ultra close next --usage-reset`",
				// Only the args command needs a record, because next starts
				// each stopped agent again.
				"record its full command in `notes.md`", "run each relaunch that you recorded in step 1",
				"the model that the `usage limit` line names",
			},
		},
		"an expired login in a close run": {
			group: closing, file: "resume.md", want: []string{
				"## Expired login", "Ask the user to run `/login`", "run `aven-ultra close next --signed-in`",
			},
		},
		"an interrupted close run": {
			group: closing, file: "resume.md",
			want: []string{"Run `aven-ultra close step <ref>` for each inflight task"},
		},
		"the repeated flag": {
			group: reviewing, file: "issues.md", want: []string{"one `--issue` flag per id"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			text := flat(tc.group.reference(t, tc.file))
			for _, want := range tc.want {
				assert.Contains(t, text, want)
			}
		})
	}
}
