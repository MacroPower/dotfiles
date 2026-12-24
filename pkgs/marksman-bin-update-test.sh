#!/usr/bin/env bash
# Tests marksman-bin-update.sh on a copy of marksman-bin.nix. The test
# reads the two files from the directory of this script. It does not
# reach the network, because functions stand in for `gh` and `nix`.
#
# The `update-script` test of pkgs/marksman-bin.nix runs this script. To
# run it by hand, run `bash pkgs/marksman-bin-update-test.sh`.
set -euo pipefail

SRC=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"

# The tag that the stand-in for `gh` prints as the latest release. No
# release of marksman carries this tag.
export LATEST=0000-00-00

# The file that holds each URL that the stand-in for `nix` received.
export FETCHED=$work/fetched

# gh stands in for `gh release view`. It prints the tag in LATEST.
gh() {
  echo "$LATEST"
}

# nix stands in for `nix store prefetch-file --json URL`. It appends the
# URL to the file at FETCHED. It fails for a URL that holds the text in
# FAIL_FETCH. For every other URL, it prints a hash that ends in the tag
# and the file name of the URL.
nix() {
  local url=${!#}
  echo "$url" >>"$FETCHED"
  if [[ -n ${FAIL_FETCH:-} && $url == *"$FAIL_FETCH"* ]]; then
    echo "error: unable to download '$url': HTTP error 404" >&2
    return 1
  fi
  echo "{\"hash\": \"sha256-${url#*/releases/download/}\"}"
}

# The script runs under bash, and bash runs an exported function before
# a program of the same name.
export -f gh nix

# fail MESSAGE prints the message and the output of the last run of the
# script, and it ends the test.
fail() {
  echo "marksman-bin-update-test: $1" >&2
  if [[ -f out ]]; then
    sed 's/^/  /' out >&2
  fi
  exit 1
}

# fresh puts a copy of the script and of the package file in pkgs/.
fresh() {
  rm -rf pkgs
  mkdir pkgs
  cp "$SRC/marksman-bin-update.sh" "$SRC/marksman-bin.nix" pkgs/
  chmod u+w pkgs/*
}

# update runs the script as the pkg:update task runs it, with the
# arguments of the function. It writes the output of the script to the
# file `out`.
update() {
  : >"$FETCHED"
  bash pkgs/marksman-bin-update.sh "$@" >out 2>&1
}

# rest FILE prints each line of FILE without a version or a hash.
rest() {
  grep -v -e 'version = "' -e 'hash = "' "$1"
}

# A release that lacks a binary. The download of that binary fails, and
# the script must leave the package file unchanged.
for binary in marksman-macos marksman-linux-arm64 marksman-linux-x64; do
  fresh
  if FAIL_FETCH=$binary update; then
    fail "the script succeeded although the download of $binary failed"
  fi
  cmp -s pkgs/marksman-bin.nix "$SRC/marksman-bin.nix" ||
    fail "the script changed the package file although the download of $binary failed"
done

# A release that holds every binary. The package file must hold the
# latest version, and the hash of each binary on the line after the URL
# of that binary.
fresh
update || fail 'the script failed on a release that holds every binary'
grep -qF "version = \"$LATEST\"" pkgs/marksman-bin.nix ||
  fail 'the script did not write the latest version to the package file'
for binary in marksman-macos marksman-linux-arm64 marksman-linux-x64; do
  grep -A1 -F "/$binary\";" pkgs/marksman-bin.nix | grep -qF "hash = \"sha256-$LATEST/$binary\"" ||
    fail "the package file does not hold the hash of $binary after the URL of that binary"
done
[[ $(grep -c 'hash = "' pkgs/marksman-bin.nix) == "$(wc -l <"$FETCHED")" ]] ||
  fail 'the script did not download one binary for each hash of the package file'
[[ $(rest pkgs/marksman-bin.nix) == "$(rest "$SRC/marksman-bin.nix")" ]] ||
  fail 'the script changed a line of the package file without a version or a hash'
cp pkgs/marksman-bin.nix updated.nix

# The package file at the latest version. The script must not
# download a binary or change a file.
update || fail 'the script failed on a package file at the latest version'
[[ ! -s $FETCHED ]] ||
  fail 'the script downloaded a binary for a package file at the latest version'
cmp -s pkgs/marksman-bin.nix updated.nix ||
  fail 'the script changed a package file at the latest version'

# The same file with --force. The script must download the binaries
# again, and it must write the same hashes.
update --force || fail 'the script failed with --force on a package file at the latest version'
[[ -s $FETCHED ]] || fail 'the script downloaded no binary with --force'
cmp -s pkgs/marksman-bin.nix updated.nix ||
  fail 'the script changed the package file with --force although the release is the same'

echo "marksman-bin-update-test: pass"
