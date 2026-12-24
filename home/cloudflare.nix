# Installs the Cloudflare CLI, cf, for the write commands that the user
# runs. lib/mkDarwin.nix imports this module, so only the Macs get cf.
# The write token then never enters the terrarium VM.
{
  pkgs,
  lib,
  config,
  ...
}:
let
  inherit (config.sops) secrets;

  # The wrapper reads the write token and the account ID from sops for
  # each command, so cf does not need `cf auth login`. wrapProgram writes
  # a script that runs with `bash -e`, so the wrapper exits when cat
  # cannot read a secret.
  #
  # The terrarium VM can write to the repositories of the Mac, so the
  # last two variables keep the API commands from running the code of the
  # current directory with the token:
  #
  # - Without CF_DELEGATION, cf runs the copy of cf in the node_modules
  #   of the directory in place of itself. cf sets the variable for that
  #   copy, to stop it from starting another one. The banner of cf then
  #   says `local version`.
  # - Without CLOUDFLARE_COMPLIANCE_REGION, cf evaluates the
  #   cloudflare.config.ts of the directory to read the region. `public`
  #   is the default region.
  #
  # Commands that work on a Workers project, such as `cf deploy`, still
  # run the code of that project. So do commands that read the name of
  # the Worker from cloudflare.config.ts, which `--worker` avoids.
  setEnv = ''
    CLOUDFLARE_API_TOKEN=$(cat "${secrets.cloudflare_cli_write_token.path}")
    CLOUDFLARE_ACCOUNT_ID=$(cat "${secrets.cloudflare_account_id.path}")
    CF_DELEGATION=1
    CLOUDFLARE_COMPLIANCE_REGION=public
    export CLOUDFLARE_API_TOKEN CLOUDFLARE_ACCOUNT_ID CF_DELEGATION CLOUDFLARE_COMPLIANCE_REGION
  '';

  # The join keeps the shell completions of cf. In the package,
  # bin/cloudflare is a relative link to bin/cf, so in the join it runs
  # the wrapper too.
  cfWrapped = pkgs.symlinkJoin {
    name = "cf-wrapped";
    pname = "cf";
    inherit (pkgs.cf) version meta;
    paths = [ pkgs.cf ];
    nativeBuildInputs = [ pkgs.makeWrapper ];
    postBuild = ''
      wrapProgram $out/bin/cf --run ${lib.escapeShellArg setEnv}
    '';
  };
in
{
  config = lib.mkIf config.dotfiles.sops.enable {
    home.packages = [ cfWrapped ];
  };
}
