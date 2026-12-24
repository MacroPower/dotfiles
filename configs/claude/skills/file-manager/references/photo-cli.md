# photo-cli reference

EXIF-driven photo organizer. `copy` and `archive` write to `--output` and
do not change the source. The exception is `archive --delete-on-source`
(`-f`), which deletes each source photo that it archives. Project:
<https://github.com/photo-cli/photo-cli>, docs: <https://photocli.com>.

## Subcommands

| Verb | What it does |
| --- | --- |
| `copy` | Copy photos into a new folder hierarchy named by EXIF date/address. |
| `info` | Dump EXIF (date, coordinates, reverse-geocoded address) to a CSV report. |
| `archive` | Copy photos into `<year>/<month>/<day>` folders and index them in a SQLite database. Incremental. |
| `list` | List the albums and photos of an archive. On macOS, it opens the listed photos in Preview unless you pass `--raw` (`-r`), which prints their paths. When the output is not a terminal, it splits each path longer than 80 columns across lines. |
| `mcp` | Start an MCP server over stdio that queries the database of an archive. |
| `address` | Print the reverse-geocoded address for a single photo. |
| `settings` | Print the value of every setting, or of one setting with `-k <Name>`. |

Run `photo-cli help <verb>` for the full flag set on each.

## Settings

Default supported extensions: `jpg`, `jpeg`, `heic`, `png`, `hif`. A `.mov`
file with the same base name as a photo, such as the video of an iPhone
Live Photo, is a companion file. photo-cli ignores every other file,
including a video without a photo.

`copy` copies each companion alongside its photo. `archive` copies a
companion only together with a photo that it adds, so it can leave out a
video in these cases:

- Of several byte-identical photos, `archive` keeps one. It leaves out the
  companions of the others and still reports success, even when the photo
  that it keeps has no companion.
- When the archive already holds a photo without its companion, `archive`
  does not add the companion. The run fails with error code 27
  (`FileVerifyErrors`).

Never run `photo-cli settings` with `-v` or `-r`. Both fail with an
unhandled exception, because they write to the Nix store. Set an
environment variable with the name of the setting instead:

```bash
DateFormatWithDay=yyyyMMdd photo-cli copy ...
```

A list setting takes one variable for each element, counted from 0. The
default of `SupportedExtensions` fills the elements 0 to 4, so element 5
adds an extension:

```bash
SupportedExtensions__5=dng photo-cli copy ...
CompanionExtensions__0=mov CompanionExtensions__1=mp4 photo-cli copy ...
```

To change a setting for every run, set `dotfiles.photo-cli.settings` in the
dotfiles repository. `mcp` ignores the variables, so pass it the archive
folder as `--input` and a database outside that folder as
`--custom-database-path`.

## Key flags (`copy`)

| Long | Short | Purpose |
| --- | --- | --- |
| `--input` | `-i` | Source folder (default: cwd). Never modified. |
| `--output` | `-o` | Destination folder. Must be empty or absent. |
| `--process-type` | `-f` | Folder strategy: `SubFoldersPreserveFolderHierarchy` (2), `FlattenAllSubFolders`, etc. |
| `--naming-style` | `-s` | File naming pattern: `DateTimeWithSecondsAddress` (8), `DayAddress`, etc. |
| `--folder-append` | `-a` | Decorate folder names: `DayRange` (4), `FirstYearMonthDay`, `FirstYearMonth`, `FirstYear`, `MatchingMinimumAddress`. |
| `--folder-append-location` | `-p` | `Prefix` (1) or `Suffix` for the folder decoration. |
| `--number-style` | `-n` | Suffix style for duplicate timestamps: `PaddingZeroCharacter` (2), etc. |
| `--reverse-geocode` | `-e` | Provider: `OpenStreetMapFoundation` (2), `BigDataCloud` (1), `GoogleMaps` (3), `LocationIq` (5). |
| `--openstreetmap-properties` | `-r` | OSM admin levels to use, space-separated. For example, `country city town suburb`. |
| `--no-coordinate` | `-c` | Action for photos with no GPS: `Continue` (0), `PreventProcess` (1), `DontCopyToOutput` (2), `InSubFolder` (3). |
| `--no-taken-date` | `-t` | Action for photos with no date: `Continue` (0), `PreventProcess` (1), `DontCopyToOutput` (2), `InSubFolder` (3), `AppendToEndOrderByFileName` (4), `InsertToBeginningOrderByFileName` (5). |
| `--verify` | `-v` | Verify each copy with SHA1; writes `sha1.lst`. |

`info` and `archive` share `-i`, `-o`, `-e`, `-r`, `-c`, `-t`, but their
`-c` and `-t` accept only `Continue` (0) and `PreventProcess` (1). The
`--output` of `info` is a file that ends in `.csv`.

**Beware:** some short flags have another meaning in another verb, so never
paste the short flags of `copy` into another verb.

- `-a` means `--folder-append` for `copy`, `--all-folders` for `info`, and
  `--album-name` for `archive`.
- `-f` means `--process-type` for `copy`, but `--delete-on-source` for
  `archive`. `archive -f 2` deletes source photos.

## Reverse-geocode providers

The default is `Disabled` (0), so pass `--reverse-geocode` to get addresses.
`copy`, `info`, and `archive` also require the flag that selects the parts
of the address. The flag is `-r` for `OpenStreetMapFoundation` and
`LocationIq`, `--bigdatacloud-levels` (`-u`) for `BigDataCloud`, and
`--googlemaps-types` (`-m`) for `GoogleMaps`.

| Provider | API key | Rate limit | Use when |
| --- | --- | --- | --- |
| `OpenStreetMapFoundation` (2) | none | 1 req/sec | First choice. No setup, fine for personal libraries. |
| `BigDataCloud` (1) | yes | 50k/month | Larger libraries with a free key. |
| `GoogleMaps` (3) | yes | paid | Best precision, paid. |
| `LocationIq` (5) | yes | 5k/day | Free tier, good street-level detail. |

The API keys go in the environment variables
`PHOTO_CLI_BIG_DATA_CLOUD_API_KEY`, `PHOTO_CLI_GOOGLE_MAPS_API_KEY`, and
`PHOTO_CLI_LOCATIONIQ_API_KEY`. OpenStreetMap does not need a key.

## Idiomatic invocations

Inspect EXIF for everything under a directory before doing anything:

```bash
photo-cli info \
  --all-folders \
  --reverse-geocode OpenStreetMapFoundation \
  --openstreetmap-properties country city town suburb \
  --input ~/Downloads/photos \
  --output ~/Downloads/photos-report.csv
```

Organize into `<date-range>-<original-folder>/<datetime>-<address>.jpg`,
preserving the source tree (the README's headline example):

```bash
photo-cli copy \
  --input ~/Downloads/photos \
  --output ~/Pictures/sorted \
  --process-type SubFoldersPreserveFolderHierarchy \
  --naming-style DateTimeWithSecondsAddress \
  --folder-append DayRange \
  --folder-append-location Prefix \
  --number-style PaddingZeroCharacter \
  --reverse-geocode OpenStreetMapFoundation \
  --openstreetmap-properties country city town suburb \
  --no-coordinate InSubFolder \
  --no-taken-date InSubFolder \
  --verify
```

Same command, short aliases:

```bash
photo-cli copy -i ~/Downloads/photos -o ~/Pictures/sorted \
  -f 2 -s 8 -a 4 -p 1 -n 2 \
  -e 2 -r country city town suburb \
  -c 3 -t 3 -v
```

Flatten everything into `<country>/<city>/<suburb>/<day>-<address>.jpg`.
photo-cli leaves out each part that the address lacks, such as the town of
a photo in a city:

```bash
photo-cli copy \
  --input ~/Downloads/photos \
  --output ~/Pictures/by-place \
  --process-type FlattenAllSubFolders \
  --group-by AddressHierarchy \
  --naming-style DayAddress \
  --reverse-geocode OpenStreetMapFoundation \
  --openstreetmap-properties country city town suburb \
  --number-style OnlySequentialNumbers \
  --no-taken-date AppendToEndOrderByFileName \
  --no-coordinate InSubFolder
```

## Workflow tips

- Run `info` first to verify the EXIF actually contains what you expect.
- Before you delete the source, list the source files that the output
  lacks. `copy` and `archive` leave out every file that is not a supported
  photo or its companion, such as a video without a photo, and `archive`
  can also leave out a companion. This command compares the contents and
  prints each source file without an identical copy in the output:

  ```bash
  join -v 1 \
    <(fd -u -t f . src/ -x sha1sum | sort -k1,1) \
    <(fd -u -t f . sorted/ -x sha1sum | sort -k1,1)
  ```

- Use `--verify` for important libraries (extra SHA1 pass, writes `sha1.lst`).
- For a library that grows, use `archive` instead of repeating `copy`.
  `archive` adds only the photos that the archive lacks, but `copy` fails
  when the output folder is not empty.
- To get the whole paths of archived photos in a script, query the database
  instead of `list --raw`. `Path` is relative to the archive folder:

  ```bash
  sqlite3 -readonly archive/photo-cli.sqlite3 \
    'SELECT Path FROM Photos WHERE Year = 2024'
  ```

- Pipe the `info` CSV into `jq`, `awk`, or a spreadsheet to cross-check
  what got geocoded vs. what didn't.
- With `InSubFolder`, `copy` puts photos without a date, a coordinate, or
  both into subfolders named `no-photo-taken-date`, `no-address`, and
  `no-address-and-no-photo-taken-date`. Triage those by hand.
- The wrapped `photo-cli` emits dashed timestamps
  (`yyyy-MM-dd_HH-mm-ss`); the home-manager module sets the four
  `Date*Format*` env vars at wrap time. See
  [naming.md](naming.md#photo-cli-round-trip) for the lowercase
  post-processing.
