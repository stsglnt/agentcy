"""Open the agentcy terminal UI in its own GTK window, so GNOME treats it as the agentcy app.

GNOME ties a window to a dock launcher by the window's Wayland app ID, which must match the
launcher file name. A window of the default terminal carries that terminal's app ID, so the
dock cannot tie it to agentcy. This script owns the window and sets the app ID itself.

It uses the system PyGObject with GTK 3 and VTE 2.91 (the Ubuntu packages python3-gi and
gir1.2-vte-2.91), so nothing new is installed.

Usage: agentcy-window.py BRIDGE WORKSPACE
"""

from __future__ import annotations

import sys

import gi

gi.require_version("Gdk", "3.0")
gi.require_version("Gtk", "3.0")
gi.require_version("Vte", "2.91")
from gi.repository import Gdk, GLib, Gtk, Vte  # noqa: E402

# The launcher file name, icon name, and StartupWMClass all use this same string.
APP_ID = "io.github.witseko.agentcy"
USAGE = "usage: agentcy-window.py BRIDGE WORKSPACE"


class AgentcyApplication(Gtk.Application):
    """A single-instance application: a second launch only raises the first window."""

    def __init__(self, bridge: str, workspace: str) -> None:
        super().__init__(application_id=APP_ID)
        self.bridge = bridge
        self.workspace = workspace
        self.window: Gtk.ApplicationWindow | None = None
        self.terminal: Vte.Terminal | None = None

    def do_activate(self) -> None:
        """Raise the open window, or build it on the first launch."""
        if self.window is not None:
            self.window.present()
            return
        self.window = self.build_window()
        self.window.show_all()
        self.start_ui()

    def build_window(self) -> Gtk.ApplicationWindow:
        """Build the window with one terminal that fills it."""
        window = Gtk.ApplicationWindow(application=self, title="agentcy")
        window.set_default_size(1280, 800)
        window.set_icon_name(APP_ID)
        self.terminal = Vte.Terminal()
        # The UI draws its own scrolling views, so terminal scrollback would only waste memory.
        self.terminal.set_scrollback_lines(0)
        self.terminal.connect("child-exited", self.on_child_exited)
        self.terminal.connect("key-press-event", self.on_key_press)
        window.add(self.terminal)
        return window

    def start_ui(self) -> None:
        """Run `agentcy ui` in the terminal with a fixed argument list and no shell."""
        argv = [self.bridge, "ui", "--workspace", self.workspace]
        self.terminal.spawn_async(
            Vte.PtyFlags.DEFAULT,
            self.workspace,
            argv,
            None,
            GLib.SpawnFlags.DEFAULT,
            None,
            None,
            -1,
            None,
            self.on_spawned,
        )

    def write_error(self, message: str) -> None:
        """Show an error line in the terminal; VTE needs CRLF line ends."""
        self.terminal.feed(f"\r\nagentcy: {message}\r\n".encode())

    def on_spawned(self, _terminal: Vte.Terminal, _pid: int, error: GLib.Error | None) -> None:
        """Report a failed start in the window instead of closing it silently."""
        if error is not None:
            self.write_error(f"cannot start the terminal UI: {error.message}")

    def on_child_exited(self, _terminal: Vte.Terminal, status: int) -> None:
        """Close on a clean exit; keep the window open on a failure so the error stays readable."""
        if status == 0:
            self.quit()
            return
        self.write_error(f"the terminal UI exited with status {status}")

    def on_key_press(self, terminal: Vte.Terminal, event: Gdk.EventKey) -> bool:
        """Copy with Ctrl+Shift+C and paste with Ctrl+Shift+V, as in other GNOME terminals."""
        modifiers = Gdk.ModifierType.CONTROL_MASK | Gdk.ModifierType.SHIFT_MASK
        if event.state & modifiers != modifiers:
            return False
        key = Gdk.keyval_to_lower(event.keyval)
        if key == Gdk.KEY_c:
            terminal.copy_clipboard_format(Vte.Format.TEXT)
            return True
        if key == Gdk.KEY_v:
            terminal.paste_clipboard()
            return True
        return False


def main() -> int:
    """Start the application with the bridge and workspace from the command line."""
    if len(sys.argv) != 3:
        print(USAGE, file=sys.stderr)
        return 2
    bridge, workspace = sys.argv[1], sys.argv[2]
    # GTK 3 on Wayland sends the program name, not the application ID, as the window app ID.
    # The program name defaults to this file name, so without this line the dock shows a
    # separate "agentcy-window.py" entry with no icon. It must run before any window exists.
    GLib.set_prgname(APP_ID)
    GLib.set_application_name("agentcy")
    application = AgentcyApplication(bridge, workspace)
    # Pass only the program name, so GApplication does not try to open the paths as files.
    return application.run([sys.argv[0]])


if __name__ == "__main__":
    sys.exit(main())
