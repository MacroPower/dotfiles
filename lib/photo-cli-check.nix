# Builds the flake check `photo-cli`, which runs the photo-cli wrapper of
# home/photo-cli.nix. `photo-cli settings` prints the value that photo-cli
# uses for each setting. The check fails in each of these cases:
#
# - The date formats or the supported extensions that home/photo-cli.nix
#   sets do not reach photo-cli.
# - A value that another module sets in dotfiles.photo-cli.settings does
#   not reach photo-cli. The check sets a string, a number, a boolean, a
#   list, and an attrset with a dot in one key.
# - A variable that the shell sets does not override the value of the
#   wrapper.
{
  pkgs,
  lib,
}:
let
  # The wrapper of home/photo-cli.nix with the given settings.
  wrapperWith =
    settings:
    let
      module = lib.evalModules {
        modules = [
          ../home/photo-cli.nix
          {
            options = {
              dotfiles.sops.enable = lib.mkEnableOption "sops";
              home.packages = lib.mkOption { type = lib.types.listOf lib.types.package; };
              sops.secrets = lib.mkOption { type = lib.types.raw; };
            };
            config = {
              _module.args = { inherit pkgs; };
              dotfiles.photo-cli = { inherit settings; };
            };
          }
        ];
      };
    in
    lib.getExe (lib.head module.config.home.packages);

  default = wrapperWith { };
  # Every value differs from the default of photo-cli.
  custom = wrapperWith {
    DateFormatWithDay = "yyyy_MM_dd";
    ConnectionLimit = 7;
    LogCategoryNameOutput = true;
    CompanionExtensions = [
      "mov"
      "mp4"
    ];
    LogLevel = {
      Default = "Critical";
      PhotoCli = "Error";
      "System.Net.Http.HttpClient" = "Critical";
    };
  };
in
pkgs.runCommand "photo-cli" { } ''
  export HOME=$TMPDIR/home
  mkdir -p "$HOME"

  fail=0
  # Compares the lines that `photo-cli settings` prints for the keys that
  # match the regex $3 with the lines of stdin.
  expect() {
    local name=$1 wrapper=$2 keys=$3 want got
    want=$(cat)
    got=$("$wrapper" settings | grep -E "^($keys)=")
    if [ "$got" != "$want" ]; then
      printf '%s: photo-cli uses\n%s\nwant\n%s\n' "$name" "$got" "$want" >&2
      fail=1
    fi
  }

  expect "default settings" ${default} 'Date.*|SupportedExtensions' <<'EOF'
  DateFormatWithMonth=yyyy-MM
  DateFormatWithDay=yyyy-MM-dd
  DateTimeFormatWithMinutes=yyyy-MM-dd_HH-mm
  DateTimeFormatWithSeconds=yyyy-MM-dd_HH-mm-ss
  SupportedExtensions=jpg,jpeg,heic,png,hif
  EOF

  expect "custom settings" ${custom} \
    'LogLevel.*|DateFormatWithDay|ConnectionLimit|CompanionExtensions|LogCategoryNameOutput' <<'EOF'
  LogLevel.Default=Critical
  LogLevel.PhotoCli=Error
  LogLevel.System.Net.Http.HttpClient=Critical
  DateFormatWithDay=yyyy_MM_dd
  ConnectionLimit=7
  CompanionExtensions=mov,mp4
  LogCategoryNameOutput=True
  EOF

  DateFormatWithDay=yyyyMMdd expect "variable of the shell" ${default} DateFormatWithDay <<'EOF'
  DateFormatWithDay=yyyyMMdd
  EOF

  # Bash cannot assign a variable with a dot in its name, so env(1) sets it.
  cat > dotted <<'EOF'
  #!${pkgs.runtimeShell}
  exec env LogLevel__System.Net.Http.HttpClient=None ${custom} "$@"
  EOF
  chmod +x dotted
  expect "dotted variable of the shell" ./dotted 'LogLevel.*' <<'EOF'
  LogLevel.Default=Critical
  LogLevel.PhotoCli=Error
  LogLevel.System.Net.Http.HttpClient=None
  EOF

  [ "$fail" = 0 ]
  touch "$out"
''
