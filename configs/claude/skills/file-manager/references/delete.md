# Delete

Removing files safely.

## gomi (safer rm)

```bash
gomi <file>  # send file to trash
gomi <dir>/  # send directory to trash
```

gomi follows the XDG trash spec on every OS, macOS included.
Home-manager manages its config at `~/.config/gomi/config.yaml`.
gomi picks the trash by the filesystem that holds the file:

- Same filesystem as the home trash: `$XDG_DATA_HOME/Trash`, else `~/.local/share/Trash`.
  On macOS this trash is not Finder's `~/.Trash`, so Finder does not list the file and cannot put it back.
- Another filesystem: `$topdir/.Trash/$uid` or `$topdir/.Trash-$uid` at the root of that mount, when one of them already exists.
  gomi does not create either directory.
- Any other file: the home trash when `home_fallback` is on.
  The dev container turns it off, so there gomi refuses the file.

Each trash holds `files/`, with the trashed files, and `info/`, with one `<name>.trashinfo` per file.
The `Path=` line of a `.trashinfo` holds the original path, percent-encoded.
In a trash at the root of a mount, that path is relative to the mount.

Caveats:
- `-r`, `-R`, `-i`, and `-d` parse but do nothing, and gomi always recurses.
- `-f` ignores nonexistent files, as `rm -f` does, and skips the confirmation of `--prune`.
  A file that exists but that gomi cannot move still fails.
- gomi refuses each path in `forbidden_paths` of the config and everything under it, such as `/usr` and the trash directories.
  The entry `/` matches only `/` itself.
  The entries for `/etc` and `/var` set `recursive: false`, so gomi refuses each of those directories but trashes the files in it.
- To restore a file, move it from `files/` back to the `Path=` of its `.trashinfo`, then delete the `.trashinfo`.
  Do not use `gomi -b`, because it opens an interactive picker.

## Recipes

### Find and remove duplicate files

See [dedupe.md](dedupe.md).

### Find and remove empty subdirectories

```bash
czkawka_cli empty-folders -d src/                    # report only
czkawka_cli empty-folders -d src/ -y                 # move to trash
fd -t d . src/ -x rmdir {} 2>/dev/null               # portable, refuses non-empty
```

The `fd` form is safe by `rmdir`'s refusal to remove non-empty dirs;
prefer `czkawka_cli` on huge trees where the per-dir fork cost adds up.
