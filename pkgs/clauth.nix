{
  lib,
  stdenv,
  rustPlatform,
  fetchFromGitHub,
  installShellFiles,
  makeWrapper,
}:

rustPlatform.buildRustPackage (finalAttrs: {
  pname = "clauth";
  version = "0.20.0";

  src = fetchFromGitHub {
    owner = "uwuclxdy";
    repo = "clauth";
    rev = "v${finalAttrs.version}";
    hash = "sha256-TRnBaTodLL7iY81YC8dC8dlYZWiidiu1zOESlXVMNtA=";
  };

  cargoHash = "sha256-4UCg5iUx4FlNT4C6kold24bKnXVfHz5HqGUPrVftSgw=";

  nativeBuildInputs = [
    installShellFiles
    makeWrapper
  ];

  doCheck = false;

  # Nix owns the binary and the completions, so turn off the self-update and
  # the first-launch prompt that edits the shell rc.
  postInstall = ''
    wrapProgram $out/bin/clauth \
      --set-default CLAUTH_NO_UPDATE 1 \
      --set-default CLAUTH_NO_COMPLETIONS 1
  ''
  + lib.optionalString (stdenv.buildPlatform.canExecute stdenv.hostPlatform) ''
    installShellCompletion --cmd clauth \
      --bash <($out/bin/clauth completions bash) \
      --fish <($out/bin/clauth completions fish) \
      --zsh <($out/bin/clauth completions zsh)
  '';

  meta = {
    description = "Claude Code account switcher and usage monitor";
    homepage = "https://github.com/uwuclxdy/clauth";
    license = lib.licenses.mit;
    mainProgram = "clauth";
  };
})
