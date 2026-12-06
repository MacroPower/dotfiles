{ config, pkgs, ... }:
let
  inherit (config.stylix.inputs) tinted-schemes;
in
{
  stylix = {
    enable = true;
    autoEnable = true;
    polarity = "dark";

    # Stylix master reports release 26.11, but nixpkgs, home-manager, and
    # nix-darwin unstable report 27.05, so every evaluation warns about a
    # mismatch. Remove this line after stylix master reports 27.05
    # (https://github.com/nix-community/stylix/pull/2570).
    enableReleaseChecks = false;

    base16Scheme = "${tinted-schemes}/base16/onedark.yaml";
    override = {
      base00 = "23272e"; # darker background
    };

    fonts = {
      monospace = {
        package = pkgs.fira-code-symbols;
        name = "FiraCode Nerd Font Mono Symbols";
      };
      sansSerif = {
        package = pkgs.fira;
        name = "Fira Sans";
      };
      serif = {
        package = pkgs.merriweather;
        name = "Merriweather";
      };
      emoji = {
        package = pkgs.noto-fonts-color-emoji;
        name = "Noto Color Emoji";
      };
      sizes.terminal = 14;
    };
  };
}
