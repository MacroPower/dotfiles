# Builds the flake check `mcp-host-proxy`. `macs` holds the
# home-manager configuration of every macOS host, by name, and `guest`
# is the one of the terrarium VM. Every Mac runs the same terrarium
# image. So each server of `servers` must run on every Mac and reach the
# sessions of the guest at one loopback URL, even on a Mac whose own
# sessions leave the server off. The `hostProxy` entry of a server in
# home/claude.nix configures that path, and flake.nix sets `servers`. The
# check reads the URL from the server entry of the guest:
#
# - The guest renders the server as an `http` server, with no command
#   and no secret.
# - A systemd socket of the guest listens on the port of the URL and
#   forwards it to host.lima.internal.
# - Each Mac that renders the server in its own sessions renders it at
#   the URL of the guest.
# - A launchd agent of each Mac runs the command of the server with
#   `--listen` on the port of the URL.
# - A launchd agent of each Mac watches the directory of the sops-nix
#   secrets and restarts the agent of the server.
# - The Lima defaults of each Mac keep Lima from forwarding each port
#   that a host proxy socket of the guest listens on. The rule covers a
#   range of ports, because Lima reads its rules only when the VM
#   starts. A rule for one port does not cover the port of a server that
#   a `task switch` adds while the VM runs.
# - Each Mac that runs a gmail proxy installs its sign-in command,
#   gmail-mcp-login, and the guest does not install it.
#
# Evaluation fails with a list of the broken conditions when any of them
# does not hold.
{
  pkgs,
  lib,
  macs,
  guest,
  servers,
}:
let
  # The loopback addresses that the host proxy sockets of the guest
  # listen on.
  guestListens = lib.mapAttrsToList (_: socket: socket.Socket.ListenStream) (
    lib.filterAttrs (name: _: lib.hasPrefix "mcp-host-proxy-" name) guest.systemd.user.sockets
  );

  # home/virtualization.nix writes the Lima defaults as JSON.
  ignoresGuestPort =
    macHome: port:
    lib.any (
      rule:
      (rule.ignore or false)
      && rule ? guestPortRange
      && lib.elem port (
        map toString (lib.range (lib.head rule.guestPortRange) (lib.last rule.guestPortRange))
      )
    ) (builtins.fromJSON macHome.home.file.".lima/_config/default.yaml".text).portForwards;

  installsGmailLogin = home: lib.any (p: (p.name or "") == "gmail-mcp-login") home.home.packages;

  # The port of the loopback URL of the guest's server, or "" when the
  # guest does not render one.
  guestPort =
    name:
    let
      # The mcp module of home-manager sets each unset field to null.
      match = builtins.match "http://127\\.0\\.0\\.1:([0-9]+)/.*" (
        toString (guest.programs.mcp.servers.${name}.url or null)
      );
    in
    if match == null then "" else builtins.head match;

  guestFaults = lib.concatMap (
    name:
    let
      guestServer = guest.programs.mcp.servers.${name};
      port = guestPort name;
      socket = guest.systemd.user.sockets."mcp-host-proxy-${name}" or null;
      service = guest.systemd.user.services."mcp-host-proxy-${name}" or null;
    in
    lib.optional (
      guestServer.type != "http" || port == ""
    ) "${name}: the guest does not render an http server at a loopback URL"
    ++ lib.optional (
      guestServer.command != null
    ) "${name}: the guest server still runs a command in the session"
    ++ lib.optional (
      socket == null || socket.Socket.ListenStream != "127.0.0.1:${port}"
    ) "${name}: no systemd socket of the guest listens on 127.0.0.1:${port}"
    ++ lib.optional (
      service == null
      || !(lib.hasSuffix " host.lima.internal:${port}" (lib.head service.Service.ExecStart))
    ) "${name}: no service of the guest forwards the port to host.lima.internal:${port}"
  ) servers;

  macFaults =
    macName: macHome:
    lib.concatMap (
      name:
      let
        port = guestPort name;
        macServer = macHome.programs.mcp.servers.${name} or null;
        agent = macHome.launchd.agents."mcp-host-proxy-${name}" or null;
        restart = macHome.launchd.agents.mcp-host-proxy-restart or null;
      in
      lib.optional (
        macServer != null
        && (macServer.type != "http" || (macServer.url or null) != guest.programs.mcp.servers.${name}.url)
      ) "${macName}: ${name}: the Mac does not render the server at the URL of the guest"
      ++ lib.optional (
        agent == null
        ||
          lib.takeEnd 2 agent.config.ProgramArguments != [
            "--listen"
            "127.0.0.1:${port}"
          ]
      ) "${macName}: ${name}: no launchd agent of the Mac runs the proxy on 127.0.0.1:${port}"
      ++
        lib.optional
          (
            restart == null
            || agent == null
            || !(lib.elem (dirOf macHome.sops.defaultSymlinkPath) restart.config.WatchPaths)
            || !(lib.elem agent.config.Label restart.config.ProgramArguments)
          )
          "${macName}: ${name}: no launchd agent of the Mac restarts the proxy after sops-nix writes new secrets"
    ) servers
    ++ lib.concatMap (
      listen:
      let
        port = lib.last (lib.splitString ":" listen);
      in
      lib.optional (!(ignoresGuestPort macHome port))
        "${macName}: no ignore rule for a port range in the Lima defaults covers guest port ${port} of a host proxy socket"
    ) guestListens
    ++ lib.optional (
      macHome.launchd.agents ? mcp-host-proxy-gmail && !(installsGmailLogin macHome)
    ) "${macName}: the Mac runs a gmail proxy but does not install gmail-mcp-login";

  faults =
    guestFaults
    ++ lib.concatLists (lib.mapAttrsToList macFaults macs)
    ++ lib.optional (installsGmailLogin guest) "the guest installs gmail-mcp-login";
in
assert lib.assertMsg (faults == [ ]) "mcp-host-proxy:\n${lib.concatStringsSep "\n" faults}";
pkgs.runCommand "mcp-host-proxy-check" { } "touch $out"
