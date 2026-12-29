#!/usr/bin/env bash
# Tests digikam-bin-update.sh on a copy of digikam-bin.nix. The test
# reads the two files from the directory of this script. It does not
# reach the network, because functions stand in for `curl` and `nix`.
#
# The `update-script` test of pkgs/digikam-bin.nix runs this script. To
# run it by hand, run `bash pkgs/digikam-bin-update-test.sh`.
set -euo pipefail

SRC=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"

# The versions that the stand-in for `curl` lists, in the order of the
# listing. The highest version is neither the last of them nor the last
# in alphabetical order.
export VERSIONS="1000.9.0 1000.10.0 1000.2.0"
LATEST=1000.10.0

# The file that holds each URL that the stand-in for `nix` received.
export FETCHED=$work/fetched

# curl stands in for `curl URL`. It prints a directory listing that links
# each version of VERSIONS two times, as the server does. It also links
# the parent directory, a beta, and another site.
curl() {
  local version
  echo '<a href="/stable/">Parent Directory</a>'
  echo '<a href="2000.0.0-beta1/">2000.0.0-beta1/</a>'
  for version in $VERSIONS; do
    echo "<a href=\"$version/\"><img></a> <a href=\"$version/\">$version/</a>"
  done
  echo '<a href="https://kde.org/">KDE</a>'
}

# nix stands in for `nix store prefetch-file --json URL`. It appends the
# URL to the file at FETCHED. It fails when FAIL_FETCH is set. Otherwise
# it prints a hash that ends in the file name of the URL.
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
  echo "digikam-bin-update-test: $1" >&2
  if [[ -f out ]]; then
    sed 's/^/  /' out >&2
  fi
  exit 1
}

# fresh puts a copy of the script and of the package file in pkgs/.
fresh() {
  rm -rf pkgs
  mkdir pkgs
  cp "$SRC/digikam-bin-update.sh" "$SRC/digikam-bin.nix" pkgs/
  chmod u+w pkgs/*
}

# update runs the script as the pkg:update task runs it, with the
# arguments of the function. It writes the output of the script to the
# file `out`.
update() {
  : >"$FETCHED"
  bash pkgs/digikam-bin-update.sh "$@" >out 2>&1
}

# rest FILE prints each line of FILE without a version or a hash.
rest() {
  grep -v -e 'version = "' -e 'hash = "' "$1"
}

# A listing without a version. The script must fail and say why.
fresh
if VERSIONS='' update; then
  fail 'the script succeeded although the listing holds no version'
fi
grep -q 'does not list a version' out ||
  fail 'the script did not report that the listing holds no version'
cmp -s pkgs/digikam-bin.nix "$SRC/digikam-bin.nix" ||
  fail 'the script changed the package file although the listing holds no version'

# A release that lacks the package for macOS. The download fails, and the
# script must leave the package file unchanged.
fresh
if FAIL_FETCH=1 update; then
  fail 'the script succeeded although the download failed'
fi
cmp -s pkgs/digikam-bin.nix "$SRC/digikam-bin.nix" ||
  fail 'the script changed the package file although the download failed'

# A release that holds the package. The package file must hold the highest
# version and the hash of the package that its url attribute names.
fresh
update || fail 'the script failed on a release that holds the package'
grep -qF "version = \"$LATEST\"" pkgs/digikam-bin.nix ||
  fail 'the script did not write the highest version to the package file'
# shellcheck disable=SC2016 # The package file holds ${version} literally.
url=$(grep -Po '(?<=url = ")[^"]+' pkgs/digikam-bin.nix | sed "s|\${version}|$LATEST|g")
[[ $(<"$FETCHED") == "$url" ]] ||
  fail "the script did not download $url, which the package file names"
grep -qF "hash = \"sha256-${url##*/}\"" pkgs/digikam-bin.nix ||
  fail 'the script did not write the hash of the package to the package file'
[[ $(rest pkgs/digikam-bin.nix) == "$(rest "$SRC/digikam-bin.nix")" ]] ||
  fail 'the script changed a line of the package file without a version or a hash'
cp pkgs/digikam-bin.nix updated.nix

# The package file at the latest version. The script must not download the
# package or change a file.
update || fail 'the script failed on a package file at the latest version'
[[ ! -s $FETCHED ]] ||
  fail 'the script downloaded the package for a package file at the latest version'
cmp -s pkgs/digikam-bin.nix updated.nix ||
  fail 'the script changed a package file at the latest version'

# The same file with --force. The script must download the package again,
# and it must write the same hash.
update --force || fail 'the script failed with --force on a package file at the latest version'
[[ -s $FETCHED ]] || fail 'the script did not download the package with --force'
cmp -s pkgs/digikam-bin.nix updated.nix ||
  fail 'the script changed the package file with --force although the release is the same'

echo "digikam-bin-update-test: pass"
