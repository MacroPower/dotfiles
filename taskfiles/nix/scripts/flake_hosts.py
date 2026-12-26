#!/usr/bin/env python3
"""Print the derivation of each host and mark the hosts that a change affects.

Usage: flake_hosts.py [--base REV] [--force] [HOST]...

The hosts are the darwin, NixOS, and home-manager configurations of the flake
in the current directory. For each host, the script prints one line with a
status, the name, and the path of the derivation. A HOST argument is the full
name of a host, such as nixos-orbstack. The status compares the host with a
base revision, which is the merge base of HEAD and master by default:

  same     the derivation does not differ from the base
  changed  the derivation differs, or the host does not evaluate at the base
  new      the base does not have the host
  removed  only the base has the host
  failed   the host does not evaluate in the working tree

The script prints the error of a failed evaluation on stderr. It exits with
status 1 when a host does not evaluate in the working tree.

Both revisions evaluate from a copy of their tree in the store. The copy does
not carry a git revision, which the darwin hosts put into
system.configurationRevision. Otherwise each commit changes every darwin
host. So the derivation of a darwin host differs from the one that
`nix eval .#...` prints.

The script evaluates one host at a time in a process of its own, because one
evaluation of every host holds all of them in memory. It records each result
in the cache directory of the user, under the key that flake-check-key.sh
prints. Every worktree of the machine reads these records, and a run that
stops early leaves the records of the hosts that it finished. Nothing removes
old records. After a garbage collection, a recorded derivation might not exist
in the store. --force then creates it again.
"""

import argparse
import json
import os
import subprocess
import sys
import tempfile
from functools import cached_property
from pathlib import Path

# Each host kind with the attribute that holds its system derivation.
HOST_KINDS = [
    ("darwinConfigurations", "config.system.build.toplevel"),
    ("nixosConfigurations", "config.system.build.toplevel"),
    ("homeConfigurations", "activationPackage"),
]

KEY_SCRIPT = Path(__file__).resolve().parent / "flake-check-key.sh"
CACHE = "Library/Caches" if sys.platform == "darwin" else ".cache"
RECORDS = Path.home() / CACHE / "dotfiles-checks/hosts"

# Evaluates to a pair of the kind and the name for each host.
LIST_HOSTS = """
let
  flake = builtins.getFlake "{source}";
  list = kind: map (name: [ kind name ]) (builtins.attrNames (flake.${kind} or { }));
in
builtins.concatMap list [ {kinds} ]
""".replace("{kinds}", " ".join(f'"{kind}"' for kind, _ in HOST_KINDS))


def resolve(flake_ref: str, *options: str) -> str:
    """Fetch a flake reference once and return its source tree in the store.

    Every later evaluation reads that copy, so git sees one fetch per revision
    instead of one per host. On the virtiofs mount inside the Lima VM, git
    sometimes reads an empty index, which makes Nix report a tree without
    flake.nix. That failure is transient, so the fetch gets one retry.
    Evaluating a store copy leaves `self.rev` unset, which only blanks
    `system.configurationRevision`.
    """
    for attempt in range(2):
        proc = subprocess.run(["nix", "flake", "metadata", "--json", *options, flake_ref], capture_output=True, text=True)
        if proc.returncode == 0:
            return json.loads(proc.stdout)["path"]
        if attempt or "does not contain a '/flake.nix' file" not in proc.stderr:
            raise subprocess.CalledProcessError(proc.returncode, proc.args, proc.stdout, proc.stderr)
    raise AssertionError("unreachable")


def run(cmd: list[str]) -> str:
    return subprocess.run(cmd, capture_output=True, text=True, check=True).stdout.strip()


class Tree:
    """The flake at a commit, or in the working tree when commit is None."""

    def __init__(self, commit: str | None, *, force: bool) -> None:
        self.commit = commit
        self.force = force
        self.key = self.read_key()

    def read_key(self) -> str:
        """Return the key of the records, or an empty string for an unknown tree."""
        proc = subprocess.run([KEY_SCRIPT, *([self.commit] if self.commit else [])], stdout=subprocess.PIPE, text=True, check=True)
        return proc.stdout.strip()

    @cached_property
    def source(self) -> str:
        """The copy of the tree in the store. It exists only after a host without a record needs it."""
        # Without the explicit commit, Nix reads the uncommitted changes too.
        source = resolve(f"git+file:.?rev={self.commit}" if self.commit else ".", "--no-update-lock-file")
        # The copy can hold a change that the key does not cover.
        if self.key and self.read_key() != self.key:
            sys.exit("hosts: the tree changed while Nix copied it; run the task again")
        return source

    def recorded(self, name: str, command: list[str]) -> str:
        """Return the output of a Nix command that evaluates this tree.

        "{source}" in an argument stands for the copy of the tree.
        """
        record = RECORDS / self.key / name
        if self.key and not self.force:
            try:
                return record.read_text()
            except OSError:
                pass
        output = run([arg.replace("{source}", self.source) for arg in command])
        if self.key:
            self.write(record, output)
        return output

    @staticmethod
    def write(record: Path, output: str) -> None:
        """Write a record in one step, so that no other run reads a part of it."""
        try:
            record.parent.mkdir(parents=True, exist_ok=True)
            with tempfile.NamedTemporaryFile("w", dir=record.parent, delete=False) as tmp:
                tmp.write(output)
            os.replace(tmp.name, record)
        except OSError as e:
            print(f"hosts: cannot record the result: {e}", file=sys.stderr)

    @cached_property
    def hosts(self) -> dict[str, str]:
        """The attribute path of the system derivation of each host, by name."""
        # Only an impure evaluation accepts a flake reference without a hash.
        output = self.recorded("hosts.json", ["nix", "eval", "--json", "--impure", "--expr", LIST_HOSTS])
        suffixes = dict(HOST_KINDS)
        return {name: f'{kind}."{name}".{suffixes[kind]}' for kind, name in json.loads(output)}

    def drv(self, name: str) -> str | None:
        """Return the derivation of a host, or None after a failed evaluation."""
        attr = f"{self.hosts[name]}.drvPath"
        try:
            return self.recorded(f"{name}.drv", ["nix", "eval", "--raw", "--no-update-lock-file", f"{{source}}#{attr}"])
        except subprocess.CalledProcessError as e:
            where = f"at {self.commit}" if self.commit else "in the working tree"
            print(f"hosts: {name} does not evaluate {where}:\n{e.stderr.strip()}", file=sys.stderr)
            return None


def compare(name: str, base: Tree, work: Tree) -> tuple[str, str]:
    """Return the status and the derivation of a host."""
    if name not in work.hosts:
        return "removed", ""
    drv = work.drv(name)
    if drv is None:
        return "failed", ""
    if name not in base.hosts:
        return "new", drv
    return "same" if base.drv(name) == drv else "changed", drv


def main() -> int:
    parser = argparse.ArgumentParser(
        prog="task nix:hosts --", description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    parser.add_argument("hosts", nargs="*", metavar="HOST", help="full name of a host to evaluate (default every host)")
    parser.add_argument("--base", metavar="REV", help="git rev to compare with (default the merge base of HEAD and master)")
    parser.add_argument("--force", action="store_true", help="evaluate again instead of reading the records")
    args = parser.parse_args()

    if args.base:
        commit = run(["git", "rev-parse", "--verify", f"{args.base}^{{commit}}"])
    else:
        commit = run(["git", "merge-base", "HEAD", "master"])
    base = Tree(commit, force=args.force)
    work = Tree(None, force=args.force)

    names = list(work.hosts | base.hosts)
    if unknown := [name for name in args.hosts if name not in names]:
        print(f"hosts: unknown host: {', '.join(unknown)}\nThe hosts are: {', '.join(names)}", file=sys.stderr)
        return 2
    selected = list(dict.fromkeys(args.hosts)) or names

    print(f"hosts: comparing with {commit}", file=sys.stderr)
    width = max(map(len, selected))
    failed = False
    for name in selected:
        status, drv = compare(name, base, work)
        failed |= status == "failed"
        print(f"{status:<7}  {name:<{width}}  {drv}".rstrip(), flush=True)
    return 1 if failed else 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except subprocess.CalledProcessError as e:
        print(f"command failed: {' '.join(map(str, e.cmd))}\n{(e.stderr or '').strip()}", file=sys.stderr)
        sys.exit(1)
