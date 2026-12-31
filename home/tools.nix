{
  pkgs,
  config,
  lib,
  ...
}:

let
  baseDirenvConfig = {
    global = {
      hide_env_diff = true;
      warn_timeout = "30s";
    };
  };
  sandboxDirenvConfig = lib.optionalAttrs (config.dotfiles.hostname == "terrarium") {
    whitelist.prefix = [ config.dotfiles.reposDir ];
  };

  # A self-hosted atuin sync server runs on each macOS host, bound to
  # loopback. The terrarium Lima VM reaches it through the Lima host
  # gateway (host.lima.internal), which under vmType=vz proxies the
  # guest's connection to the host's loopback. Hosts with no local server
  # (TrueNAS and the Nix container) set sync.mode to "off".
  atuinPort = 8888;
  atuinSyncAddress =
    if config.dotfiles.hostname == "terrarium" then
      "http://host.lima.internal:${toString atuinPort}"
    else if pkgs.stdenv.hostPlatform.isDarwin then
      "http://127.0.0.1:${toString atuinPort}"
    else
      null;

  atuinServerDataDir = "${config.xdg.dataHome}/atuin-server";

  # The macOS host's atuin encryption key, visible in the terrarium guest
  # through a read-only Lima mount at the same absolute path. Shared
  # between key_path (what atuin reads) and the systemd guards below
  # (which keep atuin off when the mount is absent).
  atuinKeyPath = "/Users/${config.dotfiles.username}/.local/share/atuin/key";

  # tfswitch refuses to create the immediate parent of its `-b` symlink
  # target and falls back to ~/bin when missing, which the Claude sandbox
  # denies. Activation materializes ~/.terraform.versions/bin; this mkdir
  # prelude re-creates it at runtime should the directory be removed
  # mid-session.
  tfswitchWrapped = pkgs.symlinkJoin {
    name = "tfswitch-wrapped";
    pname = "tfswitch";
    inherit (pkgs.tfswitch) version meta;
    paths = [ pkgs.tfswitch ];
    nativeBuildInputs = [ pkgs.makeWrapper ];
    postBuild = ''
      wrapProgram $out/bin/tfswitch \
        --run "mkdir -p ${config.home.homeDirectory}/.terraform.versions/bin"
    '';
  };

  # tflint vendors a go-plugin version that ignores PLUGIN_UNIX_SOCKET_DIR
  # and always binds its IPC sockets in `os.TempDir()`. The Claude sandbox
  # overrides $TMPDIR to a path that blocks unix-socket binds, so redirect
  # to ~/.tflint.d/tmp, which is in the sandbox's write + unix-socket
  # allowlists via the opentofu bundle. Outside the sandbox the redirect
  # is harmless -- sockets just land under ~/.tflint.d/tmp instead of the
  # system temp dir.
  tflintWrapped = pkgs.symlinkJoin {
    name = "tflint-wrapped";
    pname = "tflint";
    inherit (pkgs.tflint) version meta;
    paths = [ pkgs.tflint ];
    nativeBuildInputs = [ pkgs.makeWrapper ];
    postBuild = ''
      wrapProgram $out/bin/tflint \
        --run "mkdir -p ${config.home.homeDirectory}/.tflint.d/tmp" \
        --set TMPDIR "${config.home.homeDirectory}/.tflint.d/tmp"
    '';
  };

  # Devbox puts the packages of a project ahead of the Nix profiles on
  # PATH, and a devbox.json can list git. On the terrarium VM, only the
  # git of home/git.nix retries a failed open of the index. So the devbox
  # of that VM puts the directory of that git ahead of the packages of
  # every project, in `devbox run`, in `devbox shell`, and through
  # direnv. The directory holds only the programs of git, so the other
  # tools still come from the project.
  # lib/devbox-git-check.nix tests which git a project gets.
  devboxWrapped = pkgs.symlinkJoin {
    name = "devbox-wrapped";
    pname = "devbox";
    inherit (pkgs.devbox) version meta;
    paths = [ pkgs.devbox ];
    nativeBuildInputs = [ pkgs.makeWrapper ];
    postBuild = ''
      wrapProgram $out/bin/devbox \
        --set DEVBOX_PATH_PREFIX "${config.programs.git.package}/bin"
    '';
  };

  # copilot-api-proxy reads its log destination from COPILOT_PROXY_LOG_FILE.
  # Its `run` mode (the `ccp` alias) remains silent on stderr so it never
  # corrupts claude's TUI, and emits nothing at all unless this is set, so
  # default it under the conventional XDG state dir alongside mcp-fetch,
  # hook-router, and the other tools. --set-default keeps it overridable per
  # invocation (e.g. with COPILOT_PROXY_LOG_LEVEL=debug); the binary creates
  # the parent directory itself on first write.
  copilotApiProxyWrapped = pkgs.symlinkJoin {
    name = "copilot-api-proxy-wrapped";
    pname = "copilot-api-proxy";
    inherit (pkgs.copilot-api-proxy) version meta;
    paths = [ pkgs.copilot-api-proxy ];
    nativeBuildInputs = [ pkgs.makeWrapper ];
    postBuild = ''
      wrapProgram $out/bin/copilot-api-proxy \
        --set-default COPILOT_PROXY_LOG_FILE "${config.xdg.stateHome}/copilot-api-proxy/copilot-api-proxy.log"
    '';
  };

  # On macOS, carapace ranks the BSD completers in its darwin and bsd
  # groups above the GNU completers in its unix group. The macOS hosts
  # put GNU coreutils, findutils, diffutils, patch, sed, and tar first on
  # PATH (home/default.nix). These choice files pin each of those commands
  # to its GNU completer. carapace reads the first line of each choice file as
  # name@group. GNU diff has its completer in the common group.
  gnuCarapaceChoices = lib.optionalAttrs pkgs.stdenv.hostPlatform.isDarwin (
    lib.listToAttrs (
      map (name: lib.nameValuePair "carapace/choices/${name}" { text = "${name}@unix\n"; }) [
        "base64"
        "basename"
        "cat"
        "chgrp"
        "chmod"
        "chown"
        "cksum"
        "cp"
        "cut"
        "date"
        "dd"
        "df"
        "dirname"
        "du"
        "env"
        "find"
        "head"
        "id"
        "ln"
        "ls"
        "mkdir"
        "mv"
        "od"
        "patch"
        "rm"
        "rmdir"
        "sed"
        "sort"
        "stat"
        "tail"
        "tar"
        "tee"
        "touch"
        "tr"
        "uniq"
        "wc"
        "who"
        "xargs"
      ]
    )
    // {
      "carapace/choices/diff".text = "diff@common\n";
    }
  );
in
{
  programs = {
    bat = {
      enable = true;
      config = {
        style = "numbers,changes,header";
        pager = "less -FR";
      };
    };

    eza = {
      enable = true;
      icons = "auto";
      colors = "auto";
      git = true;
      extraOptions = [
        "--group-directories-first"
        "--header"
        "--all"
      ];
    };

    fzf = {
      enable = true;
      # Atuin owns Ctrl-R. Its bind_ctrl_r setting defaults to true, and
      # home-manager sources its fish init after fzf's. Drop fzf's redundant
      # Ctrl-R history widget so the two stop fighting over the binding (fzf
      # keeps Ctrl-T and Alt-C). The empty command also silences
      # home-manager's Ctrl-R conflict warning.
      historyWidget.command = "";
    };

    zoxide.enable = true;

    direnv = {
      enable = true;
      nix-direnv.enable = true;
      enableGitIntegration = true;
      config = baseDirenvConfig // sandboxDirenvConfig;
    };

    gh = {
      enable = true;
      extensions = [ ];
      settings = {
        git_protocol = "ssh";
        editor = "nvim";
        # Interactive `gh auth login` requests short-lived tokens that gh
        # refreshes itself, instead of tokens that never expire. The
        # --with-token login in home/claude.nix ignores this setting.
        expiring_credentials = "enabled";
      };
    };

    bottom.enable = true;

    ripgrep = {
      enable = true;
      arguments = [
        "--smart-case"
        "--hidden"
        "--glob=!.git"
      ];
    };

    nix-index.enable = true;
    nix-index-database.comma.enable = true;

    nix-your-shell = {
      enable = true;
      nix-output-monitor.enable = true;
    };

    carapace = {
      enable = true;
      environment.CARAPACE_MATCH = true;
    };

    fd.enable = true;

    yazi = {
      enable = true;
      shellWrapperName = "y";
    };

    atuin = {
      enable = true;
      daemon.enable = true;
      settings = {
        update_check = false;
        show_whats_new = false;
        style = "auto";
        keymap_mode = "auto";
        bind_up_arrow = false;
        # fzf owns Ctrl-T. atuin 18.26 and later bind Ctrl-T to the thread
        # picker when threads.enabled is true or `atuin setup` turns threads
        # on.
        bind_ai_resume = false;

        # atuin 18.24 and later put a fresh install's data in ~/.atuin/data.
        # Pin the XDG location, which the Lima key mount, key_path, and the
        # Claude sandbox deny rule all name.
        data_dir = "${config.xdg.dataHome}/atuin";

        # Show synced history from all machines by default
        filter_mode = "global";
        # Auto-filter by git repo when inside one
        workspaces = true;
        # Search bar at the top (fzf-like)
        invert = true;

        # Keep history clean, exclude trivial commands
        history_filter = [
          "^cd$"
          "^ls$"
          "^clear$"
          "^exit$"
          "^pwd$"
        ];

        # Track subcommands for better `atuin stats`
        stats.common_subcommands = [
          "cargo"
          "docker"
          "git"
          "go"
          "kubectl"
          "nix"
          "npm"
          "systemctl"
          "tmux"
          "task"
          "dagger"
          "gh"
          "brew"
        ];
      }
      // lib.optionalAttrs (atuinSyncAddress != null) {
        sync_address = atuinSyncAddress;
        auto_sync = true;
        # The daemon runs every periodic sync and reads its interval from
        # daemon.sync_frequency. The top-level sync_frequency applies only
        # when the daemon is off.
        daemon.sync_frequency = "5m";
      }
      // lib.optionalAttrs (atuinSyncAddress == null) {
        # atuin 18.26 and later read sync.mode. "off" turns off record
        # sync on the hosts without a local sync server. The synced hosts
        # keep the default, "full".
        sync.mode = "off";
      }
      // lib.optionalAttrs (config.dotfiles.hostname == "terrarium") {
        # Read the encryption key straight from the macOS host's atuin data
        # dir, which Lima mounts into the guest at the same absolute path.
        # The guest decrypts the same synced history as the host without a
        # local copy, so `atuin login` does not need `-k`. The mount is
        # read-only, which is fine -- atuin only reads the key. The
        # `systemd.user` guards below keep a missing mount from hanging
        # every shell.
        key_path = atuinKeyPath;
      }
      //
        lib.optionalAttrs
          (
            !builtins.elem config.dotfiles.hostname [
              "terrarium"
              "linux"
            ]
          )
          {
            # Search through the daemon's in-memory index, which ranks
            # results by frequency and recency scores. The fuzzy syntax of
            # this mode does not support the `|` (OR) operator. When the
            # client cannot reach the daemon, it falls back to plain fuzzy
            # search and shows a warning on every search. Terrarium and the
            # dev container ("linux") keep plain fuzzy search because their
            # daemon does not always run. The `systemd.user` guards below
            # keep the terrarium daemon down whenever the host key mount is
            # missing. The published dev shell image has no systemd and does
            # not start a daemon.
            search_mode = "daemon-fuzzy";
          };
    };

    jq.enable = true;
    trippy.enable = true;
    lazydocker = {
      enable = true;
      settings = {
        # `settings` replaces the home-manager module's default wholesale,
        # so re-state the compose template it ships with.
        commandTemplates.dockerCompose = "docker compose";

        gui.theme = {
          activeBorderColor = [
            "#${config.lib.stylix.colors.base0D}"
            "bold"
          ];
          inactiveBorderColor = [ "#${config.lib.stylix.colors.base04}" ];
          selectedLineBgColor = [ "#${config.lib.stylix.colors.base02}" ];
          optionsTextColor = [ "#${config.lib.stylix.colors.base0C}" ];
        };
      };
    };
    # Difftool mode makes `git difftool` run difft and leaves `git diff`
    # on delta, which home/git.nix sets as the pager.
    difftastic = {
      enable = true;
      git = {
        enable = true;
        mode = "difftool";
      };
    };
    docker-cli.enable = true;

    nh = {
      enable = true;
      flake = "${config.dotfiles.reposDir}/dotfiles";
    };

    tealdeer = {
      enable = true;
      settings.updates.auto_update = true;
    };
  };

  # The comma and nix-index wrappers of nix-index-database do not set a
  # version, a homepage, or a description. The inventory reads the packages
  # that they wrap instead, so `task nix:pkg-diff` reports their bumps.
  dotfiles.extraInventoryPackages = [
    pkgs.comma
    pkgs.nix-index-unwrapped
  ];

  # The Dagger CLI removes engine containers of other versions, and their
  # caches, each time it connects to its own engine. Keep them so that
  # projects pinned to different Dagger versions each keep their own engine.
  #
  # The agents on the terrarium VM start from a bash login shell, and
  # home-manager does not manage bash on that host. hosts/nixos/terrarium.nix
  # makes /etc/profile load home.sessionVariables, so the agents get this
  # variable.
  home.sessionVariables.DAGGER_LEAVE_OLD_ENGINE = "1";

  # The Dagger CLI mounts $XDG_CONFIG_HOME/dagger/engine.json over the
  # engine image's /etc/dagger/engine.json when it creates the engine
  # container. The file replaces the image's config, so it repeats the
  # image's docker.io mirror. The xdg.configFile block in this module sets
  # the whole attribute set, so this entry names the same path through
  # home.file. The CLI on macOS reads the same path, so only the terrarium
  # VM gets the file. The engines on the macOS hosts keep their default
  # policies.
  #
  # The engine's default garbage collection prunes every unused result,
  # cache volumes included, until 20% of the disk is free. On a nearly full
  # disk, it empties the cache volumes after every session. The defaults also
  # drop each cache volume that no session used for 48 hours, so setting
  # gc.maxUsedSpace alone does not keep them. The one policy here sets no
  # free-space floor and bounds only the engine's own use, as its garbage
  # collector measures it. The engine resolves maxUsedSpace against the size
  # of the disk that holds its state, and sweepSize against maxUsedSpace. It
  # counts each share in whole GiB, adds one, and returns that many decimal
  # gigabytes. The bound of "20%" therefore comes to a little less than a
  # fifth of the disk.
  #
  # After each session ends, the engine compares its use with the bound.
  # When its use is more than the bound, the engine removes the least
  # recently used results until its use falls to about 80% of the bound. It
  # keeps every result that a running session holds. One sweep of a fifth of
  # the bound makes room for many sessions. The engine therefore does not
  # prune a little after each one.
  #
  # The bound applies to each engine container. DAGGER_LEAVE_OLD_ENGINE
  # keeps one engine per Dagger version, and each engine has its own state
  # volume and its own bound. No policy in this file watches free space, so
  # the engine of an old version keeps its cache however full the disk gets.
  # The engines of a few Dagger versions can together fill the disk. Remove
  # an old engine with `docker rm -fv dagger-engine-<version>` when no
  # project uses that version.
  #
  # The Lima config of each macOS host sets the size of the VM disk, and the
  # bound scales with it. A 120 GiB disk gives a bound of about 22 GiB, which
  # holds the Nix and Go cache volumes of the toolchains several times over.
  home.file."${config.xdg.configHome}/dagger/engine.json" =
    lib.mkIf (config.dotfiles.hostname == "terrarium")
      {
        source = (pkgs.formats.json { }).generate "dagger-engine.json" {
          registries."docker.io".mirrors = [ "mirror.gcr.io" ];
          gc.policies = [
            {
              all = true;
              maxUsedSpace = "20%";
              sweepSize = "20%";
            }
          ];
        };
      };

  home.packages =
    with pkgs;
    [
      copilotApiProxyWrapped
      bfs
      go-task
      yq-go
      viddy
      doppler
      dagger
      nvd
      nurl
      sops
      age
      hyperfine
      sd
      procs
      xh
      knot-dns
      dive
      cosign
      tokei
      gping
      lefthook
      tfswitchWrapped
      tflintWrapped
      (if config.dotfiles.hostname == "terrarium" then devboxWrapped else devbox)
      angle-grinder
      zstd
      pv
      progress
    ]
    ++ lib.optionals pkgs.stdenv.hostPlatform.isDarwin [
      mdcopy
    ];

  # Relocates the tofu CLI config out of ~/.terraform.d/ so the Claude
  # sandbox (which blocks $HOME) can reach it via TF_CLI_CONFIG_FILE.
  # Credentials-free on purpose: backend tokens are supplied at runtime
  # via TF_TOKEN_* env vars, never stored here.
  #
  # plugin_cache_dir shares downloaded providers across all checkouts and
  # worktrees: providers download once into ~/.terraform.d/plugin-cache and
  # each .terraform/providers entry becomes a symlink into it. This keeps the
  # per-worktree .terraform copies workmux seeds (home/claude.nix files.copy)
  # lightweight. Enabling the cache can make the *first* init in a pre-existing
  # repo fail on a checksum mismatch if its lockfile lacks h1: hashes -- fix
  # once with `tofu providers lock`.
  xdg.configFile = {
    "opentofu/tofurc".text = ''
      disable_checkpoint           = true
      disable_checkpoint_signature = true
      plugin_cache_dir             = "${config.home.homeDirectory}/.terraform.d/plugin-cache"
    '';
  }
  // gnuCarapaceChoices;

  # tfswitch defaults to symlinking /usr/local/bin/tofu (denied by the
  # Claude sandbox) and falls back to ~/bin (creation also denied).
  # Point it at ~/.terraform.versions/bin, which lives under a path
  # already in the sandbox's allowWrite list for the opentofu bundle.
  home.file.".tfswitch.toml".text = ''
    bin = "${config.home.homeDirectory}/.terraform.versions/bin/tofu"
    product = "opentofu"
  '';

  # tfswitch installs the `tofu` symlink into ~/.terraform.versions/bin but
  # never creates that directory itself -- when the parent is missing it
  # silently falls back to symlinking ~/bin, which the Claude sandbox denies.
  # Materialize the directory at activation (independent of the tfswitchWrapped
  # runtime mkdir) so the configured bin path always wins.
  home.file.".terraform.versions/bin/.keep".text = "";

  # tofu/terraform will not create the plugin_cache_dir themselves -- they warn
  # and skip caching when it is absent. Materialize it at activation (same
  # pattern as the tfswitch bin dir above) so the tofurc setting always takes.
  home.file.".terraform.d/plugin-cache/.keep".text = "";

  home.sessionPath = [ "$HOME/.terraform.versions/bin" ];

  # On terrarium the daemon is useless without the host key mount. It dies
  # at startup ("could not load encryption key"), but atuin-daemon.socket
  # keeps listening. Fish's preexec hook runs `atuin history start` on each
  # Enter and waits for it. Against the dead daemon, each call stalls the
  # shell for 0.5 to 2 seconds before atuin saves the command locally. When
  # the socket is not listening at all, the client instead falls back to
  # direct sqlite in ~10ms, silently. These guards force that fallback
  # whenever the daemon cannot work:
  #
  # - ConditionPathExists on the socket is the load-bearing guard: no key,
  #   no listener, instant fallback. The service gets the same condition
  #   because default.target also starts it directly; without it a missing
  #   key means a permanent crash loop (Restart=on-failure with capped
  #   backoff) that systemd's default 5-in-10s start limit never trips.
  # - The start limit handles every other crash cause: when a
  #   socket-activated service hits its limit, systemd fails the socket
  #   with service-start-limit-hit and closes the listener. The window is
  #   widened past the default because the restart backoff paces starts at
  #   ~2 per 10s. A transient flap can burn the budget and park atuin in
  #   the sqlite fallback until the next login or a manual
  #   `systemctl --user reset-failed 'atuin-daemon*'` -- degraded history
  #   sync, never a hung shell.
  systemd.user = lib.mkIf (config.dotfiles.hostname == "terrarium") {
    sockets.atuin-daemon.Unit.ConditionPathExists = atuinKeyPath;
    services.atuin-daemon.Unit = {
      ConditionPathExists = atuinKeyPath;
      StartLimitIntervalSec = "1h";
      StartLimitBurst = 5;
    };
  };

  # Self-hosted atuin sync server, bound to loopback: the local client
  # reaches it directly and the Lima guest via host.lima.internal, but it
  # is never exposed to the LAN, so leaving registration open is low-risk.
  # ATUIN_CONFIG_DIR isolates server state from the home-manager-managed
  # client config at ~/.config/atuin.
  #
  # The server does not use the graphical session or the login keychain.
  # So it runs in the per-user launchd domain, which a system daemon of
  # home-manager loads at boot. The server then answers SSH clients while
  # the Mac waits at the login window.
  launchd.agents.atuin-server = lib.mkIf pkgs.stdenv.hostPlatform.isDarwin {
    enable = true;
    domain = "user";
    config = {
      ProgramArguments = [
        (lib.getExe' config.programs.atuin.package "atuin-server")
        "start"
      ];
      KeepAlive = true;
      RunAtLoad = true;
      EnvironmentVariables = {
        ATUIN_HOST = "127.0.0.1";
        ATUIN_PORT = toString atuinPort;
        ATUIN_OPEN_REGISTRATION = "true";
        ATUIN_DB_URI = "sqlite://${atuinServerDataDir}/atuin.db";
        ATUIN_CONFIG_DIR = atuinServerDataDir;
      };
      StandardOutPath = "${atuinServerDataDir}/server.log";
      StandardErrorPath = "${atuinServerDataDir}/server.err.log";
    };
  };

  # launchd opens StandardOutPath/StandardErrorPath at load time and does
  # not create their parent directory, so the data dir must exist before
  # home-manager's setupLaunchAgents bootstraps the agent -- otherwise the
  # bootstrap fails on the missing log paths. Ordered after writeBoundary
  # (the dir's home lives under $HOME) and before setupLaunchAgents.
  home.activation.ensureAtuinServerDir = lib.mkIf pkgs.stdenv.hostPlatform.isDarwin (
    lib.hm.dag.entryBetween [ "setupLaunchAgents" ] [ "writeBoundary" ] ''
      run mkdir -p ${lib.escapeShellArg atuinServerDataDir}
    ''
  );
}
