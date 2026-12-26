# Builds the flake check `terrarium-loopback`. `tables` holds
# networking.nftables.tables of the terrarium VM.
#
# The daemon redirects each TCP connection of a non-root process to
# Envoy, except that it redirects a connection to port 53 to its DNS
# proxy. The `terrarium-loopback` table of hosts/nixos/terrarium.nix
# sends a connection to any other port of a loopback address straight
# to the server instead.
#
# The check loads the tables into a new network namespace and runs
# terrarium-loopback-probe.py there. The probe fails in each of these
# cases:
#
# - A TCP connection to a closed port on a loopback address opens
#   instead of failing with `connection refused`.
# - A TCP connection to a server on a loopback address reaches another
#   server, such as Envoy.
# - A TCP connection to port 53 of CoreDNS skips the DNS proxy of the
#   daemon.
# - A TCP connection to an address of the VM outside loopback skips
#   Envoy.
#
# The daemon replaces the boot-time `terrarium` table with its own. So
# the check loads the nat_output chain that terrarium 0.7.0 writes in
# place of that table. The chain of the daemon accepts the connections
# of root and of Envoy before it redirects. Root in the namespace runs
# the probe, so the chain of the check omits those rules.
{
  pkgs,
  lib,
  tables,
}:
let
  daemonTable = ''
    table inet terrarium {
      chain nat_output {
        type nat hook output priority dstnat; policy accept;
        udp dport 53 redirect to :53
        tcp dport 53 redirect to :53
        tcp dport 80 redirect to :15080
        tcp dport 443 redirect to :15443
        meta l4proto tcp redirect to :15001
      }
    }
  '';
  hostTables = lib.concatStrings (
    lib.mapAttrsToList (name: table: ''
      table ${table.family} ${name} {
      ${table.content}
      }
    '') (lib.filterAttrs (name: table: table.enable && name != "terrarium") tables)
  );
in
pkgs.runCommand "terrarium-loopback"
  {
    nativeBuildInputs = [
      pkgs.iproute2
      pkgs.nftables
      pkgs.python3
      pkgs.util-linux
    ];
    ruleset = hostTables + daemonTable;
    passAsFile = [ "ruleset" ];
  }
  ''
    unshare -rn sh -c '
      set -e
      ip link set lo up
      ip addr add 192.0.2.1/32 dev lo
      nft -f "$rulesetPath"
      python3 -I ${./terrarium-loopback-probe.py}
    '
    touch $out
  ''
