# Opens the task that an aven:// link names.
# Usage: aven-link <link>
#
# pkgs/aven-link.nix builds this script and sets three variables: `aven`
# is the path of aven, `popup_args` holds the title and the size of the
# popup, and `ghostty_args` holds the extra arguments of the new window.

link=${1?Usage: aven-link <link>}

# Every web page can send a link, so accept only the scheme and one ref.
# The C locale keeps [A-Z] to the ASCII capitals.
is_ref_link() {
  local LC_ALL=C
  [[ $1 =~ ^aven://([A-Z0-9]{2,8}-[A-Z0-9]{4,16})$ ]]
}
if ! is_ref_link "$link"; then
  echo "aven-link: ignored a link that does not hold exactly one ref" >&2
  exit 1
fi
ref=${BASH_REMATCH[1]}

# Prints the name and the active pane of the client that has the focus.
# When the terminals of several clients report the focus, it prints the
# client with the latest activity.
#
# A client that runs inside a popup of tmux, such as a floax popup, never
# receives a focus event, so tmux always marks it as focused. Its terminal
# is the one of tmux itself, so leave out such clients.
focused_client() {
  local flags term pane client
  while read -r _ flags term pane client; do
    if [[ ,$flags, == *,focused,* && $term != tmux* ]]; then
      echo "$client $pane"
      return
    fi
  done < <(sort -rn <<<"$1")
  return 1
}

# Ghostty asks for a confirmation before it opens the link, and its dialog
# takes the focus from the terminal. The focus can return after this script
# starts, so wait up to one second for it.
target=
for _ in {1..10}; do
  clients=$(tmux list-clients -F '#{client_activity} #{client_flags} #{client_termname} #{pane_id} #{client_name}' 2>/dev/null) || break
  [ -n "$clients" ] || break
  target=$(focused_client "$clients") && break
  sleep 0.1
done

if [ -n "$target" ]; then
  read -r client pane <<<"$target"
  # tmux-popup-run finds the tmux server through TMUX, which only a
  # process inside tmux has.
  TMUX=$(tmux display-message -p '#{socket_path},#{pid},0')
  export TMUX
  # The second -E keeps the popup open when aven fails, such as for a task
  # that did not sync to this host yet. Escape closes that popup.
  exec tmux-popup-run -E -c "$client" -t "$pane" "${popup_args[@]}" \
    -d '#{pane_current_path}' "$aven" tui "$ref"
fi

# The login shell sets the variables that aven reads, such as EDITOR.
# -n starts an instance of its own, because a running Ghostty ignores
# --args. -F keeps macOS from restoring earlier windows in place of the
# window of the task.
#
# Ghostty closes the window when its command ends, so the read keeps the
# window open after aven fails. The user can then read the error.
exec open -n -F -a Ghostty --args "${ghostty_args[@]}" \
  -e "$(command -v fish)" --login --command \
  "$aven tui $ref; or read --prompt-str 'Press Enter to close this window. '"
