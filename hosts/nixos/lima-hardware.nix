# Lima guest-agent integration and service stability.
# Called as: import ./lima-hardware.nix nixos-lima
nixos-lima:
{
  config,
  lib,
  pkgs,
  ...
}:
let
  user = config.dotfiles.system.username;

  # Replace the upstream lima-init script wholesale. The original appends
  # mount entries to /etc/fstab between #LIMA-START/#LIMA-END markers and
  # calls `systemctl restart local-fs.target`. NixOS regenerates
  # /etc/fstab from declarative `fileSystems` on every activation, so
  # those entries vanish on the next switch and systemd unmounts them.
  # The original awk also only converted `, ` separators to tabs, so
  # mount points containing literal spaces (e.g. macOS iCloud paths
  # under /Users/<name>/Library/Mobile Documents/...) produced
  # malformed fstab lines that systemd discarded.
  #
  # The replacement script emits systemd .mount units under
  # /run/systemd/system (NixOS does not touch /run, so the units survive
  # activation) and uses systemd-escape to encode whitespace in mount
  # points. The script body lives in ../../scripts/lima-init.sh; the
  # placeholders are substituted here so we avoid IFD.
  patchedLimaInitScript =
    lib.replaceStrings
      [ "@CIDATA_MNT@" "@LIMA_PATH@" ]
      [
        "/mnt/lima-cidata"
        (pkgs.lib.makeBinPath [
          pkgs.shadow
          pkgs.gawk
          pkgs.systemd
          pkgs.mount
        ])
      ]
      (builtins.readFile ../../scripts/lima-init.sh);
in
{
  imports = [ "${nixos-lima}/lima.nix" ];

  # Grow the root partition to the end of the disk at every boot. Lima
  # grows the disk image at start when the instance's `disk` value rises,
  # and `autoResize` from nixos-lima then grows the ext4 filesystem to
  # the partition. The image variant of this configuration sets
  # growPartition by default, so a new VM grows at its first boot.
  # Without the line here, the first switch to this configuration
  # removes growpart.service, and a disk that grows later leaves the
  # partition at its old size.
  boot.growPartition = true;

  # Prevent nixos-rebuild switch from restarting lima-init or its
  # dependent lima-guestagent. This allows provisioning scripts
  # (which run inside lima-init) to call switch without killing themselves.
  systemd.services.lima-init.restartIfChanged = lib.mkForce false;
  systemd.services.lima-guestagent.restartIfChanged = lib.mkForce false;

  systemd.services.lima-init.script = lib.mkForce patchedLimaInitScript;

  # lima-init writes the key of `limactl shell` and workmux to this file
  # at every boot. NixOS owns /etc/ssh/authorized_keys.d, so a switch
  # inside the guest removes any key that lima-init writes there.
  services.openssh.authorizedKeysFiles = [ "/etc/ssh/lima_authorized_keys.d/%u" ];

  # Docker (rootful + rootless). Both daemons give their containers
  # 1.1.1.1 as the DNS server. The rootless daemon runs under
  # RootlessKit with the pasta network driver, which the user unit
  # below selects. RootlessKit starts pasta with --dns-forward=10.0.2.3,
  # so the DNS forwarder of pasta answers queries to 10.0.2.3. Without
  # the setting, rootless containers send their queries to that address.
  #
  # The setting works around drops that the forwarder showed in this VM in
  # April 2026, with passt 2025_09_19.623dbf6. Repeated nslookup runs
  # timed out about 37% of the time across fresh containers. Inside one
  # long-lived container, about 24% of the runs timed out. A packet
  # capture showed each reply reaching the socket of pasta in the VM. So
  # pasta lost the replies before it delivered them to the container.
  #
  # Queries to other non-loopback addresses take the general UDP path of
  # pasta. In the same tests, queries to 1.1.1.1 timed out in 0 of 50
  # runs, and queries to 192.168.5.2 timed out in 1 of 50. The tests
  # predate passt 2026_07_16.090d739.
  #
  # A search of the passt and podman trackers did not find a report of
  # the forwarder fault. Podman issue 21947 reports failures of all UDP
  # through pasta, and passt 2023_11_07 fixed the bug behind it, so that
  # issue does not explain the drops.
  #
  # Terrarium redirects the DNS queries that pasta sends from the VM to
  # its DNS proxy on 127.0.0.1:53 whatever their destination. It also
  # redirects the queries that the VM forwards from the kernel bridge of
  # the rootful daemon. So the specific IP is cosmetic.
  #
  # The rootful daemon needs the setting for user-defined networks, whose
  # containers query the embedded DNS server of Docker. Without the
  # setting, that server sends the queries to the nameserver in
  # /etc/resolv.conf of the VM. It sends them from the network namespace
  # of the VM and as root (TransformForIntNS and dialExtDNS in
  # `daemon/libnetwork` of moby). The nat_output chain of terrarium
  # accepts the packets of root before its DNS redirect, so those queries
  # skip the DNS proxy.
  #
  # Rootless dockerd and an embedded containerd run under the lima
  # user's systemd --user manager. No root socket, no docker group.
  # Sockets do not collide with rootful:
  # - Rootful at /run/docker.sock
  # - Rootless at $XDG_RUNTIME_DIR/docker.sock
  virtualisation.docker = {
    enable = true;
    daemon.settings = {
      dns = [ "1.1.1.1" ];
      # Avoid the 172.17-172.20 default pools so an expanding pool cannot
      # collide with the CNI bridge at 172.20.0.0/16 in terrarium.nix.
      default-address-pools = [
        {
          base = "172.30.0.0/16";
          size = 24;
        }
        {
          base = "172.31.0.0/16";
          size = 24;
        }
      ];
    };
    rootless = {
      enable = true;
      setSocketVariable = true;
      daemon.settings.dns = [ "1.1.1.1" ];
      # Default slirp4netns breaks nested network namespaces, which Dagger's
      # BuildKit workers create per build step which manifests as flaky DNS
      # ("Could not resolve host") inside nested containers. pasta handles
      # nested netns reliably and preserves source IPs on inbound.
      extraPackages = [ pkgs.passt ];
    };
  };

  # dockerd-rootless.sh reads these and assembles --net/--port-driver flags
  # for rootlesskit. No declared NixOS option exists; extend the user unit.
  systemd.user.services.docker.environment = {
    DOCKERD_ROOTLESS_ROOTLESSKIT_NET = "pasta";
    DOCKERD_ROOTLESS_ROOTLESSKIT_PORT_DRIVER = "implicit";
  };

  users.users.${user} = {
    # docker-rootless needs subuid/subgid for newuidmap/newgidmap;
    # NixOS's rootless module does not provision them on its own.
    autoSubUidGidRange = true;
    # Keep the user manager (and dockerd) alive across logout so
    # `limactl shell` reconnects always find the daemon running.
    linger = true;
  };
}
