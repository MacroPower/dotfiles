{
  config,
  pkgs,
  lib,
  ...
}:

{
  imports = [
    ../shared.nix
    ../options.nix
    ./claude-tmp.nix
    ./clones.nix
  ];

  environment.enableAllTerminfo = true;

  programs.nh = {
    # The dotfiles clone in the repos directory of the primary user, the
    # same path that home/tools.nix gives that user's nh.
    flake = "${
      config.home-manager.users.${config.dotfiles.system.username}.dotfiles.reposDir
    }/dotfiles";
    clean.dates = "03:15";
  };

  programs.nix-ld = {
    enable = true;
    libraries = with pkgs; [
      readline
      sqlite
      tcl
      libffi
      ncurses
    ];
  };

  users.users.${config.dotfiles.system.username} = {
    isNormalUser = true;
    home = "/home/${config.dotfiles.system.username}";
    shell = pkgs.fish;
    extraGroups = [ "wheel" ];
    openssh.authorizedKeys.keyFiles = [ ../../keys/authorized_keys ];
  };

  services.openssh = {
    enable = lib.mkForce true;
    settings = {
      PasswordAuthentication = false;
      KbdInteractiveAuthentication = false;
      PermitRootLogin = "no";
      AcceptEnv = [ "COLORTERM" ];
      ClientAliveInterval = 60;
      ClientAliveCountMax = 3;
    };
  };

  environment.variables.COLORTERM = "truecolor";

  security.pki.certificateFiles = config.dotfiles.system.caCertificateFiles;

  # The Python that uv installs carries its own OpenSSL, which reads the
  # CA certificates from this path. NixOS does not create the file, and
  # without it every HTTPS request of that Python fails. A link works
  # also for a process that does not get the session variables, such as
  # a systemd service.
  environment.etc."ssl/cert.pem".source = config.security.pki.caBundle;

  security.sudo.keepTerminfo = true;

  security.sudo.extraRules = [
    {
      users = [ config.dotfiles.system.username ];
      commands = [
        {
          command = "ALL";
          options = [ "NOPASSWD" ];
        }
      ];
    }
  ];

  time.timeZone = lib.mkDefault "America/New_York";

  system.stateVersion = lib.mkDefault "25.05";
}
