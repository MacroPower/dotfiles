{
  pkgs,
  lib,
  config,
  ...
}:

let
  inherit (config.lib.stylix) colors;
  inherit (pkgs.stdenv.hostPlatform) isDarwin;

  inherit (import ../lib/nerdfonts.nix) icons;
  inherit (icons) pl plr;

  # Semantic color aliases (One Dark via Stylix base16)
  tmux = {
    bg = "282C34"; # onedark background, matches airline_c guibg
    fg = colors.base05;
    accent = colors.base0B; # green (airline section A)
    accentAlt = colors.base09; # prefix active
    active = colors.base0D; # blue (secondary)
    dim = colors.base04;
    dark = colors.base00;
    muted = colors.base03;
    surface = colors.base02;
    highlight = colors.base0A;
    alert = colors.base08; # red (window bell)
  };

  # Hex color at step `step` of `steps` in a fade between two hex colors.
  blend =
    from: to: step: steps:
    lib.concatMapStrings
      (
        offset:
        let
          channel = hex: lib.fromHexString (builtins.substring offset 2 hex);
          value = channel from + (channel to - channel from) * step / steps;
        in
        lib.fixedWidthString 2 "0" (lib.toLower (lib.toHexString value))
      )
      [
        0
        2
        4
      ];

  # Hooks that turn the border of a pane red on a bell, then fade it back
  # to its usual color. tmux runs each step from its own timer, so the
  # fade spawns no process. Each bell raises @bell-id, and a step changes
  # the color only when @bell-id still names its bell. So a bell during a
  # fade restarts the fade.
  bellFadeHooks =
    let
      steps = 10;
      seconds = 0.5;
      setColors =
        flags: step:
        "set ${flags} @bell ${blend tmux.alert tmux.muted step steps} ; "
        + "set ${flags} @bell-active ${blend tmux.alert tmux.accent step steps}";
      mkStep =
        step:
        let
          pane = "-t #{pane_id}";
          delay = toString (seconds * step / steps);
          command =
            if step == steps then
              "set -pu ${pane} @bell ; set -pu ${pane} @bell-active"
            else
              setColors "-p ${pane}" step;
        in
        ''set-hook -g pane-bell[${toString step}] 'run-shell -b -C -d ${delay} "if -F ${pane} \"##{==:##{@bell-id},#{@bell-id}}\" \"${command}\""' '';
    in
    lib.concatStringsSep "\n" (
      [
        ''set-hook -g pane-bell[0] 'set -pF @bell-id "#{e|+:#{@bell-id},1}" ; ${setColors "-p" 0}' ''
      ]
      ++ map mkStep (lib.range 1 steps)
    );

  tmuxSeshPicker = pkgs.writeShellApplication {
    name = "tmux-sesh-picker";
    runtimeInputs = with pkgs; [
      sesh
      fzf
    ];
    text = ''
      selected=$(sesh list | fzf \
        --reverse --no-sort \
        --border-label ' sesh ' \
        --prompt '> ' \
        --header 'sessions' \
        --preview 'sesh preview --watch {}' \
        --preview-window 'right:50%:wrap')
      [ -n "$selected" ] && sesh connect "$selected"
    '';
  };

  tmuxFilePicker = pkgs.writeShellApplication {
    name = "tmux-file-picker";
    excludeShellChecks = [ "SC2086" ];
    runtimeInputs = with pkgs; [
      fzf
      fd
      bat
      tree
      zoxide
      coreutils-full
      git
    ];
    text = builtins.readFile ../scripts/tmux-file-picker.sh;
  };

  tmuxObsidianTask = pkgs.writeShellApplication {
    name = "tmux-obsidian-task";
    runtimeInputs = with pkgs; [
      fd
      gum
    ];
    text = ''
      vaults_dir="${config.dotfiles.obsidian.vaultsDir}"
      if [ ! -d "$vaults_dir" ]; then
        echo "No vaults found in $vaults_dir"
        sleep 1
        exit 1
      fi

      vault=$(fd --type d --max-depth 1 --base-directory "$vaults_dir" | gum choose --header "Select vault")
      [ -z "$vault" ] && exit 0

      task=$(gum input --placeholder "Task..." --header "Add task to daily note ($vault)")
      [ -z "$task" ] && exit 0

      # Append to the daily note itself, so that the popup also works while
      # Obsidian is closed. The path follows the format of daily-notes.json
      # in home/obsidian.nix.
      note="$vaults_dir/$vault/$(date +%Y/%m/%d).md"
      mkdir -p "$(dirname "$note")"
      if [ -s "$note" ]; then echo >>"$note"; fi
      printf '%s' "- [ ] $task" >>"$note"
      echo "Added to $vault: $task"
      sleep 0.5
    '';
  };

  # tmux reruns a finished #() command on every status redraw that lands in
  # a new second, and window activity or a workmux status change triggers
  # a redraw. tmux never reruns a #() command that is still running, and
  # it shows the latest line the command printed. So this script runs for
  # the life of the client and prints a line only when a segment changes.
  #
  # tmux sends SIGTERM when it frees the job, on client detach or
  # `refresh-client -S`. The script also exits when the server has
  # exited.
  tmuxStatusContext = pkgs.writeShellApplication {
    name = "tmux-status-context";
    runtimeInputs = [
      pkgs.coreutils
      pkgs.yq-go
    ];
    text = ''
      # Prints the kubeconfig path on the first line and the segments on
      # the second. The caller runs it in a subshell, so session variables
      # from one pass do not leak into the next.
      render() {
        local line
        # tmux gives #() commands the global environment only, so apply the
        # session's forwarded variables. Skip "unset" lines to keep the
        # global value of anything the session removed.
        while IFS= read -r line; do
          case $line in
            unset\ * | "") ;;
            *) eval "$line" ;;
          esac
        done <<<"$1"

        local out=""

        # Kubernetes context. The mcp-kubectx wrapper splits $KUBECONFIG
        # into a merged colon-list whose first entry, $CLAUDE_KUBECTX_LOCAL,
        # holds the authoritative current-context for both local and
        # external selections. Prefer it; fall back to the first $KUBECONFIG
        # entry, then the default kubeconfig.
        local cfg="''${CLAUDE_KUBECTX_LOCAL:-}"
        if [ -z "$cfg" ]; then
          cfg="''${KUBECONFIG:-}"
          cfg="''${cfg%%:*}"
        fi
        cfg="''${cfg:-$HOME/.kube/config}"
        if [ -f "$cfg" ]; then
          local ctx="" ns=""
          # shellcheck disable=SC2016 # $c is a yq variable
          IFS=$'\t' read -r ctx ns <<<"$(yq '(.current-context // "") as $c | [$c, ([.contexts[] | select(.name == $c) | .context.namespace][0] // "")] | @tsv' "$cfg" 2>/dev/null || true)"
          if [ -n "$ctx" ]; then
            local k8s="${icons.kubernetes} $ctx"
            [ -n "$ns" ] && k8s="$k8s($ns)"
            out="$out#[fg=#${colors.base0D}] $k8s "
          fi
        fi

        # Docker context (skip if empty or "default")
        local dctx="''${DOCKER_CONTEXT:-}"
        if [ -n "$dctx" ] && [ "$dctx" != "default" ]; then
          out="$out#[fg=#${colors.base0D}] ${icons.docker} $dctx "
        fi

        # AWS
        if [ -n "''${AWS_PROFILE:-}" ]; then
          local aws_seg="${icons.aws} ''${AWS_PROFILE}"
          [ -n "''${AWS_DEFAULT_REGION:-}" ] && aws_seg="$aws_seg@''${AWS_DEFAULT_REGION}"
          out="$out#[fg=#${colors.base09}] $aws_seg "
        fi

        # Azure
        if [ -n "''${AZURE_SUBSCRIPTION:-}" ]; then
          out="$out#[fg=#${colors.base0D}] ${icons.azure} ''${AZURE_SUBSCRIPTION} "
        fi

        # GCloud
        local gcloud_account="''${CLOUDSDK_CORE_ACCOUNT:-}"
        local gcloud_project="''${CLOUDSDK_CORE_PROJECT:-}"
        if [ -n "$gcloud_account" ] || [ -n "$gcloud_project" ]; then
          local gc="${icons.gcloud} "
          [ -n "$gcloud_account" ] && gc="$gc$gcloud_account"
          [ -n "$gcloud_project" ] && gc="$gc($gcloud_project)"
          out="$out#[fg=#${colors.base0D}] $gc "
        fi

        printf '%s\n%s\n' "$cfg" "$out"
      }

      stamp="''${TMPDIR:-/tmp}/tmux-status-context.$$"
      trap 'rm -f "$stamp"' EXIT
      trap 'exit 0' TERM HUP INT

      # `read -t` on a FIFO that this script holds open for reading and
      # writing never gets data or EOF, so each pass waits without
      # spawning sleep.
      mkfifo "$stamp.fifo"
      exec 3<>"$stamp.fifo"
      rm -f "$stamp.fifo"

      prev_env=$'\x01'
      prev_out=$'\x01'
      cfg=""
      out=""
      while :; do
        env=$(tmux show-environment -s 2>/dev/null) || exit 0
        if [ "$env" != "$prev_env" ] || [ "$cfg" -nt "$stamp" ]; then
          prev_env=$env
          # Touch the stamp before render reads the kubeconfig, so a write
          # during render still counts as newer on the next pass.
          : >"$stamp"
          # $() drops the newline after empty segments, so the second read
          # hits EOF.
          { IFS= read -r cfg || true; IFS= read -r out || true; } <<<"$(render "$env")"
          if [ "$out" != "$prev_out" ]; then
            prev_out=$out
            printf '%s\n' "$out"
          fi
        fi
        read -rt 5 -u 3 _ || true
      done
    '';
  };

  tmuxHints = pkgs.writeShellApplication {
    name = "tmux-hints";
    runtimeInputs = [
      pkgs.coreutils
      pkgs.ncurses
      pkgs.tmux
    ];
    text = ''
      # Stylix colors (injected at build time)
      color_accent="${colors.base0B}"
      color_active="${colors.base0E}"
      color_dim="${colors.base04}"
      color_key="${colors.base0D}"
    ''
    + builtins.readFile ../scripts/tmux-hints.sh;
  };

  tmuxNvimPopup = pkgs.writeShellApplication {
    name = "tmux-nvim-popup";
    runtimeInputs = [
      pkgs.tmux
      pkgs.coreutils
      tmuxPopupRun
    ];
    text = builtins.readFile ../scripts/tmux-nvim-popup.sh;
  };

  tmuxHintsToggle = pkgs.writeShellApplication {
    name = "tmux-hints-toggle";
    runtimeInputs = [
      pkgs.coreutils
      pkgs.tmux
    ];
    text = builtins.readFile ../scripts/tmux-hints-toggle.sh;
  };

  # Suppress workmux's global sidebar hooks for the duration of a popup so
  # they don't fire against the popup's transient session/window and trigger
  # shutdown_all_sidebars() when the popup closes.
  #
  # Sourced by both tmux-floax-run and tmux-popup-run. Defines:
  #   _suppress_workmux_hooks  -- snapshot + unset
  #   _restore_workmux_hooks   -- replay from snapshot (idempotent)
  #
  # Concurrency: nested invocations are safe. Inner wrappers see the hooks
  # already unset (snapshot lacks _sidebar-sync), capture nothing, restore
  # nothing. The outermost wrapper holds the real snapshot and restores on
  # exit (last-to-finish wins).
  #
  # Each direction joins its set-hook commands with `;` into one tmux
  # call, so a popup costs three tmux processes in total.
  workmuxHooksLib = pkgs.writeText "workmux-hooks.sh" ''
    _WORKMUX_HOOKS=(
      'after-new-session[99]'
      'after-new-window[99]'
      'window-resized[99]'
      'after-select-window[98]'
      'client-session-changed[98]'
      'after-kill-pane[98]'
    )
    # Alternating hook names and commands from the snapshot.
    _saved_hooks=()

    _suppress_workmux_hooks() {
      local _all_hooks _h _line _args=()
      _all_hooks=$(tmux show-hooks -g 2>/dev/null) || return 0
      [[ $_all_hooks == *_sidebar-sync* ]] || return 0
      for _h in "''${_WORKMUX_HOOKS[@]}"; do
        # show-hooks -g lines look like: hook-name[index] command...
        while IFS= read -r _line; do
          if [[ $_line == "$_h "* ]]; then
            _saved_hooks+=("$_h" "''${_line#"$_h "}")
          fi
        done <<<"$_all_hooks"
        [ "''${#_args[@]}" -gt 0 ] && _args+=(";")
        _args+=(set-hook -gu "$_h")
      done
      tmux "''${_args[@]}" 2>/dev/null || true
    }

    _restore_workmux_hooks() {
      local _i _args=()
      for ((_i = 0; _i < ''${#_saved_hooks[@]}; _i += 2)); do
        [ "''${#_args[@]}" -gt 0 ] && _args+=(";")
        _args+=(set-hook -g "''${_saved_hooks[_i]}" "''${_saved_hooks[_i + 1]}")
      done
      _saved_hooks=()
      [ "''${#_args[@]}" -gt 0 ] || return 0
      tmux "''${_args[@]}" 2>/dev/null || true
    }
  '';

  # Generic synchronous popup wrapper. Always passes -E itself, so the popup
  # closes when its command exits. A caller that passes a second -E keeps
  # the popup open when the command fails. Forward -T, -w, -h, -d, and the
  # trailing command verbatim.
  tmuxPopupRun = pkgs.writeShellApplication {
    name = "tmux-popup-run";
    excludeShellChecks = [ "SC1091" ];
    runtimeInputs = [ pkgs.tmux ];
    text = ''
      # shellcheck source=/dev/null
      source "${workmuxHooksLib}"

      _suppress_workmux_hooks
      trap _restore_workmux_hooks EXIT HUP INT TERM

      tmux display-popup -E "$@"
    '';
  };

  # Dedicated picker wrappers so the tmux key bindings can invoke them with
  # no inner quoting -- avoids breaking the single-quoted string that
  # tmux-which-key wraps each menu command in.
  tmuxSeshPopup = pkgs.writeShellApplication {
    name = "tmux-sesh-popup";
    runtimeInputs = [ tmuxPopupRun ];
    text = ''tmux-popup-run -T " sesh " -w 70% -h 70% tmux-sesh-picker'';
  };

  tmuxFilePopup = pkgs.writeShellApplication {
    name = "tmux-file-popup";
    runtimeInputs = [
      pkgs.tmux
      tmuxPopupRun
    ];
    text = ''
      cwd=$(tmux display-message -p '#{pane_current_path}')
      tmux-popup-run -T " files " -w 80% -h 80% -d "$cwd" tmux-file-picker --git-root
    '';
  };

  # The title and the size of every popup that shows the aven TUI.
  avenPopupArgs = [
    "-T"
    " aven "
    "-w"
    "80%"
    "-h"
    "80%"
  ];

  # aven infers its project from the working directory, so these open in the
  # active pane's directory instead of a persistent floax session.
  tmuxAvenPopup = pkgs.writeShellApplication {
    name = "tmux-aven-popup";
    runtimeInputs = [
      pkgs.tmux
      tmuxPopupRun
    ];
    text = ''
      cwd=$(tmux display-message -p '#{pane_current_path}')
      tmux-popup-run ${lib.escapeShellArgs avenPopupArgs} -d "$cwd" aven tui -p
    '';
  };

  tmuxAvenAddPopup = pkgs.writeShellApplication {
    name = "tmux-aven-add-popup";
    runtimeInputs = [
      pkgs.tmux
      tmuxPopupRun
    ];
    text = ''
      cwd=$(tmux display-message -p '#{pane_current_path}')
      tmux-popup-run -T " add task " -w 120 -h 30 -d "$cwd" aven tui --add-task-only
    '';
  };

  # Opens `aven://<ref>` links, which Claude writes for each task ref.
  #
  # Outside tmux, the app starts a second instance of Ghostty. That
  # instance reads the same config, so it also takes the global keys, such
  # as the key of the quick terminal. The unbind of each global key leaves
  # the key to the instance that the user already runs.
  avenLink = pkgs.callPackage ../pkgs/aven-link.nix {
    inherit tmuxPopupRun;
    tmux = config.programs.tmux.package;
    fish = config.programs.fish.package;
    popupArgs = avenPopupArgs;
    ghosttyArgs = map (
      bind: "--keybind=${lib.head (lib.splitString "=" (lib.removePrefix "global:" bind))}=unbind"
    ) (lib.filter (lib.hasPrefix "global:") (config.programs.ghostty.settings.keybind or [ ]));
  };

  # The tmux format that is true when the mouse is on an aven link.
  onAvenLink = "#{m/r:^aven://[A-Z0-9]+-[A-Z0-9]+$,#{mouse_hyperlink}}";

  tmux-floax = pkgs.tmuxPlugins.mkTmuxPlugin {
    pluginName = "tmux-floax";
    rtpFilePath = "floax.tmux";
    version = "0-unstable-2026-02-24";
    src = pkgs.fetchFromGitHub {
      owner = "omerxx";
      repo = "tmux-floax";
      rev = "133f526793d90d2caa323c47687dd5544a2c704b";
      hash = "sha256-9Hb9dn2qHF6KcIhtogvycX3Z0MoQrLPLCzZXtjGlPHw=";
    };
  };

  floaxScripts = "${tmux-floax}/share/tmux-plugins/tmux-floax/scripts";

  # Saves the tmux environment with tmux-resurrect every 10 minutes.
  # tmux-continuum saves through a #() command in status-right, and tmux
  # reruns a finished #() command on a status redraw, so this loop sleeps
  # between saves instead. The config starts the loop with `run-shell -b`,
  # so every config reload starts another copy. Each copy records its PID
  # in @resurrect-autosave-pid, and a copy exits when the option names a
  # different PID or the server has exited, so one loop saves per server.
  tmuxResurrectAutosave = pkgs.writeShellApplication {
    name = "tmux-resurrect-autosave";
    runtimeInputs = [
      pkgs.coreutils
      pkgs.tmux
    ];
    text = ''
      tmux set-option -g @resurrect-autosave-pid "$$"

      while sleep 600; do
        owner=$(tmux show-option -gqv @resurrect-autosave-pid 2>/dev/null) || exit 0
        [ "$owner" = "$$" ] || exit 0
        ${pkgs.tmuxPlugins.resurrect}/share/tmux-plugins/resurrect/scripts/save.sh quiet >/dev/null 2>&1 || true
      done
    '';
  };

  tmuxFloaxRun = pkgs.writeShellApplication {
    name = "tmux-floax-run";
    excludeShellChecks = [ "SC1091" ];
    runtimeInputs = [ pkgs.tmux ];
    text = ''
      # Source floax utils for set_bindings, unset_bindings, and env vars
      # shellcheck source=/dev/null
      source "${floaxScripts}/utils.sh"

      # Suppress all workmux sidebar hooks for the lifetime of this popup.
      # Without this, hooks fire on new-session/new-window and attach a sidebar
      # to the floax session. When the popup command exits, the orphaned sidebar
      # detects it's the last pane and triggers shutdown_all_sidebars().
      # shellcheck source=/dev/null
      source "${workmuxHooksLib}"
      _suppress_workmux_hooks
      trap _restore_workmux_hooks EXIT HUP INT TERM

      WIDTH="$FLOAX_WIDTH"
      HEIGHT="$FLOAX_HEIGHT"

      while [[ "''${1-}" == --* ]]; do
        case "$1" in
          --width) WIDTH="$2"; shift 2 ;;
          --height) HEIGHT="$2"; shift 2 ;;
          *) break ;;
        esac
      done

      NAME="''${1:?usage: tmux-floax-run [--width W] [--height H] <name> [command...]}"
      shift
      COMMAND="''${*:-}"

      # Toggle off if already in this session
      if [ "$(tmux display-message -p '#{session_name}')" = "$NAME" ]; then
        unset_bindings
        tmux detach-client
        exit 0
      fi

      # Store context for floax scripts (embed, menu, etc.)
      tmux setenv -g FLOAX_SESSION_NAME "$NAME"
      tmux setenv -g ORIGIN_SESSION "$(tmux display -p '#{session_name}')"
      tmux setenv -g FLOAX_TITLE " $NAME "

      set_bindings

      CURRENT_PATH="$(tmux display-message -p '#{pane_current_path}')"

      if ! tmux has-session -t "$NAME" 2>/dev/null; then
        if [ -n "$COMMAND" ]; then
          tmux new-session -d -s "$NAME" -c "$CURRENT_PATH" -e FLOAX=1 "$COMMAND"
        else
          tmux new-session -d -s "$NAME" -c "$CURRENT_PATH" -e FLOAX=1
        fi
        tmux set-option -t "$NAME" status off
      elif [ -z "$COMMAND" ] && [ "''${FLOAX_CHANGE_PATH:-}" = "true" ]; then
        # Auto-cd for persistent sessions (scratch)
        session_path="$(tmux display -t "$NAME" -p '#{pane_current_path}' 2>/dev/null || echo "")"
        if [ -n "$session_path" ] && [ "$session_path" != "$CURRENT_PATH" ]; then
          tmux send-keys -R -t "$NAME" " cd \"$CURRENT_PATH\"" C-m
        fi
      fi

      # Show floating popup (blocks until dismissed)
      tmux popup \
        -S "fg=$FLOAX_BORDER_COLOR" \
        -s "fg=$FLOAX_TEXT_COLOR" \
        -T " $NAME " \
        -w "$WIDTH" -h "$HEIGHT" \
        -b rounded -E \
        "tmux attach-session -t '$NAME'" || true

      # Cleanup: destroy leftover command sessions (e.g. after embed moves the
      # window out, leaving only the placeholder). Persistent sessions (no
      # COMMAND) are kept alive across toggles.
      if [ -n "$COMMAND" ] && tmux has-session -t "$NAME" 2>/dev/null; then
        tmux kill-session -t "$NAME"
      fi

      # Restore workmux hooks (also runs via EXIT trap for abnormal exits)
      _restore_workmux_hooks

      # Remove root-table bindings and reset session name for menu
      unset_bindings
      tmux setenv -g FLOAX_SESSION_NAME scratch
    '';
  };

  # Shared tmux binding definitions -- single source of truth for both
  # direct keybindings and which-key menu items.
  #
  # Fields:
  #   group     - hint category (general, windows, panes, etc.)
  #   name      - display name (present = appears in which-key)
  #   key       - key shared by direct bind and which-key
  #   cmd       - tmux command string
  #   repeat    - (optional) -r flag for direct binding
  #   transient - (optional) transient which-key menu item
  #   table     - (optional) "root" for -n, or key table name for -T
  b = {
    # General
    commandPrompt = {
      group = "general";
      name = "Command prompt";
      key = ":";
      cmd = "command-prompt";
    };
    lastWindow = {
      group = "general";
      name = "Last window";
      key = "tab";
      cmd = ''run-shell "workmux last-agent"'';
    };
    reloadConfig = {
      group = "general";
      name = "Reload config";
      key = "r";
      # refresh-client -S restarts tmux-status-context, which otherwise
      # keeps running the script it started with.
      cmd = ''source-file ~/.config/tmux/tmux.conf \; refresh-client -S \; display-message "Config reloaded"'';
    };
    clearScreen = {
      group = "general";
      name = "Clear scrollback";
      key = "c";
      cmd = "clear-history";
    };
    hintsToggle = {
      group = "general";
      name = "Hints sidebar";
      key = "?";
      cmd = ''run-shell "tmux-hints-toggle"'';
    };
    listKeys = {
      group = "general";
      name = "+Keys";
      key = "I";
      cmd = "list-keys -N";
    };

    # Windows
    newWindow = {
      group = "windows";
      name = "New window";
      key = "t";
      cmd = ''new-window -c "#{pane_current_path}"'';
    };
    splitH = {
      group = "windows";
      name = "Split horizontal";
      key = "s";
      cmd = ''split-window -h -c "#{pane_current_path}"'';
    };
    splitV = {
      group = "windows";
      name = "Split vertical";
      key = "v";
      cmd = ''split-window -v -c "#{pane_current_path}"'';
    };
    swapWindowPrev = {
      group = "windows";
      name = "Swap prev";
      key = "[";
      cmd = "swap-window -t -1 \\; select-window -t -1";
      repeat = true;
    };
    swapWindowNext = {
      group = "windows";
      name = "Swap next";
      key = "]";
      cmd = "swap-window -t +1 \\; select-window -t +1";
      repeat = true;
    };
    renameWindow = {
      group = "windows";
      name = "Rename";
      key = "R";
      cmd = ''command-prompt -I "#W" "rename-window -- \"%%%\""'';
    };
    killWindow = {
      group = "windows";
      name = "Kill";
      key = "X";
      cmd = ''confirm -p "Kill window #W? (y/n)" kill-window'';
    };
    nextWindow = {
      group = "windows";
      name = "Next";
      key = "n";
      cmd = "next-window";
      repeat = true;
    };
    prevWindow = {
      group = "windows";
      name = "Previous";
      key = "b";
      cmd = "previous-window";
      repeat = true;
    };

    # Panes (navigation via smart-splits.nvim: C-hjkl, resize: C-S-hjkl, see extraConfig)
    resizeLeft = {
      group = "panes";
      name = "Left";
      key = "H";
      cmd = "resize-pane -L 5";
      repeat = true;
      transient = true;
    };
    resizeDown = {
      group = "panes";
      name = "Down";
      key = "J";
      cmd = "resize-pane -D 5";
      repeat = true;
      transient = true;
    };
    resizeUp = {
      group = "panes";
      name = "Up";
      key = "K";
      cmd = "resize-pane -U 5";
      repeat = true;
      transient = true;
    };
    resizeRight = {
      group = "panes";
      name = "Right";
      key = "L";
      cmd = "resize-pane -R 5";
      repeat = true;
      transient = true;
    };
    swapPanePrev = {
      group = "panes";
      name = "Swap prev";
      key = "[";
      cmd = "swap-pane -U";
      repeat = true;
    };
    swapPaneNext = {
      group = "panes";
      name = "Swap next";
      key = "]";
      cmd = "swap-pane -D";
      repeat = true;
    };
    zoomPane = {
      group = "panes";
      name = "Zoom";
      key = "z";
      cmd = "resize-pane -Z";
    };
    breakPane = {
      group = "panes";
      name = "Break pane";
      key = "B";
      cmd = "break-pane";
    };
    grabPane = {
      group = "panes";
      name = "Grab/join pane";
      key = "g";
      cmd = ''choose-window "join-pane -h -s \"%%%\""'';
    };
    movePane = {
      group = "panes";
      name = "Send to window";
      key = "m";
      cmd = ''command-prompt -p "send pane to:" "join-pane -h -t \"%%%\""'';
    };
    killPane = {
      group = "panes";
      name = "Kill pane";
      key = "C";
      cmd = ''confirm -p "Kill pane? (y/n)" kill-pane'';
    };
    onlyPane = {
      group = "panes";
      name = "Only (kill others)";
      key = "O";
      cmd = ''confirm -p "Kill all other panes? (y/n)" "kill-pane -a"'';
    };
    displayPanes = {
      group = "panes";
      name = "Display numbers";
      key = "i";
      cmd = "display-panes";
    };
    rotatePanes = {
      group = "panes";
      name = "Rotate";
      key = "a";
      cmd = "rotate-window";
      transient = true;
    };
    markPane = {
      group = "panes";
      name = "Mark";
      key = "u";
      cmd = ''select-pane -m \; display-message "Pane marked"'';
    };
    respawnPane = {
      group = "panes";
      name = "Respawn";
      key = "Z";
      cmd = ''confirm -p "Respawn pane? (y/n)" "respawn-pane -k"'';
    };

    # Sessions
    seshPicker = {
      group = "sessions";
      name = "Switcher (sesh)";
      key = "j";
      cmd = ''run-shell "tmux-sesh-popup"'';
    };
    sessionTree = {
      group = "sessions";
      name = "Session tree";
      key = "w";
      cmd = "choose-tree -Zs";
    };
    sessionRename = {
      group = "sessions";
      name = "Rename";
      key = "$";
      cmd = ''command-prompt -I "#S" "rename-session -- \"%%%\""'';
    };
    newSession = {
      group = "sessions";
      name = "New";
      key = "N";
      cmd = "new-session -c ~";
    };
    detach = {
      group = "sessions";
      name = "Detach";
      key = "Q";
      cmd = "detach";
    };
    killSession = {
      group = "sessions";
      name = "Kill session";
      key = "&";
      cmd = ''confirm -p "Kill session #S? (y/n)" kill-session'';
    };
    killServer = {
      group = "sessions";
      name = "Kill server";
      key = "*";
      cmd = ''confirm -p "Kill server (all sessions)? (y/n)" kill-server'';
    };

    # Floax-based popups (persistent sessions, embeddable via C-M-e)
    scratchPopup = {
      group = "popups";
      name = "Scratch terminal";
      key = "`";
      cmd = ''run-shell "tmux-floax-run scratch"'';
    };
    scratchMenu = {
      group = "popups";
      name = "Floax menu";
      key = "~";
      cmd = ''run-shell "${floaxScripts}/menu.sh"'';
    };
    gituniaPopup = {
      group = "popups";
      name = "gitunia";
      key = "G";
      cmd = ''run-shell "tmux-floax-run --width 90% --height 90% gitunia gitunia"'';
    };
    lazydockerPopup = {
      group = "popups";
      name = "lazydocker";
      key = "D";
      cmd = ''run-shell "tmux-floax-run --width 90% --height 90% lazydocker lazydocker"'';
    };
    obsidianTask = {
      group = "popups";
      name = "Add task (obsidian)";
      key = "o";
      cmd = ''run-shell "tmux-floax-run --width 60% --height 30% obsidian tmux-obsidian-task"'';
    };

    avenPopup = {
      group = "popups";
      name = "Tasks (aven)";
      key = "A";
      cmd = ''run-shell "tmux-aven-popup"'';
    };
    avenAddTask = {
      group = "popups";
      name = "Add task (aven)";
      key = "+";
      cmd = ''run-shell "tmux-aven-add-popup"'';
    };

    # Pickers remain display-popup (need parent pane context)
    filePicker = {
      group = "popups";
      name = "File picker";
      key = "F";
      cmd = ''run-shell "tmux-file-popup"'';
    };

    # Workmux
    workmuxDash = {
      group = "workmux";
      name = "Dashboard";
      key = "S";
      cmd = ''run-shell "tmux-floax-run --width 100 --height 30 wm-dash workmux dashboard"'';
    };
    workmuxSidebar = {
      group = "workmux";
      name = "Sidebar";
      key = "T";
      cmd = ''run-shell "workmux sidebar --session"'';
    };
    workmuxLast = {
      group = "workmux";
      name = "Last done";
      key = "W";
      cmd = ''run-shell "workmux last-done"'';
    };

    # Toggles
    toggleSync = {
      group = "toggles";
      name = "Sync panes";
      key = "y";
      cmd = ''set-window-option synchronize-panes \; display-message "sync #{?synchronize-panes,ON,OFF}"'';
    };
  };

  # Which-key menu hierarchy -- references b.* entries above
  whichKeyMenus = [
    b.commandPrompt
    b.lastWindow
    b.reloadConfig
    { separator = true; }
    {
      name = "+Windows";
      key = "w";
      menu = [
        b.newWindow
        b.splitH
        b.splitV
        { separator = true; }
        b.sessionTree
        b.swapWindowPrev
        b.swapWindowNext
        b.nextWindow
        b.prevWindow
        { separator = true; }
        b.renameWindow
        b.killWindow
      ];
    }
    {
      name = "+Panes";
      key = "p";
      menu = [
        {
          name = "+Resize";
          key = "r";
          menu = [
            b.resizeLeft
            b.resizeDown
            b.resizeUp
            b.resizeRight
          ];
        }
        b.swapPanePrev
        b.swapPaneNext
        b.displayPanes
        b.rotatePanes
        b.zoomPane
        { separator = true; }
        b.breakPane
        b.grabPane
        b.movePane
        b.markPane
        b.respawnPane
        b.killPane
        b.onlyPane
      ];
    }
    {
      name = "+Sessions";
      key = "s";
      menu = [
        b.seshPicker
        b.sessionTree
        b.sessionRename
        b.newSession
        b.detach
        { separator = true; }
        b.killSession
        b.killServer
      ];
    }
    {
      name = "+Popups";
      key = "o";
      menu = [
        b.scratchPopup
        b.scratchMenu
        b.gituniaPopup
        b.lazydockerPopup
        b.filePicker
        b.avenPopup
        b.avenAddTask
        b.obsidianTask
      ];
    }
    {
      name = "+Workmux";
      key = "M";
      menu = [
        b.workmuxDash
        b.workmuxSidebar
        b.workmuxLast
      ];
    }
    {
      name = "+Toggles";
      key = "t";
      menu = [
        b.toggleSync
        b.hintsToggle
      ];
    }
    { separator = true; }
    b.clearScreen
    b.hintsToggle
    b.listKeys
  ];

  # Generate a tmux `bind` line from a binding record
  mkBindLine =
    entry:
    let
      tableFlag =
        if entry ? table && entry.table == "root" then
          "-n "
        else if entry ? table then
          "-T ${entry.table} "
        else
          "";
      repeatFlag = if entry.repeat or false then "-r " else "";
    in
    "bind ${repeatFlag}${tableFlag}'${entry.key}' ${entry.cmd}";

  # Generate all direct bind lines from the binding attrset
  bindLines = lib.concatMapStringsSep "\n" mkBindLine (lib.attrValues b);

  # Hint generation -- builds a flat cheat sheet from binding data
  hintGroups = [
    {
      id = "general";
      label = "GENERAL";
    }
    {
      id = "windows";
      label = "WINDOWS";
    }
    {
      id = "panes";
      label = "PANES";
    }
    {
      id = "sessions";
      label = "SESSIONS";
    }
    {
      id = "popups";
      label = "POPUPS";
    }
    {
      id = "workmux";
      label = "WORKMUX";
    }
    {
      id = "toggles";
      label = "TOGGLES";
    }
  ];

  entriesForGroup = gid: lib.filter (e: (e.group or "") == gid) (lib.attrValues b);

  padRight =
    width: str:
    str + builtins.substring 0 (lib.max 0 (width - builtins.stringLength str)) "                    ";

  # Display symbols for special key names in hints
  keySymbols = {
    tab = "⇥";
  };

  displayKey = k: keySymbols.${k} or k;

  # Display width of a key (1 for symbol replacements, byte length for ASCII)
  keyDisplayWidth =
    k:
    let
      dk = displayKey k;
    in
    if keySymbols ? ${k} then 1 else builtins.stringLength dk;

  fmtHintEntry =
    e:
    let
      dk = displayKey e.key;
      # Compensate for multi-byte UTF-8 symbols that are only 1 column wide
      padWidth = 6 + (builtins.stringLength dk - keyDisplayWidth e.key);
    in
    "  ${padRight padWidth dk}${lib.toLower e.name}";

  fmtHintGroup =
    { id, label }:
    let
      entries = entriesForGroup id;
    in
    lib.optionalString (entries != [ ])
      "\n${label}\n${lib.concatMapStringsSep "\n" fmtHintEntry entries}";

  tmuxHintsText = "tmux\n" + lib.concatMapStrings fmtHintGroup hintGroups + "\n";

  tmuxHintsFile = pkgs.writeText "tmux-hints.txt" tmuxHintsText;

  # Convert a binding record or menu node to a which-key YAML item
  mkWhichKeyItem =
    item:
    if item ? separator then
      { separator = true; }
    else if item ? menu then
      {
        inherit (item) name key;
        menu = map mkWhichKeyItem item.menu;
      }
    else
      {
        inherit (item) name key;
        command = item.cmd;
      }
      // lib.optionalAttrs (item.transient or false) { transient = true; };

  tmuxWhichKeyConfig = (pkgs.formats.yaml { }).generate "config.yaml" {
    command_alias_start_index = 200;
    keybindings.prefix_table = "C-b";
    title = {
      style = "align=centre,bold";
      prefix = "tmux";
      prefix_style = "fg=green,align=centre,bold";
    };
    position = {
      x = "R";
      y = "P";
    };
    custom_variables = [ ];
    macros = [ ];
    items = map mkWhichKeyItem whichKeyMenus;
  };
in
{
  programs.tmux = {
    enable = true;
    package =
      if config.dotfiles.tmux.socketPath != null then
        pkgs.symlinkJoin {
          name = "tmux-wrapped";
          paths = [ pkgs.tmux ];
          nativeBuildInputs = [ pkgs.makeWrapper ];
          postBuild = ''
            wrapProgram $out/bin/tmux \
              --add-flags "-S ${config.dotfiles.tmux.socketPath}"
          '';
        }
      else
        pkgs.tmux;
    prefix = "C-b";
    mouse = true;
    baseIndex = 1;
    historyLimit = 50000;
    escapeTime = 0;
    terminal = "tmux-256color";
    keyMode = "vi";
    aggressiveResize = true;
    plugins = with pkgs.tmuxPlugins; [
      sensible
      {
        plugin = yank;
        extraConfig = "set -g @yank_selection_mouse 'clipboard'";
      }
      open
      {
        plugin = fuzzback;
        extraConfig = ''
          set -g @fuzzback-bind /
          set -g @fuzzback-popup 1
          set -g @fuzzback-popup-size '90%'
        '';
      }
      {
        plugin = logging;
        extraConfig = ''
          set -g @logging-path "$HOME/.local/share/tmux/logging"
          set -g @logging_key "k"
          set -g @screen-capture-key "P"
          set -g @save-complete-history-key "A"
        '';
      }
      {
        plugin = tmux-thumbs;
        extraConfig = ''
          set -g @thumbs-key f
          set -g @thumbs-upcase-command 'tmux-nvim-popup "{}"'

          # Hint styling
          set -g @thumbs-hint-fg-color "#${tmux.bg}"
          set -g @thumbs-hint-bg-color "#${tmux.highlight}"
          set -g @thumbs-contrast enabled
          set -g @thumbs-position off_left
          set -g @thumbs-reverse enabled
        '';
      }
      {
        plugin = extrakto;
        extraConfig = ''
          set -g @extrakto_key "e"
          set -g @extrakto_copy_key "tab"
          set -g @extrakto_insert_key "enter"
        '';
      }
      {
        plugin = tmux-floax;
        extraConfig = ''
          set -g @floax-bind 'F13'
          set -g @floax-bind-menu 'F14'
          set -g @floax-width '80%'
          set -g @floax-height '80%'
          set -g @floax-border-color '#${tmux.muted}'
          set -g @floax-text-color '#${tmux.dim}'
          set -g @floax-change-path 'true'
          set -g @floax-title ' scratch '
        '';
      }
      {
        plugin = tmux-which-key;
        extraConfig = ''
          set -g @tmux-which-key-xdg-enable 1
        '';
      }
      {
        plugin = tmux-fzf;
        extraConfig = ''set -g @tmux-fzf-launch-key "E"'';
      }
      {
        plugin = resurrect;
        extraConfig = ''
          set -g @resurrect-capture-pane-contents 'on'
          set -g @resurrect-strategy-nvim 'session'
          set -g @resurrect-processes '"~btm" "~lazydocker" "~gitunia"'
          run-shell -b ${lib.getExe tmuxResurrectAutosave}
        '';
      }
    ];
    extraConfig = ''
      # --- smart-splits.nvim integration ---
      # Forward C-h/j/k/l (navigation) and C-S-h/j/k/l (resize) to the
      # active pane when it is running nvim, vim, or fzf. In any other
      # pane, the keys select or resize the pane in that direction. tmux
      # evaluates the `if -F` format itself, so a keypress spawns no
      # process. The smart-splits tmux backend sets @pane-is-vim, which also
      # covers an nvim that runs under another program, such as `git
      # commit`. The pane_current_command match covers fzf, and nvim when
      # no backend sets the option.
      is_vim='#{||:#{@pane-is-vim},#{m/r:^\.?(g?(view|l?n?vim?x?|fzf)(diff)?)(-wrapped)?$,#{pane_current_command}}}'

      bind-key -n C-h if -F "$is_vim" 'send-keys C-h' 'select-pane -L'
      bind-key -n C-j if -F "$is_vim" 'send-keys C-j' 'select-pane -D'
      bind-key -n C-k if -F "$is_vim" 'send-keys C-k' 'select-pane -U'
      bind-key -n C-l if -F "$is_vim" 'send-keys C-l' 'select-pane -R'

      # Resize via Ctrl+Shift+hjkl. Spelled `C-S-h` (not `C-H`) because
      # tmux collapses `C-H` to `C-h` -- the legacy control byte is
      # identical (0x08), so the explicit `S-` modifier is required and
      # only works with extended-keys on (set further down in this file).
      bind-key -n 'C-S-h' if -F "$is_vim" 'send-keys C-S-h' 'resize-pane -L 3'
      bind-key -n 'C-S-j' if -F "$is_vim" 'send-keys C-S-j' 'resize-pane -D 3'
      bind-key -n 'C-S-k' if -F "$is_vim" 'send-keys C-S-k' 'resize-pane -U 3'
      bind-key -n 'C-S-l' if -F "$is_vim" 'send-keys C-S-l' 'resize-pane -R 3'

      bind-key -r -T copy-mode-vi C-h select-pane -L
      bind-key -r -T copy-mode-vi C-j select-pane -D
      bind-key -r -T copy-mode-vi C-k select-pane -U
      bind-key -r -T copy-mode-vi C-l select-pane -R

      # --- Theme ---

      # Status bar layout
      set -g status-position bottom
      # Each refresh reruns every finished #() command through /bin/sh,
      # and macOS syspolicyd scans each unsigned Nix binary it launches.
      # tmux-status-context keeps running, so a refresh does not rerun
      # it.
      set -g status-interval 5
      set -g status-left-length 40
      set -g status-right-length 120
      set -g status-style "bg=#${tmux.bg},fg=#${tmux.fg}"
      set -g window-status-separator ""

      # Status left: session name (orange when prefix is active, blue otherwise)
      set -g status-left "${
        lib.concatStrings [
          "#[fg=#${tmux.dark}]"
          "#[bg=#{?client_prefix,##${tmux.accentAlt},##${tmux.accent}}]"
          "#[bold] #S "
          "#{?synchronize-panes,#[fg=##${tmux.dark}]#[bg=##${tmux.highlight}] SYNC ,}"
        ]
      }"

      # Status right: context segments + user@host + time
      set -g status-right "${
        lib.concatStrings [
          "#[fg=#${tmux.dim},bg=#${tmux.bg}]"
          "#(tmux-status-context)"
          "#[fg=#${tmux.surface},bg=#${tmux.bg}]${plr}"
          "#[fg=#${tmux.fg},bg=#${tmux.surface}] #{user}@#h "
          "#[fg=#{?client_prefix,##${tmux.accentAlt},##${tmux.accent}},bg=#${tmux.surface}]${plr}"
          "#[fg=#${tmux.dark},bg=#{?client_prefix,##${tmux.accentAlt},##${tmux.accent}},bold] %I:%M %p "
        ]
      }"

      # Window tabs
      # First window gets the session-to-bg arrow via window_start_flag
      set -g window-status-format "${
        lib.concatStrings [
          "#{?window_start_flag,"
          "#[fg=#{?client_prefix,##${tmux.accentAlt},##${tmux.accent}}]"
          "#[bg=#${tmux.bg}]#[nobold]${pl},}"
          "#{?window_bell_flag,#[fg=##${tmux.alert}]#[bold],#{?window_activity_flag,#[fg=##${tmux.highlight}],#[fg=##${tmux.dim}]}}"
          "#[bg=#${tmux.bg}] #I #W#{?window_zoomed_flag, Z,}#{?@workmux_status, #{@workmux_status},} "
        ]
      }"
      set -g window-status-current-format "${
        lib.concatStrings [
          "#{?window_start_flag,"
          "#[fg=#{?client_prefix,##${tmux.accentAlt},##${tmux.accent}}]"
          "#[bg=#${tmux.active}]#[nobold]${pl},"
          "#[fg=#${tmux.bg}]#[bg=#${tmux.active}]${pl}}"
          "#[fg=#${tmux.dark},bg=#${tmux.active},bold] #I #W#{?window_zoomed_flag, Z,}#{?@workmux_status, #{@workmux_status},} "
          "#[fg=#${tmux.active},bg=#${tmux.bg}]${pl}"
        ]
      }"

      set -g window-status-activity-style "none"
      # By default, tmux reverses the tab of a window with a bell.
      # window-status-format colors that tab itself.
      set -g window-status-bell-style "none"
      # tmux 3.8 underlines the current tab by default. The format above
      # draws the current tab itself.
      set -g window-status-current-style default

      # Borders
      # bellFadeHooks sets @bell and @bell-active on a pane that rings.
      # tmux draws a border that two panes share in the style of one of
      # them, so a pane can ring without a red border.
      set -g pane-border-style "fg=#{?@bell,###{@bell},##${tmux.muted}}"
      set -g pane-active-border-style "fg=#{?@bell,###{@bell-active},##${tmux.accent}}"
      # A config reload keeps the hooks of the running server, so remove
      # the steps of a longer fade first.
      set-hook -gu pane-bell
      ${bellFadeHooks}
      set -g popup-border-style "fg=#${tmux.muted}"
      set -g popup-border-lines rounded
      set -g display-panes-border-style "fg=#${tmux.muted}"
      set -g tree-mode-border-style "fg=#${tmux.muted}"

      # Pane numbers from display-panes match the pane border colors
      set -g display-panes-colour "#${tmux.muted}"
      set -g display-panes-active-colour "#${tmux.accent}"

      # tmux 3.8 gives popups and menus a dark grey background by default.
      # Keep the terminal background so every popup and menu matches the
      # floax popups, whose -s style replaces popup-style. Menu borders
      # match popup-border-style, and the selected item matches mode-style.
      set -g popup-style default
      set -g menu-style "fg=#${tmux.fg}"
      set -g menu-border-style "fg=#${tmux.muted}"
      set -g menu-selected-style "bg=#${tmux.surface},fg=#${tmux.highlight}"

      # Messages
      set -g message-style "bg=#${tmux.surface},fg=#${tmux.fg}"
      set -g message-command-style "bg=#${tmux.surface},fg=#${tmux.fg}"

      # Copy mode / selection
      set -g mode-style "bg=#${tmux.surface},fg=#${tmux.highlight}"
      set -g copy-mode-match-style "bg=#${tmux.surface},fg=#${tmux.highlight}"
      set -g copy-mode-current-match-style "bg=#${tmux.highlight},fg=#${tmux.dark}"

      # --- General settings ---

      # On macOS, the sensible plugin sets default-command to the store
      # path of reattach-to-user-namespace. The tmux server keeps that
      # path after the garbage collector deletes it, and then every new
      # pane exits at once. An empty value starts default-shell instead.
      set -g default-command ""

      # The login fish runs tmux as a child, so the server inherits
      # SHLVL=1 and the fish in each pane raises it to 2. Without the
      # variable, each pane starts at 1, and the prompt shows the level
      # only for a shell that is nested inside a pane.
      set-environment -gr SHLVL

      # Forward session env vars for tmux-status-context script
      set -ga update-environment COLORTERM
      set -ga update-environment AWS_PROFILE
      set -ga update-environment AWS_DEFAULT_REGION
      set -ga update-environment AZURE_SUBSCRIPTION
      set -ga update-environment CLOUDSDK_CORE_ACCOUNT
      set -ga update-environment CLOUDSDK_CORE_PROJECT
      set -ga update-environment DOCKER_CONTEXT
      set -ga update-environment KUBECONFIG

      set -g allow-passthrough all
      set -g set-clipboard on
      set -g renumber-windows on
      set -g focus-events on
      set -g detach-on-destroy no-detached
      set -g wrap-search off
      set -g monitor-activity on
      set -g visual-activity off
      set -g activity-action other
      set -g display-time 3000
      set -g display-panes-time 3000
      set -g pane-base-index 1
      set -g set-titles on
      set -g set-titles-string "#S / #W"
      set -g automatic-rename-format "#{?#{m:.*-wrapped,#{pane_current_command}},#{s/^\\.//;s/-wrapped$//:pane_current_command},#{pane_current_command}}#{?pane_in_mode, (#{pane_mode}),}#{?pane_dead,[dead],}"

      # Modal scrollbars appear while scrolling in copy mode. tmux 3.8 draws
      # them over the pane, so the pane keeps its width and the text does
      # not reflow.
      set -g pane-scrollbars modal
      set -g pane-scrollbars-style "bg=#${tmux.bg},fg=#${tmux.muted}"

      # --- Keybindings (generated from shared binding definitions) ---
      ${bindLines}

      # Disable built-in layout bindings (next-layout, preset layouts).
      unbind Space
      unbind M-1
      unbind M-2
      unbind M-3
      unbind M-4
      unbind M-5

      # vi-style copy mode (yank plugin handles 'y' for clipboard integration)
      bind -T copy-mode-vi v send-keys -X begin-selection
      bind -T copy-mode-vi C-v send-keys -X rectangle-toggle
      bind -T copy-mode-vi Y send-keys -X select-line \; send-keys -X copy-selection-and-cancel
      bind -T copy-mode-vi Escape send-keys -X cancel

      # k9s turns on mouse reporting, so the default binding hands each
      # drag in a k9s pane to k9s, which ignores it. A drag there starts
      # a copy-mode selection instead, as in a pane without mouse
      # reporting, and the release copies the text to the clipboard.
      # k9s still gets clicks and the wheel. Copy mode takes the release
      # of the drag, so k9s first gets a release in SGR encoding, which
      # tcell always turns on. Without it, k9s holds the button down and
      # drops the next click. In the second branch, only a k9s pane
      # reports the mouse, so a pane without mouse reporting, such as a
      # shell, never gets the release. Every other pane keeps the
      # default binding. The match also covers `.k9s-wrapped`, the name
      # that macOS reports for the nix wrapper of k9s.
      bind -n MouseDrag1Pane if -F '#{||:#{pane_in_mode},#{&&:#{mouse_any_flag},#{!:#{m/r:^\.?k9s(-wrapped)?$,#{pane_current_command}}}}}' { send-keys -M } { if -F '#{mouse_any_flag}' { run -C "send-keys -l '\e[<0;#{e|+:#{mouse_x},1};#{e|+:#{mouse_y},1}m'" } ; copy-mode -M }

      # A click on an aven link opens its task. Ghostty 1.4.0 and later ask
      # for a confirmation before they open a link with a custom scheme, and
      # no setting turns that dialog off. Ghostty sends each click without
      # Shift to tmux, so tmux opens the link itself. The match accepts only
      # letters and digits in the ref, because any program can print a link.
      #
      # The app in the pane gets neither the press nor the release, because
      # an app that reads the mouse, such as Claude Code, can open the link
      # a second time. The script runs on the release, so a drag that starts
      # on a link in a pane without mouse reporting still selects text.
      # run-shell shows the output or the failure of a command over the
      # pane, so the binding drops both.
      bind -n MouseDown1Pane if -F '${onAvenLink}' { select-pane -t= } { select-pane -t= ; send-keys -M }
      bind -n MouseUp1Pane if -F '${onAvenLink}' { run -b '${lib.getExe avenLink.handler} #{q:mouse_hyperlink} >/dev/null 2>&1 || true' } { send-keys -M }

      # Incremental search in copy mode
      bind -T copy-mode-vi / command-prompt -i -I "#{pane_search_string}" -p "(search down)" "send -X search-forward-incremental \"%%%\""
      bind -T copy-mode-vi ? command-prompt -i -I "#{pane_search_string}" -p "(search up)" "send -X search-backward-incremental \"%%%\""

      # --- Terminal support ---

      # Ghostty
      # tmux 3.8 detects Ghostty from its XTVERSION reply and enables the
      # Ghostty feature set, which includes RGB, extkeys, and sync.
      #
      # `always` (not `on`) so tmux forwards CSI u extended keys to inner
      # apps even when they don't advertise support. Claude Code doesn't
      # emit `CSI > 4 ; N m` or `CSI ? 2027 h`, so `on` would downgrade
      # Shift+Enter to plain \r and break multi-line input.
      set -g extended-keys always

      # Hyperlink (OSC 8) support
      set -as terminal-features ',*:hyperlinks'

      # Generic undercurl/colored underline support
      set -as terminal-overrides ',*:Smulx=\E[4::%p1%dm'
      set -as terminal-overrides ',*:Setulc=\E[58::2::%p1%{65536}%/%d::%p1%{256}%/%{255}%&%d::%p1%{255}%&%d%;m'

      # OSC 52 clipboard passthrough. With `set-clipboard on`, tmux uses this
      # format when re-emitting yanks or child OSC 52 sequences to the outer
      # terminal. Ms takes two params: %p1 is the selection ("c", "p", ...)
      # and %p2 is the base64 payload — see tty-features.c:87 in tmux source.
      # Dropping %p2%s strips the data and turns every copy into an empty
      # paste request. terminal-overrides is a comma-separated list where
      # each entry is `term:cap`, so combined term lists only set the last
      # term; one line per term family is the only correct form.
      set -as terminal-overrides ',xterm*:Ms=\E]52;%p1%s;%p2%s\007'
      set -as terminal-overrides ',tmux*:Ms=\E]52;%p1%s;%p2%s\007'
      set -as terminal-overrides ',screen*:Ms=\E]52;%p1%s;%p2%s\007'
    '';
  };

  xdg.configFile."tmux/plugins/tmux-which-key/config.yaml".source = tmuxWhichKeyConfig;
  xdg.configFile."hints/tmux.txt".source = tmuxHintsFile;

  home.activation.tmuxSocketDir = lib.mkIf (config.dotfiles.tmux.socketPath != null) (
    lib.hm.dag.entryAfter [ "writeBoundary" ] ''
      run mkdir -p -m 0700 "$(dirname "${config.dotfiles.tmux.socketPath}")"
    ''
  );

  # macOS learns the aven:// scheme from the copy of the app that copyApps
  # writes. Register the copy, so that a link works right after the first
  # switch.
  home.activation.registerAvenLink = lib.mkIf isDarwin (
    lib.hm.dag.entryAfter [ "copyApps" ] ''
      run /System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister \
        -f "$HOME/${config.targets.darwin.copyApps.directory}/Aven Link.app" \
        || echo "cannot register Aven Link.app for aven:// links" >&2
    ''
  );

  # Ensure tmux-which-key's init.tmux is writable so the plugin can rebuild it
  home.activation.tmuxWhichKeyPermissions = lib.hm.dag.entryAfter [ "writeBoundary" ] ''
    f="$HOME/.local/share/tmux/plugins/tmux-which-key/init.tmux"
    if [ -f "$f" ] && [ ! -w "$f" ]; then
      chmod u+w "$f"
    fi
  '';

  home.packages = [
    tmuxStatusContext
    tmuxSeshPicker
    tmuxFilePicker
    tmuxObsidianTask
    tmuxHints
    tmuxHintsToggle
    tmuxNvimPopup
    tmuxPopupRun
    tmuxSeshPopup
    tmuxFilePopup
    tmuxAvenPopup
    tmuxAvenAddPopup
    tmuxFloaxRun
    pkgs.sesh
  ]
  ++ lib.optional isDarwin avenLink;
}
