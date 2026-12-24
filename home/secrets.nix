{
  config,
  lib,
  pkgs,
  ...
}:

lib.mkIf config.dotfiles.sops.enable {
  sops = {
    defaultSopsFile = ../secrets/dotfiles.yaml;
    age.keyFile = "${config.home.homeDirectory}/.config/sops/age/keys.txt";

    secrets = {
      kagi_api_key.key = "KAGI_API_KEY";
      gh_token.key = "GH_TOKEN";
      argocd_api_token.key = "ARGOCD_API_TOKEN";
      argocd_base_url.key = "ARGOCD_BASE_URL";
      dagger_cloud_token.key = "DAGGER_CLOUD_TOKEN";
      spacelift_api_key_endpoint.key = "SPACELIFT_API_KEY_ENDPOINT";
      spacelift_api_key_id.key = "SPACELIFT_API_KEY_ID";
      spacelift_api_key_secret.key = "SPACELIFT_API_KEY_SECRET";
      hass_token.key = "HASS_TOKEN";
      # The Desktop app OAuth client that gmailWrapper in claude.nix
      # signs in to Google's Gmail MCP server with.
      google_gmail_mcp_client_id.key = "GOOGLE_GMAIL_MCP_CLIENT_ID";
      google_gmail_mcp_client_secret.key = "GOOGLE_GMAIL_MCP_CLIENT_SECRET";
      # The read-only API token that cloudflareWrapper in claude.nix sends
      # to the Cloudflare API MCP server.
      cloudflare_mcp_read_token.key = "CLOUDFLARE_MCP_READ_TOKEN";
      # Rendered to disk so the workmux wrapper can cat and export them into
      # the sandbox for atuin auto-login. Only the host register task reads
      # ATUIN_EMAIL, through `sops exec-env`, so this list leaves it out.
      atuin_username.key = "ATUIN_USERNAME";
      atuin_password.key = "ATUIN_PASSWORD";
    }
    # The cf wrapper in cloudflare.nix reads these two. Only the Macs
    # install cf, so no other host decrypts its write token.
    // lib.optionalAttrs pkgs.stdenv.hostPlatform.isDarwin {
      cloudflare_account_id.key = "CLOUDFLARE_ACCOUNT_ID";
      cloudflare_cli_write_token.key = "CLOUDFLARE_CLI_WRITE_TOKEN";
    };
  };
}
