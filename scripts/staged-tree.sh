#!/usr/bin/env bash
# Runs a command in a temporary copy of the staged tree.
#
# usage: staged-tree.sh <command> [<argument>...]
#
# A pre-commit hook that reads the working tree also sees the changes
# that the commit leaves unstaged. This script exports the index to a
# temporary directory and runs the command there, so the command reads
# the content that the commit records. In a hook, git sets
# GIT_INDEX_FILE, so `git commit -a` and `git commit <path>` export the
# index that they build.
set -euo pipefail

root=$(git rev-parse --show-toplevel)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# On the Lima virtiofs mount, git can fail to read a file for a moment,
# so the loop exports again in two cases:
#
# - Opening .git/index can fail for about a second while another process
#   replaces the file. Git reads a missing index as an empty one, so the
#   copy comes back empty.
# - Opening a loose object immediately after git freshens it, such as
#   in `git add` of an unchanged file, can fail with EACCES. Git then
#   reports the object as corrupt and exits nonzero.
#
# A failed export leaves part of the tree behind, including an empty
# file for the object that git could not read. So each attempt empties
# the copy first. Otherwise git refuses to overwrite those files, and a
# later read of an empty index passes the emptiness check with a partial
# tree.
for attempt in 1 2 3 4 5; do
  find "$tmp" -mindepth 1 -delete
  if git -C "$root" checkout-index --all --prefix="$tmp/"; then
    [[ -n $(ls -A "$tmp") ]] && break
    reason="git read an index with no entries"
  else
    reason="git could not export the index"
  fi
  if ((attempt == 5)); then
    echo "staged-tree: $reason; retry the commit" >&2
    exit 1
  fi
  sleep 1
done

# A hook inherits GIT_DIR and GIT_INDEX_FILE. Unset them so that a git
# command in the copy cannot write to this repository.
# shellcheck disable=SC2046 # the variable names split on whitespace
unset $(git rev-parse --local-env-vars)

cd "$tmp"
"$@"
