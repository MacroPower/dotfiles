{
  pkgs,
  lib,
  config,
  ...
}:

let
  taskDir = ../configs/task;
  taskSubdirs = [
    "ssh"
    "k8s"
    "helm"
    "pvc"
    "externalsecrets"
    "cert"
    "cilium"
  ]
  ++ config.dotfiles.taskSubdirs;
  globalTaskfile = pkgs.writeText "Taskfile.yaml" (
    lib.concatStrings (
      [
        ''
          version: "3"

          tasks:
            default:
              cmd: task -g -l

          includes:
        ''
      ]
      ++ map (name: "  ${name}:\n    taskfile: ./task/${name}/Taskfile.yaml\n") taskSubdirs
    )
  );

  # gomi 1.14 and later read this file onto the upstream defaults, so each
  # key that this file leaves out keeps its default. An explicit empty
  # list or empty string in the file replaces the default. Set every key
  # whose default differs from the behavior you want
  # (https://github.com/babarot/gomi/blob/main/README.md#configuration).
  gomiConfig = (pkgs.formats.yaml { }).generate "gomi-config.yaml" {
    core = {
      trash = {
        # Both strategies put files in the XDG trash ($XDG_DATA_HOME/Trash,
        # else ~/.local/share/Trash) on every OS. auto also lists the
        # legacy ~/.gomi trash when that directory exists. gomi_dir applies
        # only to the legacy strategy, so it remains unset.
        strategy = if pkgs.stdenv.hostPlatform.isDarwin then "auto" else "xdg";
        home_fallback = config.dotfiles.gomi.homeFallback;
        # gomi refuses to trash each of these paths and everything under
        # it, but / matches only itself. An entry with recursive set to
        # false protects only the directory itself, so gomi trashes the
        # files in /etc and /var. gomi resolves symlinks, so on macOS the
        # /var entry also covers /private/var. When a listed path holds
        # $TMPDIR, gomi refuses $TMPDIR itself but trashes the files in
        # it. With an empty list, gomi refuses only /, ., .., and //. The
        # list copies the upstream default of gomi 1.14.1. gomi expands
        # $HOME and $XDG_DATA_HOME when it runs.
        forbidden_paths = [
          "$HOME/.local/share/Trash"
          "$HOME/.trash"
          "$XDG_DATA_HOME/Trash"
          "/tmp/Trash"
          "/var/tmp/Trash"
          "$HOME/.gomi"
          "/"
          {
            path = "/etc";
            recursive = false;
          }
          "/usr"
          {
            path = "/var";
            recursive = false;
          }
          "/bin"
          "/sbin"
          "/lib"
          "/lib64"
        ];
      };
      # gomi -b asks before it restores each file, and prints each path
      # that it restores to.
      restore = {
        confirm = true;
        verbose = true;
      };
      # 'D' in the TUI permanently deletes. Short of --prune duration
      # ranges, 'D' is gomi's only built-in equivalent of `trash empty`.
      permanent_delete.enable = true;
    };
    history = {
      # With 0, gomi lists every file in the trash. The upstream default of
      # 365 hides older files from gomi -b and from --prune too, so
      # `gomi --prune 1y` finds nothing and the trash keeps them forever.
      include.within_days = 0;
      # gomi hides each excluded file from --prune as well as from gomi -b.
      # The upstream defaults exclude .DS_Store files and files larger
      # than 10GB, so those files remain in the trash forever. The empty
      # values here replace those defaults.
      exclude = {
        files = [ ];
        patterns = [ ];
        globs = [ ];
        size = {
          min = "";
          max = "";
        };
      };
    };
    ui.preview = {
      # With syntax_highlight off, the preview of a text file is plain text.
      syntax_highlight = true;
      # Without a colorscheme, gomi highlights with chroma's monokai.
      # doom-one is chroma's style after Atom One Dark, which matches the
      # onedark scheme of lib/stylix.nix.
      colorscheme = "doom-one";
      # The empty directory_command replaces the upstream `ls` command
      # with the built-in lister of gomi. The lister prints the mode, the
      # size, and the name of each entry. It does not depend on which ls
      # comes first in PATH.
      directory_command = "";
    };
    # With logging.enabled off, gomi does not write a log, and
    # `gomi --debug` fails. These values copy the upstream defaults of
    # gomi 1.10.1. With rotation off, the log grows without a limit. With
    # it on, gomi keeps the log and three backups of about 10MB each.
    logging = {
      enabled = true;
      level = "debug";
      rotation = {
        max_size = "10MB";
        max_files = 3;
      };
    };
  };

  # Moves a file that stands in the way of a home-manager link to a
  # timestamped backup beside it. A fixed `.bak` suffix fails the
  # activation when the previous backup still exists, which Claude Code
  # triggers each time it rewrites settings.json as a plain file.
  hmBackup = pkgs.writeShellApplication {
    name = "hm-backup";
    runtimeInputs = [ pkgs.coreutils-full ];
    text = ''
      mv -- "$1" "$1.$(date +%Y%m%d-%H%M%S).bak"
    '';
  };
in

{
  imports = [
    ./options.nix
    ./aven.nix
    ./btrix.nix
    ./ca-certificates.nix
    ./stylix.nix
    ./fish.nix
    ./files.nix
    ./git.nix
    ./gpg.nix
    ./neovim.nix
    ./presenterm.nix
    ./tools.nix
    ./gh-dash.nix
    ./dbs.nix
    ./secrets.nix
  ];

  programs = {
    # Disable expensive man-cache rebuild triggered by fish enabling generateCaches
    man.generateCaches = false;

    ssh = {
      enable = true;
      enableDefaultConfig = false;
      includes = config.dotfiles.sshIncludes;
      # Apple's /usr/bin/ssh exits before connecting when it does not support
      # a KexAlgorithms entry. OpenSSH 9.9 added mlkem768x25519-sha256 and
      # sntrup761x25519-sha512, and Apple first shipped 9.9 in macOS 15.4, so
      # every Mac must run macOS 15.4 or later.
      extraConfig = ''
        SendEnv COLORTERM
        KexAlgorithms mlkem768x25519-sha256,sntrup761x25519-sha512,sntrup761x25519-sha512@openssh.com,curve25519-sha256,curve25519-sha256@libssh.org
        Ciphers chacha20-poly1305@openssh.com,aes256-gcm@openssh.com,aes128-gcm@openssh.com
        MACs hmac-sha2-256-etm@openssh.com,hmac-sha2-512-etm@openssh.com
        HostKeyAlgorithms ssh-ed25519-cert-v01@openssh.com,ssh-ed25519,sk-ssh-ed25519-cert-v01@openssh.com,sk-ssh-ed25519@openssh.com
      '';
      settings."*" = {
        AddKeysToAgent = "yes";
        ServerAliveInterval = 60;
        ServerAliveCountMax = 3;
      };
    };

    fastfetch = {
      enable = true;
      settings = {
        modules = [
          "title"
          "separator"
          "os"
          "host"
          "kernel"
          "uptime"
          "packages"
          "shell"
          "display"
          "de"
          "wm"
          "terminal"
          "terminalfont"
          "cpu"
          "gpu"
          "memory"
          "break"
          "colors"
        ];
      };
    };
  };

  dconf.enable = false;

  xdg.enable = true;

  xdg.configFile = {
    "viddy.toml".source = ../configs/viddy.toml;
    "dlv/config.yml".source = ../configs/dlv/config.yml;
    "gh-copilot/config.yml".source = ../configs/gh-copilot/config.yml;
    # The settings screen of Gitunia cannot save changes, because this link
    # leads to the read-only Nix store. Edit the source file instead.
    "gitunia/config.json".source = ../configs/gitunia/config.json;
    "gitunia/themes/onedark.json".source = ../configs/gitunia/themes/onedark.json;
    "gomi/config.yaml".source = gomiConfig;
    "kat/config.yaml".source = ../configs/kat/config.yaml;
    "terrarium/config.yaml".source = ../configs/terrarium/config.yaml;
  }
  // config.dotfiles.extraXdgConfigFiles;

  home = {
    stateVersion = "26.05";
    preferXdgDirectories = true;
    backupCommand = lib.getExe hmBackup;

    sessionPath = [
      "$HOME/.local/bin"
      "$HOME/bin"
    ];

    sessionVariables = {
      COLORTERM = "truecolor";
      EDITOR = "nvim";
      VISUAL = "nvim";
      HOMEBREW_NO_AUTO_UPDATE = "1";

      # Telemetry opt-outs. DO_NOT_TRACK is the cross-vendor
      # convention (consoledonottrack.com); the rest are the
      # per-tool switches for Microsoft CLIs, which ignore it and
      # otherwise report to dc.services.visualstudio.com.
      DO_NOT_TRACK = "1";
      AZURE_CORE_COLLECT_TELEMETRY = "false";
      AZURE_DEV_COLLECT_TELEMETRY = "no";
      DOTNET_CLI_TELEMETRY_OPTOUT = "1";
      DOTNET_NOLOGO = "1";
      POWERSHELL_TELEMETRY_OPTOUT = "1";
      POWERSHELL_UPDATECHECK = "Off";
      FUNCTIONS_CORE_TOOLS_TELEMETRY_OPTOUT = "1";
    };

    packages =
      with pkgs;
      [
        # Core utilities (GNU replacements for macOS BSD defaults)
        bc
        coreutils-full
        diffutils
        findutils
        gawk
        gnugrep
        gnupatch
        gnused
        gnutar
        gnumake
        gzip
        less
        rsync
        wget
        util-linux
        tree
        dos2unix

        # Media & graphics
        imagemagick
        ffmpeg
        sox
        graphviz

        # NUR packages (nur.jacobcolvin.com)
        kat
        kclipper
        kcl-lsp

        # System tools
        nmap
        ddrescue
        arping
        onefetch
        otel-tui
        gitunia
        azure-cli

        # Networking & debugging
        curl
        file
        fping
        iperf3
        openssl
        socat
        tcpdump
        websocat
        swaks
        grpcurl
        dhcping
        net-snmp
        gobgpd
        oha
        speedtest-go
        bandwhich

      ]
      ++ lib.optionals pkgs.stdenv.hostPlatform.isLinux [
        conntrack-tools
        dnsmasq
        envoy-bin
        ethtool
        iproute2
        ipset
        iputils
        ipvsadm
        nftables
        procps
        strace
        terrarium
      ]
      ++ config.dotfiles.extraHomePackages;

    file = {
      "Taskfile.yaml".source = globalTaskfile;
    }
    // builtins.listToAttrs (
      map (name: {
        name = "task/${name}/Taskfile.yaml";
        value.source = taskDir + "/${name}/Taskfile.yaml";
      }) taskSubdirs
    );
  };

}
