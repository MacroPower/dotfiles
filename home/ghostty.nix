{
  lib,
  pkgs,
  config,
  ...
}:

let
  inherit (config.dotfiles) fonts;
in
{
  config = {
    programs.ghostty = {
      enable = true;
      package = if pkgs.stdenv.hostPlatform.isDarwin then pkgs.ghostty-bin else null;
      systemd.enable = false;
      settings = {
        window-height = 40;
        window-width = 80;

        window-padding-x = 8;
        window-padding-y = "8,0";

        # Stylix scales its terminal size by 4/3 on macOS, but Ghostty
        # takes the size in points, so pass the size unscaled.
        font-size = lib.mkForce config.stylix.fonts.sizes.terminal;
        font-style = fonts.style;
        font-feature = lib.mapAttrsToList (name: on: if on then name else "-${name}") fonts.featureSettings;

        macos-option-as-alt = "left";
        keybind = [
          "global:cmd+grave_accent=toggle_quick_terminal"
          "cmd+d=unbind"
          "cmd+shift+d=unbind"
          "shift+ctrl+alt+super+left_super=text:\\x02"
          "alt+right=text:\\x1b[1;3C"
          "alt+left=text:\\x1b[1;3D"
          "alt+up=text:\\x1b[1;3A"
          "alt+down=text:\\x1b[1;3B"
        ];
        quick-terminal-screen = "mouse";
        quick-terminal-position = "right";
        # Disable auto-updates (managed by Nix)
        auto-update = "off";
        # Let OSC 52 writes (pbcopy shim inside lima) through without prompting.
        clipboard-write = "allow";
      };
    };
  };
}
