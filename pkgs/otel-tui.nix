{
  lib,
  stdenv,
  fetchurl,
}:

let
  version = "0.7.6";

  srcs = {
    "aarch64-darwin" = {
      url = "https://github.com/ymtdzzz/otel-tui/releases/download/v${version}/otel-tui_Darwin_arm64.tar.gz";
      hash = "sha256-jaeAWobHBYlcEqU9hhIvK22g6k7hQQ45FvV4rS5zrfc=";
    };
    "x86_64-darwin" = {
      url = "https://github.com/ymtdzzz/otel-tui/releases/download/v${version}/otel-tui_Darwin_x86_64.tar.gz";
      hash = "sha256-TQYBVPmgNyi5Ym0CkrZC72aDBOnH1Klnx3v5XQ3aOPY=";
    };
    "aarch64-linux" = {
      url = "https://github.com/ymtdzzz/otel-tui/releases/download/v${version}/otel-tui_Linux_arm64.tar.gz";
      hash = "sha256-u5zF7936kboGydx7OfB6Z8pvvitKti6X7YviynIaw+M=";
    };
    "x86_64-linux" = {
      url = "https://github.com/ymtdzzz/otel-tui/releases/download/v${version}/otel-tui_Linux_x86_64.tar.gz";
      hash = "sha256-H/+6IATMB55T7TDPf0UQPbC0mPRndiM4d7As6F0vXw0=";
    };
  };

  src =
    srcs.${stdenv.hostPlatform.system} or (throw "Unsupported system: ${stdenv.hostPlatform.system}");
in
stdenv.mkDerivation {
  pname = "otel-tui";
  inherit version;

  src = fetchurl {
    inherit (src) url hash;
  };

  sourceRoot = ".";
  dontStrip = true;

  installPhase = ''
    install -Dm755 otel-tui $out/bin/otel-tui
  '';

  meta = {
    description = "Terminal OpenTelemetry viewer";
    homepage = "https://github.com/ymtdzzz/otel-tui";
    license = lib.licenses.mit;
    platforms = builtins.attrNames srcs;
    mainProgram = "otel-tui";
  };
}
