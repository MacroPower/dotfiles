package launch_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/launch"
)

// The order of the required fields and of the properties differs, and
// neither is alphabetical, so the test can tell the two orders apart.
const checkSchema = `{
	"type": "object",
	"properties": {
		"n": {"type": "integer"},
		"text": {"type": "string", "minLength": 2},
		"flags": {"type": "array", "minItems": 1, "items": {"type": "boolean"}},
		"kind": {"type": "string", "enum": ["done", "<open>"]},
		"inner": {
			"type": "object",
			"properties": {"z": {"type": "string"}, "a": {"type": "string"}},
			"required": ["z", "a"]
		}
	},
	"required": ["text", "n"]
}`

func TestCheck(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		result string
		want   []string
	}{
		"a value that matches": {
			result: `{"n": 1, "text": "ok", "flags": [true], "kind": "<open>", "inner": {"z": "", "a": ""}}`,
		},
		"a field that the schema does not name": {
			result: `{"n": 1, "text": "ok", "x": null}`,
		},
		"another type": {
			result: `[]`,
			want:   []string{"the result must have the type object"},
		},
		"null": {
			result: `null`,
			want:   []string{"the result must have the type object"},
		},
		"an object as a string": {
			result: `{"n": 1, "text": {}}`,
			want:   []string{"the result.text must have the type string"},
		},
		"a string as an array": {
			result: `{"n": 1, "text": "ok", "flags": "true"}`,
			want:   []string{"the result.flags must have the type array"},
		},
		"a boolean as an integer": {
			result: `{"n": true, "text": "ok"}`,
			want:   []string{"the result.n must have the type integer"},
		},
		"a whole number with a fraction as an integer": {
			result: `{"n": 1.0, "text": "ok"}`,
			want:   []string{"the result.n must have the type integer"},
		},
		"a number with an exponent as an integer": {
			result: `{"n": 1e2, "text": "ok"}`,
			want:   []string{"the result.n must have the type integer"},
		},
		"an integer of more than 64 bits": {
			result: `{"n": -100000000000000000000, "text": "ok"}`,
		},
		"a value that the enum does not hold": {
			result: `{"n": 1, "text": "ok", "kind": "Done"}`,
			want:   []string{`the result.kind must be one of "done", "<open>"`},
		},
		"a text whose white space reaches the least length": {
			result: `{"n": 1, "text": " \ta\n"}`,
			want:   []string{"the result.text must not be empty"},
		},
		"a text that reaches the least length in bytes only": {
			result: `{"n": 1, "text": "\u00e9"}`,
			want:   []string{"the result.text must not be empty"},
		},
		"too few entries": {
			result: `{"n": 1, "text": "ok", "flags": []}`,
			want:   []string{"the result.flags must hold at least 1 entries"},
		},
		"wrong entries": {
			result: `{"n": 1, "text": "ok", "flags": [0, true, "x"]}`,
			want: []string{
				"the result.flags[0] must have the type boolean",
				"the result.flags[2] must have the type boolean",
			},
		},
		"missing fields before the faults of the other fields": {
			result: `{"inner": {"a": 1}, "kind": "x", "flags": []}`,
			want: []string{
				"the result lacks the field text",
				"the result lacks the field n",
				"the result.flags must hold at least 1 entries",
				`the result.kind must be one of "done", "<open>"`,
				"the result.inner lacks the field z",
				"the result.inner.a must have the type string",
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			file := filepath.Join(t.TempDir(), "1-1.json")
			writeFile(t, filepath.Join(filepath.Dir(file), "1-1.schema.json"), checkSchema)
			writeFile(t, file, tc.result)

			got, err := launch.Check(file)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestCheckUnreadableResult(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		result string
		want   string
	}{
		"empty":             {result: "", want: "unexpected end of JSON input: line 1 column 1"},
		"cut off":           {result: "{", want: "unexpected end of JSON input: line 1 column 1"},
		"a wrong character": {result: "{\n \"\u00e9\": x}", want: "looking for beginning of value: line 2 column 7"},
		"text after it":     {result: "{}\n{}", want: "after top-level value: line 2 column 1"},
		"not UTF-8":         {result: "{\"text\": \"\xff\"}", want: "the text is not valid UTF-8"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			file := filepath.Join(t.TempDir(), "1-1.json")
			writeFile(t, filepath.Join(filepath.Dir(file), "1-1.schema.json"), checkSchema)
			writeFile(t, file, tc.result)

			got, err := launch.Check(file)
			require.NoError(t, err)
			require.Len(t, got, 1)
			assert.Contains(t, got[0], file+" does not hold JSON: ")
			assert.Contains(t, got[0], tc.want)
		})
	}
}

func TestCheckMissingFiles(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "1-1.json")

	_, err := launch.Check(file)
	require.ErrorIs(t, err, fs.ErrNotExist)

	writeFile(t, filepath.Join(filepath.Dir(file), "1-1.schema.json"), checkSchema)

	got, err := launch.Check(file)
	require.NoError(t, err)
	assert.Equal(t, []string{file + " does not exist"}, got)
}

func TestCheckInvalidSchema(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"not JSON":                     `{`,
		"null":                         `null`,
		"no type":                      `{}`,
		"an unknown type":              `{"type": "number"}`,
		"an array without items":       `{"type": "array"}`,
		"an object without properties": `{"type": "object", "required": []}`,
		"an object without required":   `{"type": "object", "properties": {}}`,
		"properties in an array":       `{"type": "object", "properties": [], "required": []}`,
		"a wrong property": `{"type": "object", "properties": {"a": {"type": "null"}},
			"required": []}`,
		"a property without a schema": `{"type": "object", "properties": {"a": null}, "required": []}`,
	}
	for name, schema := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			file := filepath.Join(t.TempDir(), "1-1.json")
			writeFile(t, filepath.Join(filepath.Dir(file), "1-1.schema.json"), schema)
			writeFile(t, file, `{}`)

			_, err := launch.Check(file)
			require.ErrorIs(t, err, launch.ErrSchema)
		})
	}
}

func writeFile(t *testing.T, file, text string) {
	t.Helper()

	require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o755))
	require.NoError(t, os.WriteFile(file, []byte(text), 0o644))
}

func readFile(t *testing.T, file string) string {
	t.Helper()

	data, err := os.ReadFile(file)
	require.NoError(t, err)

	return string(data)
}
