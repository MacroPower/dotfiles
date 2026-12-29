package launch

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"strings"
	"text/template"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
)

// ParseTemplates parses the files of a directory. Each template has the
// name of its file, and the final newline of a file does not belong to its
// text.
//
// The templates can call these functions:
//
//   - json returns a value as JSON text.
//   - escape returns a text as it stands between the quotes of a JSON
//     string.
//   - inc returns a number plus 1.
//   - indent puts three spaces before each line of a text.
func ParseTemplates(files fs.FS, dir string) (*template.Template, error) {
	root := template.New(dir).Funcs(template.FuncMap{
		"json":   func(value any) (string, error) { return runs.Encode(value, "") },
		"escape": escape,
		"inc":    func(n int) int { return n + 1 },
		"indent": func(text string) string { return "   " + strings.ReplaceAll(text, "\n", "\n   ") },
	})

	entries, err := fs.ReadDir(files, dir)
	if err != nil {
		return nil, fmt.Errorf("listing the %s: %w", dir, err)
	}

	for _, entry := range entries {
		text, err := fs.ReadFile(files, dir+"/"+entry.Name())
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

// escape returns a text as it stands between the quotes of a JSON string.
func escape(text string) (string, error) {
	quoted, err := runs.Encode(text, "")
	if err != nil {
		return "", err //nolint:wrapcheck // the error names the encoding
	}

	return quoted[1 : len(quoted)-1], nil
}

// Render returns the text of a template of the set that load returns.
func Render(load func() (*template.Template, error), name string, data any) (string, error) {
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

// AttemptAs asks for a call as [Attempt] does, and it decodes the result.
// The value is nil when the agent and its retry returned nothing.
func AttemptAs[T any](ask Ask, call Call) (*T, error) {
	answer, err := Attempt(ask, call)
	if err != nil {
		return nil, fmt.Errorf("asking for the agent %s: %w", call.Label, err)
	}

	var value *T

	if answer != nil {
		err = json.Unmarshal(answer, &value)
		if err != nil {
			return nil, fmt.Errorf("reading the result of the agent %s: %w", call.Label, err)
		}
	}

	return value, nil
}
