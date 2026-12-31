{
  config,
  lib,
  ...
}:

let
  cfg = config.dotfiles.system.darwin.spotlight;
in

{
  options.dotfiles.system.darwin.spotlight.enable = lib.mkOption {
    type = lib.types.bool;
    default = false;
    description = ''
      Hide web suggestions, files, folders, mail, messages, music, photos,
      and Safari results from Spotlight, and disable Spotlight indexing on
      external and network volumes via a launchd daemon that watches
      /Volumes.
    '';
  };

  config = lib.mkIf cfg.enable {
    # The switches of System Settings > Spotlight that are off. Despite its
    # name, the key lists the sources that Spotlight hides. The domain needs
    # the capital S, because cfprefsd compares domain names by case. Spotlight
    # reads the list when it starts, so a change shows after the next login.
    system.defaults.CustomUserPreferences."com.apple.Spotlight".EnabledPreferenceRules = [
      "Custom.relatedContents" # Show Related Content: web and Siri suggestions
      "System.files" # Files, which does not hide every file by itself
      "System.folders"
      "com.apple.mail"
      "com.apple.MobileSMS" # Messages
      "com.apple.Music"
      "com.apple.Photos"
      "com.apple.Safari" # Safari bookmarks and history

      # The file types in the sheet behind the info button of Files
      "System.documents"
      "Domain.IMAGES"
      "Domain.MENU_OTHER" # Others
      "Domain.MOVIES"
      "Domain.MUSIC" # Audio files
      "Domain.PDF"
      "Domain.PRESENTATIONS"
      "Domain.SOURCE" # Developer: source code files
      "Domain.SPREADSHEETS"
    ];

    # Disable Spotlight indexing on network and external volumes.
    # Watches /Volumes for mount events, and also runs at boot (RunAtLoad).
    # The plist holds the text of the script, because launchd can start
    # the daemon before macOS mounts /nix.
    launchd.daemons.spotlight-volume-blocker = {
      serviceConfig = {
        ProgramArguments = [
          "/bin/sh"
          "-c"
          (builtins.readFile ../../../scripts/spotlight-volume-blocker.sh)
          "spotlight-volume-blocker"
          "/Volumes"
        ];
        WatchPaths = [ "/Volumes" ];
        RunAtLoad = true;
        StandardErrorPath = "/dev/null";
        StandardOutPath = "/dev/null";
      };
    };
  };
}
