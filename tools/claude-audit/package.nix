{
  lib,
  buildGoModule,
}:

buildGoModule {
  pname = "claude-audit";
  version = "0.1.0";

  src = ./.;
  vendorHash = "sha256-WXJc5lsY8uN0yxXNGGLeCIkj/U8AWQnNvkTKRkz1woU=";

  meta = {
    description = "Loads Claude Code transcripts into a SQLite database";
    homepage = "https://github.com/MacroPower/dotfiles/tree/main/tools/claude-audit";
    license = lib.licenses.asl20;
    mainProgram = "claude-audit";
  };
}
