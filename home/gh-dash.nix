{
  pkgs,
  config,
  lib,
  ...
}:

let
  cfg = config.dotfiles.ghDash;
  gh = lib.getExe config.programs.gh.package;

  # gh-dash runs each custom command through $SHELL, which is fish on
  # these hosts. So this module puts each command of more than one step
  # in a script.

  # Shows the logs of the failed GitHub Actions jobs of a PR in a pager.
  # `gh pr checks` links each Actions check to its job. So the logs come
  # from the jobs of the PR's head commit, not from older runs of the
  # branch. The script prints the links of failed checks that run
  # outside Actions.
  ghDashFailedLogs = pkgs.writeShellApplication {
    name = "gh-dash-failed-logs";
    runtimeInputs = [ pkgs.less ];
    text = ''
      repo=$1
      pr=$2

      # gh pr checks exits non-zero while a check fails or is pending.
      links=$(${gh} pr checks "$pr" --repo "$repo" --json bucket,link \
        -q '.[] | select(.bucket == "fail") | .link' || true)

      if [ -z "$links" ]; then
        echo "PR #$pr has no failed checks."
        read -rsn1 -p "Press any key to return."
        exit 0
      fi

      while IFS= read -r link; do
        if [[ $link =~ /actions/runs/[0-9]+/job/([0-9]+) ]]; then
          ${gh} run view --repo "$repo" --job "''${BASH_REMATCH[1]}" --log-failed
        else
          echo "Failed check outside GitHub Actions: $link"
        fi
      done <<<"$links" | less -R
    '';
  };

  # Opens the PR's repository in Neovim. Inside tmux, Neovim opens in a
  # new window named after the repository, like `prefix t`, so the
  # dashboard keeps its pane.
  ghDashEdit = pkgs.writeShellApplication {
    name = "gh-dash-edit";
    text = ''
      repo_path=$1
      repo=$2

      if [ -n "''${TMUX:-}" ]; then
        tmux new-window -c "$repo_path" -n "''${repo#*/}" nvim
      else
        cd "$repo_path"
        exec nvim
      fi
    '';
  };
in
{
  programs.gh-dash = {
    enable = true;
    settings = {
      pager.diff = lib.getExe pkgs.delta;
      defaults.refetchIntervalMinutes = cfg.refetchIntervalMinutes;

      # `C` checks a PR out in the local clone, which lives under
      # reposDir by repository name.
      repoPaths = lib.genAttrs (map (owner: "${owner}/*") cfg.repoOwners) (
        _: "${config.dotfiles.reposDir}/*"
      );

      # A custom PR key replaces a built-in key of the PRs view and of the
      # notifications view. So these keys avoid the built-in keys of both.
      # They also leave Ctrl alone, which tmux and Neovim use to move
      # between panes.
      keybindings.prs = [
        {
          key = "Q";
          name = "queue merge";
          # gh asks for the merge method, as it does for the built-in `m`.
          command = "${gh} pr merge {{.PrNumber}} --repo {{.RepoName}} --auto";
        }
        {
          key = "U";
          name = "undo ready";
          command = "${gh} pr ready {{.PrNumber}} --repo {{.RepoName}} --undo";
        }
        {
          key = "F";
          name = "failed logs";
          command = "${lib.getExe ghDashFailedLogs} {{.RepoName}} {{.PrNumber}}";
        }
        {
          key = "E";
          name = "edit repo";
          command = "${lib.getExe ghDashEdit} '{{.RepoPath}}' {{.RepoName}}";
        }
      ];
    }
    // lib.optionalAttrs (cfg.prSections != [ ]) {
      inherit (cfg) prSections;
    };
  };
}
