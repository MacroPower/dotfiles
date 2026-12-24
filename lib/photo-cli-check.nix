# Builds the flake check `photo-cli`, which runs the photo-cli wrapper of
# home/photo-cli.nix. `photo-cli settings` prints the value that photo-cli
# uses for each setting. The check also runs the copy and archive verbs on
# two photos that span 92 days. It fails in each of these cases:
#
# - The date formats or the supported extensions that home/photo-cli.nix
#   sets do not reach photo-cli.
# - A value that another module sets in dotfiles.photo-cli.settings does
#   not reach photo-cli. The check sets a string, a number, a boolean, a
#   list, and an attrset with a dot in one key.
# - A variable that the shell sets does not override the value of the
#   wrapper.
# - The expectedDayRange that another module sets in
#   dotfiles.photo-cli.commandDefaults does not stop copy or archive with
#   exit code 35, or a `-w` on the command line does not override it.
{
  pkgs,
  lib,
}:
let
  # The wrapper of home/photo-cli.nix with the given values of
  # dotfiles.photo-cli.
  wrapperWith =
    photoCli:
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
              dotfiles.photo-cli = photoCli;
            };
          }
        ];
      };
    in
    lib.getExe (lib.head module.config.home.packages);

  default = wrapperWith { };
  # Every value differs from the default of photo-cli.
  custom = wrapperWith {
    settings = {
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
  };
  ranged = wrapperWith {
    commandDefaults = {
      copy.expectedDayRange = 1;
      archive.expectedDayRange = 1;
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

  mkdir photos
  for date in 2024:01:01 2024:04:02; do
    photo=photos/''${date//:/-}.jpg
    ${lib.getExe pkgs.imagemagick} -size 8x8 xc:gray "$photo"
    ${lib.getExe pkgs.exiftool} -q -overwrite_original -DateTimeOriginal="$date 12:00:00" "$photo"
  done

  # Compares the exit code of the wrapper $2 with $3. The other arguments
  # are the verb and its flags.
  expect_exit() {
    local name=$1 wrapper=$2 want=$3 verb=$4 got=0 dir
    shift 4
    dir=$(mktemp -d)
    "$wrapper" "$verb" -i photos -o "$dir" "$@" > log 2>&1 || got=$?
    if [ "$got" != "$want" ]; then
      printf '%s: photo-cli %s exits with %s, want %s\n' "$name" "$verb" "$got" "$want" >&2
      cat log >&2
      fail=1
    fi
  }

  copy=(copy -f FlattenAllSubFolders -s DateTimeWithSeconds -n OnlySequentialNumbers)
  expect_exit "no day range" ${default} 0 "''${copy[@]}"
  expect_exit "no day range" ${default} 0 archive
  expect_exit "day range of the module" ${ranged} 35 "''${copy[@]}"
  expect_exit "day range of the module" ${ranged} 35 archive
  expect_exit "day range of the command line" ${ranged} 0 "''${copy[@]}" -w 92
  expect_exit "day range of the command line" ${ranged} 0 archive -w 92

  [ "$fail" = 0 ]
  touch "$out"
''
