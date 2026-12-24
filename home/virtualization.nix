{
  pkgs,
  lib,
  config,
  ...
}:
let
  # The port of the hardened Dagger engine of the workmux VM. The engine
  # service in hosts/nixos/dagger-sandbox-engine.nix publishes it, and
  # the ignore rule in lima/terrarium.yaml keeps the standalone
  # terrarium instance from forwarding it. Nix does not tie the three
  # copies together, so change them together.
  daggerEnginePort = 18412;
in
{
  home.packages = with pkgs; [
    lima
    qemu
  ];

  # Lima fills every instance's unset fields from this file each time the
  # instance starts. Workmux generates its own config for each sandbox VM
  # and does not expose Lima's audio fields. This file reaches both those
  # VMs and terrarium.
  #
  # The audio fields attach the Mac's speakers and microphone as a
  # virtio-sound device so voice mode in Claude Code works inside the
  # VMs. Lima marks them experimental, and microphone needs Lima 2.3.0 or
  # later. The VZ driver reads "default" as virtio-sound. QEMU reads it as
  # CoreAudio playback and ignores microphone.
  #
  # The ignore rules keep Lima from forwarding the guest ports of
  # dotfiles.lima.ignoredGuestPorts and
  # dotfiles.lima.ignoredGuestPortRanges back to the host. The first
  # option holds ports such as the one of aven's sync proxy
  # (home/aven.nix), and the second holds the range of the MCP host
  # proxies (home/claude.nix).
  #
  # The last rule forwards the port of the hardened Dagger engine to the
  # Unix socket dotfiles.lima.daggerEngineSocket, which sandboxed
  # commands of Claude Code use. Lima binds the socket with mode 0600,
  # so only the user of the Mac can connect. Lima creates the socket
  # only while a guest listens on the port, so the rule does nothing on
  # a host without a workmux VM. The engine binds 0.0.0.0 in the VM,
  # and this rule on the default guest IP 127.0.0.1 matches that bind
  # before the fallback rule of Lima. So Lima does not also forward the
  # port to TCP on the Mac. A TCP port there accepts every process and
  # every user of the Mac.
  #
  # Lima puts the rules of an instance before the rules of this file.
  # Every instance gets this rule, and the instance that starts last
  # takes the socket. When that instance stops, Lima removes the socket
  # for every instance. So only the workmux VM runs the engine.
  # hosts/nixos/dagger-sandbox-engine.nix starts the engine only on that
  # VM, and lima/terrarium.yaml ignores the port on the standalone
  # terrarium.
  #
  # lib.generators.toYAML writes JSON, which Lima reads as YAML. The file
  # remains a string in the evaluation, so the mcp-host-proxy check
  # (lib/mcp-host-proxy-check.nix) parses it with builtins.fromJSON on
  # every system.
  home.file.".lima/_config/default.yaml".text = lib.generators.toYAML { } {
    audio = {
      device = "default";
      microphone = true;
    };
    portForwards =
      map (port: {
        guestPort = port;
        ignore = true;
      }) (lib.unique config.dotfiles.lima.ignoredGuestPorts)
      ++ map (range: {
        guestPortRange = [
          range.from
          range.to
        ];
        ignore = true;
      }) (lib.unique config.dotfiles.lima.ignoredGuestPortRanges)
      ++ [
        {
          guestPort = daggerEnginePort;
          hostSocket = config.dotfiles.lima.daggerEngineSocket;
        }
      ];
  };
}
