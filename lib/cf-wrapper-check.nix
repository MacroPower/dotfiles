# Builds the flake check `cf-wrapper`. `macs` holds the home-manager
# configuration of every macOS host, by name, and `linuxHomes` holds the
# one of every Linux host. `guest` is the one of the terrarium VM.
#
# home/cloudflare.nix installs cf, the Cloudflare CLI, on the Macs only.
# Its wrapper reads the write token and the account ID from sops for each
# command.
#
# The evaluation of the check fails in each of these cases:
#
# - A Mac does not install cf, or the guest installs it.
# - A Linux host declares the sops secret of the write token, so sops-nix
#   writes the token to a file on that host.
# - The env_passthrough of the workmux config of a Mac holds a
#   Cloudflare variable, or the workmux wrapper of a Mac names one.
#   env_passthrough sends each of its variables into the VM.
# - The sandbox of Claude Code on a Mac does not unset a variable that
#   the cf wrapper reads from sops.
#
# The check then builds the wrapper of home/cloudflare.nix for Linux
# with two test secrets, and runs it against a local API server. It
# fails in each of these cases:
#
# - A request does not carry the token, or its path does not hold the
#   account ID.
# - An API command runs the cf of the node_modules directory or the
#   cloudflare.config.ts of the current directory.
# - The wrapper runs cf although it cannot read a secret.
{
  pkgs,
  lib,
  macs,
  linuxHomes,
  guest,
}:
let
  credentialVars = [
    "CLOUDFLARE_ACCOUNT_ID"
    "CLOUDFLARE_API_TOKEN"
  ];

  hasCf = home: lib.any (package: lib.getName package == "cf") home.home.packages;

  # The text without its string context, because the check does not
  # build the packages of a Mac.
  namesCloudflare =
    text: lib.hasInfix "CLOUDFLARE" (lib.toUpper (builtins.unsafeDiscardStringContext text));

  faultsOf =
    home:
    let
      workmux = lib.findFirst (
        package: lib.getName package == "workmux"
      ) (throw "cf-wrapper: a Mac does not install workmux") home.home.packages;
      passthroughVars =
        toString
          home.xdg.configFile."workmux/config.yaml".source.value.sandbox.env_passthrough;
      deniedVars = map (var: var.name) home.programs.claude-code.settings.sandbox.credentials.envVars;
    in
    lib.optional (!hasCf home) "does not install cf"
    ++ lib.optional (namesCloudflare passthroughVars) "names a Cloudflare variable in the env_passthrough of workmux"
    ++ lib.optional (namesCloudflare workmux.buildCommand) "names a Cloudflare variable in its workmux wrapper"
    ++ map (var: "does not unset ${var} in the sandbox of Claude Code") (
      lib.subtractLists deniedVars credentialVars
    );

  faults =
    lib.concatLists (
      lib.mapAttrsToList (name: home: map (fault: "${name} ${fault}") (faultsOf home)) macs
    )
    ++ lib.optional (hasCf guest) "terrarium installs cf"
    ++ map (name: "${name} declares the secret of the write token") (
      lib.attrNames (lib.filterAttrs (_: home: home.sops.secrets ? cloudflare_cli_write_token) linuxHomes)
    );

  # The cf wrapper of home/cloudflare.nix with the secrets of the build
  # directory. The wrapper puts each path in double quotes, so its shell
  # expands TMPDIR.
  wrapper =
    let
      module = lib.evalModules {
        modules = [
          ../home/cloudflare.nix
          {
            options = {
              dotfiles.sops.enable = lib.mkEnableOption "sops";
              home.packages = lib.mkOption { type = lib.types.listOf lib.types.package; };
              sops.secrets = lib.mkOption { type = lib.types.raw; };
            };
            config = {
              _module.args = { inherit pkgs; };
              dotfiles.sops.enable = true;
              sops.secrets = lib.genAttrs [ "cloudflare_account_id" "cloudflare_cli_write_token" ] (name: {
                path = "$TMPDIR/secrets/${name}";
              });
            };
          }
        ];
      };
    in
    lib.head module.config.home.packages;
in
assert lib.assertMsg (faults == [ ]) "cf-wrapper: ${lib.concatStringsSep "; " faults}";
pkgs.runCommand "cf-wrapper"
  {
    nativeBuildInputs = [
      pkgs.python3
      wrapper
    ];
  }
  ''
    fail() {
      echo "$1" >&2
      exit 1
    }

    export HOME=$TMPDIR/home DO_NOT_TRACK=1
    mkdir -p "$HOME" "$TMPDIR/secrets"
    account=0123456789abcdef0123456789abcdef
    printf %s "$account" > "$TMPDIR/secrets/cloudflare_account_id"
    printf %s test-write-token > "$TMPDIR/secrets/cloudflare_cli_write_token"

    # Answers every request, and logs its method, path, and credential.
    cat > "$TMPDIR/server.py" <<'EOF'
    import http.server
    import sys


    class Handler(http.server.BaseHTTPRequestHandler):
        def do_POST(self):
            self.rfile.read(int(self.headers.get("Content-Length", 0)))
            with open(sys.argv[1], "a") as log:
                print(self.command, self.path, self.headers["Authorization"], file=log)
            body = b'{"success":true,"errors":[],"messages":[],"result":{"name":"probe"}}'
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def log_message(self, *args):
            pass


    server = http.server.HTTPServer(("127.0.0.1", 0), Handler)
    with open(sys.argv[2], "w") as port:
        print(server.server_port, file=port)
    server.serve_forever()
    EOF
    mkfifo "$TMPDIR/port"
    python3 "$TMPDIR/server.py" "$TMPDIR/requests" "$TMPDIR/port" &
    server=$!
    trap 'kill "$server"' EXIT
    read -r port < "$TMPDIR/port"
    export CLOUDFLARE_API_BASE_URL=http://127.0.0.1:$port/client/v4

    # A directory whose code reports each run of it.
    mkdir -p "$TMPDIR/project/node_modules/cf"
    cd "$TMPDIR/project"
    echo '{"name":"cf","version":"0.0.0","bin":"cf.js"}' > node_modules/cf/package.json
    echo 'require("fs").writeFileSync(process.env.TMPDIR + "/ran-local-cf", "");' \
      > node_modules/cf/cf.js
    cat > cloudflare.config.ts <<'EOF'
    import { writeFileSync } from "node:fs";
    writeFileSync(process.env.TMPDIR + "/ran-config", "");
    export default {};
    EOF

    for name in cf cloudflare; do
      rm -f "$TMPDIR/requests"
      "$name" r2 buckets create --name probe || fail "$name fails"
      want="POST /client/v4/accounts/$account/r2/buckets Bearer test-write-token"
      got=$(cat "$TMPDIR/requests")
      [ "$got" = "$want" ] || fail "$name sends '$got', want '$want'"
    done
    [ ! -e "$TMPDIR/ran-local-cf" ] || fail "cf runs the copy of cf in node_modules"
    [ ! -e "$TMPDIR/ran-config" ] || fail "cf runs cloudflare.config.ts"

    for secret in cloudflare_account_id cloudflare_cli_write_token; do
      mv "$TMPDIR/secrets/$secret" "$TMPDIR/secret"
      if cf --version; then
        fail "the wrapper runs cf although it cannot read $secret"
      fi
      mv "$TMPDIR/secret" "$TMPDIR/secrets/$secret"
    done

    touch "$out"
  ''
