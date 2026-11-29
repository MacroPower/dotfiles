#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
README="$SCRIPT_DIR/../../../README.md"
BEGIN="<!-- BEGIN INVENTORY -->"
END="<!-- END INVENTORY -->"

# With --staged, evaluate the flake from a copy of the staged tree, so
# the inventory matches the commit and not the unstaged changes around
# it. The copy is not a git repository, so the flake reference is a path.
if [[ ${1:-} == --staged ]]; then
  eval_inventory=("$SCRIPT_DIR/../../../scripts/staged-tree.sh" nix eval --raw "path:.#inventory")
else
  eval_inventory=(nix eval --raw ".#inventory")
fi

# On success the evaluation prints only progress lines, such as
# "fetching path input", so keep its stderr and print it on failure.
# With --staged, the stderr also holds the export errors of git and of
# staged-tree.sh. Under pipefail the pipeline takes the status of the
# evaluation, because jq exits 0 on empty input.
err=$(mktemp)
trap 'rm -f "$err"' EXIT
if ! inventory=$("${eval_inventory[@]}" 2>"$err" | jq -r -f "$SCRIPT_DIR/inventory.jq"); then
  cat "$err" >&2
  exit 1
fi

# Replace everything between the markers. Uses ENVIRON to avoid awk's
# -v escape processing (which mangles backslashes in the content).
INVENTORY="$inventory" awk \
  -v begin="$BEGIN" -v end="$END" '
  $0 == begin { print; printf "%s\n", ENVIRON["INVENTORY"]; skip=1; next }
  $0 == end   { print; skip=0; next }
  !skip
' "$README" >"$README.tmp" && mv "$README.tmp" "$README"
