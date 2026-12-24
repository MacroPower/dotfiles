#!/usr/bin/env bash
# Runs each update script of its arguments in order. When a script fails,
# the remaining scripts still run. The exit status is then 1, and the last
# lines of the output name each script that failed.
#
# Usage: update-pkgs.sh SCRIPT...
set -euo pipefail

# An update script can exit with its own status after Ctrl-C, and the
# loop would then start the next script.
trap 'exit 130' INT

failed=()
for script in "$@"; do
  echo "==> $script"
  bash "$script" || failed+=("$script")
done

if ((${#failed[@]})); then
  echo "update-pkgs: these scripts failed:" >&2
  printf '  %s\n' "${failed[@]}" >&2
  exit 1
fi
