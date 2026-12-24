#!/usr/bin/env bash
# Tests radar-update.sh on copies of radar.nix and radar-desktop.nix.
# The test reads the three files from the directory of this script. It
# does not reach the network, because functions stand in for `gh` and
# `nix`.
#
# The `update-script` test of pkgs/radar.nix runs this script. To run
# it by hand, run `bash pkgs/radar-update-test.sh`.
set -euo pipefail

SRC=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"

# The versions of the releases that the stand-in for `gh` knows. LATEST is
# the latest release, OLDER is the release before it, and OLDEST is the
# release before OLDER. No release of radar carries one of these versions.
export LATEST=9999.10.0
export OLDER=9999.9.1
export OLDEST=9999.9.0

# The versions of the releases that hold the desktop archive.
export DESKTOP="$LATEST $OLDER $OLDEST"

# The file that holds each URL that the stand-in for `nix` received.
export FETCHED=$work/fetched

# gh stands in for three commands, and it prints what the filter of the
# option -q selects from the JSON of the command:
#
# - `gh release view --json tagName` prints the latest release.
# - `gh release list` prints every release in the order of its creation.
#   OLDEST comes first, as a patch of an earlier minor version does.
# - `gh release view TAG --json assets` prints the assets of a release.
#   It fails when TAG holds the text in FAIL_VIEW.
gh() {
  local filter=${!#} json='{"assets": []}' version
  case "$*" in
  'release list '*)
    json="[{\"tagName\": \"v$OLDEST\"}, {\"tagName\": \"v$LATEST\"}, {\"tagName\": \"v$OLDER\"}]"
    ;;
  *' --json tagName '*)
    json="{\"tagName\": \"v$LATEST\"}"
    ;;
  *)
    if [[ -n ${FAIL_VIEW:-} && $3 == *"$FAIL_VIEW"* ]]; then
      echo "error connecting to api.github.com" >&2
      return 1
    fi
    for version in $DESKTOP; do
      if [[ $3 == "v$version" ]]; then
        json="{\"assets\": [{\"name\": \"checksums.txt\"}, {\"name\": \"radar-desktop_v${version}_darwin_universal.zip\"}]}"
      fi
    done
    ;;
  esac
  jq -r "$filter" <<<"$json"
}

# nix stands in for `nix store prefetch-file --json URL`. It appends the
# URL to the file at FETCHED. It fails for a URL that holds the text in
# FAIL_FETCH. For every other URL, it prints a hash that ends in the
# file name of the URL.
nix() {
  local url=${!#}
  echo "$url" >>"$FETCHED"
  if [[ -n ${FAIL_FETCH:-} && $url == *"$FAIL_FETCH"* ]]; then
    echo "error: unable to download '$url': HTTP error 404" >&2
    return 1
  fi
  echo "{\"hash\": \"sha256-${url##*/}\"}"
}

# The script runs under bash, and bash runs an exported function before
# a program of the same name.
export -f gh nix

# fail MESSAGE prints the message and the output of the last run of the
# script, and it ends the test.
fail() {
  echo "radar-update-test: $1" >&2
  if [[ -f out ]]; then
    sed 's/^/  /' out >&2
  fi
  exit 1
}

# fresh puts a copy of the script and of each package file in pkgs/.
fresh() {
  rm -rf pkgs
  mkdir pkgs
  cp "$SRC/radar-update.sh" "$SRC/radar.nix" "$SRC/radar-desktop.nix" pkgs/
  chmod u+w pkgs/*
}

# update runs the script as the pkg:update task runs it, with the
# arguments of the function. It writes the output of the script to the
# file `out`.
update() {
  : >"$FETCHED"
  bash pkgs/radar-update.sh "$@" >out 2>&1
}

# same DIR succeeds when each package file in pkgs/ equals the file of
# the same name in DIR.
same() {
  cmp -s pkgs/radar.nix "$1/radar.nix" && cmp -s pkgs/radar-desktop.nix "$1/radar-desktop.nix"
}

# version FILE prints the version that FILE holds.
version() {
  grep -Po '(?<=version = ")[^"]+' "$1"
}

# hash_of FILE NAME prints the hash of the archive whose URL ends in
# NAME. Each package file holds the hash of an archive on the line after
# the URL of that archive.
hash_of() {
  grep -A1 -F "$2\";" "$1" | grep -Po '(?<=hash = ")[^"]+'
}

# rest FILE prints each line of FILE that holds no version and no hash.
rest() {
  grep -v -e 'version = "' -e 'hash = "' "$1"
}

# A download that fails. The script must leave both package files
# unchanged. It downloads the archive of radar-desktop after the archives
# of radar.
for archive in radar-desktop_ _linux_amd64; do
  fresh
  if FAIL_FETCH=$archive update; then
    fail "the script succeeded although the download of the $archive archive failed"
  fi
  same "$SRC" ||
    fail "the script changed a package file although the download of the $archive archive failed"
done

# A request for the assets of the latest release that fails. The script
# must not take the failure for a release without the desktop archive.
fresh
if FAIL_VIEW=$LATEST update; then
  fail 'the script succeeded although it could not read the assets of the latest release'
fi
same "$SRC" ||
  fail 'the script changed a package file although it could not read the assets of the latest release'

# A release that holds every archive. Each package file must hold the
# latest version, and the hash of each archive after the URL of that
# archive.
fresh
update || fail 'the script failed on a release that holds every archive'
[[ $(version pkgs/radar.nix) == "$LATEST" && $(version pkgs/radar-desktop.nix) == "$LATEST" ]] ||
  fail 'the script did not write the latest version to both package files'
for name in _darwin_arm64.tar.gz _darwin_amd64.tar.gz _linux_arm64.tar.gz _linux_amd64.tar.gz; do
  [[ $(hash_of pkgs/radar.nix "$name") == "sha256-radar_v$LATEST$name" ]] ||
    fail "radar.nix does not hold the hash of the $name archive after the URL of that archive"
done
[[ $(hash_of pkgs/radar-desktop.nix _darwin_universal.zip) == "sha256-radar-desktop_v${LATEST}_darwin_universal.zip" ]] ||
  fail 'radar-desktop.nix does not hold the hash of its archive'
for file in radar.nix radar-desktop.nix; do
  [[ $(rest "pkgs/$file") == "$(rest "$SRC/$file")" ]] ||
    fail "the script changed a line of $file that holds no version and no hash"
done
if grep -q WARNING out; then
  fail 'the script printed a warning for a release that holds every archive'
fi
mkdir updated
cp pkgs/radar.nix pkgs/radar-desktop.nix updated/

# Both package files at the latest version. The script must download no
# archive and change no file.
update || fail 'the script failed on package files at the latest version'
[[ ! -s $FETCHED ]] ||
  fail 'the script downloaded an archive for package files at the latest version'
same updated || fail 'the script changed a package file at the latest version'

# The same files with --force. The script must download the archives
# again. Each replacement then puts back the text that the file already
# holds, and the script must not count that replacement as a failure.
update --force || fail 'the script failed with --force on package files at the latest version'
[[ -s $FETCHED ]] ||
  fail 'the script downloaded no archive with --force'
same updated || fail 'the script changed a package file with --force although the release is the same'

# radar.nix at the latest version and radar-desktop.nix at the version
# before it. A run that stopped between its two writes leaves the files
# in this state. Without --force, the script must bring
# radar-desktop.nix to the latest version.
cp "$SRC/radar-desktop.nix" pkgs/radar-desktop.nix
update || fail 'the script failed when only radar-desktop.nix was behind the latest version'
same updated ||
  fail 'the script did not bring radar-desktop.nix to the latest version when only that file was behind'

# A latest release without the desktop archive. The script must bring
# radar.nix to that release and radar-desktop.nix to the newest release
# that holds the archive, and it must print a warning.
fresh
DESKTOP="$OLDEST $OLDER" update ||
  fail 'the script failed on a release without the desktop archive'
cmp -s pkgs/radar.nix updated/radar.nix ||
  fail 'the script did not update radar.nix to a release without the desktop archive'
[[ $(version pkgs/radar-desktop.nix) == "$OLDER" ]] ||
  fail 'the script did not write the newest version that holds the desktop archive to radar-desktop.nix'
[[ $(hash_of pkgs/radar-desktop.nix _darwin_universal.zip) == "sha256-radar-desktop_v${OLDER}_darwin_universal.zip" ]] ||
  fail 'radar-desktop.nix does not hold the hash of the newest desktop archive'
grep -q "^WARNING: radar $LATEST does not hold the desktop archive" out ||
  fail 'the script did not print a warning for a release without the desktop archive'
mkdir behind
cp pkgs/radar.nix pkgs/radar-desktop.nix behind/

# The same files and the same releases. The script must not download an
# archive, and it must print the warning again.
DESKTOP="$OLDEST $OLDER" update ||
  fail 'the script failed on package files at the newest versions'
[[ ! -s $FETCHED ]] ||
  fail 'the script downloaded an archive for package files at the newest versions'
same behind || fail 'the script changed a package file at the newest version'
grep -q '^WARNING: ' out ||
  fail 'the script did not print a warning while radar-desktop.nix is behind radar.nix'

# Only a release before the version of radar-desktop.nix holds the
# archive. The script must keep the version of the file.
DESKTOP=$OLDEST update ||
  fail 'the script failed when only an earlier release holds the desktop archive'
same behind || fail 'the script moved radar-desktop.nix to an earlier release'

# The archive of the latest release exists now. The script must bring
# radar-desktop.nix to that release.
update || fail 'the script failed after the latest release got its desktop archive'
same updated ||
  fail 'the script did not bring radar-desktop.nix to the latest version after the release got its desktop archive'

# A version in radar-desktop.nix that sed does not match. sed reads the
# version `0[0]` as a pattern that matches only the text `00`, so the
# command that replaces the version matches no line. The script must
# fail, name the file, and leave both package files unchanged.
fresh
sed -i 's|version = "[^"]*"|version = "0[0]"|' pkgs/radar-desktop.nix
mkdir before
cp pkgs/radar.nix pkgs/radar-desktop.nix before/
if update; then
  fail 'the script succeeded although a replacement in radar-desktop.nix matched no line'
fi
grep -q 'no line of radar-desktop.nix matches' out ||
  fail 'the script did not name the file in which a replacement matched no line'
same before ||
  fail 'the script changed a package file although a replacement in radar-desktop.nix matched no line'

echo "radar-update-test: pass"
