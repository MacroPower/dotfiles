{
  config,
  lib,
  pkgs,
  ...
}:

let
  cfg = config.dotfiles.system.darwin.digikam;
  inherit (pkgs) digikam-bin;
in

{
  options.dotfiles.system.darwin.digikam.enable = lib.mkOption {
    type = lib.types.bool;
    default = false;
    description = ''
      Install the digiKam photo manager from the installer package that
      upstream publishes.
    '';
  };

  config = lib.mkIf cfg.enable {
    # Homebrew disabled its digikam cask on macOS, because the package does
    # not pass the Gatekeeper check. nix-darwin runs only its own
    # activation scripts, so the script extends postActivation, as in
    # epson-scan-v19ii.nix.
    #
    # The script reads the installed version from the app, because the
    # package receipt holds 8.6.0 for later versions too. The preinstall
    # script of the package deletes the old /Applications/digiKam.org.
    system.activationScripts.postActivation.text = lib.mkAfter ''
      digikam_version=$(/usr/bin/defaults read /Applications/digiKam.org/digikam.app/Contents/Info CFBundleShortVersionString 2>/dev/null || true)
      if [ "$digikam_version" != "${digikam-bin.version}" ]; then
        echo "[digikam] installing v${digikam-bin.version}..." >&2
        /usr/sbin/installer -pkg "${digikam-bin}" -target /
      fi
    '';
  };
}
