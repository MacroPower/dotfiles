# Builds the flake check `playwright-chromium`. `hosts` holds the NixOS
# configuration of every host that the build system can run, by name. The
# Chromium that Playwright downloads is a prebuilt binary, so on NixOS it
# starts through nix-ld and gets its shared libraries from
# programs.nix-ld.libraries. hosts/nixos/terrarium.nix and
# hosts/nixos/orbstack.nix take that list from chromiumLibraries of
# pkgs/playwright-cli.nix, and the playwright-cli wrapper uses the same
# list.
#
# The build cannot download a browser, so the check takes the archives that
# the Playwright of nixpkgs pins, before nixpkgs patches them. Their
# revision can differ from the one of playwright-cli. The check fails when
# `chrome` or `chrome-headless-shell` does not render a page with the
# loader and the libraries of each host that installs playwright-cli.
{
  pkgs,
  lib,
  hosts,
}:
let
  inherit (pkgs.playwright-driver.components) chromium chromium-headless-shell;

  # home/playwright.nix installs playwright-cli and its skill.
  installsPlaywright =
    { config, ... }:
    let
      home = config.home-manager.users.${config.dotfiles.system.username};
    in
    home.dotfiles ? claude && home.dotfiles.claude.skills ? playwright-cli;

  # The package that the nix-ld module of nixpkgs builds from
  # programs.nix-ld.libraries.
  nixLdLibraries =
    name: config:
    lib.findFirst (package: lib.getName package == "ld-library-path")
      (throw "playwright-chromium: ${name} installs playwright-cli without programs.nix-ld")
      config.environment.systemPackages;

  # The value of a session variable of a host. The build sandbox does not
  # hold /run/current-system, so the value names the package of the
  # libraries instead. The system path of the host holds the same files,
  # but its build needs every system package of the host.
  sessionVariable =
    name: config: variable:
    lib.replaceStrings [ "/run/current-system/sw" ] [ "${nixLdLibraries name config}" ]
      config.environment.sessionVariables.${variable};

  # Renders a page with both browsers on the host `name`.
  checkHost =
    name:
    { config, ... }:
    ''
      export NIX_LD=${lib.escapeShellArg (sessionVariable name config "NIX_LD")}
      export NIX_LD_LIBRARY_PATH=${lib.escapeShellArg (sessionVariable name config "NIX_LD_LIBRARY_PATH")}
      expect_render ${name} ${config.environment.ldso} ${chromium.src} chrome
      expect_render ${name} ${config.environment.ldso} ${chromium-headless-shell.src} chrome-headless-shell
    '';
in
pkgs.runCommand "playwright-chromium-check"
  {
    nativeBuildInputs = [ pkgs.patchelfUnstable ];
    env.FONTCONFIG_FILE = pkgs.makeFontsConf { fontDirectories = [ pkgs.dejavu_fonts ]; };
  }
  ''
    export HOME=$TMPDIR

    # Starts the browser $4 of the archive $3 and renders a page with it on
    # the host $1. The sandbox does not hold the loader path that each
    # program of the archive names, where NixOS links nix-ld. So the
    # function makes each program name $2, the nix-ld of the host. chrome
    # also starts chrome_crashpad_handler.
    expect_render() {
      local host=$1 ldso=$2 src=$3 browser=$4 dir=$TMPDIR/$4 path file dom
      path=$(find "$src" -type f -name "$browser")
      cp -r "''${path%/*}" "$dir"
      chmod -R u+w "$dir"
      for file in "$dir"/*; do
        if patchelf --print-interpreter "$file" >/dev/null 2>&1; then
          patchelf --set-interpreter "$ldso" "$file"
        fi
      done
      dom=$(timeout 60 "$dir/$browser" --headless --no-sandbox --disable-gpu --dump-dom \
        'data:text/html,<p id="p"></p><script>p.textContent = "sum " + (40 + 2)</script>') || {
        echo "$browser does not start with the nix-ld libraries of $host" >&2
        exit 1
      }
      if [[ $dom != *'<p id="p">sum 42</p>'* ]]; then
        echo "$browser renders this page on $host, want a paragraph with the text sum 42: $dom" >&2
        exit 1
      fi
      rm -rf "$dir"
    }

    ${lib.concatStrings (lib.mapAttrsToList checkHost (lib.filterAttrs (_: installsPlaywright) hosts))}

    touch "$out"
  ''
