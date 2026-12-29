{
  lib,
  fetchurl,
  jq,
  runCommand,
}:

let
  version = "9.2.0";
in
# The installer package that upstream publishes for Macs with Apple silicon.
# hosts/darwin/modules/digikam.nix runs it during activation. When a new
# version ships, KDE moves the files of the old one to its Attic and
# redirects this URL to them, so an old pin still downloads.
fetchurl {
  url = "https://download.kde.org/stable/digikam/${version}/digiKam-${version}-Qt6-MacOS-arm64.pkg";
  hash = "sha256-Ya+IZaCpX2oEOvAaTJYRdwHERCwMQM4dKPjLb3ieNvU=";

  passthru = {
    inherit version;

    # Runs pkgs/digikam-bin-update-test.sh, which tests
    # pkgs/digikam-bin-update.sh on a copy of this file. The update script
    # finds the version and the hash of this file by the text around them,
    # so the test also fails after an edit that changes that text. The
    # test does not reach the network.
    #
    # To build the test by hand, run:
    #
    #   nix build --no-link --impure --expr '((builtins.getFlake (toString ./.))
    #     .inputs.nixpkgs.legacyPackages.${builtins.currentSystem}.callPackage
    #     ./pkgs/digikam-bin.nix { }).tests'
    tests.update-script = runCommand "digikam-bin-update-test" { nativeBuildInputs = [ jq ]; } ''
      mkdir pkgs
      cp ${./digikam-bin-update-test.sh} pkgs/digikam-bin-update-test.sh
      cp ${./digikam-bin-update.sh} pkgs/digikam-bin-update.sh
      cp ${./digikam-bin.nix} pkgs/digikam-bin.nix
      bash pkgs/digikam-bin-update-test.sh
      touch $out
    '';
  };

  meta = {
    description = "Photo manager (upstream macOS installer package)";
    homepage = "https://www.digikam.org";
    license = lib.licenses.gpl2Plus;
    platforms = [ "aarch64-darwin" ];
    sourceProvenance = with lib.sourceTypes; [ binaryNativeCode ];
  };
}
