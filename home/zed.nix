{
  pkgs,
  config,
  osConfig ? { },
  ...
}:

let
  inherit (config.dotfiles) fonts;

  hasOsConfig = osConfig ? networking;
  isDarwin = hasOsConfig && pkgs.stdenv.hostPlatform.isDarwin;
  inherit (config.dotfiles) username hostname;
  flakeExpr = "builtins.getFlake (toString ./.)";
  # NixOS configs are keyed by hostname alone; darwin and home-manager use username@hostname.
  isNixOS = hasOsConfig && !isDarwin;
  configName =
    let
      name = if isNixOS then hostname else "${username}@${hostname}";
    in
    ''"${name}"'';
  configType =
    if isDarwin then
      "darwinConfigurations"
    else if isNixOS then
      "nixosConfigurations"
    else
      "homeConfigurations";

  nixdOptions =
    let
      flakeConfig = "(${flakeExpr}).${configType}.${configName}";
    in
    if hasOsConfig then
      {
        ${if isDarwin then "darwin" else "nixos"} = {
          expr = "${flakeConfig}.options";
        };
        home-manager = {
          expr = "${flakeConfig}.options.home-manager.users.type.getSubOptions []";
        };
      }
    else
      {
        home-manager = {
          expr = "${flakeConfig}.options";
        };
      };
in
{
  config = {
    programs.zed-editor = {
      enable = true;
      package = pkgs.zed-bin;

      extensions = [
        # themes & icons
        "material-icon-theme"
        "one-dark-pro"
        # languages
        "nix"
        "csharp"
        "toml"
        "dockerfile"
        "fish"
        "latex"
        "java"
        "scss"
        "git-firefly"
        "sql"
        "csv"
        "ini"
        # infra
        "terraform"
        "helm"
      ];

      userSettings = {
        languages = {
          Nix = {
            # Zed 1.10 and later format only some languages on save by
            # default, and Nix is not one of them.
            format_on_save = "on";
            language_servers = [
              "nixd"
              "!nil"
            ];
          };
        };
        lsp = {
          nixd = {
            settings = {
              nixpkgs = {
                expr = "(${flakeExpr}).${configType}.${configName}.pkgs";
              };
              formatting = {
                command = [ "nixfmt" ];
              };
              options = nixdOptions;
            };
          };
        };
        agent = {
          default_model = {
            provider = "copilot_chat";
            model = "claude-opus-5.5";
          };
          favorite_models = [ ];
          model_parameters = [ ];
        };
        edit_predictions = {
          mode = "subtle";
          provider = "copilot";
        };
        ui_font_size = config.stylix.fonts.sizes.terminal * 1.0;
        ui_font_weight = fonts.weight * 1.0;
        ui_font_family = config.stylix.fonts.monospace.name;
        ui_font_features = fonts.featureSettings;
        buffer_font_size = config.stylix.fonts.sizes.terminal * 1.0;
        buffer_font_weight = fonts.weight * 1.0;
        buffer_font_family = config.stylix.fonts.monospace.name;
        buffer_font_features = fonts.featureSettings;
        terminal = {
          font_family = config.stylix.fonts.monospace.name;
          font_features = fonts.featureSettings;
        };
        # Disable auto-updates (managed by Nix)
        auto_update = false;
        # The keymap that Zed releases before 1.14.2 name "VSCode". Later
        # releases load more bindings of VS Code under that name.
        base_keymap = "Zed";
        vim_mode = false;
        icon_theme = "Material Icon Theme";
        theme = "One Dark Pro";
        wrap_guides = [
          88
          120
        ];
        ssh_connections = [
          {
            host = "nixos-orbstack.orb.local";
            username = "jacobcolvin";
          }
        ];
      };

      userKeymaps = [
        {
          context = "Workspace";
          bindings = {
            "shift shift" = "file_finder::Toggle";
          };
        }
      ];
    };

  };
}
