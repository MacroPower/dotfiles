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
  version = "0.19.0";

  src = fetchFromGitHub {
    owner = "uwuclxdy";
    repo = "clauth";
    rev = "v${finalAttrs.version}";
    hash = "sha256-u2zGX6s02f2uH0b8NtyhZlwZiMGiQdapS3m2EJYXjDA=";
  };

  cargoHash = "sha256-5lH5OAVe3aDdhmekws5mMwHcE8M+BhfuNdqTr93T2fc=";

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
