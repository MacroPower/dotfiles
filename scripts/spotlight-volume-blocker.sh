#!/bin/sh
# Turns off Spotlight indexing on external and network volumes.
#
# usage: spotlight-volume-blocker.sh <directory>
#
# macOS mounts these volumes in /Volumes. It also keeps a symbolic link
# to the startup volume there, such as `/Volumes/Macintosh HD`. The
# script skips each symbolic link, because Spotlight must index the
# startup volume.
#
# The launchd daemon in hosts/darwin/modules/spotlight.nix passes the
# text of this file to `/bin/sh -c`, so the script must run in the
# /bin/sh of macOS.

for vol in "$1"/*/; do
  # test follows a symbolic link when its path ends in a slash.
  if [ -d "$vol" ] && [ ! -L "${vol%/}" ]; then
    mdutil -i off "$vol"
  fi
done
