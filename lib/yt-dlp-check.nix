# Builds the flake check `yt-dlp`. `homes` holds the home-manager
# configuration of every host, by name.
#
# The web-archive skill of Claude Code saves video and audio with
# yt-dlp and relies on the defaults of configs/yt-dlp/config, such as
# the output path. So home/claude.nix imports home/yt-dlp.nix, which
# installs both. The evaluation of the check fails when a host that
# loads the skill does not install yt-dlp or does not write that
# config. The error names each such host.
#
# `guest` is the home-manager configuration of terrarium. The check runs
# yt-dlp with the config of that host. The build cannot reach YouTube,
# so yt-dlp-offline-plugin.py replaces it with a local test server. The
# check fails in each of these cases:
#
# - yt-dlp requests a translation of a manual subtitle track, such as
#   en-de-DE, or does not request each original English track.
# - yt-dlp does not save the video, or does not embed the other subtitle
#   tracks, when a subtitle track fails with HTTP 429.
{
  pkgs,
  lib,
  homes,
  guest,
}:
let
  loadsSkill = home: home.dotfiles ? claude && home.dotfiles.claude.skills ? web-archive;
  hasYtDlp =
    home:
    lib.any (package: lib.getName package == "yt-dlp") home.home.packages
    && home.xdg.configFile ? "yt-dlp/config";

  # yt-dlp loads plugins from <plugin dir>/<name>/yt_dlp_plugins.
  plugins = pkgs.linkFarm "yt-dlp-check-plugins" {
    "offline/yt_dlp_plugins/extractor/offline.py" = ./yt-dlp-offline-plugin.py;
  };
  badHosts = lib.attrNames (lib.filterAttrs (_: home: loadsSkill home && !hasYtDlp home) homes);
in
assert lib.assertMsg (badHosts == [ ])
  "yt-dlp: these hosts load the web-archive skill without yt-dlp and its config: ${lib.concatStringsSep ", " badHosts}";
pkgs.runCommand "yt-dlp-check"
  {
    nativeBuildInputs = [
      pkgs.yt-dlp
      pkgs.ffmpeg-headless
    ];
  }
  ''
    fail() {
      echo "$1" >&2
      exit 1
    }

    export HOME=$TMPDIR XDG_CONFIG_HOME=$TMPDIR/config
    mkdir -p "$XDG_CONFIG_HOME/yt-dlp"
    cp ${guest.xdg.configFile."yt-dlp/config".source} "$XDG_CONFIG_HOME/yt-dlp/config"

    export TEST_VIDEO=$TMPDIR/source.mp4
    ffmpeg -loglevel error -f lavfi -i testsrc=d=1 -f lavfi -i sine=d=1 \
      -c:v mpeg4 -c:a aac "$TEST_VIDEO"

    # The thumbnail and SponsorBlock need the internet.
    timeout 300 yt-dlp --plugin-dirs ${plugins} \
      --no-embed-thumbnail --no-sponsorblock \
      -o "$TMPDIR/video.%(ext)s" \
      'https://www.youtube.com/watch?v=BaW_jenozKc' 2>&1 | tee log \
      || fail "yt-dlp fails when a subtitle track fails"

    got=$(sed -n 's/.*Downloading subtitles: //p' log | sed 's/, /\n/g' | sort | xargs)
    want="en en-US en-orig"
    [ "$got" = "$want" ] || fail "yt-dlp requests the subtitles $got, want $want"
    grep -qF "Unable to download video subtitles for 'en': HTTP Error 429" log \
      || fail "the test server does not fail the automatic subtitles"

    [ -f video.mkv ] || fail "yt-dlp does not save the video when a subtitle track fails"
    subtitles=$(ffprobe -v error -select_streams s -show_entries stream_tags=title \
      -of default=nokey=1:noprint_wrappers=1 video.mkv)
    [ "$subtitles" = en-US ] || fail "the video embeds the subtitles $subtitles, want en-US"

    touch "$out"
  ''
