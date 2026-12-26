#!/usr/bin/env bash
# Prints the key under which `task nix:flake-check` records a pass and
# `task nix:hosts` records the derivations of the hosts.
#
# usage: flake-check-key.sh [<commit>]
#
# The key is a hash of the Nix version and of a git tree. With a commit,
# the tree is the one of that commit. Otherwise it is the tree that the
# flake in the current directory evaluates. Equal trees have the same key
# in every worktree and in every copy of the staged tree.
#
# The script prints nothing when it does not know the tree, such as in
# the source that CI mounts without a git repository.
set -euo pipefail

# Prints the tree of the tracked files with their uncommitted changes,
# because a flake in a worktree reads those. The writes land in a
# temporary index and a temporary object directory. So a check changes
# neither the index of the worktree nor the objects of the repository.
worktree_tree() (
  tmp=$(mktemp -d) || exit
  trap 'rm -rf "$tmp"' EXIT
  index=$(git rev-parse --path-format=absolute --git-path index) &&
    mkdir "$tmp/objects" &&
    # git compares the content of each file that changed at or after the
    # time of the index file. A copy with a later time hides such a
    # change, so -p keeps the time.
    cp -p "$index" "$tmp/index" &&
    # git freshens an object that an alternate already holds, so the
    # objects of the repository are not an alternate here. --missing-ok
    # accepts the blobs that the temporary directory does not hold.
    export GIT_INDEX_FILE="$tmp/index" GIT_OBJECT_DIRECTORY="$tmp/objects" &&
    git add --update &&
    git write-tree --missing-ok
)

if (($# > 0)); then
  tree=$(git rev-parse --verify "$1^{tree}")
elif [[ -e .git ]]; then
  # Without a key, the check still runs. So an index that git cannot read
  # for a moment does not fail the check.
  if ! tree=$(worktree_tree); then
    echo "flake-check-key: cannot hash the worktree, so the check runs without a record" >&2
    exit 0
  fi
else
  # The copy of the staged tree is not a git repository, so
  # scripts/staged-tree.sh passes the hash.
  tree=${STAGED_TREE:-}
fi
[[ -n $tree ]] || exit 0

# Lix prints its config files after the first line. Those paths differ
# between shells, so the key leaves them out.
version=$(nix --version | sed -n 1p)
printf '%s\n' "$tree" "$version" | sha256sum | cut -c1-64
