package launch_test

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/launch"
)

const (
	modelID = "claude-opus-5-6"

	limitError  = "You've hit your weekly limit \u00b7 resets 3pm"
	loginError  = "Login expired \u00b7 Please run /login"
	brokenError = "API Error: Connection error."
)

// message returns one line of a transcript. content is a string or a list
// of parts.
func message(t *testing.T, kind, model string, content any, failed bool) string {
	t.Helper()

	entry := map[string]any{
		"type":    kind,
		"message": map[string]any{"role": kind, "model": model, "content": content},
	}
	if failed {
		entry["isApiErrorMessage"] = true
	}

	line, err := json.Marshal(entry)
	require.NoError(t, err)

	return string(line) + "\n"
}

func textParts(texts ...string) []map[string]string {
	parts := []map[string]string{{"type": "tool_use", "text": "not a text"}}
	for _, text := range texts {
		parts = append(parts, map[string]string{"type": "text", "text": text})
	}

	return parts
}

// agentTranscript writes the transcript of the agent whose files carry
// name, and returns its path. failure is the API error that ended the
// agent, or empty.
func agentTranscript(t *testing.T, dir, name, failure string) string {
	t.Helper()

	text := `{"type": "summary"}` + "\n" + "not JSON\n[]\n" +
		message(t, "user", "", "Read the whole file "+agentFile(dir, name+".md")+", and carry on.", false) +
		message(t, "assistant", "claude-haiku-4-5", textParts("Reading."), false) +
		message(t, "assistant", modelID, textParts("Working."), false)
	if failure != "" {
		text += message(t, "assistant", "<synthetic>", textParts(strings.SplitN(failure, " ", 2)...), true)
	}

	file := filepath.Join(t.TempDir(), "agent.output")
	writeFile(t, file, text+`{"type": "system"}`+"\n")

	return file
}

// take passes a notification without an error text to a launch.
func take(t *testing.T, l *testLaunch, output string) launch.Outcome {
	t.Helper()

	got, err := l.Take(output, nil)
	require.NoError(t, err)

	return got
}

func TestTake(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		failure string
		result  string
		next    string
		want    launch.Outcome
	}{
		"a result": {
			result: planNote,
			next:   "review T-1",
		},
		"no result": {
			next: "plan T-1 retry",
		},
		"a result that does not match the schema": {
			result: `{"note": 1}`,
			next:   "plan T-1 retry",
		},
		"a usage limit": {
			failure: limitError,
			next:    "plan T-1",
			want: launch.Outcome{
				Stop: &launch.Stop{Cause: launch.CauseUsageLimit, Text: limitError, Model: modelID},
			},
		},
		"an expired login": {
			failure: loginError,
			next:    "plan T-1",
			want: launch.Outcome{
				Stop: &launch.Stop{Cause: launch.CauseExpiredLogin, Text: loginError, Model: modelID},
			},
		},
		"another error": {
			failure: brokenError,
			next:    "plan T-1 retry",
		},
		"a result although an error ended the agent": {
			failure: limitError,
			result:  planNote,
			next:    "review T-1",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir, l := start(t)
			if tc.result != "" {
				writeFile(t, agentFile(dir, "1-1.json"), tc.result)
			}

			before := record(t, dir)

			got := take(t, l, agentTranscript(t, dir, "1-1", tc.failure))
			assert.Equal(t, tc.want, got)
			assert.Equal(t, tc.next, waiting(l))
			assert.Equal(t, tc.next, waiting(reopen(t, dir)))
			assert.Equal(t, tc.want.Stop != nil, before == record(t, dir))
		})
	}
}

func TestTakeIgnoresAnotherAgent(t *testing.T) {
	t.Parallel()

	const other = "the launch does not wait for that agent"

	dir, l := start(t)
	writeFile(t, agentFile(dir, "1-1.json"), planNote)

	plan := agentTranscript(t, dir, "1-1", limitError)
	require.Empty(t, take(t, l, plan))

	// Claude Code can notify the caller again about an agent that ended.
	// The result of the agent that still runs does not count for it.
	before := record(t, dir)

	writeFile(t, agentFile(dir, "1-2.json"), reviewNote)
	assert.Equal(t, launch.Outcome{Ignored: other}, take(t, l, plan))
	assert.Equal(t, before, record(t, dir))

	review := agentTranscript(t, dir, "1-2", "")
	require.Empty(t, take(t, l, review))
	assert.Equal(t, launch.Outcome{Ignored: "the launch has ended"}, take(t, l, review))

	// An agent of an earlier launch can still run.
	require.NoError(t, launch.Begin(dir, given{Task: "T-1"}))

	l = reopen(t, dir)
	assert.Equal(t, launch.Outcome{Ignored: other}, take(t, l, plan))
	assert.Equal(t, "plan T-1", waiting(l))
}

// An agent can end with an ordinary message that mentions a limit. Only
// the mark of an API error makes the last message count as an error.
func TestTakeIgnoresAnErrorTextWithoutTheMark(t *testing.T) {
	t.Parallel()

	dir, l := start(t)
	output := filepath.Join(t.TempDir(), "agent.output")
	writeFile(t, output, message(t, "user", "", "Read "+agentFile(dir, "1-1.md")+".", false)+
		message(t, "assistant", modelID, limitError, false))

	assert.Empty(t, take(t, l, output))
	assert.Equal(t, "plan T-1 retry", waiting(l))
}

func TestTakeWithATranscriptAndAnErrorText(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		failure string
		message string
	}{
		"the error of the transcript comes first": {
			failure: limitError,
			message: brokenError,
		},
		"the error text counts for a transcript without an error": {
			message: limitError,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir, l := start(t)

			got, err := l.Take(agentTranscript(t, dir, "1-1", tc.failure), &tc.message)
			require.NoError(t, err)
			assert.Equal(t, launch.Outcome{
				Stop: &launch.Stop{Cause: launch.CauseUsageLimit, Text: limitError, Model: modelID},
			}, got)
			assert.Equal(t, "plan T-1", waiting(l))
		})
	}
}

func TestTakeWithoutATranscript(t *testing.T) {
	t.Parallel()

	limit, none := "failed: "+limitError, ""

	tests := map[string]struct {
		message *string
		err     error
		result  string
		next    string
		want    launch.Outcome
	}{
		"no error text": {
			next: "plan T-1",
			err:  launch.ErrNoTranscript,
		},
		"a usage limit": {
			message: &limit,
			next:    "plan T-1",
			want:    launch.Outcome{Stop: &launch.Stop{Cause: launch.CauseUsageLimit, Text: limit}},
		},
		"an empty error text": {
			message: &none,
			next:    "plan T-1 retry",
		},
		"a result": {
			result: planNote,
			next:   "review T-1",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir, l := start(t)
			if tc.result != "" {
				writeFile(t, agentFile(dir, "1-1.json"), tc.result)
			}

			output := filepath.Join(dir, "empty.output")
			writeFile(t, output, "")

			got, err := l.Take(output, tc.message)
			require.ErrorIs(t, err, tc.err)
			assert.Equal(t, tc.want, got)
			assert.Equal(t, tc.next, waiting(l))
		})
	}
}

func TestTakeWithoutAnOutputFile(t *testing.T) {
	t.Parallel()

	dir, l := start(t)
	before := record(t, dir)

	for _, output := range []string{filepath.Join(dir, "missing.output"), dir} {
		_, err := l.Take(output, nil)
		require.ErrorIs(t, err, launch.ErrNoOutput)
		require.ErrorContains(t, err, output+" does not exist")
	}

	assert.Equal(t, before, record(t, dir))
}

func TestStopTexts(t *testing.T) {
	t.Parallel()

	const (
		limit = launch.CauseUsageLimit
		login = launch.CauseExpiredLogin
	)

	// Each text of an error, with the cause that the launch finds.
	tests := map[string]string{
		limitError: limit,
		limitError + " \u00b7 out of usage credits":                                                 limit,
		"You've hit your limit":                                                                     limit,
		"You've reached your Fable 5 limit. Run /usage-credits to continue":                         limit,
		"You're out of usage credits. Run /usage-credits to keep using Fable":                       limit,
		"You're out of extra usage":                                                                 limit,
		"Usage limit reached":                                                                       limit,
		"You've hit\n  your\tweekly limit":                                                          limit,
		loginError:                                                                                  login,
		"Login reached its time limit \u00b7 Please run /login":                                     login,
		"Failed to authenticate: this login reached its time limit":                                 login,
		"Failed to authenticate: OAuth session expired and could not be refreshed":                  login,
		"Failed to authenticate: your claude.ai login expired. Claude Code tried to renew it":       login,
		"Failed to authenticate: OAuth token revoked. Log in again.":                                login,
		"Failed to authenticate. API Error: 401 OAuth access token has expired":                     login,
		"Failed to authenticate. API Error: 401 OAuth token has expired. Please obtain a new token": login,
		"OAuth token revoked \u00b7 Please run /login":                                              login,
		"You've hit your weekly limit. Please run /login":                                           login,
		"Context limit reached":                                                                     "",
		brokenError:                                                                                 "",
	}
	for text, want := range tests {
		t.Run(text, func(t *testing.T) {
			t.Parallel()

			dir, l := start(t)
			output := filepath.Join(dir, "empty.output")
			writeFile(t, output, "")

			got, err := l.Take(output, &text)
			require.NoError(t, err)

			if want == "" {
				assert.Nil(t, got.Stop)

				return
			}

			require.NotNil(t, got.Stop)
			assert.Equal(t, want, got.Stop.Cause)
			assert.Equal(t, strings.Join(strings.Fields(text), " "), got.Stop.Text)
		})
	}
}

func TestStopTextHasALimit(t *testing.T) {
	t.Parallel()

	dir, l := start(t)
	failure := limitError + strings.Repeat(" \u00b7", 200)

	got := take(t, l, agentTranscript(t, dir, "1-1", failure))
	require.NotNil(t, got.Stop)
	assert.Equal(t, string([]rune(failure)[:200]), got.Stop.Text)
}
