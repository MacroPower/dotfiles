{
  config,
  lib,
  pkgs,
  ...
}:

let
  runOnline = import ../lib/run-online.nix { inherit pkgs; };
  commandScope = config.dotfiles.claude.commandScope;
  # `playwright-cli open` starts a daemon that holds the browser, and
  # later commands talk to it. The scope of a command of Claude Code
  # stops each process that the command leaves behind, so with
  # commandScope.enable every call runs through claude-command-daemon.
  # The daemon then lives in a scope that outlives the command, and
  # `playwright-cli close` still ends it.
  playwrightCli =
    if commandScope.enable then
      pkgs.writeShellScriptBin "playwright-cli" ''
        exec ${lib.getExe commandScope.daemonProgram} ${lib.getExe pkgs.playwright-cli} "$@"
      ''
    else
      pkgs.playwright-cli;
  # playwright-cli reads ~/.playwright/cli.config.json as its global config
  # (merged under any project-local .playwright/cli.config.json; not XDG).
  # An explicit browserName suppresses the launchOptions.channel = "chrome"
  # fallback, so sessions use the bundled chromium from ~/.cache/ms-playwright
  # instead of system Google Chrome.
  cliConfig = (pkgs.formats.json { }).generate "playwright-cli-config.json" {
    browser = {
      browserName = "chromium";
      # On Linux, playwright-cli 0.1.20 and later start the bundled
      # Chromium without its sandbox by default.
      launchOptions.chromiumSandbox = true;
    };
  };
in
{
  dotfiles = {
    claude.skills.playwright-cli.source = ../configs/claude/skills/playwright-cli;

    # ~/.playwright sits directly under $HOME (not XDG), so none of the
    # blanket read paths in home/claude.nix cover it. The bundle feeds the
    # sandbox read allowlist and the Read(...) permission entries; the
    # browser cache is already readable (~/.cache on Linux, ~/Library/Caches
    # read+write on macOS where the sandbox runs).
    claude.toolBundles.playwright = {
      sandbox.allowRead = [ "~/.playwright" ];
    };

    # The wrapper has no package metadata, so the README inventory reads
    # the metadata of the package that it wraps.
    extraInventoryPackages = lib.optionals commandScope.enable [ pkgs.playwright-cli ];
  };

  home = {
    packages = [ playwrightCli ];
    file.".playwright/cli.config.json".source = cliConfig;

    # Each playwright-cli release needs one revision of Chromium, and
    # `open` fails until that revision is in the browser cache. The command
    # downloads only what the cache lacks, so most activations download
    # nothing. It also deletes the revisions that no installed Playwright
    # uses. The container of hosts/linux/container.nix leaves the step out,
    # because its published image would then hold the browser.
    activation.installPlaywrightBrowser = lib.mkIf (config.dotfiles.hostname != "linux") (
      lib.hm.dag.entryAfter [ "writeBoundary" ] ''
        run ${lib.getExe runOnline} ${lib.getExe pkgs.playwright-cli} install-browser chromium
      ''
    );
  };
}
