{
  config,
  lib,
  pkgs,
  ...
}:

let
  # The terrarium VM reads each checkout through a virtiofs mount. On
  # that mount, open() of .git/index fails with ENOENT while another
  # process renames a new index over it, and git reads a missing index
  # as an empty one. A commit in the guest has recorded an empty tree
  # that way. The patch retries the open while lstat() still finds the
  # file. It changes only this package, so nothing else in the closure
  # rebuilds. The install check runs the whole git test suite, so the
  # override skips it. home/tools.nix puts this git ahead of the git of
  # each Devbox project.
  gitRetryIndexOpen = (pkgs.git.override { doInstallCheck = false; }).overrideAttrs (old: {
    patches = (old.patches or [ ]) ++ [ ../pkgs/git-retry-index-open.patch ];
  });
in
{
  programs.git = {
    enable = true;
    package = lib.mkIf (config.dotfiles.hostname == "terrarium") gitRetryIndexOpen;

    settings = {
      user = {
        name = config.dotfiles.git.userName;
        email = config.dotfiles.git.userEmail;
      };
      merge.conflictstyle = "diff3";
      diff.colorMoved = "default";
      rerere.enabled = true;
      column.ui = "auto";
      branch.sort = "-committerdate";
      push.autoSetupRemote = true;
      rebase.autoStash = true;
      fetch.prune = true;
      # workmux reads origin/HEAD to find the branch that new worktrees
      # start from (base_branch = "auto" in home/claude.nix). By default,
      # fetch never updates an existing origin/HEAD, so the ref still names
      # the old branch after the remote changes its default branch.
      fetch.followRemoteHEAD = "always";
      init.defaultBranch = "main";
      # The Lima VM and macOS share each checkout through a virtiofs
      # mount, and each side records its own uid, device, and inode in
      # the index. With the default setting, git on one side treats every
      # entry that the other side wrote as changed. It hashes each file
      # again and rewrites the whole index. A reader on virtiofs can get
      # ENOENT for .git/index during that rewrite, and git reads a
      # missing index as an empty one. The minimal setting compares only
      # the size and the whole-second mtime, which both sides agree on.
      core.checkStat = "minimal";
    };

    ignores = [
      "**/.claude/settings.local.json"
      "**/.claude/scheduled_tasks.lock"
      "**/.claude/worktrees/"
      "**/.workmux/"
      "**/.worktrees/"
      "**/.chief/"
      "**/.playwright-cli/"
      "**/.venv/"
      "**/.venv-*/"
    ];
  };

  programs.delta = {
    enable = true;
    enableGitIntegration = true;
    options = {
      navigate = true;
      light = false;
      line-numbers = true;
      line-numbers-left-style = "line";
      line-numbers-right-style = "line";
      # Commit hashes and `#123` references link to GitHub.
      hyperlinks = true;
      # With the default format, every file name and line number of a diff
      # is a file:// link. less underlines each of these links, and they
      # open the file without the line. The empty format leaves them out.
      hyperlinks-file-link-format = "";
    };
  };
}
