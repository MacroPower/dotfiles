# Builds the flake check `claude-check-in`. `home` is the home-manager
# configuration of the terrarium VM.
#
# The claude-check-in hooks of home/claude.nix wake Claude while a
# background command is still running. The check runs the hook of the
# Stop event with prepared state files. It fails in each of these cases:
#
# - Stop does not have a claude-check-in hook that sets `args` and
#   `asyncRewake` and whose `timeout` is longer than one hour.
#   UserPromptSubmit does not have the same hook without `asyncRewake`.
#   The evaluation of the check fails.
# - The hook does not wake Claude 10, 30, and 90 minutes after the
#   modification time of the state file of a command, or it wakes Claude
#   before one of these times.
# - The hook waits although the time of a check-in passed during a turn.
# - The check-in leaves out the ID, the run time, the description, or the
#   command of a task, or the instructions for Claude.
# - The hook wakes Claude for a command whose end the transcript of the
#   session records, or for a command that a subagent stopped with
#   TaskStop, whose end only the transcript of the subagent records.
# - The end of one command stops the check-in of a command that still
#   runs.
# - The hook waits or wakes Claude although no shell command is running,
#   for the watch command of the aven-ultraclose skill, or in an
#   unattended session.
# - The hook keeps waiting after a later run of either hook, or after its
#   parent process ended. The hook wakes Claude although a later run
#   started while the hook read the transcripts.
{
  pkgs,
  lib,
  home,
}:
let
  # The claude-check-in hook of `event`.
  hookOf =
    event:
    lib.findFirst (hook: lib.hasSuffix "/bin/claude-check-in" hook.command)
      (throw "claude-check-in: ${event} does not have a claude-check-in hook")
      (lib.concatMap (entry: entry.hooks) (home.programs.claude-code.settings.hooks.${event} or [ ]));
  stop = hookOf "Stop";
  prompt = hookOf "UserPromptSubmit";
in
assert lib.assertMsg (
  stop.args or null == [ ] && stop.asyncRewake or false && stop.timeout or 0 > 3600
) "claude-check-in: the Stop hook must set args, asyncRewake, and a timeout longer than one hour";
assert lib.assertMsg
  (prompt.command == stop.command && prompt.args or null == [ ] && !(prompt.asyncRewake or false))
  "claude-check-in: the UserPromptSubmit hook must run the same script with args and in the foreground";
pkgs.runCommand "claude-check-in" { nativeBuildInputs = [ pkgs.jq ]; } ''
  hook=${stop.command}
  # The transcript of this input does not exist.
  two=$(jq -nc '{hook_event_name: "Stop", transcript_path: "/missing.jsonl", background_tasks: [
    {id: "b1", type: "shell", status: "running", description: "First job", command: "make\nfirst"},
    {id: "b2", type: "shell", status: "running", description: "Second job", command: "make second"},
    {id: "a1", type: "subagent", status: "running", description: "An agent"}]}')
  one=$(jq -c '.background_tasks |= .[:1]' <<<"$two")

  # Each case runs in a subshell of its own, which is the parent process
  # of the hook, so the state directory of the hook carries its PID.
  begin() {
    name=$1
    export XDG_RUNTIME_DIR=$TMPDIR/$name
    state=$XDG_RUNTIME_DIR/claude-check-in/$BASHPID
    mkdir -p "$state"
  }

  fail() {
    echo "$name: $1" >&2
    exit 1
  }

  # Sets the modification time of the state file $1 to $2 seconds ago.
  age() {
    touch -d "@$((EPOCHSECONDS - $2))" "$state/$1"
  }

  # Starts the hook with the input $1.
  start() {
    began=$EPOCHSECONDS
    "$hook" <<<"$1" >"$TMPDIR/$name.out" 2>"$TMPDIR/$name.err" &
    pid=$!
  }

  # Fails unless the hook exits with the status $1, and between $2 and $3
  # seconds after its start.
  ends() {
    if ! timeout "$(($3 + 5))" tail --pid="$pid" -f /dev/null; then
      kill "$pid"
      fail "the hook still runs after $3 seconds"
    fi
    took=$((EPOCHSECONDS - began))
    status=0
    wait "$pid" || status=$?
    [ "$status" = "$1" ] || fail "the hook exits $status, want $1: $(cat "$TMPDIR/$name.err")"
    ((took >= $2 && took <= $3)) || fail "the hook took $took seconds, want $2 to $3"
    [ ! -s "$TMPDIR/$name.out" ] || fail "the hook writes to standard output"
    [ "$status" = 2 ] || [ ! -s "$TMPDIR/$name.err" ] ||
      fail "the hook prints: $(cat "$TMPDIR/$name.err")"
  }

  # Fails unless the check-in holds the text $1.
  shows() {
    grep -qF -- "$1" "$TMPDIR/$name.err" ||
      fail "the check-in does not hold '$1': $(cat "$TMPDIR/$name.err")"
  }

  first() {
    begin first
    age b1 590
    start "$two"
    ends 2 8 40
    shows 'b1, running for at least 10 minutes: First job'
    shows '    make'
    shows '    first'
    shows 'b2, running for at least 0 minutes: Second job'
    shows '    make second'
    shows 'Name the work that is running now, and estimate what is left.'
    shows 'Decide whether the result is worth the remaining time.'
    shows 'Tell the user when the command takes much longer than expected, or stop it'
    # The next check-in is due at 30 minutes, so the hook waits again.
    start "$one"
    sleep 2
    kill -0 "$pid" || fail "the hook does not wait for the next check-in"
    kill "$pid"
  }

  second() {
    begin second
    age checked 900
    age b1 1790
    start "$one"
    ends 2 8 40
    shows 'at least 30 minutes'
  }

  hourly() {
    begin hourly
    age checked 3000
    age b1 5390
    start "$one"
    ends 2 8 40
    shows 'at least 90 minutes'
  }

  passed() {
    begin passed
    age checked 900
    age b1 1200
    start "$one"
    ends 2 0 5
    shows 'at least 20 minutes'
  }

  # Writes a transcript that records the end of b1, and prints the input
  # $1 with its path. The event of a monitor does not record an end.
  record() {
    jq -nc '{type: "user", message: {content: "Start b2"}},
      {type: "queue-operation", operation: "enqueue",
        content: "<task-notification>\n<task-id>b2</task-id>\n<event>line</event>\n</task-notification>"},
      {type: "queue-operation", operation: "enqueue",
        content: "<task-notification>\n<task-id>b1</task-id>\n<status>completed</status>\n</task-notification>"}' \
      >"$TMPDIR/$name.jsonl"
    jq -c --arg path "$TMPDIR/$name.jsonl" '.transcript_path = $path' <<<"$1"
  }

  ended() {
    begin ended
    age b1 1200
    start "$(record "$one")"
    ends 0 0 5
  }

  # A subagent stopped b1, so only the transcript of the subagent records
  # the end.
  substop() {
    begin substop
    age b1 1200
    mkdir -p "$TMPDIR/substop/subagents"
    jq -nc '{type: "user", message: {content: "Start b1"}}' >"$TMPDIR/substop.jsonl"
    jq -nc '{type: "user", toolUseResult: {
      message: "Successfully stopped task: b1 (make first)", task_id: "b1", task_type: "local_bash"}}' \
      >"$TMPDIR/substop/subagents/agent-x.jsonl"
    start "$(jq -c --arg path "$TMPDIR/substop.jsonl" '.transcript_path = $path' <<<"$one")"
    ends 0 0 5
  }

  # A turn starts while the hook reads the transcript. The transcript is
  # a FIFO, so the read lasts until this case opens and closes it.
  late() {
    begin late
    age b1 1200
    mkfifo "$TMPDIR/late.jsonl"
    start "$(jq -c --arg path "$TMPDIR/late.jsonl" '.transcript_path = $path' <<<"$one")"
    sleep 1
    "$hook" <<<'{"hook_event_name":"UserPromptSubmit","prompt":"hello"}'
    timeout 5 bash -c ': >"$1"' bash "$TMPDIR/late.jsonl" ||
      fail "the hook does not read the transcript"
    ends 0 0 10
  }

  # The check-in of b1 is due at once, and the check-in of b2 after 10
  # seconds.
  partly() {
    begin partly
    age b1 1200
    age b2 590
    start "$(record "$two")"
    ends 2 8 40
    shows 'b2, running for at least 10 minutes: Second job'
    ! grep -qF b1 "$TMPDIR/$name.err" || fail "the check-in lists b1, which ended"
  }

  # Commands that ran long enough for a check-in, but that must not get
  # one.
  silent() {
    begin silent
    for id in b1 a1 m1; do
      age "$id" 1200
    done
    for tasks in \
      '[]' \
      '[{"id":"a1","type":"subagent"},{"id":"m1","type":"monitor","command":"tail -f log"}]' \
      '[{"id":"b1","type":"shell","command":"aven-ultra close watch"}]'; do
      start "{\"background_tasks\":$tasks}"
      ends 0 0 5
    done
    export CLAUDE_CODE_SESSION_ATTENDED=0
    start "$one"
    ends 0 0 5
  }

  # Runs the hook with the input $2 while an earlier run waits. $1 is the
  # name of the case.
  canceled() {
    begin "$1"
    start "$one"
    sleep 1
    "$hook" <<<"$2" 2>/dev/null &
    second=$!
    ends 0 0 40
    kill "$second" 2>/dev/null || true
  }

  orphan() {
    begin orphan
    # The inner shell is the parent of the hook and ends after 1 second.
    HOOK=$hook INPUT=$one ERR=$TMPDIR/orphan.err bash -c \
      '"$HOOK" <<<"$INPUT" >/dev/null 2>"$ERR" & echo "$!" >"$XDG_RUNTIME_DIR/pid"; sleep 1'
    pid=$(cat "$XDG_RUNTIME_DIR/pid")
    timeout 45 tail --pid="$pid" -f /dev/null ||
      { kill "$pid"; fail "the hook still runs after its parent ended"; }
    [ ! -s "$TMPDIR/orphan.err" ] || fail "the hook prints: $(cat "$TMPDIR/orphan.err")"
  }

  # The cases wait on the hook, so they run at the same time.
  pids=()
  for case in first second hourly passed ended substop late partly silent orphan; do
    "$case" &
    pids+=("$!")
  done
  canceled stop "$one" &
  pids+=("$!")
  canceled prompt '{"hook_event_name":"UserPromptSubmit","prompt":"hello"}' &
  pids+=("$!")
  failed=0
  for case in "''${pids[@]}"; do
    wait "$case" || failed=1
  done
  [ "$failed" = 0 ]
  touch "$out"
''
