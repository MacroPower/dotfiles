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
# - yt-dlp does not keep the .vtt file of the embedded subtitles beside
#   the video, or leaves another file there.
# - A `--sponsorblock-remove` run does not cut the video, or a second run
#   in the same directory cuts it again. A run that adds a subtitle track
#   with `--sub-langs all` and `--force-overwrites` cuts it again.
# - An audio command of the skill does not save an opus file, or does not
#   save an m4a file when m4a replaces opus in the command. The check runs
#   each `yt-dlp -x` command of references/yt-dlp.md.
# - A second run of an audio command in the same directory fails, leaves
#   another file beside the audio, or saves audio without a cover.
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
    ffmpeg -loglevel error -f lavfi -i testsrc=d=10 -f lavfi -i sine=d=10 \
      -c:v mpeg4 -c:a aac "$TEST_VIDEO"
    export TEST_THUMBNAIL=$TMPDIR/thumbnail.jpg
    ffmpeg -loglevel error -i "$TEST_VIDEO" -frames:v 1 -update 1 "$TEST_THUMBNAIL"

    yt-dlp() {
      timeout 300 yt-dlp --plugin-dirs ${plugins} "$@"
    }
    count_frames() {
      ffprobe -v error -count_packets -select_streams v:0 \
        -show_entries stream=nb_read_packets -of default=nokey=1:noprint_wrappers=1 "$1"
    }
    url='https://www.youtube.com/watch?v=BaW_jenozKc'

    yt-dlp -o "$TMPDIR/video/video.%(ext)s" "$url" 2>&1 | tee log \
      || fail "yt-dlp fails when a subtitle track fails"

    got=$(sed -n 's/.*Downloading subtitles: //p' log | sed 's/, /\n/g' | sort | xargs)
    want="en en-US en-orig"
    [ "$got" = "$want" ] || fail "yt-dlp requests the subtitles $got, want $want"
    grep -qF "Unable to download video subtitles for 'en': HTTP Error 429" log \
      || fail "the test server does not fail the automatic subtitles"

    [ -f video/video.mkv ] || fail "yt-dlp does not save the video when a subtitle track fails"
    subtitles=$(ffprobe -v error -select_streams s -show_entries stream_tags=title \
      -of default=nokey=1:noprint_wrappers=1 video/video.mkv)
    [ "$subtitles" = en-US ] || fail "the video embeds the subtitles $subtitles, want en-US"
    got=$(cd video && echo *)
    want="video.en-US.vtt video.mkv"
    [ "$got" = "$want" ] || fail "yt-dlp saves $got, want $want"

    # The second run must find that the first run already cut the video.
    for attempt in 1 2; do
      yt-dlp --sponsorblock-remove sponsor -o "$TMPDIR/cut/video.%(ext)s" "$url" \
        || fail "run $attempt of yt-dlp --sponsorblock-remove fails"
      count_frames cut/video.mkv > "cut-$attempt"
    done
    [ "$(cat cut-1)" -lt "$(count_frames video/video.mkv)" ] \
      || fail "yt-dlp --sponsorblock-remove does not cut the video"
    [ "$(cat cut-2)" = "$(cat cut-1)" ] \
      || fail "a second run cuts the video again, from $(cat cut-1) to $(cat cut-2) frames"
    yt-dlp --sponsorblock-remove sponsor --sub-langs all --force-overwrites \
      -o "$TMPDIR/cut/video.%(ext)s" "$url" || fail "yt-dlp --force-overwrites fails"
    [ -f cut/video.de-DE.vtt ] || fail "--sub-langs all does not add a subtitle track"
    got=$(count_frames cut/video.mkv)
    [ "$got" = "$(cat cut-1)" ] \
      || fail "a run with --force-overwrites cuts the video from $(cat cut-1) to $got frames"

    # Join the lines of each command, and take the commands for audio.
    sed -e ':a' -e '/\\$/{N;s/\\\n//;ba}' ${../configs/claude/skills/web-archive/references/yt-dlp.md} \
      | grep '^yt-dlp -x .*--audio-format opus .*<[a-z-]*url>$' > audio-commands \
      || fail "the web-archive skill has no audio command"
    while read -r command <&3; do
      for format in opus m4a; do
        rm -rf audio
        run=''${command/--audio-format opus/--audio-format $format}
        run="''${run%<*} -o '$TMPDIR/audio/audio.%(ext)s' '$url'"
        want="audio.en-US.vtt audio.$format"
        for attempt in 1 2; do
          eval "$run" || fail "run $attempt of the audio command fails: $run"
          got=$(cd audio && echo *)
          [ "$got" = "$want" ] || fail "run $attempt of the audio command saves $got, want $want: $run"
        done
        cover=$(ffprobe -v error -select_streams v -show_entries stream=codec_name \
          -of default=nokey=1:noprint_wrappers=1 "audio/audio.$format")
        [ "$cover" = mjpeg ] || fail "the audio command does not keep the cover: $run"
      done
    done 3< audio-commands

    touch "$out"
  ''
