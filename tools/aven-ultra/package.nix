{
  lib,
  buildGoModule,
  git,
}:

buildGoModule {
  pname = "aven-ultra";
  version = "0.1.0";

  src = ./.;
  vendorHash = "sha256-yqtj+zCo7u2UwaQ12bHCHPNucgQNkvkN7nfkLynB67Y=";

  nativeCheckInputs = [ git ];

  meta = {
    description = "Commands of the aven-ultraclose and aven-ultrareview skills";
    homepage = "https://github.com/MacroPower/dotfiles/tree/main/tools/aven-ultra";
    license = lib.licenses.asl20;
    mainProgram = "aven-ultra";
  };
}
