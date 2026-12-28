# Derived from OrbStack's generated /etc/nixos/orbstack.nix.
# Keep in sync when OrbStack updates its template.

{
  lib,
  config,
  pkgs,
  ...
}:

{
  # Add OrbStack CLI tools to PATH
  environment.shellInit = ''
    . /opt/orbstack-guest/etc/profile-early

    # add your customizations here

    . /opt/orbstack-guest/etc/profile-late
  '';

  # Enable documentation
  documentation = {
    man.enable = true;
    doc.enable = true;
    info.enable = true;
  };

  # Disable systemd-resolved
  services.resolved.enable = false;
  # OrbStack manages /etc/resolv.conf directly; skip resolvconf so it
  # does not race with the bind-mount above (assertion in newer nixpkgs).
  networking.resolvconf.enable = false;
  environment.etc."resolv.conf".source = "/opt/orbstack-guest/etc/resolv.conf";

  # Faster DHCP - OrbStack uses SLAAC exclusively
  networking.dhcpcd.extraConfig = ''
    noarp
    noipv6
  '';

  # Disable sshd
  services.openssh.enable = false;

  # systemd
  systemd.services = {
    "systemd-oomd".serviceConfig.WatchdogSec = 0;
    "systemd-userdbd".serviceConfig.WatchdogSec = 0;
    "systemd-udevd".serviceConfig.WatchdogSec = 0;
    "systemd-timesyncd".serviceConfig.WatchdogSec = 0;
    "systemd-timedated".serviceConfig.WatchdogSec = 0;
    "systemd-portabled".serviceConfig.WatchdogSec = 0;
    "systemd-nspawn@".serviceConfig.WatchdogSec = 0;
    "systemd-machined".serviceConfig.WatchdogSec = 0;
    "systemd-localed".serviceConfig.WatchdogSec = 0;
    "systemd-logind".serviceConfig.WatchdogSec = 0;
    "systemd-journald@".serviceConfig.WatchdogSec = 0;
    "systemd-journald".serviceConfig.WatchdogSec = 0;
    "systemd-journal-remote".serviceConfig.WatchdogSec = 0;
    "systemd-journal-upload".serviceConfig.WatchdogSec = 0;
    "systemd-importd".serviceConfig.WatchdogSec = 0;
    "systemd-hostnamed".serviceConfig.WatchdogSec = 0;
    "systemd-homed".serviceConfig.WatchdogSec = 0;
    "systemd-networkd".serviceConfig.WatchdogSec = lib.mkIf config.systemd.network.enable 0;

    # OrbStack 2.3.0 and later wait for this file before they run a command
    # in a machine that starts. The sudo wrappers then exist.
    "orbstack-login-ready" = {
      description = "Signal readiness for OrbStack commands";
      wantedBy = [ "sysinit.target" ];
      after = [ "suid-sgid-wrappers.service" ];
      unitConfig.DefaultDependencies = false;
      serviceConfig = {
        Type = "oneshot";
        ExecStart = "${pkgs.coreutils}/bin/touch /run/orbstack-login-ready";
      };
    };
  };

  # ssh config
  programs.ssh.extraConfig = ''
    Include /opt/orbstack-guest/etc/ssh_config
  '';

  # indicate builder support for emulated architectures
  nix.settings.extra-platforms = [
    "x86_64-linux"
    "i686-linux"
  ];

  users.groups.orbstack.gid = 67278;
}
