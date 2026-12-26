# This function builds run-online, which runs a command of a
# home-manager activation step that fetches from the network. A step
# passes the command and its arguments to it, as in
# `run ${lib.getExe runOnline} uv python install`.
#
# run-online runs the command and exits 0 when the command succeeds.
# When the command fails, run-online asks http://github.com for a
# response. It exits with the status of the command when github.com
# answers, so a real error still fails the activation. When github.com
# does not answer, it prints a warning and exits 0, and the next
# activation runs the command again.
#
# The switch of a NixOS host can run the activation while the network
# is down. On the terrarium VM, switch-to-configuration stops CoreDNS
# when the new generation changes it. It then restarts
# home-manager-<user>.service, and it starts CoreDNS only after that
# restart ends. A step that fails then fails the unit, and nh does not
# add the generation to the bootloader.
#
# The probe asks for a plain HTTP page, so a missing CA certificate
# does not count as a network outage. The RUN_ONLINE_PROBE_URL variable
# replaces the URL of the probe, so that the tests in passthru.tests
# do not depend on the network of the build.
#
# The flake check `run-online` of flake.nix fails when run-online fails
# its tests. The evaluation of the check fails when a step in the list of
# the check does not run its command through run-online. Add each
# activation step of terrarium that fetches from the network to that
# list.
{ pkgs }:
let
  runOnline = pkgs.writeShellApplication {
    name = "run-online";
    text = ''
      status=0
      "$@" || status=$?
      if [[ $status -eq 0 ]]; then
        exit 0
      fi
      probe=''${RUN_ONLINE_PROBE_URL:-http://github.com}
      if ${pkgs.curl}/bin/curl --silent --output /dev/null --max-time 10 "$probe"; then
        exit "$status"
      fi
      echo "WARNING: '$1' exited with status $status, and $probe did not answer." \
        "The network is down, so the activation goes on without it." \
        "The next activation runs it again." >&2
    '';
    passthru.tests.behavior =
      pkgs.runCommand "run-online-test"
        {
          nativeBuildInputs = [ runOnline ];
        }
        ''
          set -u
          fail() {
            echo "FAIL: $*" >&2
            exit 1
          }

          # Port 1 of the loopback refuses each connection, so the probe
          # fails without the network of the build.
          offline=http://127.0.0.1:1/
          echo answer > page
          online=file://$PWD/page

          RUN_ONLINE_PROBE_URL=$offline run-online true 2> err ||
            fail "a command that succeeds made run-online fail"
          [[ ! -s err ]] || fail "a command that succeeds printed a warning: $(cat err)"

          RUN_ONLINE_PROBE_URL=$offline run-online sh -c 'test "$1" = "a b"' _ "a b" ||
            fail "run-online changed the arguments of the command"

          RUN_ONLINE_PROBE_URL=$offline run-online sh -c 'exit 3' 2> err ||
            fail "a failed command made run-online fail while the network was down"
          grep -q "WARNING: 'sh' exited with status 3" err ||
            fail "a failed command printed no warning while the network was down: $(cat err)"

          status=0
          RUN_ONLINE_PROBE_URL=$online run-online sh -c 'exit 3' 2> err || status=$?
          [[ $status -eq 3 ]] ||
            fail "a failed command made run-online exit $status, not 3, while the network was up"
          [[ ! -s err ]] || fail "a failed command printed a warning while the network was up: $(cat err)"

          touch $out
        '';
  };
in
runOnline
