#!/usr/bin/env python3
"""Check the pkg:update task against the update scripts in pkgs/.

Usage: check-pkg-update.py [REPO_ROOT]

An update script is a file that matches pkgs/*-update.sh. The check fails
in each of these cases:

- The SCRIPTS variable of the pkg:update task in
  taskfiles/nix/Taskfile.yaml does not list an update script. The package
  of that script then remains at an old version.
- SCRIPTS lists a script that the repository does not hold. Every run of
  the task then fails.
- An entry of SCRIPTS is not of the form `pkgs/<name>-update.sh`.
- The repository does not hold a package file of an update script. The
  package files of pkgs/<name>-update.sh are pkgs/<name>.nix and each
  pkgs/<file>.nix that the script names as `$DIRNAME/<file>.nix`.
- A file that matches pkgs/*.nix pins a version, and it is not a package
  file of an update script. A file pins a version when a line of it is of
  the form `version = "<text>";`.

The check does not see a package file that a script names in another way,
or a version that a file pins in another form, such as a commit.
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

ENTRY_RE = re.compile(r"pkgs/[^/\s]+-update\.sh")

# A path that a script builds from DIRNAME, which holds its own directory.
# Braces can surround the name, and a double quote can precede the slash.
PACKAGE_FILE_RE = re.compile(r"\$(?:DIRNAME|\{DIRNAME\})\"?/([\w.+-]+\.nix)(?![\w.+-])")

# A line that sets the version of a package to a literal. A version that
# holds an antiquotation comes from another value, so the line does not
# pin it.
PINNED_VERSION_RE = re.compile(r"^\s*version = \"(?:(?!\$\{)[^\"])+\";", re.MULTILINE)


def check_task(entries: object, scripts: set[str]) -> list[str]:
    """Return each difference between the entries of SCRIPTS and scripts."""
    if not isinstance(entries, list):
        return [f"{TASKFILE} does not define the {TASK} task with a SCRIPTS list"]

    faults = []
    listed = set()
    for entry in entries:
        if isinstance(entry, str) and ENTRY_RE.fullmatch(entry):
            listed.add(entry)
        else:
            faults.append(
                f"the {TASK} task holds the entry {entry!r}, "
                "want a string of the form `pkgs/<name>-update.sh`"
            )

    faults += [f"the {TASK} task does not run {s}" for s in sorted(scripts - listed)]
    faults += [
        f"the {TASK} task runs {s}, which the repository does not hold"
        for s in sorted(listed - scripts)
    ]
    return faults


def package_files(root: Path, script: str) -> set[str]:
    """Return the package files of script."""
    text = (root / script).read_text()
    files = {script.removesuffix("-update.sh") + ".nix"}
    return files | {f"pkgs/{name}" for name in PACKAGE_FILE_RE.findall(text)}


def check_package_files(root: Path, scripts: set[str]) -> list[str]:
    """Return each package file that root lacks or that no script updates."""
    faults = []
    updated = set()
    for script in sorted(scripts):
        files = package_files(root, script)
        updated |= files
        faults += [
            f"{script} updates {file}, which the repository does not hold"
            for file in sorted(files)
            if not (root / file).is_file()
        ]

    pinned = {
        str(p.relative_to(root))
        for p in root.glob("pkgs/*.nix")
        if PINNED_VERSION_RE.search(p.read_text())
    }
    faults += [
        f"{file} pins a version, but no update script updates it"
        for file in sorted(pinned - updated)
    ]
    return faults


def main() -> int:
    root = Path(sys.argv[1]) if len(sys.argv) > 1 else Path(__file__).resolve().parents[3]
    entries = json.loads(
        subprocess.run(
            ["yq", "-o=json", f'.tasks["{TASK}"].vars.SCRIPTS', str(root / TASKFILE)],
            check=True,
            stdout=subprocess.PIPE,
            text=True,
        ).stdout
    )
    scripts = {str(p.relative_to(root)) for p in root.glob("pkgs/*-update.sh")}

    faults = check_task(entries, scripts) + check_package_files(root, scripts)
    for fault in faults:
        print(f"check-pkg-update: {fault}", file=sys.stderr)
    return 1 if faults else 0


if __name__ == "__main__":
    sys.exit(main())
