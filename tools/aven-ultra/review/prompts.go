package review

import (
	"embed"
	"fmt"
	"strings"
	"sync"
	"text/template"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
)

const (
	// decisionMark opens each note that records a decision of the user.
	decisionMark = "Review decision:"

	// orchestratorMark opens each note that records an answer of the
	// orchestrator. The user did not see the question, so the note must
	// not read as a decision of the user.
	orchestratorMark = "Orchestrator answer:"
)

var (
	// promptFiles holds the templates of the assignments. Each file holds one
	// assignment, or one rule that several of them share. A shared rule keeps
	// the agents in agreement. For example, the reviewer and the reviser share
	// the rule for a solution, so that a reviser does not write a solution
	// that the next reviewer rejects.
	//
	// These rules have a reason that the text does not give:
	//
	//   - rules.tmpl has each agent start a shell command with a cd. The shell
	//     of an agent starts in the main checkout, and a script that runs
	//     there writes its relative paths into it.
	//   - rules.tmpl names the commands that print a part of another task.
	//     Without them, agents read each linked task with every note.
	//   - rules.tmpl names the database that claude-audit writes. Without it,
	//     agents scan every saved transcript to count a kind of call. setup.md
	//     has the orchestrator load the database.
	//   - credit.tmpl names the sections of the history that list the applied
	//     answers. An answer that names a new task, such as a split, does not
	//     leave a note, and the launch that applies it drops it from the
	//     answers of later launches.
	//   - settled.tmpl lists the answers and the open questions. A reviewer
	//     that does not know an answer reports the settled point again, and
	//     the task then never converges.
	//   - writing.tmpl does not name a skill, so a skill that changes, appears,
	//     or disappears does not need a change to the file.
	//
	//go:embed prompts/*.tmpl
	promptFiles embed.FS

	// schemaFiles holds the templates of the schemas of the results. The
	// questions of a reviser reach AskUserQuestion, which shows a header of 12
	// characters at most.
	//
	//go:embed schemas/*.tmpl
	schemaFiles embed.FS

	loadPrompts = sync.OnceValues(func() (*template.Template, error) {
		return parseTemplates(promptFiles, "prompts")
	})

	loadSchemas = sync.OnceValues(func() (*template.Template, error) {
		return parseTemplates(schemaFiles, "schemas")
	})
)

// promptData is the data of a prompt template.
type promptData struct {
	*loopState

	// Close is the close that a challenger tries to refute.
	Close *closeProposal

	// Findings holds the findings that a reviser answers, or the findings
	// that a bounded review checks.
	Findings []finding

	// Number is the number of the round.
	Number int

	// Exact keeps the pass of a reviser minimal.
	Exact bool

	// Bounded limits a review to Findings and their fixes.
	Bounded bool

	// Earlier says that earlier rounds happened.
	Earlier bool
}

// Decision returns the opening of a note that records a decision of the
// user.
func (d *promptData) Decision() string { return decisionMark }

// Orchestrator returns the opening of a note that records an answer of
// the orchestrator.
func (d *promptData) Orchestrator() string { return orchestratorMark }

// Result returns what the earlier agents of the launch returned.
func (d *promptData) Result() *result { return &d.out }

// Rebutted returns the rebuttals of the launch.
func (d *promptData) Rebutted() []string { return d.rebutted }

// History returns the path of the file that records each finding with the
// answer of the reviser.
func (d *promptData) History() string { return d.Task.Dir + "/history.md" }

// Before returns the path of the file that holds the task as it was
// before the review.
func (d *promptData) Before() string { return d.Task.Dir + "/before.md" }

// Scratch returns the directory for the throwaway files of the agents.
func (d *promptData) Scratch() string { return d.Task.Dir + "/scratch" }

// AllReported returns the title of each issue that the review reported.
func (d *promptData) AllReported() []string {
	titles := append([]string{}, d.Reported...)
	for _, i := range d.out.Issues {
		titles = append(titles, i.Title)
	}

	return titles
}

// parseTemplates parses the files of a directory. The final newline of a
// file does not belong to its text.
func parseTemplates(files embed.FS, dir string) (*template.Template, error) {
	root := template.New(dir).Funcs(template.FuncMap{
		"json": func(value any) (string, error) { return runs.Encode(value, "") },
		"inc":  func(n int) int { return n + 1 },
	})

	entries, err := files.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("listing the %s: %w", dir, err)
	}

	for _, entry := range entries {
		text, err := files.ReadFile(dir + "/" + entry.Name())
		if err != nil {
			return nil, fmt.Errorf("reading the template: %w", err)
		}

		_, err = root.New(entry.Name()).Parse(strings.TrimSuffix(string(text), "\n"))
		if err != nil {
			return nil, fmt.Errorf("parsing the template: %w", err)
		}
	}

	return root, nil
}

// renderPrompt returns the assignment of a template.
func renderPrompt(name string, data *promptData) (string, error) {
	return render(loadPrompts, name, data)
}

// renderSchema returns the schema of a template. With light, the schema
// of a reviser has the field needs_review.
func renderSchema(name string, light bool) (string, error) {
	return render(loadSchemas, name, struct {
		Types      []string
		Kinds      []string
		CloseKinds []string
		Light      bool
	}{
		Types: issueTypes,
		Kinds: closeKinds,
		// A reviewer without a close leaves the kind empty.
		CloseKinds: append([]string{""}, closeKinds...),
		Light:      light,
	})
}

// render returns the text of a template.
func render(load func() (*template.Template, error), name string, data any) (string, error) {
	templates, err := load()
	if err != nil {
		return "", err
	}

	var text strings.Builder

	err = templates.ExecuteTemplate(&text, name, data)
	if err != nil {
		return "", fmt.Errorf("rendering the template: %w", err)
	}

	return text.String(), nil
}
