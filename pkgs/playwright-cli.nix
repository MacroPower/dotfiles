{
  lib,
  stdenv,
  buildNpmPackage,
  fetchFromGitHub,
  makeWrapper,
  runCommand,
  jq,
  # The libraries of chromiumLibraries.
  alsa-lib,
  at-spi2-atk,
  atk,
  cairo,
  cups,
  dbus,
  expat,
  glib,
  gobject-introspection,
  libgbm,
  libGL,
  libx11,
  libxcb,
  libxcomposite,
  libxdamage,
  libxext,
  libxfixes,
  libxkbcommon,
  libxrandr,
  nspr,
  nss,
  pango,
  pciutils,
  systemd,
  vulkan-loader,
}:

let
  # Chromium runtime deps. The list mirrors the `buildInputs +
  # appendRunpaths` of nixpkgs' pkgs/development/web/playwright/chromium.nix
  # at the same pin. We do not use nixpkgs' chromium binary itself, because
  # its revision belongs to the playwright release of nixpkgs. The alpha
  # playwright-core of this package expects another revision, which its
  # browsers.json names. We borrow only its dynamic-link dep closure to
  # populate LD_LIBRARY_PATH. The alpha chromium that `playwright-cli
  # install-browser chromium` downloads into ~/.cache/ms-playwright can
  # then exec on NixOS. Net cost on a typical NixOS host is small, because
  # most libs are already in the system closure. On a minimal headless
  # host, it is a few MiB of net-new paths.
  #
  # hosts/nixos/terrarium.nix and hosts/nixos/orbstack.nix read the list
  # through passthru, so that the Chromium of any other Playwright starts
  # there without this wrapper. The list evaluates only on Linux.
  chromiumLibraries = [
    alsa-lib
    at-spi2-atk
    atk
    cairo
    cups
    dbus
    expat
    glib
    gobject-introspection
    libgbm
    libGL
    libx11
    libxcb
    libxcomposite
    libxdamage
    libxext
    libxfixes
    libxkbcommon
    libxrandr
    nspr
    nss
    pango
    pciutils
    stdenv.cc.cc.lib
    systemd
    vulkan-loader
  ];
in
# Unlike pkgs/claude-powerline.nix (fetchurl + mkDerivation + tar), the
# playwright-cli bin loads `playwright-core/lib/tools/cli-client/program`,
# so we need npm to populate node_modules/playwright-core. The alpha playwright dep predates
# anything in nixpkgs, so we cannot symlink pkgs.playwright-test the
# way playwright-mcp does upstream.
#
# Sourced from GitHub (not the npm tarball) because upstream's
# .npmignore strips package-lock.json, which buildNpmPackage requires.
# `rev` is the gitHead reported by `npm view @playwright/cli@<ver>`.
buildNpmPackage {
  pname = "playwright-cli";
  version = "0.1.27";

  src = fetchFromGitHub {
    owner = "microsoft";
    repo = "playwright-cli";
    rev = "d699ce8a1bab86b75e25caf3c465b821b1ca24a1";
    hash = "sha256-Fmw8u25KkRBaBfHDe6O3ZXbTGQ8Gd+Y4aEz/0Z/xe9s=";
  };

  npmDepsHash = "sha256-534jscCnU71BM4rsi2A2rfrL10HJPu8Chf6QjgxFjpU=";

  dontNpmBuild = true;

  nativeBuildInputs = [ makeWrapper ];

  # playwright-cli looks for a newer release once a day. Its notice tells
  # the reader to run `npm install -g` and `playwright-cli install --skills`.
  # Nix pins the package and the skill, so the wrapper turns the check off.
  postFixup = ''
    wrapProgram $out/bin/playwright-cli ${
      lib.escapeShellArgs (
        [
          "--set-default"
          "NO_UPDATE_NOTIFIER"
          "1"
        ]
        ++ lib.optionals stdenv.hostPlatform.isLinux [
          "--prefix"
          "LD_LIBRARY_PATH"
          ":"
          (lib.makeLibraryPath chromiumLibraries)
        ]
      )
    }
  '';

  # Runs pkgs/playwright-cli-update-test.sh, which tests
  # pkgs/playwright-cli-update.sh on a copy of this file. The update
  # script finds the version, the commit, and each hash of this file by
  # the text around them. So the test also fails after an edit of this
  # file that moves them out of the lines that the script reads. The
  # test does not reach the network.
  #
  # To build the test by hand, run:
  #
  #   nix build --no-link --impure --expr '((builtins.getFlake (toString ./.))
  #     .inputs.nixpkgs.legacyPackages.${builtins.currentSystem}.callPackage
  #     ./pkgs/playwright-cli.nix { }).tests'
  passthru.tests.update-script =
    runCommand "playwright-cli-update-test" { nativeBuildInputs = [ jq ]; }
      ''
        mkdir pkgs
        cp ${./playwright-cli-update-test.sh} pkgs/playwright-cli-update-test.sh
        cp ${./playwright-cli-update.sh} pkgs/playwright-cli-update.sh
        cp ${./playwright-cli.nix} pkgs/playwright-cli.nix
        bash pkgs/playwright-cli-update-test.sh
        touch $out
      '';

  passthru.chromiumLibraries = chromiumLibraries;

  meta = {
    description = "Playwright CLI with SKILLS for browser automation by coding agents";
    homepage = "https://github.com/microsoft/playwright-cli";
    license = lib.licenses.asl20;
    mainProgram = "playwright-cli";
  };
}
