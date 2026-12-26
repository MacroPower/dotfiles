# yt-dlp with video-archive defaults. home/claude.nix imports this
# module, because its web-archive skill saves video and audio with
# yt-dlp and depends on these defaults.
{
  pkgs,
  config,
  ...
}:

{
  home.packages = [ pkgs.yt-dlp ];

  xdg.configFile."yt-dlp/config".source = pkgs.replaceVars ../configs/yt-dlp/config {
    inherit (config.dotfiles) archivesDir;
  };
}
