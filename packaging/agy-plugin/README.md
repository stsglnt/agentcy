# Agentcy Plugin for Antigravity

This plugin bundles the `agentcy` local stdio MCP server with its conversation playbooks (`lead-conversation`, `join-conversation`, `kickoff-team`, and `new-chat-brief`), safety rules, and icon for Google Antigravity.

## Install from source

From the `agentcy` repository root:

```bash
make setup
make agy-plugin
```

This installs the plugin to `~/.gemini/config/plugins/agentcy` (override with `AGY_PLUGIN_DIR=/path/to/dir`).

To manage or disable the plugin, open **Skills & Customizations** in Antigravity and select **Agentcy**.
