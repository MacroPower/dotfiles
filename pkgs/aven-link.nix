# The macOS app that opens the task of an `aven://<ref>` link. macOS sends
# a link to the app as an Apple event, and the app passes the link to
# `handler`, which scripts/aven-link.sh describes. home/tmux.nix installs
# the app and passes the arguments of this function. lib/aven-link-check.nix
# builds only `handler`, because a Linux system cannot build the app.
{
  lib,
  stdenv,
  writeShellApplication,
  writeText,
  aven,
  coreutils,
  fish,
  tmux,
  # The tmux-popup-run package of home/tmux.nix.
  tmuxPopupRun,
  # Arguments of `tmux display-popup` that set the title and the size.
  popupArgs,
  # Arguments of Ghostty for the window that opens outside tmux.
  ghosttyArgs ? [ ],
  # The directory of the macOS `open` command.
  openDir ? "/usr/bin",
}:

let
  handler = writeShellApplication {
    name = "aven-link";
    runtimeInputs = [
      coreutils
      fish
      tmux
      tmuxPopupRun
    ];
    text = ''
      aven=${lib.getExe aven}
      popup_args=(${lib.escapeShellArgs popupArgs})
      ghostty_args=(${lib.escapeShellArgs ghosttyArgs})
      PATH=$PATH:${openDir}
    ''
    + builtins.readFile ../scripts/aven-link.sh;
  };

  infoPlist = writeText "Info.plist" (
    lib.generators.toPlist { escape = true; } {
      CFBundleExecutable = "aven-link";
      CFBundleIdentifier = "com.github.macropower.aven-link";
      CFBundleInfoDictionaryVersion = "6.0";
      CFBundleName = "Aven Link";
      CFBundlePackageType = "APPL";
      CFBundleShortVersionString = "1.0";
      CFBundleVersion = "1";
      CFBundleURLTypes = [
        {
          CFBundleTypeRole = "Viewer";
          CFBundleURLName = "aven task";
          CFBundleURLSchemes = [ "aven" ];
        }
      ];
      # macOS never activates a background app, so the terminal keeps the
      # focus that `handler` looks for. LSUIElement hides an app from the
      # Dock too, but macOS can activate that app.
      LSBackgroundOnly = true;
    }
  );
in
stdenv.mkDerivation {
  name = "aven-link";

  dontUnpack = true;

  buildPhase = ''
    runHook preBuild
    $CC -fobjc-arc -Wall -Werror -DHANDLER='"${lib.getExe handler}"' \
      -framework AppKit -o aven-link ${./aven-link.m}
    runHook postBuild
  '';

  installPhase = ''
    runHook preInstall
    app="$out/Applications/Aven Link.app/Contents"
    install -Dm755 aven-link "$app/MacOS/aven-link"
    install -Dm644 ${infoPlist} "$app/Info.plist"
    runHook postInstall
  '';

  passthru = { inherit handler infoPlist; };

  meta = {
    description = "macOS app that opens the task of an aven:// link in tmux or Ghostty";
    homepage = "https://github.com/MacroPower/dotfiles/tree/main/pkgs/aven-link.nix";
    license = lib.licenses.asl20;
    platforms = lib.platforms.darwin;
  };
}
