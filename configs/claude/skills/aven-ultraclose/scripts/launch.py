#!/usr/bin/env python3
"""The launch of one task: a chain of subagents that run one after another.

The skills that run such launches each hold a copy of this file, because
Claude Code installs each skill on its own. A test checks that the copies
are equal, so update them together.

A loop is a generator function that takes the input of a launch. It
yields one Call per agent, and it receives the result of that agent, or
None when the agent returned nothing. It returns the result of the
launch. The orchestrator starts each agent with the Agent tool, and the
agent can run for hours. So no process waits for it. The launch.json file
in the directory of the task holds the input of the launch and the result
of each finished agent. Each command replays the loop on those results
and finds the agent that the launch waits for. So a loop must depend only
on its input and on the results that it receives.

The agents directory of the task holds three files per agent, which are
named after the number of the launch and the number of the agent in it:

  N-K.md           the assignment, which ends with the schema of the result
  N-K.schema.json  that schema, for the check of the result
  N-K.json         the result, which the agent writes

After the last agent, the result-N.json file of the task directory holds
the result of launch N.

The Agent tool does not take a schema and returns the last message of the agent
to the orchestrator. So each agent writes its result to its file, and it
checks the file with this script before it ends:

  launch.py FILE   print OK, or each fault of the result in FILE

A result counts only when it passes the check. The orchestrator then never
holds an assignment or the result of a single agent in its context.
"""

import json
import re
import shlex
import sys
from dataclasses import dataclass, replace
from pathlib import Path

# The type of each agent. configs/claude/agents/aven-worker.md defines it.
# hook-router denies each call of an agent of this type that needs a
# permission prompt, because no one watches a run that lasts for days.
# tools/hook-router/promptguard holds the same name, so update both
# together.
AGENT_TYPE = "aven-worker"
# The models that the Agent tool takes. The tool does not take a model id.
MODELS = ("fable", "haiku", "opus", "sonnet")
# The file of a task directory that holds its last launch.
RECORD = "launch.json"
# The directory of a task directory that holds the files of its agents.
AGENTS = "agents"
# The texts with which Claude Code ends an agent at a usage limit, such
# as "You've hit your weekly limit" or "You've reached your Fable 5 limit".
USAGE_LIMIT = re.compile(
    r"\b(hit|reached) your\b.*\blimit\b|\bout of (usage credits|extra usage)\b"
    r"|\busage limit reached\b",
    re.I,
)
# Texts with which Claude Code ends an agent whose login does not
# work, such as "Login expired" or "Login reached its time limit". Such
# a login does not renew itself, so the user must sign in. A session of
# `claude -p` writes other texts than an interactive session, such as
# "Failed to authenticate: OAuth session expired and could not be
# refreshed". The pattern does not match every text of an expired login.
# It misses the "Login expired" text that names an Anthropic profile. An
# agent that ends with such a text counts as an agent that returned
# nothing.
EXPIRED_LOGIN = re.compile(
    r"\bplease run /login\b|\blogin reached its time limit\b"
    r"|\bfailed to authenticate: .*\b(session|login) expired\b"
    r"|\boauth token revoked\b|\boauth (access )?token has expired\b",
    re.I,
)
# The causes that stop every launch of a run, by the field of state.json
# that records each one. The login comes first, because the check of a
# usage limit needs a login.
STOPS = {"expiredLogin": EXPIRED_LOGIN, "usageLimit": USAGE_LIMIT}
# The Python type of each type of a schema.
TYPES = {"object": dict, "array": list, "string": str, "integer": int, "boolean": bool}


class LaunchError(Exception):
    """A launch that cannot continue. The text says why."""


@dataclass(frozen=True)
class Call:
    """One agent that a loop starts.

    The label names the agent for the orchestrator and in the list of
    subagents. The role selects the model. The label can say that a review
    is the last one, so no text that an agent reads holds it.
    """

    label: str
    role: str
    prompt: str
    schema: dict


def attempt(call):
    """Yield a call, and yield it one more time when the agent returned nothing.

    The retry finds the unfinished work of the first attempt.
    """
    result = yield call
    if result is None:
        result = yield replace(call, label=f"{call.label} retry")
    return result


def faults(value, schema, where="the result"):
    """Each way in which a value does not match a schema.

    The function covers the part of JSON Schema that the loops use.
    minLength counts the characters without the white space around them.
    """
    kind = schema["type"]
    # A bool is an int in Python.
    if not isinstance(value, TYPES[kind]) or (
        kind == "integer" and isinstance(value, bool)
    ):
        return [f"{where} must have the type {kind}"]
    if "enum" in schema and value not in schema["enum"]:
        listed = ", ".join(json.dumps(x) for x in schema["enum"])
        return [f"{where} must be one of {listed}"]
    if kind == "string" and len(value.strip()) < schema.get("minLength", 0):
        return [f"{where} must not be empty"]
    found = []
    if kind == "array":
        if len(value) < schema.get("minItems", 0):
            found.append(f"{where} must hold at least {schema['minItems']} entries")
        for n, item in enumerate(value):
            found += faults(item, schema["items"], f"{where}[{n}]")
    if kind == "object":
        for key in schema["required"]:
            if key not in value:
                found.append(f"{where} lacks the field {key}")
        for key, part in schema["properties"].items():
            if key in value:
                found += faults(value[key], part, f"{where}.{key}")
    return found


def load(file, schema):
    """The result in a file and its faults. The result is None with a fault."""
    try:
        value = json.loads(file.read_text(encoding="utf-8"))
    except FileNotFoundError:
        return None, [f"{file} does not exist"]
    except ValueError as e:
        return None, [f"{file} does not hold JSON: {e}"]
    found = faults(value, schema)
    return (None if found else value), found


def write(file, text):
    """Write a file in one step, so that no reader sees a part of it."""
    file.parent.mkdir(parents=True, exist_ok=True)
    tmp = file.with_name(f"{file.name}.tmp")
    tmp.write_text(text, encoding="utf-8")
    tmp.replace(file)


def said(entry):
    """The text of one entry of a transcript."""
    message = entry.get("message")
    content = message.get("content") if isinstance(message, dict) else None
    if isinstance(content, str):
        return content
    return " ".join(
        str(part.get("text") or "")
        for part in content or []
        if isinstance(part, dict) and part.get("type") == "text"
    )


def transcript(file):
    """What the transcript of an agent says: its task, its error, and its model.

    Claude Code writes one JSON object per line. The first message of the
    user holds the prompt of the agent. An agent that an API error ended
    has that error as its last message, with the isApiErrorMessage mark.
    Claude Code documents neither fact, and this function follows Claude
    Code 2.1.358. Each value is empty when the file does not give it.
    """
    messages = []
    for line in file.read_text(encoding="utf-8", errors="replace").splitlines():
        try:
            entry = json.loads(line)
        except ValueError:
            continue
        if isinstance(entry, dict) and entry.get("type") in ("user", "assistant"):
            messages.append(entry)
    if not messages:
        return "", "", ""
    error = said(messages[-1]) if messages[-1].get("isApiErrorMessage") else ""
    models = [
        str(m["message"].get("model") or "")
        for m in messages
        if m["type"] == "assistant" and isinstance(m.get("message"), dict)
    ]
    named = [m for m in models if m and m != "<synthetic>"]
    return said(messages[0]), error, named[-1] if named else ""


def begin(directory, given):
    """Start a launch of a task with the given input, in place of its last one.

    The result field that the function adds to the input names the file
    that gets the result of the launch.
    """
    file = directory / RECORD
    number = json.loads(file.read_text())["number"] + 1 if file.is_file() else 1
    given = {**given, "result": str(directory / f"result-{number}.json")}
    record = {"number": number, "input": given, "results": []}
    write(file, json.dumps(record, indent=1) + "\n")


class Launch:
    """The last launch of a task.

    The call field holds the agent that the launch waits for, or None after
    the launch ended. The value field then holds the result of the launch.
    """

    def __init__(self, directory, loop):
        self.directory, self.loop = Path(directory), loop
        try:
            self.record = json.loads((self.directory / RECORD).read_text())
        except FileNotFoundError:
            raise LaunchError(f"{self.directory} holds no {RECORD}") from None
        self.result = Path(self.record["input"]["result"])
        self.replay()

    def replay(self):
        """Run the loop on the results of the finished agents.

        Another version of the skill can start other agents, or ask them
        for other fields. The launch then cannot continue.
        """
        self.call = self.value = None
        steps, results = self.loop(self.record["input"]), self.record["results"]
        used = 0
        try:
            call = next(steps)
            for done in results:
                result = done["result"]
                if done["label"] != call.label or (
                    result is not None and faults(result, call.schema)
                ):
                    raise LaunchError(
                        "another version of the skill started the launch, and this"
                        " version cannot continue it"
                    )
                used += 1
                call = steps.send(result)
            self.call = call
        except StopIteration as end:
            if used < len(results):
                raise LaunchError(
                    "another version of the skill started the launch, and this version"
                    " cannot continue it"
                ) from None
            self.value = end.value

    def file(self, suffix):
        """A file of the agent that the launch waits for."""
        name = f"{self.record['number']}-{len(self.record['results']) + 1}"
        return self.directory / AGENTS / f"{name}{suffix}"

    def agent(self, models, script):
        """The input of the Agent tool for the agent that the launch waits for.

        The models argument maps a role to its model, and the agents of a
        role that it leaves out follow the session model. The script
        argument is the path of this file, as the agent can run it. The
        function writes the assignment of the agent to a file, so the
        prompt remains short.
        """
        call, file = self.call, self.file(".json")
        schema = json.dumps(call.schema, indent=1, ensure_ascii=False)
        check = shlex.join(["python3", str(script), str(file)])
        write(self.file(".schema.json"), schema + "\n")
        write(
            self.file(".md"),
            f"""{call.prompt.strip()}

How to return your result: the orchestrator reads your result from a file, and it does not read your reply. Write the result as one JSON object to {file}. Where this assignment tells you to return something, write it into the field of the object that takes it. The object must match this JSON Schema, and the description of a field says what the field holds:

```json
{schema}
```

Write the file after every other step, because the orchestrator can act on it at once. Then run `{check}`. When the command prints faults, repair the file and run the command again, until it prints OK. Your work counts only after that. Then reply with the word done, and with nothing else.
""",
        )
        model = models.get(call.role)
        return {
            "description": call.label,
            "subagent_type": AGENT_TYPE,
            **({"model": model} if model else {}),
            "prompt": f"Read the whole file {self.file('.md')}, and carry out the"
            " assignment that it holds.",
        }

    def add(self, result):
        """Record the result of the agent that the launch waits for."""
        self.record["results"].append({"label": self.call.label, "result": result})
        self.replay()
        if not self.call:
            write(self.result, json.dumps(self.value, indent=1) + "\n")
        write(self.directory / RECORD, json.dumps(self.record, indent=1) + "\n")

    def finished(self):
        """Record the result of the agent when its file holds one.

        An agent can finish after the session that started it stopped
        reading notifications.
        """
        if not self.call:
            return False
        result, _ = load(self.file(".json"), self.call.schema)
        if result is not None:
            self.add(result)
        return result is not None

    def take(self, output_file, error=None):
        """Record how the agent of a completion notification ended.

        The output_file argument is the transcript of the agent, and error
        is the error text of the notification, for a transcript that does
        not hold it. Return None after the launch took the result, or None
        in its place when the agent returned nothing. Return a text when
        the notification changes nothing, such as the notification of an
        agent whose result the launch already holds. Return an object when
        a cause of STOPS ended the agent. The launch then still waits for
        that agent.
        """
        if not output_file.is_file():
            raise LaunchError(
                f"{output_file} does not exist. Pass the path that the <output-file>"
                " tag of the notification names"
            )
        if not self.call:
            return "the launch has ended"
        task, failure, model = transcript(output_file)
        if task and str(self.file(".md")) not in task:
            return "the launch does not wait for that agent"
        if self.finished():
            return None
        if not task and error is None:
            raise LaunchError(
                f"{output_file} holds no transcript, and the agent wrote no valid"
                " result. Run the command again with --error and the error text of the"
                " <summary> tag of the notification, or with an empty text when the tag"
                " names no error"
            )
        text = " ".join((failure or error or "").split())
        for cause, pattern in STOPS.items():
            if pattern.search(text):
                return {"cause": cause, "text": text[:200], "model": model}
        self.add(None)
        return None


def main():
    if len(sys.argv) != 2:
        sys.exit("usage: launch.py FILE")
    file = Path(sys.argv[1])
    schema = json.loads(file.with_suffix(".schema.json").read_text(encoding="utf-8"))
    _, found = load(file, schema)
    if found:
        sys.exit("\n".join(found))
    print("OK")


if __name__ == "__main__":
    main()
