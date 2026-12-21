# A hardened Dagger engine for the sandboxed commands of Claude Code on
# the macOS host. The sandbox on macOS does not open the Docker socket,
# because access to that socket equals root access on the Mac. So the
# Dagger CLI of a sandboxed command cannot start an engine of its own.
# This module runs one engine in the workmux VM instead. The Lima
# defaults of the Mac (home/virtualization.nix) forward its port to the
# Unix socket dotfiles.lima.daggerEngineSocket, and home/claude.nix
# points the CLI at that socket through DAGGER_ENGINE.
#
# The engine refuses each exec that requests insecureRootCapabilities,
# which works like `docker run --privileged`. The same setting drops the
# network.host entitlement of the engine. Module code reaches the Mac
# only through the directories, files, and sockets that the CLI passes
# to it, and the CLI runs inside the sandbox. The engine runs on the
# rootless Docker of the VM. It mounts no Docker socket and no writable
# host path, and its only host mount is its own read-only engine.json.
# The terrarium daemon logs each connection of the engine to the access
# log of Envoy and filters none of them.
#
# Every instance of Lima gets the forward of the port, and the instance
# that starts last takes the socket. When that instance stops, Lima
# removes the socket for every instance. The standalone terrarium
# instance runs this config too, and its host name is also terrarium. So
# the engine starts only when the Lima instance name, which only root
# can read from the cidata, starts with the `wm-` prefix of workmux.
{
  config,
  lib,
  pkgs,
  ...
}:
let
  inherit (config.dotfiles.system) username;

  # The container and the volume of the engine. The Dagger CLI creates
  # and removes the containers named dagger-engine-<version>, so the
  # name must not start with that prefix.
  name = "dagger-sandbox-engine";

  # home/virtualization.nix forwards this port to the Mac, and
  # lima/terrarium.yaml ignores it on the standalone terrarium instance.
  # Nix does not tie the three copies together, so change them together.
  port = 18412;

  # The engine follows the dagger package of the flake, as the CLI does.
  # The CLI accepts an engine of version 0.19.0 or later, and the engine
  # serves each module pinned at or below its own version. So the engine
  # does not need to match the CLI of the Mac.
  image = "registry.dagger.io/engine:v${pkgs.dagger.version}";

  # The config replaces the engine.json of the image, so it repeats the
  # docker.io mirror of the image. The gc policy is the policy of
  # home/tools.nix, whose comment describes it. It bounds the use of
  # this engine at about a fifth of the VM disk. That bound applies on
  # top of the bound of each default engine, which the Dagger CLI starts
  # with ~/.config/dagger/engine.json. The volume of this engine does not
  # share a cache with those engines.
  engineConfig = (pkgs.formats.json { }).generate "${name}.json" {
    registries."docker.io".mirrors = [ "mirror.gcr.io" ];
    gc.policies = [
      {
        all = true;
        maxUsedSpace = "20%";
        sweepSize = "20%";
      }
    ];
    security.insecureRootCapabilities = false;
  };

  # The seconds that a stopping engine gets to save its cache, so that
  # its next start reads the cache instead of starting cold. A stop
  # ends a running garbage collection and skips the prune, so the save
  # gets the budget. Each grace that wraps the engine is longer
  # than this budget. So the engine exits by itself before `docker stop`
  # sends SIGKILL and before systemd kills the stop. On the Mac, Lima
  # waits only 30 seconds for the VM to shut down, so a stop of the VM
  # can still cut the save short.
  stopBudget = 300;

  docker = lib.getExe' config.virtualisation.docker.rootless.package "docker";

  # The file that holds the name of the Lima instance.
  instanceFile = "/run/lima-instance";

  # usage: write-lima-instance <lima.env> <file>
  #
  # Writes the LIMA_CIDATA_NAME value of lima.env to the file with mode
  # 0644, so that the user manager can read it. Exits 1 without writing
  # the file when lima.env does not set the value.
  writeInstance = pkgs.writeShellScript "write-lima-instance" ''
    set -euo pipefail
    value=$(${lib.getExe pkgs.gnused} -n 's/^LIMA_CIDATA_NAME=//p' "$1")
    if [[ -z $value ]]; then
      echo "write-lima-instance: $1 does not set LIMA_CIDATA_NAME" >&2
      exit 1
    fi
    tmp=$(${pkgs.coreutils}/bin/mktemp "$2.XXXXXX")
    printf '%s\n' "$value" >"$tmp"
    ${pkgs.coreutils}/bin/chmod 0644 "$tmp"
    ${pkgs.coreutils}/bin/mv "$tmp" "$2"
  '';

  # usage: is-workmux-instance <file>
  #
  # Exits 0 when the instance name in the file starts with wm-, and 1
  # when it does not or when the file is missing. systemd skips a unit
  # whose ExecCondition exits with a status from 1 to 254, inclusive.
  isWorkmuxInstance = pkgs.writeShellScript "is-workmux-instance" ''
    read -r instance 2>/dev/null <"$1" || exit 1
    [[ $instance == wm-* ]] || exit 1
  '';
in
{
  systemd = {
    # lima-init reads lima.env too, but it starts after the user
    # manager, and a switch does not run it again. So this unit writes
    # the file, and every user manager starts after it.
    services.lima-instance-name = {
      description = "Record the name of the Lima instance";
      wantedBy = [ "multi-user.target" ];
      unitConfig.RequiresMountsFor = "/mnt/lima-cidata";
      serviceConfig = {
        Type = "oneshot";
        RemainAfterExit = true;
        ExecStart = "${writeInstance} /mnt/lima-cidata/lima.env ${instanceFile}";
      };
    };
    services."user@" = {
      after = [ "lima-instance-name.service" ];
      wants = [ "lima-instance-name.service" ];
    };

    # On the standalone terrarium instance, the condition fails, and
    # `systemctl --user show -p Result dagger-sandbox-engine` prints
    # Result=exec-condition.
    user.services.${name} = {
      description = "Hardened Dagger engine for sandboxed commands on the macOS host";
      wantedBy = [ "default.target" ];
      after = [ "docker.service" ];
      requires = [ "docker.service" ];
      unitConfig.ConditionUser = username;
      environment.DOCKER_HOST = "unix://%t/docker.sock";
      serviceConfig = {
        ExecCondition = "${isWorkmuxInstance} ${instanceFile}";
        # Removes the container that a crash of the service left behind.
        ExecStartPre = "-${docker} rm -f ${name}";
        ExecStart = lib.escapeShellArgs [
          docker
          "run"
          "--rm"
          "--privileged"
          "--name"
          name
          "--volume"
          "${name}:/var/lib/dagger"
          "--volume"
          "${engineConfig}:/etc/dagger/engine.json:ro"
          "--publish"
          "127.0.0.1:${toString port}:${toString port}"
          image
          "--addr"
          "tcp://0.0.0.0:${toString port}"
          "--graceful-stop-timeout"
          "${toString stopBudget}s"
        ];
        ExecStop = "${docker} stop --timeout ${toString (stopBudget + 30)} ${name}";
        TimeoutStopSec = "${toString (stopBudget + 60)}s";
        Restart = "on-failure";
        RestartSec = "10s";
      };
    };
  };

  # The evaluation fails when the engine does not get the stop budget,
  # when `docker stop` sends SIGKILL within the budget, or when systemd
  # kills the stop before the grace of `docker stop` ends.
  assertions =
    let
      service = config.systemd.user.services.${name}.serviceConfig;
      grace = builtins.match ".* --timeout ([0-9]+) .*" service.ExecStop;
      timeout = builtins.match "([0-9]+)s" service.TimeoutStopSec;
    in
    [
      {
        assertion =
          lib.hasInfix (lib.escapeShellArgs [
            "--graceful-stop-timeout"
            "${toString stopBudget}s"
          ]) service.ExecStart
          && grace != null
          && timeout != null
          && lib.toInt (lib.head grace) > stopBudget
          && lib.toInt (lib.head timeout) > lib.toInt (lib.head grace);
        message = ''
          ${name} must pass --graceful-stop-timeout ${toString stopBudget}s to the engine,
          give `docker stop --timeout` more than ${toString stopBudget} seconds, and set
          TimeoutStopSec in seconds to more than that grace. ExecStop is
          "${service.ExecStop}", and TimeoutStopSec is "${toString service.TimeoutStopSec}".
        '';
      }
    ];

  # The check fails the system build when write-lima-instance does not
  # record the instance name of a lima.env, or when is-workmux-instance
  # accepts a name other than one of workmux.
  system.checks = [
    (pkgs.runCommand "lima-instance-gate" { } ''
      fail() {
        echo "$*" >&2
        exit 1
      }
      printf '%s\n' LIMA_CIDATA_USER=${username} LIMA_CIDATA_NAME=wm-42ef9897 LIMA_CIDATA_SLIRP_DNS=192.168.5.3 >lima.env
      ${writeInstance} lima.env instance || fail "write-lima-instance failed on a lima.env with LIMA_CIDATA_NAME."
      [[ $(cat instance) == wm-42ef9897 ]] || fail "write-lima-instance wrote '$(cat instance)', not wm-42ef9897."
      [[ $(stat -c %a instance) == 644 ]] || fail "write-lima-instance wrote mode $(stat -c %a instance), not 644."
      ${isWorkmuxInstance} instance || fail "is-workmux-instance rejected wm-42ef9897."

      echo LIMA_CIDATA_USER=${username} >no-name.env
      if ${writeInstance} no-name.env missing 2>/dev/null; then
        fail "write-lima-instance passed on a lima.env without LIMA_CIDATA_NAME."
      fi
      [[ ! -e missing ]] || fail "write-lima-instance wrote a file for a lima.env without LIMA_CIDATA_NAME."

      for value in terrarium wm terrarium-wm-1 ""; do
        printf '%s\n' "$value" >other
        if ${isWorkmuxInstance} other; then
          fail "is-workmux-instance accepted '$value'."
        fi
      done
      if ${isWorkmuxInstance} missing; then
        fail "is-workmux-instance accepted a missing file."
      fi
      touch "$out"
    '')
  ];
}
