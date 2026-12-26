# Builds the flake check `photo-cli`, which runs the photo-cli wrapper of
# home/photo-cli.nix. The wrapper passes dotfiles.photo-cli.settings to
# photo-cli as environment variables. The appsettings.json that photo-cli
# bundles overrides these variables, so pkgs/photo-cli.nix deletes the
# file.
#
# `photo-cli settings` prints the value that photo-cli uses for each
# setting. The check also runs the copy, archive, and list verbs on two
# photos that span 92 days, and the address verb on one of them. It fails
# in each of these cases:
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
# - photo-cli rejects a value that the albumType option of archive in
#   dotfiles.photo-cli.commandDefaults accepts.
# - The reverseGeocode option of address in
#   dotfiles.photo-cli.commandDefaults does not accept the same providers
#   as `photo-cli address`.
# - The hasPaidLicense that another module sets in
#   dotfiles.photo-cli.commandDefaults does not turn off the rate limit of
#   LocationIq in copy or archive, or a `-h false` on the command line does
#   not override it.
# - Without a path on the command line, archive or list does not use the
#   ArchivePath and the ArchiveDatabasePath that another module sets in
#   dotfiles.photo-cli.settings.
# - The `-o` and `-j` of archive, or the `-i` and `-j` of list, do not
#   override these paths.
{
  pkgs,
  lib,
}:
let
  # The evaluation of home/photo-cli.nix with the given values of
  # dotfiles.photo-cli.
  moduleWith =
    photoCli:
    lib.evalModules {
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

  # The wrapper of home/photo-cli.nix with the given values of
  # dotfiles.photo-cli.
  wrapperWith = photoCli: lib.getExe (lib.head (moduleWith photoCli).config.home.packages);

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
  paid = wrapperWith {
    commandDefaults = {
      copy.hasPaidLicense = true;
      archive.hasPaidLicense = true;
    };
  };
  # Every value that the enum option `name` of a verb in
  # dotfiles.photo-cli.commandDefaults accepts.
  enumValues =
    verb: name:
    let
      verbOption = (moduleWith { }).options.dotfiles.photo-cli.commandDefaults.${verb};
    in
    (verbOption.type.getSubOptions [ ]).${name}.type.nestedTypes.elemType.functor.payload.values;
  # The paths are relative, because the build directory is not known at
  # evaluation.
  archived = wrapperWith {
    settings = {
      ArchivePath = "archive";
      ArchiveDatabasePath = "database/photos.sqlite3";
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

  ${lib.concatMapStringsSep "\n" (
    albumType:
    let
      wrapper = wrapperWith { commandDefaults.archive = { inherit albumType; }; };
    in
    ''expect_exit "album type ${albumType}" ${wrapper} 0 archive -a album''
  ) (enumValues "archive" "albumType")}

  # A run of address with a provider needs an API key or the network. A
  # run without a provider fails, and its error lists each provider that
  # photo-cli accepts, such as `GoogleMaps (3)`. photo-cli colors the
  # error and breaks lines at 80 columns.
  ${default} address -i photos/2024-01-01.jpg -t AllAvailableProperties > log 2>&1 || true
  want=$(sed 's/\x1b\[[0-9;]*m//g' log | tr '\n' ' ' | grep -oE '[A-Za-z]+ +\([0-9]+\)' \
    | cut -d ' ' -f 1 | sort) || true
  got=$(printf '%s\n' ${lib.escapeShellArgs (enumValues "address" "reverseGeocode")} | sort)
  if [ "$got" != "$want" ]; then
    printf 'address providers: the reverseGeocode option accepts\n%s\nwant\n%s\n' "$got" "$want" >&2
    cat log >&2
    fail=1
  fi

  # Looks for the text $2 in the output of the wrapper that sets
  # hasPaidLicense. The other arguments are the verb and its flags. The
  # photos have no coordinates, so photo-cli prints the rate limit of
  # LocationIq but does not send a request.
  expect_rate_limit() {
    local name=$1 want=$2 verb=$3 dir
    shift 3
    dir=$(mktemp -d)
    LocationIqApiKey=fake ${paid} "$verb" -i photos -o "$dir" -e LocationIq -r country "$@" \
      > log 2>&1 || true
    if ! grep -qF "$want" log; then
      printf '%s: photo-cli %s does not print "%s"\n' "$name" "$verb" "$want" >&2
      cat log >&2
      fail=1
    fi
  }

  paid_text='As option `HasPaidLicense` selected'
  free_text="As no option 'HasPaidLicence' selected"
  expect_rate_limit "paid license of the module" "$paid_text" "''${copy[@]}"
  expect_rate_limit "paid license of the module" "$paid_text" archive
  expect_rate_limit "paid license of the command line" "$free_text" "''${copy[@]}" -h false
  expect_rate_limit "paid license of the command line" "$free_text" archive -h false

  # Archives the photos and lists them with the wrapper that sets the
  # archive paths. $2 is the archive folder and $3 is the database that
  # the verbs must use. $4 holds the flags of archive and $5 the flags of
  # list.
  expect_archive() {
    local name=$1 dir=$2 database=$3 archive_flags list_flags got want
    read -ra archive_flags <<< "$4"
    read -ra list_flags <<< "$5"
    rm -rf archive database other
    ${archived} archive -i photos "''${archive_flags[@]}" > log 2>&1 || cat log >&2
    got=$(find archive database other -name '*.sqlite3' 2>/dev/null || true)
    if [ "$got" != "$database" ]; then
      printf '%s: photo-cli archive writes the database %s, want %s\n' "$name" "$got" "$database" >&2
      fail=1
    fi
    # photo-cli breaks lines at 80 columns, so join the lines again.
    got=$(${archived} list -t PhotosByDateRange -s 2024-01-01 -r "''${list_flags[@]}" 2>&1 | tr -d '\n') || true
    for date in 2024-01-01 2024-04-02; do
      want=$(find "$dir" -name "$date*.jpg")
      if [ -z "$want" ] || [[ $got != *"$want"* ]]; then
        printf '%s: photo-cli list prints\n%s\nwithout the photo of %s in %s\n' \
          "$name" "$got" "$date" "$dir" >&2
        fail=1
      fi
    done
  }

  expect_archive "archive paths of the module" archive database/photos.sqlite3 "" ""
  expect_archive "archive paths of the command line" other/archive other/database/photos.sqlite3 \
    "-o other/archive -j other/database/photos.sqlite3" \
    "-i other/archive -j other/database/photos.sqlite3"

  [ "$fail" = 0 ]
  touch "$out"
''
