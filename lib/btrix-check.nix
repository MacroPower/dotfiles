# Builds the flake check `btrix`. `guest` is the home-manager
# configuration of the terrarium VM. The evaluation of the check fails
# when the VM does not install btrix, because the web-archive skill of
# Claude Code captures web pages with it.
#
# The build cannot reach a Docker daemon. So the check runs the wrapper
# of home/btrix.nix with a test docker, which writes a small WACZ in
# place of the crawler. The check does not test the image of the
# crawler. After you change the image tag, also run
# `btrix page https://example.com/` from the new build on a host with
# Docker. The check fails in each of these cases:
#
# - `btrix page` or `btrix site` does not move the WACZ to
#   <archivesDir>/<host>/<date>-<slug>.wacz, or does not print that path.
# - `btrix page` or `btrix site` does not pass the URL and its scope to
#   the crawler.
# - `btrix page` or `btrix site` runs the crawler, succeeds, or changes
#   the earlier WACZ when a WACZ with the same date and slug exists.
# - `btrix page` succeeds although the crawler fails.
# - `btrix page` or `btrix validate` accepts a WACZ with a file or a
#   datapackage.json that does not match its hash, a WACZ that lacks a
#   file of its datapackage.json, or a WACZ without a WARC file. The
#   missing file can be an empty file, whose hash equals the hash of the
#   output of a failed unzip.
# - `btrix validate` accepts a file that is not a ZIP archive.
{
  pkgs,
  lib,
  guest,
}:
let
  hasBtrix = lib.any (package: lib.getName package == "btrix") guest.home.packages;

  # Writes the WACZ that the crawler generates from the arguments of
  # `docker run`. TEST_FAULT names the fault that it puts in the WACZ.
  testDocker = pkgs.writers.writePython3Bin "docker" { flakeIgnore = [ "E501" ]; } ''
    import hashlib
    import json
    import os
    import pathlib
    import sys
    import zipfile

    args = sys.argv[1:]
    fault = os.environ.get("TEST_FAULT", "")
    pathlib.Path(os.environ["TEST_ARGS"]).write_text(" ".join(args))
    if fault == "crawler":
        sys.exit(9)


    def digest(data):
        return "sha256:" + hashlib.sha256(data).hexdigest()


    slug = args[args.index("--collection") + 1]
    url = args[args.index("--url") + 1]
    crawls = next(a.removesuffix(":/crawls/") for a in args if a.endswith(":/crawls/"))
    files = {
        "archive/rec-0.warc.gz": b"warc",
        "indexes/index.cdxj": b"index",
        "pages/pages.jsonl": url.encode(),
        "logs/empty.log": b"",
    }
    if fault == "no-warc":
        del files["archive/rec-0.warc.gz"]
    datapackage = json.dumps(
        {"resources": [{"name": p, "path": p, "bytes": len(d), "hash": digest(d)} for p, d in files.items()]},
        indent=2,
    ).encode()
    files["datapackage.json"] = datapackage
    files["datapackage-digest.json"] = json.dumps(
        {"path": "datapackage.json", "hash": digest(datapackage)}
    ).encode()
    if fault == "file":
        files["archive/rec-0.warc.gz"] = b"other"
    if fault == "datapackage":
        files["datapackage.json"] += b"\n"
    if fault == "missing-file":
        del files["pages/pages.jsonl"]
    if fault == "missing-empty-file":
        del files["logs/empty.log"]

    out = pathlib.Path(crawls, "collections", slug, f"{slug}.wacz")
    out.parent.mkdir(parents=True)
    with zipfile.ZipFile(out, "w") as wacz:
        for path, data in files.items():
            wacz.writestr(path, data)
  '';

  # The wrapper puts archivesDir in double quotes, so its shell expands
  # TMPDIR.
  wrapper =
    let
      module = lib.evalModules {
        modules = [
          ../home/btrix.nix
          {
            options = {
              home.packages = lib.mkOption { type = lib.types.listOf lib.types.package; };
              dotfiles.archivesDir = lib.mkOption { type = lib.types.str; };
            };
            config = {
              _module.args.pkgs = pkgs // {
                docker = testDocker;
              };
              dotfiles.archivesDir = "$TMPDIR/archives";
              dotfiles.btrix.enable = true;
            };
          }
        ];
      };
    in
    lib.head module.config.home.packages;
in
assert lib.assertMsg hasBtrix
  "btrix: terrarium does not install btrix, which the web-archive skill runs";
pkgs.runCommand "btrix-check" { nativeBuildInputs = [ wrapper ]; } ''
  fail() {
    echo "$1" >&2
    exit 1
  }

  export TEST_ARGS=$TMPDIR/args
  dir=$TMPDIR/archives/www.example.com

  # Captures a URL with the command $1 and looks for the arguments $2 in
  # the call of the crawler.
  expect_capture() {
    local cmd=$1 want=$2 got path
    got=$(btrix "$cmd" https://www.example.com/a/b --slug "My $cmd" -- --pageLimit 3) \
      || fail "btrix $cmd fails"
    path=$dir/$(date +%F)-my-$cmd.wacz
    [ "$got" = "$path" ] || fail "btrix $cmd prints $got, want $path"
    [ -f "$path" ] || fail "btrix $cmd does not write $path"
    btrix validate "$path" || fail "btrix validate rejects the WACZ of btrix $cmd"
    grep -qF -- "$want" "$TEST_ARGS" \
      || fail "btrix $cmd runs the crawler with $(cat "$TEST_ARGS"), want $want"
  }

  # Captures another URL with the slug that expect_capture used for the
  # command $1.
  expect_no_overwrite() {
    local cmd=$1 path
    path=$dir/$(date +%F)-my-$cmd.wacz
    cp "$path" "$TMPDIR/earlier.wacz"
    rm -f "$TEST_ARGS"
    if btrix "$cmd" https://www.example.com/other --slug "My $cmd"; then
      fail "btrix $cmd succeeds although $path exists"
    fi
    [ ! -e "$TEST_ARGS" ] || fail "btrix $cmd runs the crawler although $path exists"
    cmp "$path" "$TMPDIR/earlier.wacz" || fail "btrix $cmd changes the earlier $path"
  }

  expect_capture page "--url https://www.example.com/a/b --collection $(date +%F)-my-page --scopeType page --pageLimit 3"
  expect_capture site "--url https://www.example.com/a/b --collection $(date +%F)-my-site --scopeType prefix --pageLimit 3"
  expect_no_overwrite page
  expect_no_overwrite site

  if TEST_FAULT=crawler btrix page https://www.example.com/ --slug crawler; then
    fail "btrix page succeeds although the crawler fails"
  fi

  for fault in file datapackage missing-file missing-empty-file no-warc; do
    if TEST_FAULT=$fault btrix page https://www.example.com/ --slug "$fault"; then
      fail "btrix page accepts a WACZ with the fault $fault"
    fi
    wacz=$dir/$(date +%F)-$fault.wacz
    [ -f "$wacz" ] || fail "the test docker does not write $wacz"
    if btrix validate "$wacz"; then
      fail "btrix validate accepts a WACZ with the fault $fault"
    fi
  done

  echo text > "$TMPDIR/text.wacz"
  if btrix validate "$TMPDIR/text.wacz"; then
    fail "btrix validate accepts a file that is not a ZIP archive"
  fi

  touch "$out"
''
