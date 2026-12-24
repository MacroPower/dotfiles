#!/usr/bin/env bash
# Updates pkgs/marksman-bin.nix to the latest release of marksman.
# pkgs/marksman-bin-update-test.sh tests this script.
set -euo pipefail

FORCE=false
for arg in "$@"; do
  case $arg in
  -f | --force) FORCE=true ;;
  esac
done

DIRNAME=$(dirname "$0")
PKG_FILE="$DIRNAME/marksman-bin.nix"
REPO="artempyanykh/marksman"

# Get current and latest versions. The version is the tag of the release,
# which is a date without a `v` prefix.
currentVersion=$(grep -Po '(?<=version = ")[^"]+' "$PKG_FILE")
latestVersion=$(gh release view --repo "$REPO" --json tagName -q '.tagName')

echo "marksman: current=$currentVersion latest=$latestVersion"
if [[ $currentVersion == "$latestVersion" && $FORCE == false ]]; then
  echo "marksman is up-to-date"
  exit 0
fi

# Edit a copy of the package file. The script puts the copy in place only
# after every download succeeded, so a run that fails leaves the package
# file unchanged.
workDir=$(mktemp -d)
trap 'rm -rf "$workDir"' EXIT
newPkgFile="$workDir/marksman-bin.nix"
cp "$PKG_FILE" "$newPkgFile"

# Update hashes for each platform
declare -A platforms=(
  ["aarch64-darwin"]="marksman-macos"
  ["aarch64-linux"]="marksman-linux-arm64"
  ["x86_64-linux"]="marksman-linux-x64"
)

for nix_system in "${!platforms[@]}"; do
  url="https://github.com/$REPO/releases/download/${latestVersion}/${platforms[$nix_system]}"
  newHash=$(nix store prefetch-file --json "$url" | jq -r '.hash')
  currentHash=$(grep -A2 "\"$nix_system\"" "$newPkgFile" | grep -Po '(?<=hash = ")[^"]+')
  sed -i "s|$currentHash|$newHash|" "$newPkgFile"
  echo "  $nix_system: $currentHash -> $newHash"
done

# Update version
sed -i "s|version = \"$currentVersion\"|version = \"$latestVersion\"|" "$newPkgFile"

cp "$newPkgFile" "$PKG_FILE"
echo "marksman updated to $latestVersion"
