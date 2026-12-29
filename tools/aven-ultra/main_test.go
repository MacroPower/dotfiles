package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheck(t *testing.T) {
	t.Parallel()

	const schema = `{"type": "object", "properties": {"n": {"type": "integer"}}, "required": ["n", "m"]}`

	tests := map[string]struct {
		// result is the text of the result. A nil result leaves the file
		// out.
		result *string
		stdout string
		// stderr holds FILE in place of the path of the result.
		stderr string
		status int
	}{
		"valid": {
			result: ptr(`{"n": 1, "m": 2}`),
			stdout: "OK\n",
		},
		"missing": {
			stderr: "FILE does not exist\n",
			status: 1,
		},
		"not JSON": {
			result: ptr("no"),
			stderr: "FILE does not hold JSON: invalid character 'o' in literal null (expecting 'u'): line 1 column 2\n",
			status: 1,
		},
		"faults": {
			result: ptr(`{"n": "1"}`),
			stderr: "the result lacks the field m\nthe result.n must have the type integer\n",
			status: 1,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			file := filepath.Join(t.TempDir(), "1-1.json")
			schemaFile := filepath.Join(filepath.Dir(file), "1-1.schema.json")
			require.NoError(t, os.WriteFile(schemaFile, []byte(schema), 0o644))

			if tc.result != nil {
				require.NoError(t, os.WriteFile(file, []byte(*tc.result), 0o644))
			}

			var stdout, stderr strings.Builder

			assert.Equal(t, tc.status, run([]string{"check", file}, &stdout, &stderr))
			assert.Equal(t, tc.stdout, stdout.String())
			assert.Equal(t, tc.stderr, strings.ReplaceAll(stderr.String(), file, "FILE"))
		})
	}
}

func TestUsage(t *testing.T) {
	t.Parallel()

	missing := filepath.Join(t.TempDir(), "1-1.json")

	tests := map[string]struct {
		stdout string
		stderr string
		args   []string
		status int
	}{
		"help":            {args: []string{"-h"}, stdout: "usage: aven-ultra COMMAND"},
		"no command":      {stderr: "aven-ultra: invalid arguments: name a command\nusage: ", status: 1},
		"unknown command": {args: []string{"land"}, stderr: `unknown command "land"`, status: 1},
		"unknown flag":    {args: []string{"-x", "check"}, stderr: "-x\nusage: ", status: 1},
		"check no file":   {args: []string{"check"}, stderr: "check takes one file\nusage: ", status: 1},
		"check two files": {args: []string{"check", "a", "b"}, stderr: "check takes one file\nusage: ", status: 1},
		"review help":     {args: []string{"review", "--help"}, stdout: "usage: aven-ultra review COMMAND"},
		"review usage": {
			args:   []string{"review", "land"},
			stderr: "aven-ultra: invalid arguments: unknown command \"land\"",
			status: 1,
		},
		"close help": {args: []string{"close", "--help"}, stdout: "usage: aven-ultra close COMMAND"},
		"close usage": {
			args:   []string{"close", "asks"},
			stderr: "aven-ultra: invalid arguments: unknown command \"asks\"",
			status: 1,
		},
		"no schema": {args: []string{"check", missing}, stderr: "aven-ultra: checking " + missing, status: 1},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr strings.Builder

			assert.Equal(t, tc.status, run(tc.args, &stdout, &stderr))

			for want, got := range map[string]string{tc.stdout: stdout.String(), tc.stderr: stderr.String()} {
				if want == "" {
					assert.Empty(t, got)
				} else {
					assert.Contains(t, got, want)
				}
			}
		})
	}
}

func ptr(text string) *string {
	return &text
}
