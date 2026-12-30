package launch

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
)

const (
	// CauseExpiredLogin is the cause of an agent whose login does not
	// work. Such a login does not renew itself, so the user must sign in.
	CauseExpiredLogin = "expiredLogin"

	// CauseUsageLimit is the cause of an agent that a usage limit ended.
	CauseUsageLimit = "usageLimit"

	// maxStopText is the most characters that the text of a [Stop] holds.
	maxStopText = 200

	// syntheticModel is the model that Claude Code names in a message
	// that no model wrote, such as an API error.
	syntheticModel = "<synthetic>"

	// These are the types of the entries of a transcript that launch reads.
	userEntry       = "user"
	assistantEntry  = "assistant"
	attachmentEntry = "attachment"
)

// Stop says why an agent ended when the cause stops every launch of a
// run.
type Stop struct {
	// Cause is [CauseExpiredLogin] or [CauseUsageLimit].
	Cause string

	// Text is the start of the error that ended the agent.
	Text string

	// Model is the model of the agent. It is empty when the transcript
	// does not name one.
	Model string
}

// stopPatterns maps the texts with which Claude Code ends an agent to
// their cause. The login comes first, because the check of a usage limit
// needs a login.
var stopPatterns = []struct {
	pattern *regexp.Regexp
	cause   string
}{
	// Such as "Login expired" or "Login reached its time limit". A session
	// of claude -p writes other texts than an interactive session, such
	// as "Failed to authenticate: OAuth session expired and could not be
	// refreshed". The pattern does not match every text of an expired
	// login. It misses the "Login expired" text that names an Anthropic
	// profile. An agent that ends with such a text counts as an agent that
	// returned nothing.
	{
		regexp.MustCompile(
			`(?i)\bplease run /login\b|\blogin reached its time limit\b` +
				`|\bfailed to authenticate: .*\b(session|login) expired\b` +
				`|\boauth token revoked\b|\boauth (access )?token has expired\b`,
		),
		CauseExpiredLogin,
	},
	// Such as "You've hit your weekly limit" or "You've reached your Fable
	// 5 limit".
	{
		regexp.MustCompile(
			`(?i)\b(hit|reached) your\b.*\blimit\b|\bout of (usage credits|extra usage)\b` +
				`|\busage limit reached\b`,
		),
		CauseUsageLimit,
	},
}

// findStop returns the stop that an error text names, or nil for another
// error.
func findStop(text, model string) *Stop {
	text = strings.Join(strings.Fields(text), " ")

	for _, stop := range stopPatterns {
		if !stop.pattern.MatchString(text) {
			continue
		}

		if runes := []rune(text); len(runes) > maxStopText {
			text = string(runes[:maxStopText])
		}

		return &Stop{Cause: stop.cause, Text: text, Model: model}
	}

	return nil
}

// transcript holds what the transcript of an agent says. A field is empty
// when the file does not give it.
type transcript struct {
	// task is the first message, which holds the prompt of the agent.
	task string

	// failure is the API error that ended the agent.
	failure string

	// model is the last model that wrote a message.
	model string

	// background says what still runs for the agent.
	background background
}

// transcriptEntry is one line of a transcript.
type transcriptEntry struct {
	Type      string          `json:"type"`
	Timestamp string          `json:"timestamp"`
	Message   json.RawMessage `json:"message"`

	// Origin holds an [origin], and Attachment can hold a [queuedCommand].
	Origin     json.RawMessage `json:"origin"`
	Attachment json.RawMessage `json:"attachment"`

	// ToolUseResult holds the fields of the result of a tool call, such as
	// a [toolResult].
	ToolUseResult json.RawMessage `json:"toolUseResult"`

	IsAPIErrorMessage bool `json:"isApiErrorMessage"`
}

// transcriptMessage is the message of a [transcriptEntry]. Its content is
// a string or a list of [transcriptPart].
type transcriptMessage struct {
	Model      string          `json:"model"`
	StopReason string          `json:"stop_reason"`
	Content    json.RawMessage `json:"content"`
}

// transcriptPart is one part of a message, such as a text or a tool call.
type transcriptPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// readTranscript reads the transcript of an agent.
//
// Claude Code writes one JSON object per line. The first message of the
// user holds the prompt of the agent. An agent that an API error ended
// has that error as its last message, with the isApiErrorMessage mark.
// Claude Code documents neither fact, and this function follows Claude
// Code 2.1.358.
func readTranscript(file string) (transcript, error) {
	entries, err := readEntries(file)
	if err != nil {
		return transcript{}, err
	}

	var (
		got         transcript
		first, last *transcriptEntry
	)

	for i := range entries {
		entry := &entries[i]
		if !entry.spoken() {
			continue
		}

		if first == nil {
			first = entry
		}

		last = entry

		if entry.Type != assistantEntry {
			continue
		}

		model := lenient[transcriptMessage](entry.Message).Model
		if model != "" && model != syntheticModel {
			got.model = model
		}
	}

	if first == nil {
		return got, nil
	}

	got.task = first.said()
	if last.IsAPIErrorMessage {
		got.failure = last.said()
	}

	got.background = findBackground(entries, "", map[string]bool{file: true})

	return got, nil
}

// readEntries returns the messages and the attachments of a transcript.
func readEntries(file string) ([]transcriptEntry, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("reading the transcript: %w", err)
	}

	var entries []transcriptEntry

	for line := range strings.Lines(string(data)) {
		entry := lenient[transcriptEntry]([]byte(line))
		if entry.spoken() || entry.Type == attachmentEntry {
			entries = append(entries, entry)
		}
	}

	return entries, nil
}

// spoken reports whether an entry is a message to the agent or a message of
// the agent.
func (e *transcriptEntry) spoken() bool {
	return e.Type == userEntry || e.Type == assistantEntry
}

// said returns the text of an entry.
func (e *transcriptEntry) said() string {
	content := lenient[transcriptMessage](e.Message).Content

	if text := lenient[string](content); text != "" {
		return text
	}

	var texts []string

	for _, raw := range lenient[[]json.RawMessage](content) {
		part := lenient[transcriptPart](raw)
		if part.Type == "text" {
			texts = append(texts, part.Text)
		}
	}

	return strings.Join(texts, " ")
}

// lenient returns the value of a JSON text, or the zero value for a text
// that does not hold a T. Claude Code does not document the format of a
// transcript, so a part with another type counts as absent.
func lenient[T any](data []byte) T {
	var value, zero T

	err := json.Unmarshal(data, &value)
	if err != nil {
		return zero
	}

	return value
}
