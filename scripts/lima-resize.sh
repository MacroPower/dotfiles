#!/usr/bin/env bash
# Writes the VM size of the workmux config to the Lima config of each
# workmux VM.
#
# usage: lima-resize.sh
#
# Workmux reads the size in its config only when it creates a VM. Lima
# reads the size in the lima.yaml of a VM each time the VM starts, and
# cannot change the CPUs, the memory, or the disk of a running VM. The
# script does not stop or start a VM. A stopped VM gets the size at its
# next start. For a running VM, the script prints the commands that
# restart it.
#
# `limactl edit <name>` refuses a running VM, so the script passes the
# path of the lima.yaml instead. Lima validates the config in both forms.
#
# Lima cannot shrink a disk. When the workmux config names a smaller
# disk than the VM has, the script prints a warning and applies only the
# CPUs and the memory.
set -euo pipefail

config=${XDG_CONFIG_HOME:-$HOME/.config}/workmux/config.yaml
[[ -f $config ]] || exit 0

size=$(yq -o=json -I=0 '.sandbox.lima // {} | pick(["cpus", "memory", "disk"])' "$config")
instances=$(limactl list --json)

# Prints one line for each field that differs, with the name, the
# status, and the directory of the VM, then the field, its old value,
# and its new value. limactl prints the memory and the disk in bytes.
changes=$(jq -r --argjson size "$size" '
  def bytes:
    capture("^(?<n>[0-9.]+) *(?<unit>[kmgtp]?)i?b?$"; "i")
    | (.unit | ascii_downcase) as $unit
    | (.n | tonumber) * pow(1024; {"": 0, k: 1, m: 2, g: 3, t: 4, p: 5}[$unit]);
  def gib: "\(. / pow(1024; 3) * 100 | round / 100)GiB";
  select(.name | startswith("wm-"))
  | . as $vm
  | $size | to_entries[]
  | if .key == "cpus" then
      select(.value != $vm.cpus) | [.key, $vm.cpus, .value]
    elif (.value | bytes) < $vm[.key] and .key == "disk" then
      ["shrink", ($vm.disk | gib), .value]
    else
      select((.value | bytes) != $vm[.key]) | [.key, ($vm[.key] | gib), .value]
    end
  | [$vm.name, $vm.status, $vm.dir] + .
  | @tsv
' <<<"$instances")
[[ -n $changes ]] || exit 0

# limactl writes a config that it rejects to the working directory.
workdir=$(mktemp -d)
trap 'rm -rf "${workdir:?}"' EXIT
cd "$workdir"

declare -A dirs=() statuses=() edits=()
while IFS=$'\t' read -r name status dir field old new; do
  if [[ $field == shrink ]]; then
    echo "$name: keeps its $old disk, because Lima cannot shrink it to $new" >&2
    continue
  fi
  echo "$name: $field $old -> $new"
  dirs[$name]=$dir
  statuses[$name]=$status
  [[ $field == cpus ]] || new="\"$new\""
  edits[$name]+="${edits[$name]:+ | }.$field = $new"
done <<<"$changes"

for name in "${!edits[@]}"; do
  limactl edit --tty=false --set "${edits[$name]}" "${dirs[$name]}/lima.yaml"
  if [[ ${statuses[$name]} == Stopped ]]; then
    echo "$name: gets the new size at its next start"
  else
    cat <<MSG
$name: gets the new size after a restart, which ends every session,
build, and container in the VM. When no session has work in progress, run:

  limactl stop $name && limactl start $name

MSG
  fi
done
