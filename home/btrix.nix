{
  pkgs,
  lib,
  config,
  ...
}:

let
  cfg = config.dotfiles.btrix;

  defaultsYaml = pkgs.writeText "btrix-defaults.yaml" (builtins.toJSON cfg.defaults);

  btrix = pkgs.writeShellApplication {
    name = "btrix";
    runtimeInputs = [
      pkgs.coreutils-full
      pkgs.curl
      pkgs.docker
      pkgs.gnugrep
      pkgs.jq
      pkgs.slugify
      pkgs.unzip
    ];
    text = ''
      # Compares each file of a WACZ with its hash in datapackage.json, and
      # datapackage.json with its hash in datapackage-digest.json. The
      # wrapper does not use the `wacz` CLI of py-wacz for that, because
      # nixpkgs marks a dependency of py-wacz as broken.
      validate() {
        local file=$1 datapackage want got path hash count=0
        if ! want=$(unzip -p "$file" datapackage-digest.json | jq -er .hash) \
          || ! datapackage=$(unzip -p "$file" datapackage.json | jq -c .); then
          echo "btrix validate: $file is not a WACZ with a datapackage and its digest" >&2
          return 1
        fi
        got="sha256:$(unzip -p "$file" datapackage.json | sha256sum | cut -d' ' -f1)"
        if [ "$got" != "$want" ]; then
          echo "btrix validate: $file: datapackage.json does not match its hash" >&2
          return 1
        fi
        while IFS=$'\t' read -r hash path; do
          if ! got=$(unzip -p "$file" "$path" | sha256sum | cut -d' ' -f1); then
            echo "btrix validate: $file does not hold $path" >&2
            return 1
          fi
          if [ "sha256:$got" != "$hash" ]; then
            echo "btrix validate: $file: $path does not match its hash" >&2
            return 1
          fi
          case "$path" in
            archive/*) count=$((count + 1)) ;;
          esac
        done < <(jq -r '.resources[] | [.hash, .path] | @tsv' <<< "$datapackage")
        if [ "$count" -eq 0 ]; then
          echo "btrix validate: $file does not hold a WARC file" >&2
          return 1
        fi
      }

      cmd=''${1:-}
      if [ -z "$cmd" ]; then
        cat <<'EOF'
      btrix - browsertrix-crawler docker wrapper

      Usage:
        btrix crawl [args...]                 Run a crawl with the defaults YAML applied.
        btrix qa [args...]                    Run a QA pass with the defaults YAML applied.
        btrix indexer [args...]               Run the indexer entrypoint (no defaults).
        btrix create-login-profile [args...]  Launch the profile creation UI.
        btrix page <url> [opts] [-- args...]  Capture a single page end-to-end.
        btrix site <url> [opts] [-- args...]  Crawl under a URL prefix end-to-end.
        btrix validate <file.wacz>            Check the files of a WACZ against its hashes.

      Helper options (page, site):
        --slug <slug>    Override the slug derived from the page <title>.
        --profile        Mount ./profiles/profile.tar.gz into the crawler.
        --               Forward all remaining args to the crawler verbatim.
      EOF
        exit 0
      fi
      shift

      case "$cmd" in
        crawl|qa)
          exec docker run --rm \
            -v "${defaultsYaml}:/etc/btrix/defaults.yaml:ro" \
            -v "$PWD:/crawls/" \
            "${cfg.image}" \
            "$cmd" --config /etc/btrix/defaults.yaml "$@"
          ;;

        indexer)
          exec docker run --rm \
            -v "$PWD:/crawls/" \
            "${cfg.image}" \
            indexer "$@"
          ;;

        create-login-profile)
          # `docker run -it` fails when stdin is not a TTY (writeShellApplication
          # runs under `set -euo pipefail`), so drop `-i` when invoked from a
          # script. The control page on :9223 still keeps the session alive.
          if [ -t 0 ]; then
            it_flag="-it"
          else
            it_flag="-t"
          fi
          exec docker run --rm "$it_flag" \
            -p 6080:6080 -p 9223:9223 \
            -v "$PWD:/crawls/" \
            "${cfg.image}" \
            create-login-profile "$@"
          ;;

        page|site)
          url=""
          slug_input=""
          use_profile=0
          extra_args=()
          while [ $# -gt 0 ]; do
            case "$1" in
              --slug)
                if [ "$#" -lt 2 ]; then
                  echo "btrix $cmd: --slug requires a value" >&2
                  exit 2
                fi
                slug_input="$2"
                shift 2
                ;;
              --profile)
                use_profile=1
                shift
                ;;
              --)
                shift
                extra_args=( "$@" )
                break
                ;;
              --*)
                echo "btrix $cmd: unknown option: $1" >&2
                echo "Pass crawler-specific flags after '--'." >&2
                exit 2
                ;;
              *)
                if [ -z "$url" ]; then
                  url="$1"
                  shift
                else
                  echo "btrix $cmd: unexpected positional arg: $1" >&2
                  exit 2
                fi
                ;;
            esac
          done

          if [ -z "$url" ]; then
            echo "Usage: btrix $cmd <url> [--slug <slug>] [--profile] [-- <crawler args>]" >&2
            exit 2
          fi

          # Verbatim host (no www-stripping, no aliasing); matches the
          # <archivesDir>/<host>/ convention in the web-archive skill.
          rest=''${url#*://}
          host=''${rest%%/*}
          host=''${host%%:*}

          # Slug source preference: --slug > <title> > last URL path segment.
          # `|| true` swallows non-zero from curl/grep (offline, no <title>).
          title_or_arg="$slug_input"
          if [ -z "$title_or_arg" ]; then
            title_or_arg=$(
              curl -sL --max-time 15 "$url" 2>/dev/null \
                | grep -oiP '<title[^>]*>\K[^<]+' \
                | head -n1 \
                | tr -d '\n' \
                || true
            )
            if [ -z "$title_or_arg" ]; then
              path=''${rest#*/}
              if [ "$path" = "$rest" ]; then
                title_or_arg="$host"
              else
                path=''${path%/}
                title_or_arg=''${path##*/}
                [ -z "$title_or_arg" ] && title_or_arg="$host"
              fi
            fi
          fi
          slug="$(date +%F)-$(slugify "$title_or_arg")"

          base="${config.dotfiles.archivesDir}/$host"
          mkdir -p "$base"
          cd "$base"

          # Two pages with the same <title> get the same slug.
          if [ -e "./$slug.wacz" ]; then
            echo "btrix $cmd: $PWD/$slug.wacz exists." >&2
            echo "Pass another --slug, or delete the file to archive the page again." >&2
            exit 1
          fi

          # `--profile` is the in-container path; the host file lives next to
          # $PWD because we mount $PWD as /crawls/.
          profile_args=()
          if [ "$use_profile" -eq 1 ]; then
            if [ ! -f "./profiles/profile.tar.gz" ]; then
              echo "btrix $cmd: ./profiles/profile.tar.gz not found." >&2
              echo "Run 'btrix create-login-profile --url <login-url>' first." >&2
              exit 1
            fi
            profile_args=( --profile /crawls/profiles/profile.tar.gz )
          fi

          if [ "$cmd" = "page" ]; then
            scope_args=( --scopeType page )
          else
            scope_args=( --scopeType prefix )
          fi

          docker run --rm \
            -v "${defaultsYaml}:/etc/btrix/defaults.yaml:ro" \
            -v "$PWD:/crawls/" \
            "${cfg.image}" \
            crawl --config /etc/btrix/defaults.yaml \
              --url "$url" \
              --collection "$slug" \
              "''${scope_args[@]}" \
              "''${profile_args[@]}" \
              "''${extra_args[@]}"

          mv "collections/$slug/$slug.wacz" "./$slug.wacz"
          rm -rf "collections/$slug"

          validate "./$slug.wacz"

          printf '%s\n' "$PWD/$slug.wacz"
          ;;

        validate)
          if [ $# -ne 1 ]; then
            echo "Usage: btrix validate <file.wacz>" >&2
            exit 2
          fi
          validate "$1"
          ;;

        *)
          echo "btrix: unknown subcommand: $cmd" >&2
          echo "Run 'btrix' with no args for usage." >&2
          exit 2
          ;;
      esac
    '';
  };
in
{
  options.dotfiles.btrix = {
    enable = lib.mkEnableOption "btrix (browsertrix-crawler) docker wrapper";

    # The flake check btrix does not test the image. The header of
    # lib/btrix-check.nix says how to test a new tag.
    image = lib.mkOption {
      type = lib.types.str;
      default = "webrecorder/browsertrix-crawler:1.15.6";
      description = "Container image:tag for browsertrix-crawler. Pinned for reproducibility; override per-host as needed.";
    };

    defaults = lib.mkOption {
      type = lib.types.attrsOf lib.types.anything;
      default = {
        generateWACZ = true;
        workers = 4;
        behaviors = [
          "autoscroll"
          "siteSpecific"
        ];
      };
      description = ''
        Rendered to YAML and injected as `--config <store-path>` into every
        `btrix crawl` and `btrix qa` invocation, positionally before the
        user's args so per-call CLI flags still win (yargs `.config()`
        semantics).

        `scopeType` is intentionally omitted -- `btrix page` and
        `btrix site` set it themselves so the two helpers cannot bleed
        into each other.

        Array-typed crawler options, such as `behaviors` in
        `src/util/argParser.ts` of browsertrix-crawler, must be Nix
        lists. The CLI form accepts a comma-joined string, but the YAML
        loader coerces it to a wrong value without an error.
      '';
    };

  };

  config = lib.mkIf cfg.enable {
    home.packages = [ btrix ];
  };
}
