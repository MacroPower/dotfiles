{
  lib,
  stdenv,
  fetchurl,
  autoPatchelfHook,
  versionCheckHook,
  openssl,
  krb5,
  python3,
}:

let
  version = "0.29.0";

  # Upstream does not publish a build for Intel Macs.
  srcs = {
    "aarch64-darwin" = {
      url = "https://github.com/Aleksanderis/Gitunia/releases/download/v${version}/gitunia-${version}-osx-arm64.tar.gz";
      hash = "sha256-T36yV1cOVyjMVfvYeWbFe+xYinFXrfLWXUG31mVXWMc=";
    };
    "aarch64-linux" = {
      url = "https://github.com/Aleksanderis/Gitunia/releases/download/v${version}/gitunia-${version}-linux-arm64.tar.gz";
      hash = "sha256-P5IvswWcz7zRriGzQ3fkSu+fZGRw0un4jPQwRqWAIuM=";
    };
    "x86_64-linux" = {
      url = "https://github.com/Aleksanderis/Gitunia/releases/download/v${version}/gitunia-${version}-linux-x64.tar.gz";
      hash = "sha256-v30pYq9ulppcNvOupk2KheCgp9Ke0PHtj7z2tk6kEQI=";
    };
  };

  src =
    srcs.${stdenv.hostPlatform.system}
      or (throw "gitunia: unsupported system ${stdenv.hostPlatform.system}");
in
stdenv.mkDerivation {
  pname = "gitunia";
  inherit version;

  src = fetchurl { inherit (src) url hash; };

  dontStrip = true;

  # The .NET runtime in the Linux binaries opens OpenSSL and Kerberos with
  # dlopen, so they are not ELF dependencies of the binaries. autoPatchelf
  # adds them to the RPATH only from runtimeDependencies. Without OpenSSL,
  # Gitunia aborts at its first use of cryptography, such as when it opens
  # the settings screen. The macOS binary uses the libraries of macOS.
  nativeBuildInputs = lib.optionals stdenv.hostPlatform.isLinux [ autoPatchelfHook ];

  runtimeDependencies = lib.optionals stdenv.hostPlatform.isLinux [
    (lib.getLib openssl)
    (lib.getLib krb5)
  ];

  installPhase = ''
    runHook preInstall
    install -Dm755 gitunia $out/bin/gitunia
    runHook postInstall
  '';

  doInstallCheck = true;
  nativeInstallCheckInputs = [
    versionCheckHook
  ]
  ++ lib.optionals stdenv.hostPlatform.isLinux [ python3 ];

  # The check starts a TLS handshake with a plain HTTP server, which makes
  # the runtime load OpenSSL. Gitunia exits with 1 when the handshake
  # fails and with 134 when the runtime does not find OpenSSL.
  installCheckPhase = lib.optionalString stdenv.hostPlatform.isLinux ''
    runHook preInstallCheck

    python3 -u -m http.server --bind 127.0.0.1 8443 >server.log 2>&1 &
    server=$!
    timeout 30 sh -c 'until grep -q Serving server.log; do sleep 0.1; done'
    status=0
    HOME=$TMPDIR GITUNIA_RELEASE_URL=https://127.0.0.1:8443/ \
      $out/bin/gitunia update --check || status=$?
    kill "$server"
    if [ "$status" -ne 1 ]; then
      echo "gitunia update --check exited with $status instead of 1" >&2
      exit 1
    fi

    runHook postInstallCheck
  '';

  meta = {
    description = "Keyboard-first terminal Git client with a commit graph";
    homepage = "https://github.com/Aleksanderis/Gitunia";
    license = lib.licenses.mit;
    platforms = builtins.attrNames srcs;
    mainProgram = "gitunia";
    sourceProvenance = with lib.sourceTypes; [ binaryNativeCode ];
  };
}
