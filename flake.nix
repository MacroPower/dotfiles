{
  description = "jacobcolvin dotfiles";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixpkgs-unstable";
    flake-parts = {
      url = "github:hercules-ci/flake-parts";
      inputs.nixpkgs-lib.follows = "nixpkgs";
    };
    nix-darwin = {
      url = "github:nix-darwin/nix-darwin";
      inputs.nixpkgs.follows = "nixpkgs";
    };
    home-manager = {
      url = "github:nix-community/home-manager";
      inputs.nixpkgs.follows = "nixpkgs";
    };
    krewfile = {
      url = "github:brumhard/krewfile";
      inputs.nixpkgs.follows = "nixpkgs";
    };
    # No nixpkgs follows: building against llm-agents' own pinned nixpkgs
    # lets its packages substitute from cache.numtide.com.
    llm-agents.url = "github:numtide/llm-agents.nix";
    dagger = {
      url = "github:dagger/nix";
      inputs.nixpkgs.follows = "nixpkgs";
    };
    stylix = {
      url = "github:nix-community/stylix";
      inputs.nixpkgs.follows = "nixpkgs";
      inputs.gnome-shell.follows = "gnome-shell";
    };
    # stylix pins gnome-shell from gitlab.gnome.org, whose API archive
    # endpoint 404s for unauthenticated fetches; use the GitHub mirror
    # at the same rev. The mirror is an input of its own, because Lix
    # writes a lock entry for a nested url that Nix rejects as outdated,
    # and the CI container runs Nix.
    gnome-shell = {
      url = "github:GNOME/gnome-shell/c3d48039cc35374cd00f05bdb3b36a17809d59a8";
      flake = false;
    };
    nix-index-database = {
      url = "github:nix-community/nix-index-database";
      inputs.nixpkgs.follows = "nixpkgs";
    };
    sops-nix = {
      url = "github:Mic92/sops-nix";
      inputs.nixpkgs.follows = "nixpkgs";
    };
    rycee-nur = {
      url = "gitlab:rycee/nur-expressions";
      flake = false;
    };
    nur-jacobcolvin = {
      url = "git+https://nur.jacobcolvin.com";
      inputs.nixpkgs.follows = "nixpkgs";
    };
    nix-homebrew = {
      url = "github:zhaofengli/nix-homebrew";
      inputs.brew-src.follows = "brew-src";
    };
    # This repo pins Homebrew itself instead of taking nix-homebrew's pin.
    # The homebrew-cask tap tracks HEAD, so it can adopt cask DSL
    # (`zap :not_required`) before nix-homebrew bumps its pin to a Homebrew
    # that parses it. Keep this version at or above nix-homebrew's pin.
    brew-src = {
      url = "github:Homebrew/brew/7.0.19";
      flake = false;
    };
    homebrew-core = {
      url = "github:homebrew/homebrew-core";
      flake = false;
    };
    homebrew-cask = {
      url = "github:homebrew/homebrew-cask";
      flake = false;
    };
    homebrew-bundle = {
      url = "github:homebrew/homebrew-bundle";
      flake = false;
    };
    homebrew-fuse-t = {
      url = "github:macos-fuse-t/homebrew-cask";
      flake = false;
    };
    nixos-lima = {
      url = "github:nixos-lima/nixos-lima";
      inputs.nixpkgs.follows = "nixpkgs";
      inputs.nixpkgs-unstable.follows = "nixpkgs";
    };
    treefmt-nix = {
      url = "github:numtide/treefmt-nix";
      inputs.nixpkgs.follows = "nixpkgs";
    };
  };

  outputs =
    inputs@{
      self,
      nixpkgs,
      flake-parts,
      treefmt-nix,
      ...
    }:
    flake-parts.lib.mkFlake { inherit inputs; } {
      imports = [
        treefmt-nix.flakeModule
      ];

      systems = [
        "aarch64-darwin"
        "aarch64-linux"
        "x86_64-linux"
      ];

      perSystem =
        {
          config,
          pkgs,
          system,
          ...
        }:
        {
          treefmt.programs = {
            nixfmt.enable = true;
            deadnix.enable = true;
            statix.enable = true;
            shfmt = {
              enable = true;
              indent_size = 2;
              simplify = true;
            };
            prettier.enable = true;
            gofmt.enable = true;
            rustfmt.enable = true;
          };

          # Git ignores the target directory of each crate under tools/,
          # where cargo writes its build output, and the harper clone of
          # prose-lint. Devbox writes its environment to .devbox. treefmt
          # reads every file of a source that has no .git directory, so it
          # skips these directories by name.
          treefmt.settings.excludes = [
            ".devbox/*"
            "tools/*/target/*"
            "tools/prose-lint/harper/*"
          ];

          # `dagger generate` writes these files, and `task
          # dagger:generate:check` fails when they differ from its output.
          treefmt.settings.formatter.gofmt.excludes = [
            "*/dagger.gen.go"
            "*/internal/dagger/*"
          ];

          checks =
            let
              inherit (nixpkgs) lib;
              filterSystem = lib.filterAttrs (
                _: cfg: (cfg.pkgs.stdenv.hostPlatform.system or cfg.config.nixpkgs.hostPlatform) == system
              );
            in
            lib.mergeAttrsList [
              (lib.mapAttrs' (name: cfg: lib.nameValuePair "${name}_home" cfg.activationPackage) (
                filterSystem self.homeConfigurations
              ))
              (lib.mapAttrs (_: cfg: cfg.config.system.build.toplevel) (
                filterSystem (self.darwinConfigurations // self.nixosConfigurations)
              ))
              {
                sops-format = import ./lib/sops-format-check.nix {
                  inherit pkgs;
                  prettier = config.treefmt.programs.prettier.package;
                };
              }
              (lib.optionalAttrs (lib.hasSuffix "-linux" system) (
                let
                  arch = builtins.head (lib.splitString "-" system);
                  host = self.nixosConfigurations."terrarium-${arch}";
                  home = host.config.home-manager.users.${host.config.dotfiles.system.username};
                in
                {
                  neovim-headless = import ./lib/neovim-check.nix {
                    inherit (host) pkgs;
                    inherit home;
                  };

                  claude-sandbox-pin = import ./lib/claude-sandbox-pin-check.nix {
                    inherit (host) pkgs;
                    inherit lib;
                    macs = lib.mapAttrs (
                      _: darwin: darwin.config.home-manager.users.${darwin.config.system.primaryUser}
                    ) self.darwinConfigurations;
                    guest = home;
                  };

                  cf-wrapper = import ./lib/cf-wrapper-check.nix {
                    inherit (host) pkgs;
                    inherit lib;
                    macs = lib.mapAttrs (
                      _: darwin: darwin.config.home-manager.users.${darwin.config.system.primaryUser}
                    ) self.darwinConfigurations;
                    linuxHomes =
                      lib.mapAttrs (
                        _: nixos: nixos.config.home-manager.users.${nixos.config.dotfiles.system.username}
                      ) self.nixosConfigurations
                      // lib.mapAttrs (_: home: home.config) self.homeConfigurations;
                    guest = home;
                  };

                  claude-check-in = import ./lib/claude-check-in-check.nix {
                    inherit (host) pkgs;
                    inherit lib home;
                  };

                  claude-command-stdin = import ./lib/claude-command-stdin-check.nix {
                    inherit (host) pkgs;
                    inherit lib home;
                  };

                  claude-effort = import ./lib/claude-effort-check.nix {
                    inherit (host) pkgs;
                    inherit home;
                  };

                  claude-tmux-images = import ./lib/claude-tmux-images-check.nix {
                    inherit (host) pkgs;
                    inherit home;
                  };

                  claude-powerline-color = import ./lib/claude-powerline-color-check.nix {
                    inherit (host) pkgs;
                    inherit lib home;
                  };

                  delta-hyperlinks = import ./lib/delta-hyperlinks-check.nix {
                    inherit (host) pkgs;
                    inherit lib home;
                  };

                  workmux-status = import ./lib/workmux-status-check.nix {
                    inherit (host) pkgs;
                    inherit lib home;
                  };

                  aven-link = import ./lib/aven-link-check.nix {
                    inherit (host) pkgs;
                    inherit lib;
                    macs = lib.mapAttrs (
                      _: darwin: darwin.config.home-manager.users.${darwin.config.system.primaryUser}
                    ) self.darwinConfigurations;
                    guest = home;
                  };

                  aven-prime = import ./lib/aven-prime-check.nix {
                    inherit (host) pkgs;
                    inherit lib home;
                  };

                  lix-eval-cache = import ./lib/lix-eval-cache-check.nix {
                    inherit (host) pkgs;
                    inherit lib;
                    nix = host.config.nix.package;
                    macs = lib.mapAttrs (
                      _: darwin: darwin.config.home-manager.users.${darwin.config.system.primaryUser}
                    ) self.darwinConfigurations;
                    guest = home;
                  };

                  photo-cli = import ./lib/photo-cli-check.nix {
                    inherit (host) pkgs;
                    inherit lib;
                  };

                  btrix = import ./lib/btrix-check.nix {
                    inherit (host) pkgs;
                    inherit lib;
                    guest = home;
                  };

                  playwright-chromium = import ./lib/playwright-chromium-check.nix {
                    inherit (host) pkgs;
                    inherit lib;
                    hosts = filterSystem self.nixosConfigurations;
                  };

                  yt-dlp = import ./lib/yt-dlp-check.nix {
                    inherit (host) pkgs;
                    inherit lib;
                    guest = home;
                    homes =
                      lib.mapAttrs (
                        _: darwin: darwin.config.home-manager.users.${darwin.config.system.primaryUser}
                      ) self.darwinConfigurations
                      // lib.mapAttrs (
                        _: nixos: nixos.config.home-manager.users.${nixos.config.dotfiles.system.username}
                      ) self.nixosConfigurations
                      // lib.mapAttrs (_: home: home.config) self.homeConfigurations;
                  };

                  ca-bundle = import ./lib/ca-bundle-check.nix {
                    inherit (host) pkgs;
                    inherit lib;
                    hosts = lib.mapAttrs (_: nixos: nixos.config) self.nixosConfigurations;
                  };

                  # Every Mac runs the same terrarium image, so the check
                  # reads the proxies and the Lima defaults of every Mac,
                  # also of a Mac that leaves the gmail tool bundle off.
                  mcp-host-proxy =
                    let
                      macHome = darwin: darwin.config.home-manager.users.${darwin.config.system.primaryUser};
                    in
                    import ./lib/mcp-host-proxy-check.nix {
                      inherit (host) pkgs;
                      inherit lib;
                      macs = lib.mapAttrs (_: macHome) self.darwinConfigurations;
                      guest = home;
                      servers = [
                        "github"
                        "gmail"
                        "cloudflare"
                      ];
                    };

                  # Only the Macs run k9s, and every Mac takes its k9s
                  # settings from home/k9s.nix, so the check reads them
                  # from one Mac.
                  tmux-k9s-copy =
                    let
                      mac = builtins.head (lib.attrValues self.darwinConfigurations);
                    in
                    import ./lib/tmux-k9s-copy-check.nix {
                      inherit (host) pkgs;
                      tmuxConf = home.xdg.configFile."tmux/tmux.conf".source;
                      k9sSettings = mac.config.home-manager.users.${mac.config.system.primaryUser}.programs.k9s.settings;
                    };

                  tmux-obsidian-task = import ./lib/tmux-obsidian-task-check.nix {
                    inherit (host) pkgs;
                    inherit lib home;
                  };

                  devbox-git = import ./lib/devbox-git-check.nix {
                    inherit (host) pkgs;
                    inherit lib home;
                  };

                  terrarium-loopback = import ./lib/terrarium-loopback-check.nix {
                    inherit (host) pkgs;
                    inherit lib;
                    inherit (host.config.networking.nftables) tables;
                  };

                  # The check fails when run-online fails its tests, or
                  # when an activation step of terrarium that fetches from
                  # the network does not run its command through
                  # run-online.
                  run-online =
                    let
                      runOnline = import ./lib/run-online.nix { inherit (host) pkgs; };
                      steps = [
                        "installPlaywrightBrowser"
                        "installPython"
                        "krew"
                      ];
                      # lib.hasInfix matches with a regex, and a regex
                      # must not refer to a store path.
                      call = builtins.unsafeDiscardStringContext "run ${lib.getExe runOnline} ";
                      unwrapped = lib.filter (step: !(lib.hasInfix call home.home.activation.${step}.data)) steps;
                    in
                    assert lib.assertMsg (unwrapped == [ ])
                      "run-online: these activation steps of terrarium do not run their command through run-online: ${lib.concatStringsSep ", " unwrapped}";
                    runOnline.tests.behavior;
                }
              ))
            ];

          packages =
            let
              inherit (nixpkgs) lib;
              arch = builtins.head (lib.splitString "-" system);
              isLinux = lib.hasSuffix "-linux" system;
              # The pkgs of a host carries the shared overlays, which the
              # packages of this repo need, such as the harper of
              # harperOverlay.
              hostPkgs =
                if isLinux then
                  self.nixosConfigurations."terrarium-${arch}".pkgs
                else
                  self.darwinConfigurations."jacobcolvin@Jacobs-Mac-mini".pkgs;
            in
            {
              inherit (hostPkgs) prose-lint;
            }
            // lib.optionalAttrs isLinux {
              terrarium-image = self.nixosConfigurations."terrarium-${arch}".config.system.build.images.qemu-efi;
            };

        };

      flake =
        let
          inherit
            (import ./lib {
              inherit inputs self;
              paths = {
                home = ./home;
                hostMac = ./hosts/darwin/default.nix;
                hostLinux = ./hosts/linux/default.nix;
                stylix = ./lib/stylix.nix;
                aven = ./pkgs/aven.nix;
                chief = ./pkgs/chief.nix;
                clauth = ./pkgs/clauth.nix;
                digikam-bin = ./pkgs/digikam-bin.nix;
                displayplacer = ./pkgs/displayplacer.nix;
                gitunia = ./pkgs/gitunia.nix;
                otel-tui = ./pkgs/otel-tui.nix;
                zed-bin = ./pkgs/zed.nix;
                photo-cli = ./pkgs/photo-cli.nix;
                mcp-git = ./tools/mcp-git/package.nix;
                hook-router = ./tools/hook-router/package.nix;
                prose-lint = ./tools/prose-lint/package.nix;
                copilot-api-proxy = ./tools/copilot-api-proxy/package.nix;
                mcp-fetch = ./tools/mcp-fetch/package.nix;
                mcp-http-proxy = ./tools/mcp-http-proxy/package.nix;
                cookie = ./tools/cookie/package.nix;
                claude-audit = ./tools/claude-audit/package.nix;
                aven-ultra = ./tools/aven-ultra/package.nix;
                mcp-kubectx = ./tools/mcp-kubectx/package.nix;
                radar = ./pkgs/radar.nix;
                radar-desktop = ./pkgs/radar-desktop.nix;
                helm-schema = ./pkgs/helm-schema.nix;
                mcp-kagi = ./pkgs/mcp-kagi.nix;
                marksman-bin = ./pkgs/marksman-bin.nix;
                mcp-opentofu = ./tools/mcp-opentofu/package.nix;
                mcp-destiny = ./tools/mcp-destiny/package.nix;
                claude-json-sync = ./pkgs/claude-json-sync.nix;
                claude-powerline = ./pkgs/claude-powerline.nix;
                fira-code-symbols = ./pkgs/fira-code-symbols.nix;
                playwright-cli = ./pkgs/playwright-cli.nix;
                comfyui = ./pkgs/comfyui.nix;
                slugify = ./pkgs/slugify.nix;
                mdcopy = ./pkgs/mdcopy.nix;
                expire-claude-tmp = ./pkgs/expire-claude-tmp.nix;
                expire-clones = ./pkgs/expire-clones.nix;
                krewfileModule = ./lib/krewfile-module.nix;
              };
            })
            mkDarwin
            mkHome
            mkNixOS
            overlayTargets
            ;
        in
        {
          darwinConfigurations = {
            "jacobcolvin@Jacobs-Mac-mini" = mkDarwin (import ./hosts/darwin/mac-mini.nix);
            "jacobcolvin@Jacobs-MacBook-Pro" = mkDarwin (import ./hosts/darwin/mbp.nix);
          };

          nixosConfigurations =
            let
              mkLimaConfig =
                file: system:
                mkNixOS (
                  import file {
                    inherit (inputs) nixos-lima;
                    inherit system;
                  }
                );
            in
            {
              "nixos-truenas" = mkNixOS (import ./hosts/nixos/truenas.nix);
              "terrarium-aarch64" = mkLimaConfig ./hosts/nixos/terrarium.nix "aarch64-linux";
              "terrarium-x86_64" = mkLimaConfig ./hosts/nixos/terrarium.nix "x86_64-linux";
            };

          homeConfigurations = {
            "dev@aarch64-linux" = mkHome (import ./hosts/linux/container.nix "aarch64-linux");
            "dev@x86_64-linux" = mkHome (import ./hosts/linux/container.nix "x86_64-linux");
          };

          inventory = import ./lib/inventory.nix {
            inherit self;
            inherit (nixpkgs) lib;
          };

          # Attribute paths that this repo's overlays modify in nixpkgs, as a
          # JSON list for `task nix:build-plan` (see lib/default.nix).
          overlayTargets = builtins.toJSON (overlayTargets "x86_64-linux");
        };
    };
}
