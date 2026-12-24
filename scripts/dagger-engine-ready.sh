#!/usr/bin/env bash
# Fails with a hint when DAGGER_ENGINE names a Unix socket that no
# engine accepts connections on.
#
# usage: dagger-engine-ready.sh
#
# On a macOS host with the workmux VM, Claude Code sets DAGGER_ENGINE to
# the socket that Lima forwards from the hardened Dagger engine of that
# VM (hosts/nixos/dagger-sandbox-engine.nix). Lima serves the socket
# only while the VM runs. Without the VM, a dagger command fails with a
# connection error that does not name the VM. The probe connects to
# the socket, because a Lima process that crashes leaves the socket
# file behind, and a connection to that file fails. The script exits 0
# without a probe when DAGGER_ENGINE is empty or names another kind of
# engine.
set -euo pipefail

engine=${DAGGER_ENGINE:-}
[[ $engine == unix://* ]] || exit 0
socket=${engine#unix://}

if nc -zU "$socket" 2>/dev/null; then
  exit 0
fi

cat >&2 <<EOF
dagger-engine-ready: no Dagger engine accepts connections on $socket,
which DAGGER_ENGINE names.

Start the workmux VM that serves the engine, such as with
\`limactl start <name>\` for the wm-<hash> instance that \`limactl list\`
shows. A command that runs outside the sandbox can use the default
engine instead, with an empty DAGGER_ENGINE, such as
\`DAGGER_ENGINE= task check:ci\`.
EOF
exit 1
