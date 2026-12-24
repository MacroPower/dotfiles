#!/usr/bin/env bash
# Updates pkgs/mcp-kagi.nix to the latest release of kagimcp on PyPI.
# pkgs/mcp-kagi-update-test.sh tests this script.
set -euo pipefail

FORCE=false
for arg in "$@"; do
  case $arg in
  -f | --force) FORCE=true ;;
  esac
done

DIRNAME=$(dirname "$0")
PKG_FILE="$DIRNAME/mcp-kagi.nix"

# Get current and latest versions. PyPI reports a pre-release as the
# latest version only when the project has no other release.
currentVersion=$(grep -Po '(?<=version = ")[^"]+' "$PKG_FILE")
release=$(curl -fsS https://pypi.org/pypi/kagimcp/json)
latestVersion=$(jq -r '.info.version' <<<"$release")

echo "kagimcp: current=$currentVersion latest=$latestVersion"
if [[ $currentVersion == "$latestVersion" && $FORCE == false ]]; then
  echo "kagimcp is up-to-date"
  exit 0
fi

# Compute the hash of the sdist, which fetchPypi downloads. jq fails when
# the release does not hold an sdist.
sdistUrl=$(jq -er '.urls[] | select(.packagetype == "sdist") | .url' <<<"$release")
newHash=$(nix store prefetch-file --json "$sdistUrl" | jq -r '.hash')
currentHash=$(grep -Po '(?<=hash = ")[^"]+' "$PKG_FILE")

# Update version and hash in one edit, so a run that fails leaves the
# package file unchanged.
sed -i \
  -e "s|version = \"$currentVersion\"|version = \"$latestVersion\"|" \
  -e "s|$currentHash|$newHash|" \
  "$PKG_FILE"
echo "  hash: $currentHash -> $newHash"
echo "kagimcp updated to $latestVersion"
