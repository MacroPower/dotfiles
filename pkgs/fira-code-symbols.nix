# FiraCode Nerd Font Mono with the symbols that it lacks, drawn from
# JuliaMono. Fira Code lacks most arrows, dingbats, and technical
# symbols. Terminals draw those characters from a fallback font. Ghostty
# sizes some of them wrong, such as the progress bar of Claude Code
# (U+25B0 and U+25B1).
#
# JuliaMono's cell has Fira's width, and its weights span Fira's, so
# each Fira face takes the symbols of the JuliaMono face with the
# closest weight. fira-code-symbols.py lists the Unicode blocks that the
# faces fill. The faces carry the family name
# "FiraCode Nerd Font Mono Symbols", so they install next to an
# unmodified FiraCode Nerd Font Mono.
{
  lib,
  runCommand,
  python3,
  nerd-fonts,
  julia-mono,
}:

runCommand "fira-code-symbols-${nerd-fonts.fira-code.version}"
  {
    # runCommand sets neither pname nor version. Set both, so that the
    # inventory lists the version and `task nix:pkg-diff` reports the
    # bumps of the Nerd Font.
    pname = "fira-code-symbols";
    inherit (nerd-fonts.fira-code) version;

    nativeBuildInputs = [ (python3.withPackages (ps: [ ps.fonttools ])) ];
    meta = {
      description = "FiraCode Nerd Font Mono with the symbols of JuliaMono";
      license = lib.licenses.ofl;
      platforms = lib.platforms.all;
    };
  }
  ''
    python3 ${./fira-code-symbols.py} \
      ${nerd-fonts.fira-code}/share/fonts/truetype/NerdFonts/FiraCode \
      ${julia-mono}/share/fonts/truetype \
      $out/share/fonts/truetype
  ''
