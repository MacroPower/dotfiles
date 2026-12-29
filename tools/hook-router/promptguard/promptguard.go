package promptguard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// WorkflowAgentType is the agent type of an agent that a Workflow
// script starts without naming an agent type.
const WorkflowAgentType = "workflow-subagent"

// WorkerAgentType is the agent type of the agents of the
// aven-ultraclose and aven-ultrareview skills.
// configs/claude/agents/aven-worker.md defines the type. launch.py in
// the scripts directory of aven-ultraclose and AgentType in
// tools/aven-ultra/launch name it, so update them together.
const WorkerAgentType = "aven-worker"

const (
	// transcriptExt is the extension of a transcript file.
	transcriptExt = ".jsonl"

	// metadataExt is the extension of the file that Claude Code writes
	// beside the transcript of an agent.
	metadataExt = ".meta.json"

	// subagentsDir holds the transcripts of the agents of a session.
	// It sits in the directory that carries the name of the session
	// transcript without its extension.
	subagentsDir = "subagents"

	// workflowsDir sits in [subagentsDir]. It holds one directory of
	// agent transcripts for each Workflow run.
	workflowsDir = "workflows"
)

// Unattended reports whether no one answers a prompt for a tool call.
// The call comes from an agent of the Workflow tool, from an agent of
// the type [WorkerAgentType], or from an agent that one of these agents
// started, at any depth.
//
// transcriptPath, agentID, and agentType come from the hook payload of
// the call. A payload without an agent ID comes from the main
// conversation, where a person answers the prompts.
func Unattended(transcriptPath, agentID, agentType string) bool {
	if agentID == "" {
		return false
	}

	dir := subagentsPath(transcriptPath, agentID)
	seen := map[string]bool{}

	for agentID != "" && !seen[agentID] {
		if agentType == WorkflowAgentType || agentType == WorkerAgentType {
			return true
		}

		if dir == "" || agentID != filepath.Base(agentID) {
			return false
		}

		if workflowTranscript(dir, agentID) {
			return true
		}

		seen[agentID] = true
		agentID = readMetadata(dir, agentID).ParentAgentID
		agentType = readMetadata(dir, agentID).AgentType
	}

	return false
}

// Reason returns the reason of the deny that takes the place of a
// prompt. ask is the reason that the prompt gives, and an empty ask
// leaves it out.
func Reason(ask string) string {
	reason := "No one answers the prompts of this agent, so hook-router denied this call in place of a prompt. " +
		"Do the work another way, or continue without the call and name the call in your result."

	if ask == "" {
		return reason
	}

	return reason + " Reason for the prompt: " + ask
}

// subagentsPath returns the directory that holds the transcripts of the
// agents of a session. transcriptPath names the transcript of the
// session, or the transcript of the agent agentID itself. An empty
// transcriptPath returns an empty path.
func subagentsPath(transcriptPath, agentID string) string {
	if transcriptPath == "" {
		return ""
	}

	if filepath.Base(transcriptPath) != agentFile(agentID, transcriptExt) {
		return filepath.Join(strings.TrimSuffix(transcriptPath, transcriptExt), subagentsDir)
	}

	dir := filepath.Dir(transcriptPath)
	if runs := filepath.Dir(dir); filepath.Base(runs) == workflowsDir {
		return filepath.Dir(runs)
	}

	return dir
}

// workflowTranscript reports whether Claude Code keeps the transcript
// of the agent agentID with the transcripts of a Workflow run. dir is
// the directory that [subagentsPath] returns.
//
// Claude Code creates the transcript of an agent when it starts the
// agent, so the file exists before the first tool call of the agent.
func workflowTranscript(dir, agentID string) bool {
	runs := filepath.Join(dir, workflowsDir)

	entries, err := os.ReadDir(runs)
	if err != nil {
		// A session that ran no Workflow has no such directory.
		return false
	}

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		_, err := os.Stat(filepath.Join(runs, entry.Name(), agentFile(agentID, transcriptExt)))
		if err == nil {
			return true
		}
	}

	return false
}

// metadata holds the fields that [Unattended] reads from the metadata
// file of an agent.
type metadata struct {
	AgentType string `json:"agentType"`

	// ParentAgentID is the ID of the agent that started the agent. It
	// is empty for an agent that the main conversation started.
	ParentAgentID string `json:"parentAgentId"`
}

// readMetadata returns the metadata of the agent agentID from dir, the
// directory that [subagentsPath] returns. A missing or invalid file
// returns empty metadata, so the call of that agent keeps its prompt.
func readMetadata(dir, agentID string) metadata {
	if agentID != filepath.Base(agentID) {
		return metadata{}
	}

	data, err := os.ReadFile(filepath.Join(dir, agentFile(agentID, metadataExt)))
	if err != nil {
		return metadata{}
	}

	var m metadata

	err = json.Unmarshal(data, &m)
	if err != nil {
		return metadata{}
	}

	return m
}

// agentFile returns the name of the file of the agent agentID that has
// the extension ext.
func agentFile(agentID, ext string) string {
	return "agent-" + agentID + ext
}
