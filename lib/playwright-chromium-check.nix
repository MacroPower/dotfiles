# Builds the flake check `playwright-chromium`. `config` is the NixOS
# configuration of the terrarium VM. The Chromium that Playwright
# downloads is a prebuilt binary, so on terrarium it starts through nix-ld
# and gets its shared libraries from programs.nix-ld.libraries.
#
# The build cannot download a browser, so the check takes the archives that
# the Playwright of nixpkgs pins, before nixpkgs patches them. It fails
# when `chrome` or `chrome-headless-shell` does not render a page with the
# loader and the libraries of terrarium.
{
  pkgs,
  lib,
  config,
}:
let
  inherit (pkgs.playwright-driver.components) chromium chromium-headless-shell;

  # The value of a session variable of terrarium. The build sandbox does
  # not hold /run/current-system, so the value names the system path of
  # the configuration instead.
  sessionVariable =
    name:
    lib.replaceStrings [ "/run/current-system/sw" ] [ "${config.system.path}" ]
      config.environment.sessionVariables.${name};
in
pkgs.runCommand "playwright-chromium-check"
  {
    nativeBuildInputs = [ pkgs.patchelfUnstable ];
    env = {
      NIX_LD = sessionVariable "NIX_LD";
      NIX_LD_LIBRARY_PATH = sessionVariable "NIX_LD_LIBRARY_PATH";
      FONTCONFIG_FILE = pkgs.makeFontsConf { fontDirectories = [ pkgs.dejavu_fonts ]; };
    };
  }
  ''
    export HOME=$TMPDIR

    # Starts the browser $2 of the archive $1 and renders a page with it.
    # The sandbox does not hold the loader path that each program of the
    # archive names, where terrarium links nix-ld. So the function makes
    # each program name nix-ld itself. chrome also starts
    # chrome_crashpad_handler.
    expect_render() {
      local src=$1 browser=$2 dir=$TMPDIR/$2 path file dom
      path=$(find "$src" -type f -name "$browser")
      cp -r "''${path%/*}" "$dir"
      chmod -R u+w "$dir"
      for file in "$dir"/*; do
        if patchelf --print-interpreter "$file" >/dev/null 2>&1; then
          patchelf --set-interpreter ${config.environment.ldso} "$file"
        fi
      done
      dom=$(timeout 60 "$dir/$browser" --headless --no-sandbox --disable-gpu --dump-dom \
        'data:text/html,<p id="p"></p><script>p.textContent = "sum " + (40 + 2)</script>') || {
        echo "$browser does not start with the nix-ld libraries of terrarium" >&2
        exit 1
      }
      if [[ $dom != *'<p id="p">sum 42</p>'* ]]; then
        echo "$browser renders this page, want a paragraph with the text sum 42: $dom" >&2
        exit 1
      fi
      rm -rf "$dir"
    }

    expect_render ${chromium.src} chrome
    expect_render ${chromium-headless-shell.src} chrome-headless-shell

    touch "$out"
  ''
