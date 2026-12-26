{ lib, config, ... }:

let
  inherit (lib) mkOption types;

  # The weight of each face of FiraCode Nerd Font Mono Symbols, keyed by
  # its style name.
  fontWeights = {
    Light = 300;
    Regular = 400;
    Retina = 450;
    Medium = 500;
    SemiBold = 600;
    Bold = 700;
  };
in
{
  options.dotfiles = {
    username = mkOption {
      type = types.nonEmptyStr;
      description = "System username.";
    };

    homeDirectory = mkOption {
      type = types.nonEmptyStr;
      description = "Absolute path to the user's home directory.";
    };

    hostname = mkOption {
      type = types.nonEmptyStr;
      description = "Hostname for this configuration (used for nixd LSP option discovery).";
    };

    git = {
      userName = mkOption {
        type = types.str;
        default = "";
        description = "Git user.name value.";
      };
      userEmail = mkOption {
        type = types.str;
        default = "";
        description = "Git user.email value.";
      };
    };

    shell = {
      extraShellInit = mkOption {
        type = types.lines;
        default = "";
        description = "Extra fish shell init commands sourced on every shell startup (before interactiveShellInit).";
      };
      extraInteractiveInit = mkOption {
        type = types.lines;
        default = "";
        description = "Extra fish commands sourced only in interactive shells.";
      };
    };

    extraHomePackages = mkOption {
      type = types.listOf types.package;
      default = [ ];
      description = "Additional packages to install in home.packages.";
    };

    extraInventoryPackages = mkOption {
      type = types.listOf types.package;
      default = [ ];
      description = ''
        Additional packages to surface in the README inventory only. Use for
        derivations referenced transitively by Nix store path (e.g. MCP stdio
        servers invoked from program config) that should still be documented
        as installed tools, for the package inside a wrapper that sets no
        metadata of its own, or for the plugins inside a wrapper. These are
        not added to home.packages.
      '';
    };

    extraXdgConfigFiles = mkOption {
      type = types.attrsOf types.anything;
      default = { };
      description = "Additional entries merged into xdg.configFile. Each key is a relative path under XDG_CONFIG_HOME.";
    };

    taskSubdirs = mkOption {
      type = types.listOf types.nonEmptyStr;
      default = [ ];
      description = "Task subdirectory names to include in the generated global Taskfile.";
    };

    sshIncludes = mkOption {
      type = types.listOf types.nonEmptyStr;
      default = [ ];
      description = "SSH config Include directives.";
    };

    findExcludes = mkOption {
      type = types.listOf types.str;
      default = [
        ".git"
        ".worktrees"
        ".claude/worktrees"
      ];
      description = ''
        Directories that the fish `find` function leaves out of each
        search. home/fish.nix reads the list on every host, so this
        file declares the option. On a host that imports
        home/claude.nix, hook-router leaves the same directories out of
        the `rg` and `bfs` commands that its search rewrite writes. An
        entry without a slash names a directory, and an entry with a
        slash names the end of a path.
      '';
    };

    caCertificateFiles = mkOption {
      type = types.listOf types.path;
      default = [ ];
      description = "PEM certificate files to add to the CA bundle.";
    };

    sops.enable = mkOption {
      type = types.bool;
      default = true;
      description = "Whether to enable sops-nix secret decryption. Disable for hosts that receive secrets via environment variables.";
    };

    gomi.homeFallback = mkOption {
      type = types.bool;
      default = true;
      description = ''
        Whether gomi falls back to the home trash when the source file
        is on a filesystem that has no usable .Trash-$uid directory.
        Disable on hosts where a cross-device fallback would be
        destructive -- e.g. inside containers whose home directory
        lives on an ephemeral overlay.
      '';
    };

    caBundlePath = mkOption {
      type = types.nullOr types.str;
      default = null;
      internal = true;
      description = "Path to the custom CA bundle (set automatically by ca-certificates module).";
    };

    fonts = {
      style = mkOption {
        type = types.enum (builtins.attrNames fontWeights);
        default = "Medium";
        description = ''
          Style name of the monospace face that editors and terminals
          use for regular text. Each name is a face of FiraCode Nerd
          Font Mono Symbols.
        '';
      };

      weight = mkOption {
        type = types.ints.positive;
        readOnly = true;
        default = fontWeights.${config.dotfiles.fonts.style};
        description = "Numeric weight of the face that fonts.style names, for apps that take a weight.";
      };

      ligatures = mkOption {
        type = types.bool;
        default = true;
        description = "Whether editors and terminals draw the ligatures of the monospace font.";
      };

      features = mkOption {
        type = types.listOf types.nonEmptyStr;
        default = [
          "ss01"
          "ss03"
          "ss04"
          "ss06"
        ];
        description = "OpenType font features to enable across editors and terminals.";
      };

      featureSettings = mkOption {
        type = types.attrsOf types.bool;
        readOnly = true;
        default =
          lib.genAttrs config.dotfiles.fonts.features (_: true)
          // lib.optionalAttrs (!config.dotfiles.fonts.ligatures) {
            calt = false;
            liga = false;
          };
        description = ''
          OpenType features that fonts.features and fonts.ligatures
          select, mapped to whether each one is on.
        '';
      };
    };

    reposDir = mkOption {
      type = types.nonEmptyStr;
      default = "${config.dotfiles.homeDirectory}/Documents/repos";
      description = ''
        Absolute path of the directory that holds the repositories of
        this host. A host sets it in its file under hosts/. The nh flake
        path is the dotfiles clone in this directory, and the direnv
        config of the terrarium VM trusts every project in it. On a host
        that imports home/claude.nix, the Claude Code sandbox and the
        git MCP server allow the directory, workmux mounts it into the
        Lima sandbox, and the wm-spawn skill dispatches agents to the
        repositories in it. The DOTFILES_REPOS_DIR variable of Claude
        Code names it for the scripts of skills, such as the
        aven-ultraclose script that finds the other repositories of a
        run there. A Lima guest sees the directory of the macOS
        host at its macOS path, so the guest sets that path. The macOS
        hosts share one terrarium image. So each macOS host that enables
        dotfiles.claude.lima must set the path that
        hosts/nixos/terrarium.nix sets, and lib/mkDarwin.nix fails the
        evaluation of a macOS host whose path differs.
      '';
    };

    lima.ignoredGuestPorts = mkOption {
      type = types.listOf types.port;
      default = [ ];
      description = ''
        Guest ports that Lima does not forward to the macOS host. Lima
        forwards each loopback port that a guest listens on to the same
        port of the Mac. A guest that proxies one of its ports to a
        service of the Mac on the same port needs the port here, so the
        forward does not take the port of that service.
        home/virtualization.nix writes the list into the Lima defaults
        of the Mac. Lima reads these defaults only when a VM starts, so
        a new port takes effect at the next start of the VM.
      '';
    };

    lima.ignoredGuestPortRanges = mkOption {
      type = types.listOf (
        types.submodule {
          options = {
            from = mkOption {
              type = types.port;
              description = "First port of the range.";
            };
            to = mkOption {
              type = types.port;
              description = "Last port of the range, inclusive.";
            };
          };
        }
      );
      default = [ ];
      example = [
        {
          from = 7800;
          to = 7899;
        }
      ];
      description = ''
        Ranges of guest ports that Lima does not forward to the macOS
        host, for the reason that dotfiles.lima.ignoredGuestPorts
        gives. A range also covers a port that a guest starts to use
        after the VM started. Lima then ignores that port without a
        restart of the VM.
      '';
    };

    lima.daggerEngineSocket = mkOption {
      type = types.nonEmptyStr;
      default = "${config.xdg.stateHome}/dagger-sandbox/engine.sock";
      defaultText = lib.literalExpression ''"''${config.xdg.stateHome}/dagger-sandbox/engine.sock"'';
      description = ''
        The Unix socket on the macOS host at which Lima forwards the
        hardened Dagger engine of the workmux VM, which
        hosts/nixos/terrarium.nix runs. home/virtualization.nix names
        the socket in the Lima defaults of the Mac, and home/claude.nix
        points the Dagger CLI of Claude Code at it and lets sandboxed
        commands connect to it. Claude Code matches each entry of the
        sandbox socket list as an exact path, so the path is absolute.
        A sandboxed command can read the metadata of a file only under
        a sandbox read path, such as ~/.local/state, so the socket sits
        under one.
      '';
    };

    ghDash = {
      repoOwners = mkOption {
        type = types.listOf types.nonEmptyStr;
        default = [ "MacroPower" ];
        description = ''
          GitHub owners, such as users or organizations, whose repositories
          this host clones into reposDir by repository name. gh-dash finds
          the local clone of a PR from these owners when it checks the PR
          out. A host sets the list in its file under hosts/, and the list
          replaces the default.
        '';
      };

      prSections = mkOption {
        type = types.listOf (types.attrsOf types.anything);
        default = [ ];
        example = lib.literalExpression ''
          [
            {
              title = "My drafts";
              filters = "is:open author:@me draft:true";
            }
          ]
        '';
        description = ''
          The sections of the PRs view of gh-dash, each with a title, a
          search filter, and optional settings such as layout and limit.
          With an empty list, gh-dash shows its own default sections.
        '';
      };

      refetchIntervalMinutes = mkOption {
        type = types.ints.unsigned;
        default = 5;
        description = ''
          Minutes between the fetches of PRs and issues by gh-dash. The
          value 0 turns the fetches off, and the `r` key still fetches.
        '';
      };
    };

    archivesDir = mkOption {
      type = types.nonEmptyStr;
      default = "${config.dotfiles.homeDirectory}/Documents/archives";
      description = ''
        Absolute path of the directory that holds the web and media
        archives of this host. btrix and yt-dlp write each capture to
        `<archivesDir>/<host>/`. The DOTFILES_ARCHIVES_DIR variable of
        Claude Code names the directory for the web-archive skill. On a
        host that imports home/claude.nix, the Claude Code sandbox
        allows writes to it, and workmux mounts it into the Lima
        sandbox. A Lima guest sees the directory of the macOS host at
        its macOS path, so the guest sets that path. lib/mkDarwin.nix
        fails the evaluation of a macOS host that enables
        dotfiles.claude.lima and sets another path than
        hosts/nixos/terrarium.nix.
      '';
    };

    obsidian.vaultsDir = mkOption {
      type = types.nonEmptyStr;
      default = "/Users/${config.dotfiles.username}/Library/Mobile Documents/iCloud~md~obsidian/Documents";
      description = "Absolute path to the Obsidian vaults directory. Anchored at /Users/ so a mounted view inside a Lima sandbox matches the Darwin host path.";
    };

    tmux.socketPath = mkOption {
      type = types.nullOr types.nonEmptyStr;
      default = null;
      description = "Full tmux socket file path passed via -S flag. Overrides the default /tmp/tmux-<UID>/default.";
    };
  };
}
