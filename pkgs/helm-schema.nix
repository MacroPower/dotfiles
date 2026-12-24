{
  lib,
  stdenv,
  fetchurl,
}:

let
  version = "0.25.0";

  srcs = {
    "aarch64-darwin" = {
      url = "https://github.com/dadav/helm-schema/releases/download/${version}/helm-schema_${version}_Darwin_arm64.tar.gz";
      hash = "sha256-YxPvnWgxhPMUujM3mNB8XZfTy5Lw77q5jeBGtOaE308=";
    };
    "x86_64-darwin" = {
      url = "https://github.com/dadav/helm-schema/releases/download/${version}/helm-schema_${version}_Darwin_x86_64.tar.gz";
      hash = "sha256-X6nsIJxoUPpaZaytCYtsmFsapUbRJXrOAim35n4p4VA=";
    };
    "aarch64-linux" = {
      url = "https://github.com/dadav/helm-schema/releases/download/${version}/helm-schema_${version}_Linux_arm64.tar.gz";
      hash = "sha256-G+jnORPGsSA4fhRfTGY4Yn7FcGu5Lw07IW+Q+j1ncQI=";
    };
    "x86_64-linux" = {
      url = "https://github.com/dadav/helm-schema/releases/download/${version}/helm-schema_${version}_Linux_x86_64.tar.gz";
      hash = "sha256-96YOUtBJ48W+WeKU/kf5k4cPaR2pjnoKW9TwkKWXJKs=";
    };
  };

  src =
    srcs.${stdenv.hostPlatform.system} or (throw "Unsupported system: ${stdenv.hostPlatform.system}");
in
stdenv.mkDerivation {
  pname = "helm-schema";
  inherit version;

  src = fetchurl {
    inherit (src) url hash;
  };

  sourceRoot = ".";
  dontStrip = true;

  installPhase = ''
        install -dm755 $out/helm-schema/bin
        install -m755 helm-schema $out/helm-schema/bin/
        cat > $out/helm-schema/plugin.yaml <<'EOF'
    name: "schema"
    version: "${version}"
    usage: "generate jsonschemas for your helm charts"
    description: "generate jsonschemas for your helm charts"
    command: "$HELM_PLUGIN_DIR/bin/helm-schema"
    EOF
  '';

  meta = {
    description = "Generate JSON schemas from Helm charts";
    homepage = "https://github.com/dadav/helm-schema";
    license = lib.licenses.mit;
    platforms = builtins.attrNames srcs;
  };
}
