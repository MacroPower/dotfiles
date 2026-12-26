# Builds the flake check `ca-bundle`. `hosts` holds the configuration of
# every NixOS host, by name.
#
# The OpenSSL of a uv-managed Python reads its CA certificates from
# /etc/ssl/cert.pem. NixOS does not create that file, so
# hosts/nixos/default.nix links it to the CA bundle of the host. The
# evaluation of the check fails when a host does not have that link. The
# error names each such host.
{
  pkgs,
  lib,
  hosts,
}:
let
  hasBundle =
    host:
    let
      file = host.environment.etc."ssl/cert.pem" or { enable = false; };
    in
    file.enable && file.source == host.security.pki.caBundle;
  badHosts = lib.attrNames (lib.filterAttrs (_: host: !hasBundle host) hosts);
in
assert lib.assertMsg (badHosts == [ ])
  "ca-bundle: /etc/ssl/cert.pem is not the CA bundle on these hosts: ${lib.concatStringsSep ", " badHosts}";
pkgs.runCommand "ca-bundle-check" { } "touch $out"
