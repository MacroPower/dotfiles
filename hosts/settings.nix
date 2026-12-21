{ pkgs }:
{
  experimental-features = [
    "nix-command"
    "flakes"
  ];
  # A trusted user can set every daemon setting, such as post-build-hook,
  # which the root daemon runs, and can import unsigned store paths. So
  # trust equals root access. Sandboxed Claude Code commands on macOS
  # reach the daemon socket, so the primary user remains untrusted.
  trusted-users = [ "root" ];
  allowed-users = [
    "root"
  ]
  ++ (if pkgs.stdenv.hostPlatform.isDarwin then [ "@admin" ] else [ "@wheel" ]);
  # macOS Seatbelt rejects a sandbox profile whose path data for one
  # operation exceeds 64 KiB. Sandboxed builds with more than about 1060
  # store paths in their input closure therefore fail with no log output
  # (NixOS/nix#4119). darwin-system and home-manager-files exceed that cap.
  sandbox = pkgs.stdenv.hostPlatform.isLinux;
  substituters = [
    "https://cache.nixos.org"
    "https://cache.numtide.com"
  ];
  trusted-substituters = [
    "https://cache.nixos.org"
    "https://cache.numtide.com"
  ];
  trusted-public-keys = [
    "cache.nixos.org-1:6NCHdD59X431o0gWypbMrAURkbJ16ZPMQFGspcDShjY="
    "niks3.numtide.com-1:DTx8wZduET09hRmMtKdQDxNNthLQETkc/yaX7M4qK0g="
  ];
  require-sigs = true;
  # Fetch cached outputs even for derivations that set allowSubstitutes = false.
  # The nix-darwin linux-builder VM pulls in trivial aarch64-linux files (e.g.
  # /etc/nix/registry.json) marked no-substitute; on macOS those can only build
  # once the builder VM is already running, a bootstrap deadlock. The outputs
  # are generic and live in cache.nixos.org, so substituting them is safe.
  always-allow-substitutes = true;
  allow-import-from-derivation = false;
  accept-flake-config = false;
  fallback = true;
  connect-timeout = 10;
  download-attempts = 3;
  # A failing derivation (e.g. a flaky pytestCheckPhase) no longer aborts the
  # whole build; everything not downstream of it still completes, so a rerun
  # only rebuilds the failures.
  keep-going = true;
}
