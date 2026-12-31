{
  nixos-lima,
  system,
}:
let
  # The terrarium daemon writes the DNS log, and Envoy writes its
  # process log and its access log. hostModule sets each path in the
  # daemon config and rotates every file in this set. homeModule names
  # the access log and its rotated files in the Claude Code host notes.
  logs = {
    dns = "/var/lib/terrarium/dns.log";
    envoy = "/var/lib/terrarium/envoy.log";
    envoyAccess = "/var/lib/terrarium/envoy-access.log";
  };
  # logrotate keeps this many rotated files of each log.
  logRotations = 7;
  # The share of the VM's memory that the processes of one login session
  # can hold. hostModule sets it as the MemoryMax of every session scope.
  sessionMemoryMax = "75%";
  # The share of the VM's memory that every command of Claude Code holds
  # together. homeModule sets it as the limit of the slice that holds the
  # command scopes, and names it in the host notes. The commands left
  # the session scope, so the agents in that scope need the rest of the
  # sessionMemoryMax budget. The two limits are separate, so the user
  # services do not get a guaranteed share while the agents and the
  # commands both run near their limits.
  commandSliceMemoryMax = "60%";
  # The limits of each command of Claude Code. homeModule sets them on
  # the scope of each command and names them in the host notes.
  commandTasksMax = 4096;
  commandMemoryMax = "50%";
  # The address of the DNS forwarder that hostModule runs in the VM, and
  # the DNS server of Lima's network, which the forwarder queries.
  dnsForwarder = "127.0.0.53";
  limaDNS = "192.168.5.2";
in
{
  inherit system;
  username = "jacobcolvin";
  hostModule =
    {
      pkgs,
      lib,
      config,
      ...
    }:
    let
      inherit (config.dotfiles.system) username;
      userHome = config.home-manager.users.${username}.home;
      # home-manager writes the entries of home.sessionVariables,
      # home.sessionPath, and home.sessionSearchVariables to this script.
      sessionVarsScript = "${userHome.sessionVariablesPackage}/etc/profile.d/hm-session-vars.sh";
      # The config of the DNS forwarder of the VM. The comment on
      # services.coredns says why it answers AAAA queries itself.
      corefile = ''
        . {
          bind ${dnsForwarder}
          errors
          template IN AAAA {
            rcode NOERROR
          }
          forward . ${limaDNS}
        }
      '';
    in
    {
      imports = [
        ./default.nix
        (import ./lima-hardware.nix nixos-lima)
        ./dagger-sandbox-engine.nix
      ];

      networking.hostName = "terrarium";

      # Workmux multiplexes SSH over a Lima control socket and each pane/
      # agent RPC channel consumes a session. The default of 10 is hit in
      # bursts across a few worktrees; raise the ceiling for this dev VM.
      services.openssh.settings.MaxSessions = 100;

      users.users.${config.dotfiles.system.username} = {
        # Override login shell to bash. workmux sandbox generates POSIX shell
        # syntax (export VAR=value) and passes it via `limactl shell -- eval`,
        # which uses the login shell. Fish cannot parse POSIX export syntax.
        shell = lib.mkForce pkgs.bash;
        # Voice capture reads the virtio-sound device that Lima attaches
        # through ~/.lima/_config/default.yaml (home/virtualization.nix).
        # /dev/snd is root:audio 0660, and logind does not grant a seat ACL
        # to SSH sessions such as `limactl shell`.
        extraGroups = [ "audio" ];
      };

      # Workmux starts each agent from the user's bash login shell. The agent
      # and every command that it runs inherit the environment of that
      # shell. home-manager loads its session variables only in the shells
      # that it manages, and it manages only fish on this host. Every bash
      # login shell reads /etc/profile, so /etc/profile sources the
      # home-manager script.
      #
      # NixOS puts this text after the lines of /etc/profile that set the
      # system environment. Fish loads the system environment and the
      # home-manager script in the same order, so a bash login shell and
      # fish get the same values. The home-manager values replace the
      # NixOS defaults, such as EDITOR. In PATH, the home.sessionPath
      # directories come first, then /run/wrappers/bin, then the Nix
      # profiles, and /run/current-system/sw/bin comes last.
      #
      # The script holds paths in the home directory of this user, such as
      # XDG_CONFIG_HOME, so the login shells of the other users skip it.
      programs.bash.loginShellInit = ''
        if [ "$USER" = ${lib.escapeShellArg username} ]; then
          . ${sessionVarsScript}
        fi
      '';

      # The first two assertions fail the evaluation when a bash login
      # shell does not export an entry of home.sessionVariables. The first
      # assertion reads /etc/profile. It also fails when /etc/profile
      # sources the home-manager script before the system environment,
      # because the NixOS script then replaces PATH and EDITOR. The second
      # assertion reads the home-manager script. The other assertions
      # guard the DNS and nftables setup of the terrarium daemon.
      assertions =
        let
          # The line of /etc/profile that sources a script. lib.splitString
          # and lib.hasInfix reject a pattern that carries the context of
          # a store path, so the line drops the context.
          sourceLine = script: builtins.unsafeDiscardStringContext ". ${script}\n";
          # The text of /etc/profile on each side of the line that sources
          # the home-manager script.
          profileParts = lib.splitString (sourceLine sessionVarsScript) config.environment.etc.profile.text;
          # home-manager skips each entry that holds null.
          sessionVariableNames = builtins.attrNames (
            lib.filterAttrs (_: value: value != null) userHome.sessionVariables
          );
          unexported = lib.filter (
            name: !lib.hasInfix "\nexport ${name}=" userHome.sessionVariablesPackage.text
          ) sessionVariableNames;
          corednsService = config.systemd.services.coredns.serviceConfig;
          terrariumService = config.systemd.services.terrarium;
        in
        [
          {
            assertion =
              builtins.length profileParts == 2
              && lib.hasInfix (sourceLine config.system.build.setEnvironment) (builtins.head profileParts);
            message = ''
              terrarium: /etc/profile does not source the home-manager
              script after the script that sets the NixOS environment.
              Workmux starts each agent from a bash login shell, and that
              shell gets home.sessionVariables and home.sessionPath only
              from /etc/profile. Source this script in
              programs.bash.loginShellInit:
              ${sessionVarsScript}
            '';
          }
          {
            assertion = unexported == [ ];
            message = ''
              terrarium: the home-manager script that /etc/profile sources
              does not export these entries of home.sessionVariables, so
              the agents that workmux starts do not get them:
              ${lib.concatStringsSep ", " unexported}
            '';
          }
          {
            # The comment on services.coredns says why CoreDNS runs as
            # root.
            assertion = !corednsService.DynamicUser && (corednsService.User or "root") == "root";
            message = ''
              terrarium: CoreDNS does not run as root, so the terrarium
              daemon sends its UDP replies through TPROXY, and clients
              that read from an unconnected socket never get them.
            '';
          }
          {
            # The comment on systemd.services.terrarium says why the
            # daemon wants network-local-commands and restarts when the
            # nameservers change.
            assertion =
              lib.elem "network-local-commands.service" terrariumService.after
              && lib.elem "network-local-commands.service" terrariumService.wants
              && lib.all (ns: lib.elem ns terrariumService.restartTriggers) config.networking.nameservers;
            message = ''
              terrarium: the daemon might read /etc/resolv.conf before
              network-local-commands writes the nameservers to it, or
              keep the old nameservers after a switch that changes them.
              The DNS proxy then forwards each query to the old
              nameserver.
            '';
          }
          {
            # The comment on systemd.services.nftables says why a switch
            # restarts nftables.service.
            assertion =
              !config.systemd.services.nftables.reloadIfChanged
              && lib.elem "nftables.service" terrariumService.partOf
              && lib.elem "nftables.service" terrariumService.wantedBy;
            message = ''
              terrarium: a switch that changes the nftables ruleset
              replaces the rules of the daemon with the boot-time
              deny-all table and does not restart the daemon. The VM
              then loses every outbound connection.
            '';
          }
        ];

      # The VM has no swap. When its memory runs out, the kernel gives
      # each process a score and kills the process with the highest
      # score. The score is the memory that the process holds, plus the
      # oom_score_adj of the process in thousandths of the VM's memory.
      #
      # The commands of a login session run at an oom_score_adj of 0. The
      # upstream unit starts the user manager at 100, and the manager
      # starts each of its services 100 higher than itself. A user
      # service at 200 therefore outscores a session command until the
      # command holds a fifth of the VM's memory more than the service
      # holds.
      #
      # On a 47 GiB VM, twelve race-test binaries of about 5 GiB each ran
      # in one session. The kernel killed rootless dockerd, the Dagger
      # engine, every other user service, and the user manager before it
      # killed the first test binary. The upstream unit does not set
      # Restart=, so nothing restarted the dead user manager. The
      # `systemctl --user` command and rootless Docker remained down
      # until `sudo systemctl start` brought the manager back.
      #
      # With an OOMScoreAdjust of -100, the kernel ranks the manager after
      # every process at 0, and the manager starts its services at 0,
      # level with the session commands. The kernel then kills the
      # largest process first. Restart=on-failure starts the manager
      # again when it dies of a signal or exits with an error. Restarts
      # that are 5 seconds apart never reach the default start limit of
      # five starts in 10 seconds, so systemd keeps trying.
      #
      # A switch applies the restart setting to the running manager. The
      # manager and its services keep their old oom_score_adj until the
      # manager starts again. To apply the new value, reboot the VM or
      # run `sudo systemctl restart "user@$(id -u).service"`. The restart
      # stops every user service, every rootless Docker container, and
      # every running command and stdio MCP server of Claude Code.
      systemd.services."user@".serviceConfig = {
        OOMScoreAdjust = -100;
        Restart = "on-failure";
        RestartSec = "5s";
      };

      # logind puts each login in a scope named session-<id>.scope, and
      # systemd reads this drop-in into every such scope. A process
      # remains in the scope of the login that started it. Workmux
      # starts each agent with `limactl shell`, and Lima carries every
      # such shell over one SSH connection, so one login and one scope
      # hold every agent.
      #
      # When the processes of one scope need more than MemoryMax, the
      # kernel kills the largest process of that scope. It never kills a
      # process outside the scope to enforce the limit. While one login
      # holds every agent, the limit leaves the rest of the VM's memory to
      # the user services and the system. A second login, such as one that
      # a reconnected SSH connection opens, gets a limit of its own.
      # logind sets OOMPolicy=continue on each session scope, so the
      # other processes of the scope keep running. A switch applies the
      # limit to the running scopes.
      #
      # The commands of the agents do not count toward this limit.
      # dotfiles.claude.commandScope in homeModule runs each command in
      # a capped scope of the user manager, outside the session scope,
      # and the slice of those scopes has a limit of its own. So the
      # kernel enforces the limit of a command or of the slice by killing
      # a process of the commands, not an agent. The two limits are
      # separate, and together they allow more than sessionMemoryMax. When
      # the agents hold more than the share that commandSliceMemoryMax
      # leaves them while the commands fill the slice, the whole VM can
      # still run out of memory.
      #
      # systemd-oomd does not fit here. It kills a whole cgroup, and the
      # cgroup of the scope holds every agent.
      systemd.units."session-.scope" = {
        overrideStrategy = "asDropin";
        text = ''
          [Scope]
          MemoryMax=${sessionMemoryMax}
        '';
      };

      programs.nix-ld.libraries = [
        # The native recorder of Claude Code loads libasound.
        pkgs.alsa-lib
      ]
      # A project's own Playwright downloads Chromium to
      # ~/.cache/ms-playwright and starts it without the wrapper of
      # playwright-cli, which sets LD_LIBRARY_PATH.
      # lib/playwright-chromium-check.nix tests that Chromium starts.
      ++ pkgs.playwright-cli.chromiumLibraries;

      environment.systemPackages = [
        pkgs.terrarium
        # arecord is the fallback recorder of Claude Code, and `arecord -l`
        # lists the capture devices.
        pkgs.alsa-utils
      ];

      # GRUB copies each menu entry's kernel and initrd onto the ~250M Lima
      # /boot partition, and a kernel plus initrd takes ~92M, so at most two
      # distinct kernels fit. Three generations rarely span more than two
      # kernels; five did (7.2.9, 7.2.10, 7.3) and the install failed with
      # ENOSPC while copying the third kernel.
      boot.loader.grub.configurationLimit = 3;

      # br_netfilter makes bridged (container) traffic traverse netfilter
      # hooks so terrarium's nftables rules can see it.
      boot.kernelModules = [ "br_netfilter" ];

      boot.kernel.sysctl = {
        # Let bridged traffic pass through iptables/ip6tables chains.
        "net.bridge.bridge-nf-call-iptables" = 1;
        "net.bridge.bridge-nf-call-ip6tables" = 1;
        # Allow DNAT to 127.0.0.1 on dynamically-created bridge/veth interfaces.
        "net.ipv4.conf.default.route_localnet" = 1;
        # Standard IP forwarding for container networking.
        "net.ipv4.ip_forward" = 1;
      };

      # Boot-time deny-all egress. Terrarium replaces this table with
      # policy-based rules on startup. If terrarium never starts, the
      # deny-all OUTPUT remains in the kernel.
      networking.nftables = {
        enable = true;
        tables.terrarium = {
          family = "inet";
          content = ''
            chain output {
              type filter hook output priority filter; policy drop;
              oifname "lo" accept
              ct state established,related accept
            }
          '';
        };
        # Guard table -- terrarium never touches this, so it survives
        # daemon reloads. Accepts traffic carrying the policy-evaluated
        # fwmark (bit 0x2) set by the terrarium table; drops everything
        # else when the daemon is down (no terrarium table, no mark).
        tables.terrarium-guard = {
          family = "inet";
          content = ''
            chain output {
              type filter hook output priority 10; policy accept;
              ip daddr 127.0.0.0/8 accept
              ip6 daddr ::1 accept
              meta mark & 0x2 == 0x2 accept
              ct state established,related accept
              drop
            }
          '';
        };
        # Loopback table. The terrarium daemon never touches this table.
        # The nat_output chain of the daemon redirects every TCP
        # connection of a non-root process to Envoy, loopback included.
        # Envoy accepts the connection before it dials the server, so a
        # connection to a closed port opens and then resets instead of
        # failing with `connection refused`. Clients that fall back from
        # ::1 to 127.0.0.1 only on a refusal then fail, and so do clients
        # that poll a port until it accepts.
        #
        # The kernel runs the NAT chains of a hook in order of priority
        # and skips the rest after one of them binds the connection. This
        # chain runs before the one of the daemon and binds each TCP
        # connection to a loopback address to its own destination. So
        # the connection reaches the server directly. Connections to
        # port 53 still reach the DNS proxy of the daemon, which applies
        # the DNS policy of terrarium. The chain leaves out the other
        # addresses of the VM, because the DNAT of Docker for a published
        # port must still bind those connections. That DNAT skips
        # loopback.
        # lib/terrarium-loopback-check.nix tests the chain.
        tables.terrarium-loopback = {
          family = "inet";
          content = ''
            chain nat_output {
              type nat hook output priority dstnat - 10; policy accept;
              ip daddr 127.0.0.0/8 tcp dport != 53 dnat ip to ip daddr
              ip6 daddr ::1 tcp dport != 53 dnat ip6 to ip6 daddr
            }
          '';
        };
      };

      # Inbound filtering via the NixOS firewall. Accept DNATted
      # bridge-container traffic and TPROXY-marked forwarded packets.
      # Loose rpfilter avoids br_netfilter iif mismatches at the
      # nftables level (fib saddr . mark oif exists).
      networking.firewall = {
        enable = true;
        checkReversePath = "loose";
        allowedTCPPorts = [ 22 ];
        extraInputRules = ''
          ct status dnat accept
          meta mark & 0x1 == 0x1 accept
        '';
        # TPROXY-marked forwarded packets use policy routing table 100
        # (local default dev lo), which changes the FIB reverse path
        # result. Without this exception, the rpfilter chain drops them
        # because fib saddr . mark resolves via table 100 instead of main.
        extraReversePathFilterRules = ''
          meta mark & 0x1 == 0x1 accept
        '';
      };

      # Envoy user (UID 1001) matching Terrarium's default.
      users.users.envoy = {
        isSystemUser = true;
        uid = 1001;
        group = "envoy";
      };
      users.groups.envoy = { };

      # Lima's VZ driver runs gvisor-tap-vsock in its host agent, and the
      # DNS server of gvisor-tap-vsock answers at 192.168.5.2. It looks up
      # A, CNAME, MX, NS, SRV, and TXT records with the resolver of macOS,
      # which follows each network that the Mac joins. gvisor-tap-vsock
      # 0.9.0 forwards each query of another type, such as AAAA, to the
      # nameservers of /etc/resolv.conf on the Mac. It reads that file
      # one time, when the VM starts.
      # After the Mac moves to another network, those nameservers might
      # not answer, and every AAAA query then fails with SERVFAIL after 2
      # seconds. A lookup of both A and AAAA records waits for the AAAA
      # answer. The hostResolver settings of Lima configure another DNS
      # server, which VZ guests do not query.
      #
      # The VM has no global IPv6 address and no IPv6 route, so AAAA
      # records are of no use here. CoreDNS answers each AAAA query with
      # an empty NOERROR reply and forwards every other query to
      # 192.168.5.2. The Lima names, such as host.lima.internal, and the
      # names of the Mac's network still resolve through macOS. dnsmasq
      # does not fit here, because its filter-AAAA option forwards each
      # AAAA query and removes the records from the answer.
      #
      # The terrarium daemon forwards the queries that it intercepts to
      # the first nameserver of /etc/resolv.conf. It skips 127.0.0.1,
      # where its own proxy listens, so CoreDNS listens on 127.0.0.53.
      # networking.nameservers adds 127.0.0.53 as a static resolvconf
      # entry. openresolv lists only the local nameservers when one is
      # present, so /etc/resolv.conf names 127.0.0.53 alone and drops the
      # 192.168.5.2 entry of dhcpcd. Every lookup in the VM, root's
      # included, then passes through CoreDNS, and every lookup fails
      # while CoreDNS is down. The daemon reads the file when it starts
      # and when it reloads.
      #
      # CoreDNS runs as root, so that the daemon neither redirects its
      # queries nor sends its replies through TPROXY. The daemon redirects
      # the DNS queries of every user except root and Envoy to its proxy.
      # A redirect of the queries of CoreDNS loops them back to CoreDNS.
      # The daemon also marks for TPROXY each UDP packet of those users
      # that does not go to port 53. CoreDNS sends each reply from port
      # 53 to the port of the client. A client that reads from an
      # unconnected socket then never gets the reply. The nixpkgs module
      # limits CoreDNS to the capability to bind port 53.
      services.coredns = {
        enable = true;
        config = corefile;
      };
      systemd.services.coredns.serviceConfig.DynamicUser = lib.mkForce false;
      networking.nameservers = [ dnsForwarder ];

      # The DHCP server of gvisor-tap-vsock hands the VM the search
      # domains of /etc/resolv.conf on the Mac. Lima reads them one time,
      # when the VM starts, and the VM keeps them after the Mac moves to
      # another network. The resolver of the VM then tries each short
      # name under the domain of that earlier network too. openresolv
      # keeps the search line of dhcpcd beside the static 127.0.0.53
      # entry. So dhcpcd drops the domain-search and domain-name options
      # of each lease, and /etc/resolv.conf does not carry a search line.
      # These lines come after the option lines of the NixOS module,
      # because each option line takes its options off the nooption list.
      networking.dhcpcd.extraConfig = ''
        nooption domain_search, domain_name
      '';

      # The first check fails the system build when the Corefile stops
      # answering AAAA queries itself or stops forwarding A queries. It
      # also fails when CoreDNS listens on 127.0.0.1, the address of the
      # DNS proxy of terrarium. The build sandbox cannot reach
      # 192.168.5.2, so each forwarded query fails with SERVFAIL there.
      # The sandbox does not allow a bind to port 53, so the check runs
      # CoreDNS on port 5353.
      #
      # The second check fails the system build when dhcpcd passes the
      # search domain of a lease to its hooks. It dumps a lease that
      # carries a domain-search option and a domain-name option with the
      # config file that the dhcpcd service runs with.
      system.checks = [
        (pkgs.runCommand "coredns-answers-aaaa"
          {
            nativeBuildInputs = [
              config.services.coredns.package
              pkgs.dnsutils
            ];
            corefile = pkgs.writeText "Corefile" corefile;
          }
          ''
            coredns -conf="$corefile" -dns.port=5353 &
            pid=$!
            trap 'kill "$pid"' EXIT
            query() {
              dig @"$1" -p 5353 +time=1 +tries=1 example.org "$2"
            }
            for _ in $(seq 50); do
              if query ${dnsForwarder} AAAA >/dev/null; then
                break
              fi
              sleep 0.1
            done
            answer=$(query ${dnsForwarder} AAAA) || {
              echo "CoreDNS did not answer an AAAA query on ${dnsForwarder}." >&2
              exit 1
            }
            if ! grep -q 'status: NOERROR' <<<"$answer" || ! grep -q 'ANSWER: 0,' <<<"$answer"; then
              printf 'CoreDNS did not answer an AAAA query with an empty NOERROR reply:\n%s\n' "$answer" >&2
              exit 1
            fi
            answer=$(query ${dnsForwarder} A) || true
            if ! grep -q 'status: SERVFAIL' <<<"$answer"; then
              printf 'CoreDNS did not forward an A query to ${limaDNS}:\n%s\n' "$answer" >&2
              exit 1
            fi
            if query 127.0.0.1 A >/dev/null; then
              echo "CoreDNS answered on 127.0.0.1, where the DNS proxy of terrarium listens." >&2
              exit 1
            fi
            touch "$out"
          ''
        )
        (pkgs.runCommand "dhcpcd-drops-search-domain"
          {
            nativeBuildInputs = [ pkgs.dhcpcd ];
            dhcpcdConf = lib.last (
              lib.splitString " --config " config.systemd.services.dhcpcd.serviceConfig.ExecStart
            );
          }
          ''
            # A DHCP ACK that offers 192.168.5.15 and carries a DNS
            # server, the domain name old.example, and the search domain
            # old.example. The zeros fill the fixed fields of the message
            # that the lease leaves empty.
            {
              printf '\x02\x01\x06\x00'
              head -c 12 /dev/zero
              printf '\xc0\xa8\x05\x0f'
              head -c 216 /dev/zero
              printf '\x63\x82\x53\x63'
              printf '\x35\x01\x05'
              printf '\x06\x04\xc0\xa8\x05\x02'
              printf '\x0f\x0bold.example'
              printf '\x77\x0d\x03old\x07example\x00'
              printf '\xff'
            } >lease
            dump=$(dhcpcd --config "$dhcpcdConf" -4 --dumplease - <lease)
            if ! grep -qx 'domain_name_servers=${limaDNS}' <<<"$dump"; then
              printf 'dhcpcd did not dump the DNS server of the lease:\n%s\n' "$dump" >&2
              exit 1
            fi
            if grep -qE '^(domain_search|domain_name)=' <<<"$dump"; then
              printf 'dhcpcd passed the search domain of the lease to its hooks:\n%s\n' "$dump" >&2
              exit 1
            fi
            touch "$out"
          ''
        )
      ];

      # Terrarium VM-wide network filter daemon. network-local-commands
      # adds the static 127.0.0.53 entry to /etc/resolv.conf, and the
      # daemon reads that file when it starts.
      #
      # A switch that changes both units stops both. It then asks
      # systemd to start each unit in a job of its own, in no fixed
      # order. After= orders two jobs only while both wait in the queue.
      # So the daemon might start before systemd gets the job of
      # network-local-commands, and its DNS proxy then forwards to the
      # old nameserver. The daemon wants network-local-commands, so that
      # its own job also starts network-local-commands and waits for it.
      #
      # A switch that changes networking.nameservers restarts
      # network-local-commands, which rewrites /etc/resolv.conf. The
      # restart triggers restart the daemon in that switch too.
      systemd.services.terrarium = {
        description = "Terrarium VM-wide network filter daemon";
        after = [
          "network-online.target"
          "network-local-commands.service"
          "nftables.service"
          "coredns.service"
        ];
        wants = [
          "network-online.target"
          "network-local-commands.service"
          "coredns.service"
        ];
        restartTriggers = config.networking.nameservers;
        partOf = [ "nftables.service" ];
        wantedBy = [
          "multi-user.target"
          "nftables.service"
        ];
        environment = {
          HOME = "/var/lib/terrarium";
          XDG_DATA_HOME = "/var/lib/terrarium";
          XDG_STATE_HOME = "/var/lib/terrarium";
        };
        serviceConfig = {
          Type = "notify";
          ExecStart = "${pkgs.terrarium}/bin/terrarium daemon --config=/etc/terrarium/config.yaml";
          EnvironmentFile = "/etc/environment";
          RuntimeDirectory = "terrarium";
          StateDirectory = "terrarium";
          WatchdogSec = "30s";
          Restart = "always";
          RestartSec = "5s";
          StartLimitBurst = 0;
        };
      };

      # The daemon writes its rules into the inet terrarium table, which
      # networking.nftables also declares as the boot-time deny-all
      # table. Each reload of nftables.service deletes every table that
      # networking.nftables declares and loads it again. The reload then
      # puts the deny-all table back in place of the rules of the daemon,
      # and the VM loses every outbound connection. PartOf= stops and
      # restarts the daemon with nftables.service but does not pass on a
      # reload. So a switch that changes the ruleset restarts
      # nftables.service instead of reloading it, and the daemon restarts
      # with it and writes its rules again.
      systemd.services.nftables.reloadIfChanged = lib.mkForce false;

      # Terrarium egress policy, applied on every boot.
      environment.etc."terrarium/config.yaml".text = builtins.toJSON {
        logging = {
          dns = {
            enabled = true;
            format = "json";
            path = logs.dns;
          };
          envoy = {
            path = logs.envoy;
            accessLog = {
              enabled = true;
              format = "json";
              path = logs.envoyAccess;
            };
          };
          firewall.enabled = true;
        };
      };

      # Nothing else bounds these logs. In five days of uptime the DNS
      # log reached 2.4 GB and the access log 621 MB. The daemon reopens
      # its logs only on a reload, and a reload restarts the DNS proxy
      # and Envoy. So logrotate copies each file and then truncates it in
      # place. Each writer opens its file with O_APPEND, so the writer
      # puts its next line at the start of the truncated file. logrotate
      # loses the lines that arrive between its copy and its truncate.
      # delaycompress leaves the newest rotated file uncompressed, so
      # `agrind -f` reads that file. The logrotate timer fires every
      # hour, and its first run of each day rotates the logs.
      services.logrotate.settings.terrarium = {
        files = builtins.attrValues logs;
        frequency = "daily";
        rotate = logRotations;
        copytruncate = true;
        compress = true;
        delaycompress = true;
      };

      # CNI bridge network for containerd workloads.
      environment.etc."cni/net.d/10-bridge.conflist".text = builtins.toJSON {
        cniVersion = "1.0.0";
        name = "bridge";
        plugins = [
          {
            type = "bridge";
            bridge = "cni0";
            isGateway = true;
            ipMasq = false;
            ipam = {
              type = "host-local";
              ranges = [
                [
                  {
                    subnet = "172.20.0.0/16";
                    gateway = "172.20.0.1";
                  }
                ]
              ];
              routes = [ { dst = "0.0.0.0/0"; } ];
            };
            dns = {
              nameservers = [ "1.1.1.1" ];
            };
          }
          {
            type = "portmap";
            capabilities = {
              portMappings = true;
            };
          }
          { type = "loopback"; }
        ];
      };

      # Ensure the CA certificate directory exists for terrarium's
      # installCA, which copies the MITM CA cert here at runtime.
      systemd.tmpfiles.rules = [
        "d /usr/local/share/ca-certificates 0755 root root -"
        # workmux mounts the archives directory of the macOS host at this
        # path. The standalone VM of lima/terrarium.yaml does not have
        # that mount, and root owns the parent directories. So this rule
        # creates the directory for the user. The colons keep the rule
        # from changing the mode or the owner of the mounted directory.
        "d ${config.home-manager.users.${username}.dotfiles.archivesDir} :0755 :${username} :${
          config.users.users.${username}.group
        } -"
      ];
    };
  homeModule =
    { lib, config, ... }:
    {
      imports = [
        ../../home/development.nix
        ../../home/kubernetes.nix
        ../../home/claude.nix
        ../../home/tmux.nix
      ];
      dotfiles = {
        # workmux mounts the repos directory of the macOS host into this
        # VM at its macOS path. Keep this path equal to dotfiles.reposDir
        # of each macOS host that runs the VM. lib/mkDarwin.nix fails the
        # evaluation of a macOS host whose path differs.
        reposDir = "/Users/${config.dotfiles.username}/Documents/repos";
        # workmux also mounts the archives directory of the macOS host at
        # its macOS path. So this path must equal dotfiles.archivesDir of
        # each macOS host that runs the VM, which lib/mkDarwin.nix checks
        # too.
        archivesDir = "/Users/${config.dotfiles.username}/Documents/archives";
        sops.enable = false;
        git = {
          userName = "Jacob Colvin";
          userEmail = "jacobcolvin1@gmail.com";
        };
        claude = {
          dangerouslySkipPermissions = true;
          remoteControl = true;
          research.useVault = true;
          fetchAllowlist = false;
          clauth.enable = true;
          toolBundles.destiny.enable = true;
          toolBundles.monarch.enable = true;
          toolBundles.gmail.enable = true;
          # This image runs Claude inside the Lima sandbox, where
          # ~/.kube/config is the guest's own config (no host admin
          # creds). Surface it as a local kubectx source so guest-local
          # clusters behave like any normal cluster.
          guestKubeconfigLocal = true;
          # Every agent of the VM runs in one login session. A command
          # that fills the memory of the session then makes the kernel
          # kill the agents of other worktrees. So each command gets a
          # scope with limits of its own. hostModule describes the session
          # limit in the comment on its session-.scope drop-in.
          commandScope = {
            enable = true;
            tasksMax = commandTasksMax;
            memoryMax = commandMemoryMax;
            sliceMemoryMax = commandSliceMemoryMax;
          };
          # home/claude.nix renders this text as the Host Environment
          # section of ~/.claude/CLAUDE.md. Only this host has the access
          # log, the daemon that redirects TCP connections and UDP
          # datagrams, and the memory limit on login sessions. Only its
          # agents get the variables that make workmux act on the Mac. So
          # the guidance lives here and not in the instructions that
          # every host gets.
          hostContext = ''
            This host is the terrarium VM. The terrarium daemon routes each outbound connection of the VM and of its containers through Envoy.

            When a client pins an IP address outside loopback for port 443 or port 80, Envoy ignores that address. Envoy reads the TLS server name of a connection to port 443, or the `Host` header of a plain HTTP request to port 80, and connects to an address that DNS returns for the name. So `curl --resolve`, `curl --connect-to`, and `openssl s_client -connect <ip>:443 -servername <domain>` show the certificate and the response of the server in DNS, although `curl` reports the pinned address. A connection to port 443 without a server name, such as `https://<ip>/`, fails with `Connection reset by peer`. TCP connections to ports other than 53, 80, and 443 reach the pinned address.

            Never test in this VM whether a chosen IP address serves a domain over HTTPS or HTTP, such as the origin of a domain behind the Cloudflare proxy. The test can pass although that server does not hold a valid certificate for the domain. Give the user the command to run in a terminal on the Mac instead, and ask for its output:

            ```sh
            curl -sv -o /dev/null --resolve <domain>:443:<ip> https://<domain>/
            ```

            A DNS query to a chosen nameserver does not reach that nameserver. The daemon redirects each query that a non-root process sends to port 53, over UDP or over TCP, to its own DNS proxy. So `dig @<ip> <domain>` shows the answer of that proxy, although `dig` reports the chosen address. To check what one nameserver answers, such as after a change of a DNS record, give the user the `dig` command to run on the Mac.

            When a build, a fetch, or a commit hook is slow, read `${logs.envoyAccess}` first. Envoy appends one JSON line when an outbound connection closes, so the log does not show a download in progress. These fields show the destination of a connection, what it downloaded, and how fast:

            - `time`: the start of the connection, in UTC.
            - `sni`: the TLS server name of a connection to port 443. Plain HTTP requests to port 80 leave `sni` null and name the server in `authority`. TCP connections to other ports and UDP flows leave both fields null.
            - `upstream`: the address and port that Envoy connected to. It is the only field that names the connections that leave both `sni` and `authority` null. Many of those connections go to the Lima host gateway at `192.168.5.2`, not to the internet.
            - `tx_bytes`: the bytes that the connection downloaded. `rx_bytes` holds the bytes that the connection uploaded.
            - `duration`: the milliseconds that the connection remained open.

            This command totals the bytes downloaded from each server since the timestamp. Replace the timestamp with the UTC time that the slow command started.

            ```sh
            agrind -f ${logs.envoyAccess} '* | json | where time >= "2026-01-31T14:05" | sum(tx_bytes) as bytes, count by sni | sort by bytes desc'
            ```

            The output puts every connection that leaves `sni` null in one `None` row. To split that row by destination, group those connections by `authority` and by the host part of `upstream`:

            ```sh
            agrind -f ${logs.envoyAccess} '* | json | where time >= "2026-01-31T14:05" | where isNull(sni) | parse regex "^(?P<host>.*):[0-9]+$" from upstream nodrop | sum(tx_bytes) as bytes, count by authority, host | sort by bytes desc'
            ```

            logrotate rotates the log every day, so `${logs.envoyAccess}` holds only the lines that Envoy wrote after the last rotation. `${logs.envoyAccess}.1` holds the lines of the day that ended at that rotation, and the modification time of `${logs.envoyAccess}.1` is the time of the rotation. `${logs.envoyAccess}.2.gz` to `${logs.envoyAccess}.${toString logRotations}.gz` hold the days before that, newest first.

            When the slow command started before the last rotation, pipe the `.1` file and the live log to the same query. `zcat -f` decompresses the `.gz` files and copies the uncompressed files unchanged, so the same pipe reads every one of these files.

            ```sh
            zcat -f ${logs.envoyAccess}.1 ${logs.envoyAccess} | agrind '* | json | where time >= "2026-01-31T14:05" | sum(tx_bytes) as bytes, count by sni | sort by bytes desc'
            ```

            Tests that send UDP over loopback, such as the tests of a DNS server, fail with a timeout on this host. Go tests report the timeout as `read udp 127.0.0.1:50210->127.0.0.1:39613: i/o timeout`. The terrarium daemon redirects to Envoy each UDP datagram that a non-root process sends to a port other than 53. Datagrams to an address of the VM itself, such as `127.0.0.1` or `::1`, then never arrive at the sockets that listen for them.

            TCP connections over loopback work as on a host without the daemon. The daemon redirects to Envoy each TCP connection that a non-root process opens to a port other than 53 of another address. A connection to a port of `127.0.0.1` or `::1` without a listener fails with `connection refused`. A TCP connection to port 53 of a loopback address still reaches the DNS proxy of the daemon.

            To run a command that sends UDP over loopback, start it in a new network namespace, where the rules of the daemon do not apply:

            ```sh
            unshare -rn sh -c 'ip link set lo up && go test ./...'
            ```

            `unshare -rn` runs the shell as root in a new user namespace and a new network namespace. The loopback interface of a new network namespace is down, and `ip link set lo up` brings it up. Without that step, a connection to `127.0.0.1` fails with `network is unreachable`, and a socket on `::1` fails with `cannot assign requested address`.

            The namespace holds no interface other than its own loopback. Commands in the namespace cannot reach the internet, the Lima host, or a server that listens outside the namespace. So fetch the dependencies of the command before you start it. Unix sockets that have a file path work from inside the namespace, so `nix` and `devbox` still reach the Nix daemon.

            Root in the namespace is your own user outside it, so the files that the command writes belong to your user. Root in the namespace also opens each file of your user whatever the mode of the file, so tests that expect a permission error fail. To run the command as your own user, drop root with a second `unshare`. Keep the double quotes, so that the outer shell fills in your IDs. Inside the namespace, `id -u` prints 0.

            ```sh
            unshare -rn sh -c "ip link set lo up && exec unshare -U --map-user=$(id -u) --map-group=$(id -g) go test ./..."
            ```

            When a commit hook runs tests that send UDP over loopback, run `git commit` in a namespace so that the hook passes. Pass the `git commit` command as arguments after the `sh -c` string, not inside it. The outer shell then expands the commit message. So the quotes in the message, or in a heredoc that builds it, never end the single quotes of the `sh -c` string. The `sh` after the string sets `$0`, and `exec "$@"` runs the arguments after `sh`:

            ```sh
            unshare -rn sh -c 'ip link set lo up && exec "$@"' sh git commit -F msg.txt
            ```

            Hooks that also need the internet fail in the namespace. The Claude Code hook that lints commit messages finds a message only when the shell runs `git` itself. In this command, `git` is an argument of `unshare`, so that hook does not lint the message. Before you commit, run `prose-lint --commit < msg.txt` to lint the message yourself.

            workmux starts each agent of this VM with the variables `WM_SANDBOX_GUEST`, `WM_RPC_HOST`, `WM_RPC_PORT`, and `WM_RPC_TOKEN`. With these variables set, `workmux add`, `workmux merge`, and `workmux close` run on the Mac, in the worktree of your session. A private tmux server, another config directory, or another working directory does not change where they run. `workmux add` creates a worktree and a branch in the real repository and starts a Claude agent there. The Mac refuses `workmux remove` from the VM. So when you create a worktree by mistake, stop its agent with `workmux close <name>`, and ask the user to run `workmux remove <name>` in the repository on the Mac. Run these commands directly only when your task needs their effect on the Mac.

            To try out a workmux command, run it without these variables, in a new home directory with its own repository and its own tmux server:

            ```sh
            d=$(mktemp -d)
            git init -q -b main "$d/repo"
            git -C "$d/repo" commit -q --allow-empty -m init
            env -i PATH="$PATH" LANG=C.UTF-8 TERM=xterm-256color HOME="$d" TMUX_TMPDIR="$d" bash -c '
              cd "$HOME/repo" || exit
              tmux -f /dev/null new-session -d
              workmux add --no-pane-cmds feat-x
              tmux kill-server
            '
            ```

            `env -i` also drops the `XDG_*` variables, so workmux keeps its config and its state under the new home directory. Keep `LANG=C.UTF-8`, because without a UTF-8 locale workmux cannot read the output of tmux, and commands such as `workmux close` and `workmux remove` fail. `--no-pane-cmds` keeps `workmux add` from starting an agent in the VM. Never run the probe in a repository under `${config.dotfiles.reposDir}`, because the VM mounts that directory from the Mac.

            systemd runs each Bash command in a scope of its own. The processes and threads of one command number at most ${toString commandTasksMax}, and they hold at most ${commandMemoryMax} of the VM's memory. The commands of every Claude Code session together hold at most ${commandSliceMemoryMax} of the VM's memory. When a command reaches its task limit, each new fork in the command fails with `Resource temporarily unavailable`.

            When a command needs more memory than its own limit, the kernel kills one of its processes with SIGKILL. When all the commands together need more memory than their shared limit, the kernel kills the largest process of any command. That process can belong to an idle command of another Claude Code session. In both cases systemd then stops every other process of the command that lost the process. So a command that used little memory can still end with a kill. Shells report the kill as exit status 137 or 143, and `go test` reports it as `signal: killed`.

            When the shell of a command exits, systemd stops every process that the command left running, such as a server that the command started with `&`. Start a server that later commands use and that runs in the foreground with `run_in_background: true`, and stop it with TaskStop. Start a program that forks a daemon for later commands and then exits with `claude-command-daemon <program> <arguments>`. The daemon then runs in a scope with the same limits, and that scope ends when the daemon exits. `playwright-cli` runs through `claude-command-daemon` by itself, so `playwright-cli open` keeps its browser for later commands, and `playwright-cli close` ends it. A headless browser also ends after one hour without a command. git runs its automatic maintenance, such as `git gc --auto`, in the foreground of the git command that starts it, because systemd stops a maintenance run that git starts in the background.

            `systemd-run --user --scope` moves a command out of its command scope. That command then does not count toward the shared limit, and systemd does not stop it when the command ends. Do not wrap commands in it, because the command scope already caps each command.

            A restart or a crash of the user manager (`user@$(id -u).service`) ends every running command and every stdio MCP server of every Claude Code session. While the user manager does not answer, commands run without a scope and without these limits.

            After the kernel kills a command, list the processes that the kernel killed today to free memory:

            ```sh
            journalctl -k --since today -g 'Killed process'
            ```

            Each line names one killed process and gives the memory that the process held as `anon-rss`. When the processes of your command held most of that memory, do not run the command again unchanged. Run fewer processes at the same time, or lower the memory that each process needs.
          '';
        };
        btrix.enable = true;
      };
      # Inner tmux uses C-a so it doesn't collide with the macOS-host
      # tmux's C-b prefix when SSHed in from a nested session.
      programs.tmux.prefix = lib.mkForce "C-a";
    };
}
