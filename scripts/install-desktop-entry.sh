#!/bin/sh
# Add a launcher for the agentcy terminal UI and pin it to the GNOME dock (Linux).
# `make desktop-entry` runs this.
#
# Usage: install-desktop-entry.sh BRIDGE ICON WORKSPACE WINDOW_SCRIPT
#   BRIDGE         the absolute path of bin/agentcy
#   ICON           the absolute path of packaging/icon.svg
#   WORKSPACE      the absolute path of the project folder the UI opens
#   WINDOW_SCRIPT  the absolute path of packaging/linux/agentcy-window.py
#
# GNOME ties a window to a launcher by the window's app ID, which must equal the launcher
# file name. The window script sets that app ID, so the dock shows one agentcy icon with the
# running dot, and a click raises the open window. When the GTK 3 and VTE bindings are
# missing, the launcher runs the UI in the default terminal instead, and every click opens a
# new window.
set -eu

fail() {
    echo "$1" >&2
    exit 1
}

if [ "$#" -ne 4 ]; then
    fail "Usage: install-desktop-entry.sh BRIDGE ICON WORKSPACE WINDOW_SCRIPT"
fi

bridge="$1"
icon="$2"
workspace="$3"
window_script="$4"
app_id="io.github.witseko.agentcy"
data_dir="${XDG_DATA_HOME:-$HOME/.local/share}"
newline='
'

# The desktop entry Exec grammar gives these characters a meaning. Refuse such paths rather
# than escape them, so the launcher always runs exactly the given files.
check_path() {
    case "$1" in
        /*) ;;
        *) fail "Not an absolute path: $1" ;;
    esac
    case "$1" in
        *'"'* | *'`'* | *'$'* | *'\'* | *'%'* | *"'"* | *"$newline"*)
            fail "The path contains a character that a desktop entry cannot hold: $1" ;;
    esac
}

for path in "$bridge" "$icon" "$workspace" "$window_script"; do
    check_path "$path"
done

icon_theme_dir="$data_dir/icons/hicolor"
mkdir -p "$icon_theme_dir/scalable/apps"
cp "$icon" "$icon_theme_dir/scalable/apps/$app_id.svg"
# A user icon theme folder often has no index.theme. The cache tool then only prints an error,
# and GNOME finds the icon without a cache anyway.
if command -v gtk-update-icon-cache >/dev/null && [ -f "$icon_theme_dir/index.theme" ]; then
    gtk-update-icon-cache --force --quiet "$icon_theme_dir" || true
fi

applications_dir="$data_dir/applications"
entry="$applications_dir/$app_id.desktop"
mkdir -p "$applications_dir"

if /usr/bin/python3 -c 'import gi; gi.require_version("Gtk", "3.0"); gi.require_version("Vte", "2.91"); from gi.repository import Gtk, Vte' 2>/dev/null; then
    exec_line="/usr/bin/python3 \"$window_script\" \"$bridge\" \"$workspace\""
    terminal=false
else
    exec_line="\"$bridge\" ui --workspace \"$workspace\""
    terminal=true
    echo "The GTK 3 and VTE bindings are missing (python3-gi, gir1.2-vte-2.91)."
    echo "The launcher opens the default terminal, so every click opens a new window."
fi

cat > "$entry" <<EOF
[Desktop Entry]
Type=Application
Name=agentcy
Comment=Terminal UI for agentcy conversations in $workspace
Exec=$exec_line
Path=$workspace
Icon=$app_id
Terminal=$terminal
StartupWMClass=$app_id
SingleMainWindow=true
Categories=Development;
EOF
echo "Wrote $entry"

if command -v update-desktop-database >/dev/null; then
    update-desktop-database "$applications_dir" || true
fi

# Pin the launcher to the dock. Without GNOME settings there is no dock to pin to.
if ! favorites="$(gsettings get org.gnome.shell favorite-apps 2>/dev/null)"; then
    echo "Pinning skipped: gsettings cannot read org.gnome.shell favorite-apps."
    exit 0
fi

pinned="'$app_id.desktop'"
case "$favorites" in
    *"$pinned"*)
        echo "Already pinned to the dock."
        exit 0
        ;;
    "@as []" | "[]")
        new_favorites="[$pinned]"
        ;;
    "["*"]")
        new_favorites="${favorites%]}, $pinned]"
        ;;
    *)
        fail "Unexpected favorite-apps value: $favorites"
        ;;
esac
gsettings set org.gnome.shell favorite-apps "$new_favorites"
echo "Pinned to the dock."
