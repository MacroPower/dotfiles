# Builds the flake check `tmux-obsidian-task`. `home` is the home-manager
# configuration of the terrarium VM.
#
# The tmux-obsidian-task script of home/tmux.nix adds a task to the daily
# note of an Obsidian vault. The check runs the script of `home` on a
# directory of test vaults, with a test gum that selects the vault and
# enters the task. It fails in each of these cases:
#
# - The script runs the `obsidian` command, which starts the app and loses
#   the task while Obsidian is closed.
# - The task does not land unchanged in <vault>/YYYY/MM/DD.md of the
#   selected vault, or the script changes another file. The name of the
#   vault contains a space, and the task contains a backslash.
# - The task does not start on a new line in a note that has text.
# - The script succeeds, or reports the task as added, although it cannot
#   write the note.
{
  pkgs,
  lib,
  home,
}:
let
  script = lib.findFirst (
    package: lib.getName package == "tmux-obsidian-task"
  ) (throw "tmux-obsidian-task: terrarium does not install the script") home.home.packages;

  # Selects the vault $TEST_VAULT from the list on stdin, and enters the
  # task $TEST_TASK.
  testGum = pkgs.writeShellScriptBin "gum" ''
    case $1 in
      choose) grep -E "^$TEST_VAULT/?$" ;;
      input) printf '%s\n' "$TEST_TASK" ;;
    esac
  '';

  testObsidian = pkgs.writeShellScriptBin "obsidian" ''
    printf '%s\n' "$*" >>"$OBSIDIAN_LOG"
  '';
in
pkgs.runCommand "tmux-obsidian-task-check" { nativeBuildInputs = [ testObsidian ]; } ''
  export OBSIDIAN_LOG=$TMPDIR/obsidian.log
  vaults=$TMPDIR/vaults
  mkdir -p "$vaults/Other" "$vaults/Work Notes"

  # The script holds the vaults directory and the path of gum as fixed
  # strings.
  substitute ${lib.getExe script} task \
    --replace-fail ${lib.escapeShellArg home.dotfiles.obsidian.vaultsDir} "$vaults" \
    --replace-fail ${pkgs.gum} ${testGum}
  chmod +x task

  fail() {
    echo "$1" >&2
    exit 1
  }

  # Adds the task $1 to the vault "Work Notes".
  add() {
    TEST_VAULT="Work Notes" TEST_TASK=$1 ./task >task.log 2>&1
  }

  # Compares the daily note with $1, and looks for other files.
  expect_note() {
    local files
    [ ! -e "$OBSIDIAN_LOG" ] || fail "the script runs obsidian $(cat "$OBSIDIAN_LOG")"
    files=$(find "$vaults" -type f)
    [ "$files" = "$note" ] || fail "the vaults hold the files '$files', want '$note'"
    printf '%s' "$1" | cmp - "$note" || fail "the note holds '$(cat "$note")', want '$1'"
  }

  note="$vaults/Work Notes/$(date +%Y/%m/%d).md"

  add 'test C:\new' || fail "the script fails without a note: $(cat task.log)"
  expect_note '- [ ] test C:\new'

  add second || fail "the script fails on a note with a task: $(cat task.log)"
  expect_note '- [ ] test C:\new
  - [ ] second'

  rm -r "$vaults/Work Notes"
  mkdir "$vaults/Work Notes"
  touch "$vaults/Work Notes/$(date +%Y)"
  if add lost; then
    fail "the script succeeds although it cannot write the note"
  fi
  if grep -q Added task.log; then
    fail "the script reports a task that it cannot write"
  fi

  touch "$out"
''
