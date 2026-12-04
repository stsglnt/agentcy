# Upgrade from a Python version

Versions before the Go core installed agentcy as `.venv/bin/agentcy`. The current version has no Python code. It stores each repository in its own file in `~/.agentcy/stores/` and does not read the files `~/.agentcy/*.sqlite3` that earlier versions wrote. Earlier conversations therefore do not show up after the upgrade, and a migration with the Python core no longer helps. The old files stay on disk. Open one with `sqlite3` to inspect it. Follow these steps once:

1. Install the Go binaries. `make setup` also stops the old core, because a core stays alive while any conversation is open:

   ```bash
   make setup
   ```

2. Register each app or CLI again. The command path changed from `.venv/bin/agentcy` to `bin/agentcy`, and an old entry shows `Failed to connect` with `Connection closed`. Claude Code refuses to add a name that already exists, so remove the old entry first:

   ```bash
   claude mcp remove agentcy -s user
   ```

   ```bash
   make register-claude
   ```

   The option `--workspace` is gone. An entry that still passes it fails to start, so register it again without the option.

3. Register ZCode with the target that replaces the old entry, also one that still passes `--workspace`. Then open a new ZCode session:

   ```bash
   make register-zcode
   ```
