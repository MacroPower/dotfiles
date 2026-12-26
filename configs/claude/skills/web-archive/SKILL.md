---
name: web-archive
description: >-
  ALWAYS load BEFORE saving web pages, video, or audio for offline use.
---

# Web Archive

WACZ-first offline capture for the open web. Web pages, whether static,
JS-rendered, logged-in, or full crawls, go through `btrix` and land as a single
`.wacz` (the format published by the Internet Archive, Library of Congress, and
the Webrecorder ecosystem). Video and audio go through `yt-dlp`. If `btrix`
cannot script the interaction, hand off to `/playwright-cli`. If the host
cannot run `btrix`, follow [Hosts without btrix](#hosts-without-btrix).

## Decision matrix

| Input | Command | Output |
| --- | --- | --- |
| Web page (static, JS-rendered, logged-in) | `btrix page <url>` | `<slug>.wacz` |
| Web site / docs section (full crawl) | `btrix site <url> -- --pageLimit N` | `<slug>.wacz` |
| Video | `yt-dlp <url>` | `<slug>.mkv` |
| Audio, podcast feed | `yt-dlp` with the flags of [Audio extraction](references/yt-dlp.md#audio-extraction) | `<slug>.opus` |
| Multi-step interactive capture browsertrix cannot script | `/playwright-cli` | PDF / HTML / PNG |

URL-pattern heuristics, plus when to escalate from a single page to a
crawl, live in [references/decision-tree.md](references/decision-tree.md).

## Hosts without btrix

Not every host that loads this skill installs `btrix`, and `btrix` needs a
Docker daemon. Before the first capture, run
`command -v btrix && docker info`. When either command fails, use this
fallback:

- **Web page:** save a PDF and an HTML snapshot with the recipe in
  [references/playwright-handoff.md](references/playwright-handoff.md).
- **Raw `*.pdf` link:** download the file with `curl`.
- **Site crawl:** do not crawl. Tell the user that this host cannot run
  `btrix`, and offer to save single pages.

Tell the user that the fallback does not produce a WACZ, and why `btrix` did
not run.

## Output convention

The `DOTFILES_ARCHIVES_DIR` environment variable names the archives
directory of the host. Default layout:

```
$DOTFILES_ARCHIVES_DIR/<host>/<YYYY-MM-DD>-<slug>.<ext>
```

- `<host>`: the URL host preserved verbatim. Do not strip `www.` and
  do not alias-normalize (`www.example.com` remains `www.example.com`,
  `x.com` remains `x.com`, `youtu.be` remains `youtu.be`).
- `<slug>`: `slugify` applied to the page title or, when no title is
  available, the last URL path segment.
- `<ext>`: `.wacz` for web pages; `.mkv` / `.opus` for `yt-dlp`.
- Overwrite an existing archive only when the user states an explicit
  "re-archive" intent.
- Override: when the user explicitly names a directory ("save to this
  repo", "save here"), use that instead.

Logged-in profiles persist at `$DOTFILES_ARCHIVES_DIR/<host>/profiles/profile.tar.gz`
and are reused across crawls.

## Tools

| Tool | Reference |
| --- | --- |
| `btrix` wrapper around `browsertrix-crawler` (WACZ for web pages, including site crawls and logged-in captures) | [references/browsertrix-wacz.md](references/browsertrix-wacz.md) |
| `yt-dlp` (video, audio, podcast feeds) | [references/yt-dlp.md](references/yt-dlp.md) |
| `/playwright-cli` (narrow fallback for interactions browsertrix cannot script, and for hosts without `btrix`) | [references/playwright-handoff.md](references/playwright-handoff.md) |

Each reference holds the canonical invocation, flag reference, and
per-host recipes. Do not restate them here.

## Handing off to playwright-cli

`btrix` handles single-page WACZ, full-site WACZ, and logged-in
captures. On a host that can run `btrix`, hand off to `/playwright-cli`
only when the interaction itself is the thing `btrix` cannot script.
Such interactions are multi-step navigation, PDF rendering of an
already-interactive page, single-element screenshots, and per-element
interaction before capture. Recipe:
[references/playwright-handoff.md](references/playwright-handoff.md).
