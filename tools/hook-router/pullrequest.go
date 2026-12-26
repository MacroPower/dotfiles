package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"regexp"
	"strconv"

	"go.jacobcolvin.com/dotfiles/tools/hook-router/hook"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/state"
)

// pullRequestURL matches the web address of a pull request on a GitHub
// host. One such address is
// https://github.com/MacroPower/terrarium/pull/44. The expression
// captures the number.
var pullRequestURL = regexp.MustCompile(`^https://[^/?#]+/[^/?#]+/[^/?#]+/pull/([1-9]\d*)$`)

// handlePostCreatePullRequest records the pull request that a
// create_pull_request call of the GitHub MCP server opened. The record
// lets a conditional rule of [handleMCP] tell a pull request that an
// agent opened from every other one. Agents call GitHub with the token
// of the user, so the author of a pull request does not show whether
// an agent opened it.
//
// "CreatePullRequest" is a routing sentinel. The hook matcher in
// home/claude.nix names the tool whose calls reach this handler. The
// record covers every pull request that the tool opens, including one
// whose call the user approved at a prompt.
//
// Claude Code fires PostToolUse only for a call that succeeded. A call
// whose result is an error fires PostToolUseFailure instead, and no
// handler of that event records a pull request. A call that opened no
// pull request therefore leaves no record, and neither does a result
// that names no pull request.
//
// The handler is observational and takes no [io.Writer], the way
// [handleSubagentStart] does. Every store operation is fail-open. A
// pull request that the store does not record costs a prompt on its
// next edit. A returned error puts a hook-error notice in front of
// Claude for a call that already ran.
func handlePostCreatePullRequest(
	ctx context.Context,
	input []byte,
	store *state.Store,
	logger *slog.Logger,
) error {
	h, err := hook.ParseInput(input)
	if err != nil {
		logger.WarnContext(ctx, "unparsable hook input", slog.Any("error", err))

		return nil
	}

	pr, ok := openedPullRequest(h)
	if !ok {
		logger.InfoContext(ctx, "no pull request in the tool result", slog.String("tool", h.ToolName))

		return nil
	}

	attrs := []any{
		slog.String("session", h.SessionID),
		slog.String("owner", pr.Owner),
		slog.String("repo", pr.Repo),
		slog.Int("number", pr.Number),
	}

	err = store.RecordPullRequest(ctx, pr, h.SessionID)
	if err != nil {
		logger.ErrorContext(ctx, "recording pull request", append(attrs, slog.Any("error", err))...)

		return nil
	}

	logger.InfoContext(ctx, "recorded pull request", attrs...)

	return nil
}

// openedPullRequest reads the pull request that a create_pull_request
// call opened. The `owner` and `repo` arguments of the call name the
// repository, the way they do in a later call that edits the pull
// request. The result of the call supplies the number. The function
// reports false when the arguments do not name a repository, or when the
// result does not hold the web address of a pull request.
func openedPullRequest(h hook.Input) (state.PullRequest, bool) {
	owner, ok := h.ToolInput["owner"].(string)
	if !ok || owner == "" {
		return state.PullRequest{}, false
	}

	repo, ok := h.ToolInput["repo"].(string)
	if !ok || repo == "" {
		return state.PullRequest{}, false
	}

	for _, text := range resultTexts(h) {
		number, ok := pullRequestNumber(text)
		if ok {
			return state.PullRequest{Owner: owner, Repo: repo, Number: number}, true
		}
	}

	return state.PullRequest{}, false
}

// resultTexts returns the texts of an MCP tool result. Claude Code
// sends a result that has structured content as one string. It also
// sends a string for a result that it saved to a file. It sends every
// other result as a list of content blocks (see [hook.Input]). The
// function returns that string, or the text of each text block.
func resultTexts(h hook.Input) []string {
	var text string

	err := json.Unmarshal(h.RawToolResponse, &text)
	if err == nil {
		return []string{text}
	}

	var texts []string

	for _, block := range h.ToolContent {
		if block.Type == "text" {
			texts = append(texts, block.Text)
		}
	}

	return texts
}

// pullRequestNumber reads the number of a pull request from text, the
// JSON object of a create_pull_request result. The GitHub MCP server
// puts the web address of the pull request in the `html_url` member of
// structured content and in the `url` member of a text block. The
// function accepts either member in either form of the result. It
// reports false when neither member holds such an address.
func pullRequestNumber(text string) (int, bool) {
	var result map[string]any

	err := json.Unmarshal([]byte(text), &result)
	if err != nil {
		return 0, false
	}

	for _, key := range []string{"html_url", "url"} {
		address, ok := result[key].(string)
		if !ok {
			continue
		}

		m := pullRequestURL.FindStringSubmatch(address)
		if m == nil {
			continue
		}

		number, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}

		return number, true
	}

	return 0, false
}
