# Builds the flake check `yt-dlp`. `homes` holds the home-manager
# configuration of every host, by name.
#
# The web-archive skill of Claude Code saves video and audio with yt-dlp
# and relies on the defaults of configs/yt-dlp/config, such as the
# output path. The evaluation of the check fails when a host that loads
# the skill does not install yt-dlp or does not write that config. The
# error names each such host.
{
  pkgs,
  lib,
  homes,
}:
let
  loadsSkill = home: home.dotfiles ? claude && home.dotfiles.claude.skills ? web-archive;
  hasYtDlp =
    home:
    lib.any (package: lib.getName package == "yt-dlp") home.home.packages
    && home.xdg.configFile ? "yt-dlp/config";
  badHosts = lib.attrNames (lib.filterAttrs (_: home: loadsSkill home && !hasYtDlp home) homes);
in
assert lib.assertMsg (badHosts == [ ])
  "yt-dlp: these hosts load the web-archive skill without yt-dlp and its config: ${lib.concatStringsSep ", " badHosts}";
pkgs.runCommand "yt-dlp-check" { } "touch $out"
