package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"

	"go.jacobcolvin.com/dotfiles/tools/hook-router/hook"
)

// logsContentKey is the member of a get_job_logs result that holds the
// text of a job log.
const logsContentKey = "logs_content"

// handlePostJobLogs shortens the job logs in the result of a
// get_job_logs call of the GitHub MCP server. It removes the timestamp
// and the escape sequences of each line (see
// [compact.Compactor.CompactJobLog]) and replaces the result through
// [hook.UpdatedOutput].
//
// "JobLogs" is a routing sentinel. The hook matcher in home/claude.nix
// names the tool whose calls reach this handler.
//
// The replacement has the form of the tool_response, which is either a
// string that holds the JSON of the result or a list of content blocks.
// Claude Code saves a result that exceeds its limit for MCP output to a
// file before the hook runs. The tool_response is then an error message
// that names the file, and the handler leaves the message and the file
// as they are.
//
// When cfg.outputArchive is enabled, each log that the handler shortens
// ends with a pointer to a file that holds the original text. When the
// write of that file fails, or when the pointer is longer than the
// removed text, the log keeps its original text.
//
// Every error path logs at warn and returns nil, the way
// [handlePostBashCompact] does.
func handlePostJobLogs(input []byte, stdout io.Writer, cfg config, logger *slog.Logger) error {
	if cfg.compactor.Empty() {
		return nil
	}

	h, err := hook.ParseInput(input)
	if err != nil {
		logger.Warn("failed to parse hook input", slog.Any("error", err))

		return nil
	}

	if h.RawToolResponse == nil {
		return nil
	}

	var response any

	err = json.Unmarshal(h.RawToolResponse, &response)
	if err != nil {
		logger.Warn("failed to parse tool response", slog.Any("error", err))

		return nil
	}

	shorten := func(log string) (string, bool) {
		out, ok := cfg.compactor.CompactJobLog(log)
		if !ok || cfg.outputArchive.Empty() {
			return out, ok
		}

		return cfg.outputArchive.Annotate(h.SessionID, logsContentKey, log, out, logger)
	}

	updated, ok := rewriteJobLogs(response, shorten)
	if !ok {
		return nil
	}

	err = writeDecision(stdout, hook.UpdatedOutput(updated))
	if err != nil {
		logger.Warn("encoding compacted job logs", slog.Any("error", err))

		return nil
	}

	logger.Info("compacted job logs", slog.String("tool", h.ToolName))

	return nil
}

// rewriteJobLogs applies shorten to each job log in response, the
// decoded tool_response of a get_job_logs call. It changes the text
// blocks of a list in place. It reports false when shorten did not
// change any log, and the caller must then keep the original response.
func rewriteJobLogs(response any, shorten func(string) (string, bool)) (any, bool) {
	switch v := response.(type) {
	case string:
		return rewriteJobLogsText(v, shorten)

	case []any:
		changed := false

		for _, item := range v {
			block, ok := item.(map[string]any)
			if !ok || block["type"] != "text" {
				continue
			}

			text, ok := block["text"].(string)
			if !ok {
				continue
			}

			if out, ok := rewriteJobLogsText(text, shorten); ok {
				block["text"] = out
				changed = true
			}
		}

		return v, changed

	default:
		return response, false
	}
}

// rewriteJobLogsText applies shorten to each job log in text, the JSON
// object of a get_job_logs result. The result for one job holds the log
// in its `logs_content` member. The result for the failed jobs of a run
// holds one such object for each job in its `logs` member. Every other
// member keeps its value. The function reports false when shorten did
// not change any log or when text is not such an object.
func rewriteJobLogsText(text string, shorten func(string) (string, bool)) (string, bool) {
	var result map[string]json.RawMessage

	err := json.Unmarshal([]byte(text), &result)
	if err != nil {
		return text, false
	}

	changed := rewriteLogsContent(result, shorten)

	var jobs []map[string]json.RawMessage

	err = json.Unmarshal(result["logs"], &jobs)
	if err == nil {
		jobsChanged := false

		for _, job := range jobs {
			if rewriteLogsContent(job, shorten) {
				jobsChanged = true
			}
		}

		if jobsChanged {
			raw, err := marshalUnescaped(jobs)
			if err != nil {
				return text, false
			}

			result["logs"] = raw
			changed = true
		}
	}

	if !changed {
		return text, false
	}

	raw, err := marshalUnescaped(result)
	if err != nil {
		return text, false
	}

	return string(raw), true
}

// rewriteLogsContent applies shorten to the `logs_content` member of
// job and reports whether the member changed.
func rewriteLogsContent(job map[string]json.RawMessage, shorten func(string) (string, bool)) bool {
	var log string

	err := json.Unmarshal(job[logsContentKey], &log)
	if err != nil {
		return false
	}

	out, ok := shorten(log)
	if !ok {
		return false
	}

	raw, err := marshalUnescaped(out)
	if err != nil {
		return false
	}

	job[logsContentKey] = raw

	return true
}

// marshalUnescaped encodes v as JSON and writes the characters <, >,
// and & as they are. [json.Marshal] writes a six-character escape for
// each of them, and the model reads the JSON as text.
func marshalUnescaped(v any) (json.RawMessage, error) {
	var buf bytes.Buffer

	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)

	err := enc.Encode(v)
	if err != nil {
		return nil, fmt.Errorf("encoding job logs: %w", err)
	}

	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}
