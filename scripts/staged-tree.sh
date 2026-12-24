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
#
# The copy is not a git repository. The command reads the hash of the
# git tree that the copy holds from STAGED_TREE.
set -euo pipefail

root=$(git rev-parse --show-toplevel)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
copy=$tmp/tree
mkdir "$copy"
index=$(git rev-parse --path-format=absolute --git-path index)

tree=

# Exports the index to the copy and sets tree to the hash of its git
# tree. The export reads that tree and not the index, for two reasons:
#
# - Another process can change the index during the export.
# - `git add -N` leaves an entry in the index that the commit does not
#   record.
#
# A repeated call exports the same tree again. `git write-tree` freshens
# objects, so a second call of it can make read-tree fail again.
export_index() {
  local -x GIT_INDEX_FILE=$tmp/index
  if [[ -z $tree ]]; then
    cp "$index" "$GIT_INDEX_FILE" || return
    tree=$(git -C "$root" write-tree) || return
  fi
  git -C "$root" read-tree "$tree" &&
    git -C "$root" checkout-index --all --prefix="$copy/"
}

# On the Lima virtiofs mount, git can fail to read a file for a moment,
# so the loop exports again in two cases:
#
# - Opening .git/index can fail for about a second while another process
#   replaces the file.
# - Opening a loose object immediately after git freshens it, such as
#   in `git add` of an unchanged file, can fail with EACCES. Git then
#   reports the object as corrupt and exits nonzero.
#
# A failed export leaves part of the tree behind, including an empty
# file for the object that git could not read. So each attempt empties
# the copy first. Otherwise git refuses to overwrite those files.
for attempt in 1 2 3 4 5; do
  find "$copy" -mindepth 1 -delete
  export_index && break
  if ((attempt == 5)); then
    echo "staged-tree: git could not export the index; retry the commit" >&2
    exit 1
  fi
  sleep 1
done
if [[ -z $(ls -A "$copy") ]]; then
  echo "staged-tree: git read an index with no entries; retry the commit" >&2
  exit 1
fi

# A hook inherits GIT_DIR and GIT_INDEX_FILE. Unset them so that a git
# command in the copy cannot write to this repository.
# shellcheck disable=SC2046 # the variable names split on whitespace
unset $(git rev-parse --local-env-vars)

cd "$copy"
STAGED_TREE=$tree "$@"
