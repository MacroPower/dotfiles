{
  lib,
  stdenv,
  fetchurl,
  runCommand,
  jq,
}:

let
  version = "1.24.2";

  srcs = {
    "aarch64-darwin" = {
      url = "https://github.com/skyhook-io/radar/releases/download/v${version}/radar_v${version}_darwin_arm64.tar.gz";
      hash = "sha256-RAgAPtWdvv6XXJQkTGSoMvLj6mED9e8lS1tLMBky9rE=";
    };
    "x86_64-darwin" = {
      url = "https://github.com/skyhook-io/radar/releases/download/v${version}/radar_v${version}_darwin_amd64.tar.gz";
      hash = "sha256-BhFL6flKUPpAaLjFHYQSrxUI4N4ZY/QXJWfaHFpjNLc=";
    };
    "aarch64-linux" = {
      url = "https://github.com/skyhook-io/radar/releases/download/v${version}/radar_v${version}_linux_arm64.tar.gz";
      hash = "sha256-ZVNOAdTGn61pSUcX5DQhDQUSlpQP6t6uwOJDdNZKBXg=";
    };
    "x86_64-linux" = {
      url = "https://github.com/skyhook-io/radar/releases/download/v${version}/radar_v${version}_linux_amd64.tar.gz";
      hash = "sha256-QGnwoIsoD+JBNFT6sIlJQEOPZUIFAUa0rVpQ8IbbhWU=";
    };
  };

  src =
    srcs.${stdenv.hostPlatform.system} or (throw "Unsupported system: ${stdenv.hostPlatform.system}");
in
stdenv.mkDerivation {
  pname = "radar";
  inherit version;

  src = fetchurl {
    inherit (src) url hash;
  };

  sourceRoot = ".";
  dontStrip = true;

  installPhase = ''
    install -Dm755 kubectl-radar $out/bin/kubectl-radar
  '';

  # Runs pkgs/radar-update-test.sh, which tests pkgs/radar-update.sh on
  # copies of this file and of pkgs/radar-desktop.nix. The update script
  # finds the version and each hash of a package file by the text around
  # them. So the test also fails after an edit of either file that moves
  # them out of the lines that the script reads. The test does not reach
  # the network.
  #
  # To build the test by hand, run:
  #
  #   nix build --no-link --impure --expr '((builtins.getFlake (toString ./.))
  #     .inputs.nixpkgs.legacyPackages.${builtins.currentSystem}.callPackage
  #     ./pkgs/radar.nix { }).tests'
  passthru.tests.update-script = runCommand "radar-update-test" { nativeBuildInputs = [ jq ]; } ''
    mkdir pkgs
    cp ${./radar-update-test.sh} pkgs/radar-update-test.sh
    cp ${./radar-update.sh} pkgs/radar-update.sh
    cp ${./radar.nix} pkgs/radar.nix
    cp ${./radar-desktop.nix} pkgs/radar-desktop.nix
    bash pkgs/radar-update-test.sh
    touch $out
  '';

  meta = {
    description = "Modern Kubernetes visibility — topology, event timeline, and service traffic";
    homepage = "https://github.com/skyhook-io/radar";
    license = lib.licenses.asl20;
    platforms = builtins.attrNames srcs;
    mainProgram = "kubectl-radar";
  };
}
