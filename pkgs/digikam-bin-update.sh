#!/usr/bin/env bash
# Updates pkgs/digikam-bin.nix to the latest release of digiKam.
# pkgs/digikam-bin-update-test.sh tests this script.
set -euo pipefail

FORCE=false
for arg in "$@"; do
  case $arg in
  -f | --force) FORCE=true ;;
  esac
done

DIRNAME=$(dirname "$0")
PKG_FILE="$DIRNAME/digikam-bin.nix"
RELEASES="https://download.kde.org/stable/digikam"

# Get current and latest versions. The directory listing holds one
# directory for each version, and it does not sort them by version.
currentVersion=$(grep -Po '(?<=version = ")[^"]+' "$PKG_FILE")
listing=$(curl -fsSL "$RELEASES/")
latestVersion=$(grep -Po 'href="\K[0-9]+(\.[0-9]+)+(?=/")' <<<"$listing" | sort -V | tail -n 1) || {
  echo "digikam: $RELEASES/ does not list a version" >&2
  exit 1
}

echo "digikam: current=$currentVersion latest=$latestVersion"
if [[ $currentVersion == "$latestVersion" && $FORCE == false ]]; then
  echo "digikam is up-to-date"
  exit 0
fi

# Download the package before the edit, so a run that fails leaves the
# package file unchanged.
url="$RELEASES/$latestVersion/digiKam-$latestVersion-Qt6-MacOS-arm64.pkg"
newHash=$(nix store prefetch-file --json "$url" | jq -r '.hash')
currentHash=$(grep -Po '(?<=hash = ")[^"]+' "$PKG_FILE")

sed -i \
  -e "s|version = \"$currentVersion\"|version = \"$latestVersion\"|" \
  -e "s|$currentHash|$newHash|" \
  "$PKG_FILE"
echo "  $currentHash -> $newHash"
echo "digikam updated to $latestVersion"
