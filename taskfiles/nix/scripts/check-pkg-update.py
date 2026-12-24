#!/usr/bin/env python3
"""Check the pkg:update task against the update scripts in pkgs/.

Usage: check-pkg-update.py [REPO_ROOT]

An update script is a file that matches pkgs/*-update.sh. The check fails
in each of these cases:

- The pkg:update task of taskfiles/nix/Taskfile.yaml does not run an
  update script. The package of that script then remains at an old version.
- The task runs a script that the repository does not hold. Task stops at
  that command, so it never runs the scripts after it.
- An entry of the task is not of the form `bash pkgs/<name>-update.sh`.
- The repository does not hold a package file of an update script. The
  package files of pkgs/<name>-update.sh are pkgs/<name>.nix and each
  pkgs/<file>.nix that the script names as `$DIRNAME/<file>.nix`.

The check does not see a package file that a script names in another way.
One run reports every fault. The script reads the Taskfile with yq, which
devbox.json provides.
"""

import json
import re
import subprocess
import sys
from pathlib import Path

TASKFILE = "taskfiles/nix/Taskfile.yaml"
TASK = "pkg:update"

COMMAND_RE = re.compile(r"bash (pkgs/[^/\s]+-update\.sh)")

# A path that a script builds from DIRNAME, which holds its own directory.
# Braces can surround the name, and a double quote can precede the slash.
PACKAGE_FILE_RE = re.compile(r"\$(?:DIRNAME|\{DIRNAME\})\"?/([\w.+-]+\.nix)(?![\w.+-])")


def check_task(cmds: object, scripts: set[str]) -> list[str]:
    """Return each difference between the entries of the task and scripts."""
    if not isinstance(cmds, list):
        return [f"{TASKFILE} does not define the {TASK} task with a cmds list"]

    faults = []
    listed = set()
    for cmd in cmds:
        match = COMMAND_RE.fullmatch(cmd) if isinstance(cmd, str) else None
        if match:
            listed.add(match[1])
        else:
            faults.append(
                f"the {TASK} task holds the entry {cmd!r}, "
                "want a string of the form `bash pkgs/<name>-update.sh`"
            )

    faults += [f"the {TASK} task does not run {s}" for s in sorted(scripts - listed)]
    faults += [
        f"the {TASK} task runs {s}, which the repository does not hold"
        for s in sorted(listed - scripts)
    ]
    return faults


def check_package_files(root: Path, scripts: set[str]) -> list[str]:
    """Return each package file of scripts that root does not hold."""
    faults = []
    for script in sorted(scripts):
        text = (root / script).read_text()
        files = {script.removesuffix("-update.sh") + ".nix"}
        files |= {f"pkgs/{name}" for name in PACKAGE_FILE_RE.findall(text)}
        faults += [
            f"{script} updates {file}, which the repository does not hold"
            for file in sorted(files)
            if not (root / file).is_file()
        ]
    return faults


def main() -> int:
    root = Path(sys.argv[1]) if len(sys.argv) > 1 else Path(__file__).resolve().parents[3]
    cmds = json.loads(
        subprocess.run(
            ["yq", "-o=json", f'.tasks["{TASK}"].cmds', str(root / TASKFILE)],
            check=True,
            stdout=subprocess.PIPE,
            text=True,
        ).stdout
    )
    scripts = {str(p.relative_to(root)) for p in root.glob("pkgs/*-update.sh")}

    faults = check_task(cmds, scripts) + check_package_files(root, scripts)
    for fault in faults:
        print(f"check-pkg-update: {fault}", file=sys.stderr)
    return 1 if faults else 0


if __name__ == "__main__":
    sys.exit(main())
