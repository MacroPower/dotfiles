#!/usr/bin/env bash
# Tests mcp-kagi-update.sh on a copy of mcp-kagi.nix. The test reads the
# two files from the directory of this script. It does not reach the
# network, because functions stand in for `curl` and `nix`.
#
# The `update-script` test of pkgs/mcp-kagi.nix runs this script. To run
# it by hand, run `bash pkgs/mcp-kagi-update-test.sh`.
set -euo pipefail

SRC=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"

# The latest release that the stand-in for `curl` prints. No release of
# kagimcp carries this version.
LATEST=0.0.0-test
export WHEEL='{"packagetype": "bdist_wheel", "url": "https://files.example/kagimcp.whl"}'
export SDIST='{"packagetype": "sdist", "url": "https://files.example/kagimcp.tar.gz"}'
export RELEASE="{\"info\": {\"version\": \"$LATEST\"}, \"urls\": [$WHEEL, $SDIST]}"

# The file that holds each URL that the stand-in for `nix` received.
export FETCHED=$work/fetched

# curl stands in for the download of the release from PyPI. It prints
# the text in RELEASE. It fails when FAIL_CURL is set.
curl() {
  if [[ -n ${FAIL_CURL:-} ]]; then
    echo "curl: (22) The requested URL returned error: 503" >&2
    return 22
  fi
  echo "$RELEASE"
}

# nix stands in for `nix store prefetch-file --json URL`. It appends the
# URL to the file at FETCHED, and it prints a hash that ends in the file
# name of the URL. It fails when FAIL_FETCH is set.
nix() {
  local url=${!#}
  echo "$url" >>"$FETCHED"
  if [[ -n ${FAIL_FETCH:-} ]]; then
    echo "error: unable to download '$url': HTTP error 404" >&2
    return 1
  fi
  echo "{\"hash\": \"sha256-${url##*/}\"}"
}

# The script runs under bash, and bash runs an exported function before
# a program of the same name.
export -f curl nix

# fail MESSAGE prints the message and the output of the last run of the
# script, and it ends the test.
fail() {
  echo "mcp-kagi-update-test: $1" >&2
  if [[ -f out ]]; then
    sed 's/^/  /' out >&2
  fi
  exit 1
}

# fresh puts a copy of the script and of the package file in pkgs/.
fresh() {
  rm -rf pkgs
  mkdir pkgs
  cp "$SRC/mcp-kagi-update.sh" "$SRC/mcp-kagi.nix" pkgs/
  chmod u+w pkgs/*
}

# update runs the script as the pkg:update task runs it, with the
# arguments of the function. It writes the output of the script to the
# file `out`.
update() {
  : >"$FETCHED"
  bash pkgs/mcp-kagi-update.sh "$@" >out 2>&1
}

# rejects FAULT NAME VALUE runs the script on fresh files with the
# variable NAME set to VALUE in its environment. The script must fail and
# leave the package file unchanged. FAULT names the fault that the
# variable causes.
rejects() {
  fresh
  if (export "$2=$3" && update); then
    fail "the script succeeded although $1"
  fi
  cmp -s pkgs/mcp-kagi.nix "$SRC/mcp-kagi.nix" ||
    fail "the script changed the package file although $1"
}

# rest FILE prints each line of FILE without a version or a hash.
rest() {
  grep -v -e 'version = "' -e 'hash = "' "$1"
}

rejects 'PyPI did not answer' FAIL_CURL 1
rejects 'the release holds no sdist' RELEASE "{\"info\": {\"version\": \"$LATEST\"}, \"urls\": [$WHEEL]}"
rejects 'the download of the sdist failed' FAIL_FETCH 1

# A release with a wheel and an sdist. The package file must hold the
# latest version and the hash of the sdist.
fresh
update || fail 'the script failed on a release that holds an sdist'
[[ $(grep 'version = "' pkgs/mcp-kagi.nix) == *"version = \"$LATEST\";" ]] ||
  fail 'the package file does not pin exactly the latest version'
[[ $(grep 'hash = "' pkgs/mcp-kagi.nix) == *'hash = "sha256-kagimcp.tar.gz";' ]] ||
  fail 'the package file does not hold the hash of the sdist'
[[ $(rest pkgs/mcp-kagi.nix) == "$(rest "$SRC/mcp-kagi.nix")" ]] ||
  fail 'the script changed a line of the package file without a version or a hash'
cp pkgs/mcp-kagi.nix updated.nix

# The package file at the latest version. The script must not
# download the sdist or change a file.
update || fail 'the script failed on a package file at the latest version'
[[ ! -s $FETCHED ]] ||
  fail 'the script downloaded the sdist for a package file at the latest version'
cmp -s pkgs/mcp-kagi.nix updated.nix ||
  fail 'the script changed a package file at the latest version'

# The same file with --force. The script must download the sdist again,
# and it must write the same hash.
update --force || fail 'the script failed with --force on a package file at the latest version'
[[ -s $FETCHED ]] || fail 'the script did not download the sdist with --force'
cmp -s pkgs/mcp-kagi.nix updated.nix ||
  fail 'the script changed the package file with --force although the release is the same'

echo "mcp-kagi-update-test: pass"
