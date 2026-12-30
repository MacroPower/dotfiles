#!/usr/bin/env bash
# Prints the macOS updates that the last background check found.
#
# usage: macos-updates.sh
#
# macOS stores the result of each background check in the preferences of
# com.apple.SoftwareUpdate. The script reads that result, so it does not
# need the network. `softwareupdate --list` asks Apple instead, which
# takes longer. The script prints nothing when the result does not hold
# an update.
set -euo pipefail

domain=/Library/Preferences/com.apple.SoftwareUpdate

# defaults fails when the key does not exist.
updates=$(defaults read "$domain" RecommendedUpdates 2>/dev/null) || exit 0

# defaults quotes only the values that hold special characters, such as
# a space. The name of a macOS update already holds its version, and the
# name of another update, such as Safari, does not.
names=$(awk '
  function value(line) {
    sub(/^[^=]*= "?/, "", line)
    sub(/"?;$/, "", line)
    return line
  }
  /^ *"Display Name" = / { name = value($0) }
  /^ *"Display Version" = / { version = value($0) }
  /^ *}/ {
    if (name != "")
      print "  " name (version == "" || index(name, version) ? "" : " " version)
    name = version = ""
  }
' <<<"$updates")
[[ -n $names ]] || exit 0

cat <<MSG
macOS updates are available:

$names

To install one, run \`task macos:updates\` to print the labels, then run
\`task macos:install -- "<label>"\`.
MSG
