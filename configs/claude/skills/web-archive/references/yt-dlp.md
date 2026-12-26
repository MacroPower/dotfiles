# yt-dlp (video / audio)

`yt-dlp` is the only correct tool for raw video/audio capture. WACZ
wraps full HTTP fidelity, which is useful for the page surrounding a
video but terrible at storing a long media file -- the WARC bloats
and replay tools mis-handle large `Range` requests.

The user's global config at `~/.config/yt-dlp/config` already sets
the archival defaults: max-resolution sort, mkv container (merge +
remux), embedded metadata / thumbnail / chapters / English subs,
SponsorBlock chapter marks, sane network retries, and output rooted
at `$DOTFILES_ARCHIVES_DIR/<host>/<YYYY-MM-DD>-<title>.<ext>` with
`--restrict-filenames` applied. **Everything below is overrides for
when those defaults are wrong.** For the common case just supply the
URL.

## Canonical invocation

```bash
yt-dlp <url>
```

## Format overrides

The `-S` sort of the global config ranks the formats by resolution,
frame rate, HDR, and codec. To cap the resolution or to pin a format,
pass `-f`. The sort still ranks the formats that a selector such as
`bv*[height<=1080]+ba/b` matches. So a cap keeps the codec preference of
the config, and it does not need a codec filter:

```bash
# Cap at 1080p
yt-dlp -f 'bv*[height<=1080]+ba/b' <url>

# Cap at 720p
yt-dlp -f 'bv*[height<=720]+ba/b' <url>

# Pick a specific format ID (find them with -F)
yt-dlp -F <url>
yt-dlp -f 137+140 <url>
```

`-f` accepts a `/`-separated chain of fallbacks. Each candidate is a
single format spec or a `bv*+ba` combination (best video, best audio).

## Audio extraction

```bash
yt-dlp -x --audio-format opus --remux-video 'mkv>mkv' --no-embed-subs \
  --ppa 'Metadata+ffmpeg_o:-map -0:v' <url>
```

`-x` (alias `--extract-audio`) demuxes audio and converts to
`--audio-format` (`opus`, `m4a`, `mp3`, `flac`, `wav`, `vorbis`,
`aac`, `best`). `opus` is the smallest modern lossy choice; `m4a` is
the friendliest for Apple devices. yt-dlp saves `vorbis` as `.ogg` and
`aac` as `.m4a`.

Pass these two flags with every audio format, because the global
config breaks audio files without them:

- `--remux-video 'mkv>mkv'` replaces the `--remux-video mkv` of the
  config, which wraps the extracted audio in an mkv file. The rule
  applies only to mkv files, so yt-dlp does not remux the audio.
- `--no-embed-subs` prevents an error with `m4a`, `aac`, and `best`,
  because yt-dlp cannot add metadata to an `.m4a` file with embedded
  subtitles. yt-dlp saves the subtitles as `.vtt` files beside the audio.

Pass `--ppa 'Metadata+ffmpeg_o:-map -0:v'` only when yt-dlp saves an
`.opus` or a `.flac` file, which `best` can also do. The flag removes
the cover of the earlier run before yt-dlp embeds the cover again.
Without the flag, a second run on the same `.opus` file exits 1 and
leaves an empty `.temp.opus` file, and a second run on the same `.flac`
file adds a second copy of the cover. With other formats, leave the flag
out. It also deletes a cover that the site embedded in the audio file,
and yt-dlp adds a cover only when the site offers a thumbnail.

With `--audio-format wav`, also pass `--no-embed-thumbnail`, because
yt-dlp cannot embed a thumbnail in a `.wav` file and exits 1.

## Playlists, channels, podcast feeds

The default `-o` template doesn't carry playlist hierarchy. Override
the template and cap with `--playlist-end`:

```bash
# Playlist, cap at first 25
yt-dlp --playlist-end 25 \
  -o "$DOTFILES_ARCHIVES_DIR/%(webpage_url_domain)s/%(playlist_title)s/%(playlist_index)03d-%(title)s.%(ext)s" \
  <playlist-url>

# Channel, cap at most recent 10 uploads
yt-dlp --playlist-end 10 \
  -o "$DOTFILES_ARCHIVES_DIR/%(webpage_url_domain)s/%(uploader)s/%(upload_date>%Y-%m-%d)s-%(title)s.%(ext)s" \
  <channel-url>

# Podcast RSS feed (audio)
yt-dlp -x --audio-format opus --remux-video 'mkv>mkv' --no-embed-subs \
  --ppa 'Metadata+ffmpeg_o:-map -0:v' \
  -o "$DOTFILES_ARCHIVES_DIR/%(webpage_url_domain)s/%(playlist_title)s/%(upload_date>%Y-%m-%d)s-%(title)s.%(ext)s" \
  <rss-url>
```

`--playlist-end N` is shorthand for `--playlist-items :N`;
`--playlist-items` also accepts arbitrary slices (`1,3,5-10,15`).

## SponsorBlock

The config marks chapters non-destructively. To actually cut segments
out of the file:

```bash
yt-dlp --sponsorblock-remove sponsor,selfpromo,interaction <url>
```

Categories: `sponsor`, `intro`, `outro`, `selfpromo`, `interaction`,
`preview`, `music_offtopic`, `filler`.

When you run `--sponsorblock-remove` again on the same video, such as to
retry a failed subtitle track, pass `--force-overwrites`. The flag downloads
the uncut video and the subtitles again. Without the flag, yt-dlp can cut the
video again and delete content that is not in a SponsorBlock segment. yt-dlp
then exits 0 without a warning. The second cut happens when the run embeds a
subtitle track that has no `.vtt` file from the earlier run:

- The track failed in the earlier run.
- `--sub-langs` adds the track.
- Someone deleted the `.vtt` file.

## Subtitle overrides

Config defaults write + embed English (manual + auto). A video run leaves
the mkv, which embeds the subtitles, and one `.vtt` file for each track
beside it, such as `<title>.en-US.vtt`.

Do not delete the `.vtt` files, because a second run on the same video reads
them instead of downloading the tracks again. Without the files, when only
some of the tracks download, yt-dlp replaces every embedded track with these
tracks, so the mkv loses the others. A run with `--force-overwrites` downloads
every track again, so it can lose a track in the same way.

The defaults leave out the translations that YouTube generates from manual
tracks in other languages, such as `en-de`, because YouTube can answer these
requests with HTTP 429. When the speech is not in English, the automatic `en`
track is still a translation that YouTube generates from the automatic
captions.

When a subtitle track fails, yt-dlp prints a warning, saves the video without
that track, and exits 0. Read the output for `Unable to download video
subtitles`, and tell the user which tracks are missing.

Common overrides:

```bash
# All languages
yt-dlp --sub-langs all <url>

# Also the English translations of the manual tracks
yt-dlp --extractor-args "youtube:skip=" <url>

# Only separate .vtt files, without embedded subtitles
yt-dlp --write-subs --no-embed-subs --sub-langs en <url>
```

## Cookies from browser

```bash
yt-dlp --cookies-from-browser firefox <url>
yt-dlp --cookies-from-browser 'chrome:Default' <url>
yt-dlp --cookies-from-browser safari <url>
```

Reads the live browser cookie jar without an export step. Supported
browsers: `brave`, `chrome`, `chromium`, `edge`, `firefox`, `opera`,
`safari`, `vivaldi`, `whale`. The optional `:<profile>` suffix selects
a specific profile directory.

Use this for any site with an age-gate, paywall, or member-only feed.

## Download archive

```bash
yt-dlp --download-archive "$DOTFILES_ARCHIVES_DIR/<host>/.archive.txt" <url>
```

`--download-archive` records each downloaded video in a flat text file.
On the next run, yt-dlp skips entries already archived.

The config sets `--ignore-errors`, so the archive also records a video that
lost a subtitle track or whose postprocessor failed, such as the remux to
mkv. A later run then skips that video and exits 0. When the output shows an
`ERROR` line or `Unable to download video subtitles`, retry the video:

1. Delete its line, `<extractor> <id>`, such as `youtube BaW_jenozKc`, from
   the archive file.
2. Run the command again with `--force-overwrites`. Without this flag,
   yt-dlp uses the file that the failed run left, and the remux of that file
   can fail again.

To leave a video with a failed postprocessor out of the archive, pass
`--no-abort-on-error`. A failed subtitle track then stops that video before
its download.

## Per-host filename overrides

Tweets often lack a `title`, so fall back to `uploader` + `id`:

```bash
yt-dlp -o "$DOTFILES_ARCHIVES_DIR/%(webpage_url_domain)s/%(upload_date>%Y-%m-%d)s-%(uploader)s-%(id)s.%(ext)s" <url>
```

## Common gotchas

- The default `-o` uses `%(upload_date>%Y-%m-%d)s`. Videos with no
  upload date (rare on YouTube, common on Vimeo / Twitter) produce
  `NA-<title>.<ext>`. Override `-o` if you want a different fallback.
- A `youtube:` value of `--extractor-args` replaces the one of the global
  config. To keep the translated subtitles out, add `skip=translated_subs`
  to yours, such as
  `--extractor-args "youtube:player_client=web;skip=translated_subs"`.
- Live streams need `--live-from-start` to capture from the beginning
  rather than from the moment yt-dlp connects.
- Geo-blocked content can be unblocked with `--geo-bypass` or
  `--geo-bypass-country <CC>`, but neither helps when the host
  fingerprints by IP rather than headers.
- `--ignore-config` disables loading the user config file. Rarely
  useful but exists if a one-off must run with vanilla defaults.
