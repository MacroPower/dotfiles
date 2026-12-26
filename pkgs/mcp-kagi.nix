{
  python3Packages,
  fetchPypi,
  jq,
  runCommand,
}:

let
  version = "1.2.0";

  # nixpkgs marks fastmcp-slim broken when its mcp argument is 2.x or
  # later. nixpkgs' mcp-nixos builds against a scope that swaps in mcp_1,
  # and Hydra builds fastmcp in that scope. Building against the same
  # scope lets every dependency substitute from cache.nixos.org, so only
  # kagimcp itself builds locally. Keep this scope identical to the one
  # in nixpkgs' pkgs/by-name/mc/mcp-nixos/package.nix.
  ps = python3Packages.overrideScope (
    final: _prev: {
      mcp = final.mcp_1;
    }
  );
in

ps.buildPythonApplication {
  pname = "kagimcp";
  inherit version;
  pyproject = true;

  src = fetchPypi {
    pname = "kagimcp";
    inherit version;
    hash = "sha256-JK20TD2wBOTGtHNjUyvWxilcmmBgHyn+u/hRrgbcaDU=";
  };

  # kagimcp returns the whole text of each page that extract_count asks
  # for. The patch cuts each page at extract_max_chars, and it removes
  # link targets and runs of blank lines. When a release moves the
  # patched code, rebase the patch.
  patches = [ ./mcp-kagi-extract-limit.patch ];

  build-system = [ ps.hatchling ];

  # The sdist pins pydantic~=2.12.5; nixpkgs moves faster than Kagi's
  # generated client, and the pin is a codegen artifact, not a real
  # ceiling. Relax it and let the imports check catch actual breakage.
  pythonRelaxDeps = [ "pydantic" ];

  dependencies = with ps; [
    fastmcp
    pydantic
    urllib3
    python-dateutil
    typing-extensions
  ];

  # The sdist bundles a generated openapi_client for the Kagi v1 API.
  pythonImportsCheck = [
    "kagimcp"
    "openapi_client"
  ];

  # Tests the patch, so a release that breaks it fails the build.
  checkPhase = ''
    runHook preCheck
    python ${./mcp-kagi-extract-limit-test.py}
    runHook postCheck
  '';

  # Runs pkgs/mcp-kagi-update-test.sh, which tests
  # pkgs/mcp-kagi-update.sh on a copy of this file. The update script
  # finds the version and the hash of this file by the text around them.
  # So the test also fails after an edit that moves them out of the lines
  # that the script reads. The test does not reach the network.
  #
  # To build the test by hand, run:
  #
  #   nix build --no-link --impure --expr '((builtins.getFlake (toString ./.))
  #     .inputs.nixpkgs.legacyPackages.${builtins.currentSystem}.callPackage
  #     ./pkgs/mcp-kagi.nix { }).tests'
  passthru.tests.update-script = runCommand "mcp-kagi-update-test" { nativeBuildInputs = [ jq ]; } ''
    mkdir pkgs
    cp ${./mcp-kagi-update-test.sh} pkgs/mcp-kagi-update-test.sh
    cp ${./mcp-kagi-update.sh} pkgs/mcp-kagi-update.sh
    cp ${./mcp-kagi.nix} pkgs/mcp-kagi.nix
    bash pkgs/mcp-kagi-update-test.sh
    touch $out
  '';
}
