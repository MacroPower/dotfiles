{
  pkgs,
  lib,
  config,
  ...
}:

let
  inherit (lib) mkOption types;
  cfg = config.dotfiles.kubernetes;

  helmPlugins = [
    pkgs.kubernetes-helmPlugins.helm-diff
    pkgs.kubernetes-helmPlugins.helm-unittest
    pkgs.helm-schema
  ]
  ++ cfg.extraHelmPlugins;

  # The wrapper of nixpkgs puts the version in its name and sets neither
  # pname nor version. Set both, so that the inventory lists the version
  # and `task nix:pkg-diff` reports the bumps of helm.
  helmWrapped =
    (pkgs.wrapHelm pkgs.kubernetes-helm {
      plugins = helmPlugins;
    }).overrideAttrs
      {
        pname = "helm";
        inherit (pkgs.kubernetes-helm) version;
      };
in
{
  options.dotfiles.kubernetes = {
    extraPackages = mkOption {
      type = types.listOf types.package;
      default = [ ];
      description = "Additional Kubernetes-related packages.";
    };

    extraKrewPlugins = mkOption {
      type = types.listOf types.nonEmptyStr;
      default = [ ];
      description = "Additional kubectl krew plugin names to install.";
    };

    extraHelmPlugins = mkOption {
      type = types.listOf types.package;
      default = [ ];
      description = "Additional Helm plugins to install.";
    };
  };

  config = {
    # The inventory does not see the plugins inside the helm wrapper, so
    # list them here. `task nix:pkg-diff` then reports their bumps.
    dotfiles.extraInventoryPackages = helmPlugins;

    home = {
      packages =
        with pkgs;
        [
          kubectl
          kubeconform
          kustomize
          helmWrapped
          kubectx
          cilium-cli
          hubble
          krew
          stern
          kubelogin
          fluxcd
          chart-testing
          cmctl
          argocd
          spacectl
        ]
        ++ cfg.extraPackages;
    };

    programs = {
      krewfile = {
        enable = true;
        krewPackage = pkgs.krew;
        indexes = {
          default = "https://github.com/kubernetes-sigs/krew-index.git";
          netshoot = "https://github.com/nilic/kubectl-netshoot.git";
        };
        plugins = [
          "netshoot/netshoot" # https://github.com/nilic/kubectl-netshoot
          "gadget" # inspektor gadget
          "tree" # https://github.com/ahmetb/kubectl-tree
          "blame" # https://github.com/knight42/kubectl-blame
          "get-all" # https://github.com/corneliusweig/ketall
          "graph" # https://github.com/steveteuber/kubectl-graph
          "krew"
        ]
        ++ cfg.extraKrewPlugins;
      };

      kubecolor = {
        enable = true;
        enableAlias = true;
        # kubecolor defaults to preset "auto", which probes the terminal
        # background and always resolves to dark under TERM=tmux-*.
        settings.preset = if config.stylix.polarity == "light" then "light" else "dark";
      };
    };
  };
}
