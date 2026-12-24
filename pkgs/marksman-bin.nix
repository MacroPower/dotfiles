{
  lib,
  stdenv,
  fetchurl,
  autoPatchelfHook,
  versionCheckHook,
  icu,
  jq,
  runCommand,
}:

let
  version = "2026-12-18";

  srcs = {
    "aarch64-linux" = {
      url = "https://github.com/artempyanykh/marksman/releases/download/${version}/marksman-linux-arm64";
      hash = "sha256-Y+4V+OdmzcHclUahV1UHevet8CtGd36ztXnprRt559A=";
    };
    "x86_64-linux" = {
      url = "https://github.com/artempyanykh/marksman/releases/download/${version}/marksman-linux-x64";
      hash = "sha256-F/76R1RfeYzqi5L+KKSh4Syb3gFgNcDwQKnMo2PKL4Q=";
    };
    "aarch64-darwin" = {
      url = "https://github.com/artempyanykh/marksman/releases/download/${version}/marksman-macos";
      hash = "sha256-1KxmYYD6FImsKpAY4KdnzqB4BcD/y0WJBHertNtmt6s=";
    };
  };

  src =
    srcs.${stdenv.hostPlatform.system}
      or (throw "marksman-bin: unsupported system ${stdenv.hostPlatform.system}");
in
stdenv.mkDerivation {
  pname = "marksman";
  inherit version;

  src = fetchurl { inherit (src) url hash; };

  dontUnpack = true;
  dontStrip = true;

  # The Linux binaries link against libstdc++, which autoPatchelf points
  # at the nix store copy. The .NET runtime in the binaries opens icu with
  # dlopen, so icu is not one of their ELF dependencies. autoPatchelf adds
  # it to the RPATH only from runtimeDependencies. Without icu, the binary
  # aborts at startup. The macOS binary uses the icu of macOS.
  nativeBuildInputs = lib.optionals stdenv.hostPlatform.isLinux [ autoPatchelfHook ];

  buildInputs = lib.optionals stdenv.hostPlatform.isLinux [ stdenv.cc.cc.lib ];

  runtimeDependencies = lib.optionals stdenv.hostPlatform.isLinux [ (lib.getLib icu) ];

  installPhase = ''
    install -Dm755 $src $out/bin/marksman
  '';

  # The check runs `marksman --version`, which aborts when the binary does
  # not find icu.
  doInstallCheck = stdenv.hostPlatform.isLinux;
  nativeInstallCheckInputs = [ versionCheckHook ];

  # Runs pkgs/marksman-bin-update-test.sh, which tests
  # pkgs/marksman-bin-update.sh on a copy of this file. The update script
  # finds the version and each hash of this file by the text around them.
  # So the test also fails after an edit that moves them out of the lines
  # that the script reads. The test does not reach the network.
  #
  # To build the test by hand, run:
  #
  #   nix build --no-link --impure --expr '((builtins.getFlake (toString ./.))
  #     .inputs.nixpkgs.legacyPackages.${builtins.currentSystem}.callPackage
  #     ./pkgs/marksman-bin.nix { }).tests'
  passthru.tests.update-script =
    runCommand "marksman-bin-update-test" { nativeBuildInputs = [ jq ]; }
      ''
        mkdir pkgs
        cp ${./marksman-bin-update-test.sh} pkgs/marksman-bin-update-test.sh
        cp ${./marksman-bin-update.sh} pkgs/marksman-bin-update.sh
        cp ${./marksman-bin.nix} pkgs/marksman-bin.nix
        bash pkgs/marksman-bin-update-test.sh
        touch $out
      '';

  meta = {
    description = "Language Server for Markdown (upstream self-contained release)";
    homepage = "https://github.com/artempyanykh/marksman";
    license = lib.licenses.mit;
    platforms = builtins.attrNames srcs;
    mainProgram = "marksman";
    sourceProvenance = with lib.sourceTypes; [ binaryNativeCode ];
  };
}
