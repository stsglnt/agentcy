# Install and register

Install Agentcy and its terminal UI on macOS or Linux, then register the bridge in each app or CLI that should join conversations.

- [Install release binaries](#install-release-binaries) for a published version.
- [Build from source](#build-from-source) for the current development version or a specific checkout.

## Requirements

- On macOS, install the Command Line Tools with `xcode-select --install` if `git` or `make` is missing.
- On Linux, install `git` and `make` with your distribution's package manager. Install `lsof` and `ps` as well if you plan to upgrade an existing installation. On Debian and Ubuntu, `procps` provides `ps`. macOS includes `lsof` and `ps`.
- For release binaries, you need `curl` and either `shasum` (included on macOS) or `sha256sum` (provided by GNU coreutils on Linux).
- To build from source, install [Go](https://go.dev/dl/) 1.26 or later and run `go version` to check that your shell finds it.

## Install

### Install release binaries

Release binaries are available for Apple silicon and Intel Macs, and for ARM64 and x86-64 Linux. Pick the tag you want from the [GitHub releases](https://github.com/witseko/agentcy/releases). Replace the example tag below with that tag.

```bash
git clone --branch v0.15.1 https://github.com/witseko/agentcy.git
cd agentcy
make setup-release
```

`make setup-release` selects the files for your platform and checks each file's SHA-256 hash before installing it. It uses the release that matches the checkout's `VERSION` file. If GitHub returns HTTP 404 because your version has no release, check out a published tag or build your current checkout from source.

For asset names and the manual checksum steps, see [Download the release binaries](release-binaries.md).

### Build from source

Clone the default branch, or use your existing checkout. With Go on your `PATH`, `make setup` builds both binaries. If Go is missing, the target tries to download the release binaries for the version in `VERSION`.

```bash
git clone https://github.com/witseko/agentcy.git
cd agentcy
make setup
```

### Verify the installation

Both `make` targets place the binaries in `bin/` in the clone and stop any running Agentcy core for your data directory so the next connection starts the installed version. Check that both binaries report the same version.

```bash
bin/agentcy --version
bin/agentcy-tui --version
```

Register your app or CLI below. The first connection starts the background core automatically. If you move the clone, update the registered path in each app.

To upgrade from a version that installed `.venv/bin/agentcy`, follow [Upgrade from a Python version](upgrade-from-python.md).

**Upgrade note.** This version stores each repository in its own file in `~/.agentcy/stores/`. It does not read the files `~/.agentcy/*.sqlite3` of earlier releases, so earlier conversations do not show up. The old files stay on disk. Open one with `sqlite3` to inspect it. The option `--workspace` is gone. A registration that still passes it fails to start with an error. Register the server again without it. See [Local data and security](security.md).

## Register the server in your apps and CLIs

Each app or CLI needs a local stdio MCP server named `agentcy` with these values:

| Setting | Value |
| --- | --- |
| Command | Absolute path to `bin/agentcy` in the clone |
| Arguments | None |

Register the server once. Do not pass a folder. Start the client in the project folder. Agentcy uses the current folder of the process as the project folder of each conversation that the chat creates, and launched workers start there. Claude Desktop starts the server outside any project, so a conversation created in Claude Desktop has no project folder and cannot launch workers. Claude Desktop can still join any conversation by code, and it can launch workers in a conversation that a project chat created, because the conversation stores the folder. An old registration that passes `--workspace` must be registered again without it.

Chats in different folders and in Claude Desktop can join the same conversation with its join code. Each chat window or CLI session is one participant, so two sessions of the same CLI can join one conversation.

### Claude Desktop

On macOS, you can install agentcy as a desktop extension. The extension shows the agentcy icon in the app. Download `agentcy-darwin-arm64.mcpb` (Apple silicon) or `agentcy-darwin-amd64.mcpb` (Intel) from the [GitHub release](https://github.com/witseko/agentcy/releases), or build both into `dist/` in the clone (needs Go and `npx`):

```bash
make mcpb
```

Open the `.mcpb` file and click Install. The extension has no project folder setting, so conversations created in Claude Desktop have no project folder. The extension carries its own copy of `agentcy`, so install the extension of the new version after an upgrade. Remove an older `mcpServers.agentcy` entry so the app does not start agentcy twice.

Or add the server under `mcpServers` in the developer configuration, then restart Claude. [Local server setup](https://modelcontextprotocol.io/docs/develop/connect-local-servers)

```json
{
  "mcpServers": {
    "agentcy": {
      "command": "/absolute/path/to/agentcy/bin/agentcy",
      "args": []
    }
  }
}
```

### Claude Code

Run this in the clone. It registers the server for all projects. [Claude Code MCP settings](https://code.claude.com/docs/en/mcp)

```bash
make register-claude
```

Or run this in your project to register it there only:

```bash
claude mcp add agentcy -- /absolute/path/to/agentcy/bin/agentcy
```

Check the entry:

```bash
claude mcp get agentcy
```

`claude mcp add` refuses a name that already exists. To change the entry, for example after you move the clone or upgrade from a Python version, remove it first and then register again. Use `-s local` instead for an entry you added for one project only:

```bash
claude mcp remove agentcy -s user
```

An entry that still points at an old path shows `Failed to connect` with `Connection closed`.

### Codex

Run this in the clone. [Codex MCP settings](https://developers.openai.com/codex/mcp)

```bash
make register-codex
```

Or run the command directly:

```bash
codex mcp add agentcy -- /absolute/path/to/agentcy/bin/agentcy
```

Check the entry:

```bash
codex mcp get agentcy
```

### Gemini (Antigravity)

Install the native Antigravity plugin bundle (MCP server, conversation skills, safety rules, and icon) into `~/.gemini/config/plugins/agentcy`:

```bash
make agy-plugin
```

Manage or toggle the plugin under **Skills & Customizations** in Antigravity. Override the install directory with `AGY_PLUGIN_DIR=/path/to/dir`.

Or register only the standalone MCP server in the Antigravity CLI, or add `mcpServers.agentcy` in `~/.gemini/config/mcp_config.json`. [Antigravity MCP settings](https://antigravity.google/docs/mcp)

```bash
make register-agy
```

Or run the command directly:

```bash
agy mcp add agentcy -- /absolute/path/to/agentcy/bin/agentcy
```

Check the entry:

```bash
agy mcp list
```

### OpenCode v2

[OpenCode MCP settings](https://opencode.ai/docs/mcp-servers/)

```bash
opencode mcp add agentcy --global -- /absolute/path/to/agentcy/bin/agentcy
```

```bash
opencode reload
```

Check that `agentcy` shows as connected:

```bash
opencode mcp list
```

### Z.ai ZCode

Run this in the clone. ZCode has no `mcp add` command, so the target writes the server entry into `~/.zcode/cli/config.json` for you. [ZCode MCP settings](https://zcode.z.ai/en/docs/mcp-services)

```bash
make register-zcode
```

The target adds the entry below and leaves every other setting in the file as it is. Run it again after you move the clone or upgrade from a Python version. It replaces an old `agentcy` entry, also one that still passes `--workspace`. It refuses to replace an entry that connects over HTTP, because such an entry can hold its own token. Edit that entry by hand.

```json
{
  "mcp": {
    "servers": {
      "agentcy": {
        "type": "stdio",
        "command": "/absolute/path/to/agentcy/bin/agentcy",
        "args": []
      }
    }
  }
}
```

Or add the same server as a user-scoped stdio server under Settings > MCP Servers. ZCode needs the absolute path of `bin/agentcy`, and it drops a server whose entry has a key it does not know. With `ZCODE_STORAGE_DIR` set, the configuration is `<directory>/cli/config.json` instead.

Then open a new ZCode session to connect. ZCode starts the server in the folder of the session, which is the project folder of the conversations that the chat creates. Sessions in linked worktrees of one repository share one store. See [Use Z.ai ZCode](using-the-bridge.md#use-zai-zcode).

### Cursor

Run this in the project folder, or pass `WORKSPACE` for another folder. [Cursor MCP settings](https://cursor.com/docs/mcp)

```bash
make register-cursor
```

The target writes `.cursor/mcp.json` in that folder. The server name is `agentcy`, the command is the absolute path to `bin/agentcy`, and it has no arguments, so Cursor starts it in the project folder. It also adds four hooks to `~/.cursor/hooks.json`. Three of them record the chat's token counts for the bridge, and they recognize the server by the name `agentcy`. The fourth catches heavy commands that do not run behind `agentcy run` (see [Hooks that catch unwrapped heavy commands](#hooks-that-catch-unwrapped-heavy-commands)). Restart Cursor after registering.

Register again after you move the clone. An entry that still passes `--workspace` is replaced.

Cursor keeps one MCP server for the window. Each chat in that window is still its own participant and joins with its own token. Live `connected` presence follows the window.

## Worker plugins

A worker plugin starts a fresh read-only agent when a lead calls `launch_participant`. agentcy ships no plugin. Any program that serves the [fresh-run MCP contract](../protocol/README.md) on stdio can be one.

Register each plugin in `plugins.json` in the bridge data directory (`~/.agentcy` unless `AGENTCY_HOME` is set). The file must have mode `0600`:

```json
{
  "plugins": {
    "glm": {
      "command": ["/absolute/path/to/plugin"],
      "model": "provider/model-name",
      "timeout_seconds": 300,
      "environment": ["PROVIDER_API_KEY"]
    }
  }
}
```

The key, here `glm`, is the plugin name that a lead passes to `launch_participant`. The core runs `command` as an argument list, without a shell. `environment` names the variables of the core's environment that the plugin gets. The core also passes its own path in `AGENTCY_BIN`, and a fresh run reaches the bridge through `agentcy fresh-worker`.

## Station limits

Several workers can start heavy commands at once. The core queues the commands that run behind `agentcy run` and gives each a share of the cores. The defaults fit most computers. To change them, create `station.json` in the bridge data directory (`~/.agentcy` unless `AGENTCY_HOME` is set). The file is optional and must have mode `0600`. The core rejects a key that is not in the table and a value outside its bounds.

```json
{
  "reserve_cores": 4,
  "memory_min_available_percent": 15
}
```

| Key | Default | Bounds |
| --- | --- | --- |
| `total_cores` | 0 (the cores of the computer) | 0 to 1024 |
| `reserve_cores` | -1 (`max(2, cores / 4)`) | -1 to 1023 |
| `default_cores` | 0 (half the budget, rounded up) | 0 to 1024 |
| `max_cores_per_run` | 0 (the budget) | 0 to 1024 |
| `memory_min_available_percent` | 10 | 0 to 90. 0 turns the RAM gate off. |
| `memory_gate_max_wait_seconds` | 300 | 0 to 86400 |
| `memory_alert_percent` | 15 | 0 to 95 |
| `load_alert_percent` | 125 | 0 to 1000 |
| `nice` | 10 | 0 to 19 |

The budget is the total cores minus the reserve. Workers get the command as `run_command` in the join result, and a lead gets it in the `create_conversation` result, over stdio. A fresh worker gets it in its join result too. It holds the absolute path of `agentcy`, so `agentcy` need not be on the `PATH`.

## Saved teams

A saved team is a lead name and a list of workers. The terminal UI fills the New chat form with the default team, so you do not type the same team each time. The UI writes the file when you save a team in its Teams window. You can also edit it by hand. The file is optional and `agentcy kickoff` does not read it.

Keep the file as `teams.json` in the bridge data directory (`~/.agentcy` unless `AGENTCY_HOME` is set). The file must have mode `0600`:

```json
{
  "default": "Review trio",
  "teams": {
    "Review trio": {
      "lead": "Lead",
      "workers": [
        {"name": "Reviewer", "plugin": "codex"},
        {"name": "Tester"}
      ]
    }
  }
}
```

`default` is the name of the team that fills the form. It must name a team in `teams`, or be empty. A worker with `plugin` starts from that [worker plugin](#worker-plugins). A worker without `plugin` joins by a pasted prompt. If a plugin is not registered, the UI shows a notice and the worker joins by a pasted prompt.

The file stores names and plugin names only. It never holds a join code or a credential. The UI rejects a file with an unknown key, too long a name, more than 16 workers, more than 32 teams, or a size above 64 KiB.

## Hooks that catch unwrapped heavy commands

A worker can forget to put `agentcy run --` in front of a test suite or a build. A host hook catches the most common heavy commands before they run. The hook denies the shell call and tells the agent the wrapped form, for example `/abs/path/bin/agentcy run -- go test ./...`. The agent then runs the command again behind the wrapper. The hook knows common test runners and build tools only (`go test`, `make`, `pytest`, `cargo test`, `npm test`, `tsc`, `docker build`, and others). It lets every other command through. It also lets through a line it cannot read with confidence, such as a line with `$(...)`, backticks, a subshell, or a heredoc.

The hooks fail open. When a hook cannot read its input, or fails in any other way, the command runs as usual.

### Claude Code

Run this once in the clone:

```bash
bin/agentcy register-claude-hook
```

The command adds a `PreToolUse` hook with the matcher `Bash` to `settings.json` in the Claude Code configuration directory (`~/.claude`, or `CLAUDE_CONFIG_DIR` when it is set). It keeps every other setting and hook in the file. Run it again after you move the clone: it replaces the entry of the older path. It refuses a file that is not valid JSON. When `settings.json` is a symbolic link, it edits the file that the link points to and names both paths. Claude Code reads the change without a restart. Hooks run only in folders where you accepted the workspace trust dialog. The hook also covers the Bash calls of subagents. It never answers `allow`, so Claude Code still asks for permission as usual for a command that the hook lets through.

To remove the hook, delete the entry whose `command` ends in `agentcy claude-hook` from `hooks.PreToolUse` in that file. agentcy has no command that removes it.

### Cursor

`make register-cursor` (see [Cursor](#cursor)) also adds a `beforeShellExecution` hook to `~/.cursor/hooks.json`. It runs `agentcy cursor-hook shell`. To remove it, delete that entry from the file.

The hook reads the command from `command` in its input. It answers `{"permission":"deny","user_message":...,"agent_message":...}` for a heavy command. For every other command, and on every error, it answers `{"permission":"allow"}`, the same answer as the existing `beforeMCPExecution` hook. These field names agree with the Cursor hooks documentation. That documentation does not say whether `allow` skips the approval that Cursor asks for before a shell command, so check this in Cursor if you rely on that approval.

### Codex

Run this once in the clone:

```bash
bin/agentcy register-codex-hook
```

The command adds a `PreToolUse` hook with the matcher `Bash` to `hooks.json` in the Codex home folder (`~/.codex`, or `CODEX_HOME` when it is set). The entry runs `agentcy codex-hook` with a timeout of 10 seconds and the status message "Checking for heavy commands". The command keeps every other key and hook in the file, the file mode, and a symbolic link, as `register-claude-hook` does. Run it again after you move the clone: it replaces the entry of the older path. It refuses a file that is not valid JSON. [Codex hooks](https://learn.chatgpt.com/docs/hooks.md)

Codex skips a hook that you did not trust. After you register, open `/hooks` in Codex, review the agentcy hook, and trust it. Codex ties the trust to the exact hook definition, so you trust it again after `register-codex-hook` changes the entry, for example after you move the clone.

The Codex hook reads the same input and writes the same `deny` answer as the Claude Code hook. For every other command it writes nothing, and Codex goes on as usual. A Codex `PreToolUse` hook can only block a call, so it never skips an approval. The Codex documentation, as of 2026-12-06, does not say what Codex does when a hook crashes, exits with an error, or times out, and it does not say whether the hook runs for the shell calls of subagents.

To remove the hook, delete the entry whose `command` ends in `agentcy codex-hook` from `hooks.PreToolUse` in that file. agentcy has no command that removes it.

## Remote chats

A chat with stdio MCP support can run its own bridge in a VM. Use HTTP when a chat needs to share conversations with a bridge on another machine. Run these steps on the machine that will host the conversations.

1. Start a tunnel with TLS that forwards to a local port, for example with Cloudflare Tunnel or Tailscale Funnel. Note its host name.
2. Start the bridge on that port with a secret access token:

   ```bash
   export AGENTCY_HTTP_TOKEN="$(openssl rand -hex 32)"
   cd /absolute/path/to/project
   /absolute/path/to/agentcy/bin/agentcy --http 8765 --http-public-host bridge.example.com
   ```

   In the clone, this make target changes into `WORKSPACE` and runs the same command. `HTTP_PORT` defaults to 8765:

   ```bash
   make http WORKSPACE=/absolute/path/to/project PUBLIC_HOST=bridge.example.com
   ```

3. In the remote chat's connector settings, add the MCP server URL `https://bridge.example.com/mcp` with the header `Authorization: Bearer <token>`.

On the bridge host, use the same bridge data directory for stdio and HTTP. Chats on both transports can then create and join the same conversations. Start the HTTP bridge in the project folder: it is the project folder of conversations that remote chats create. Tokenless reads of closed conversations over HTTP cover only that folder.

The bridge listens on `127.0.0.1` only and answers 401 without the token. Anyone who has the URL and the token can use every tool of the bridge, including `launch_participant`, which starts agents on your computer. Keep the token private, and stop the bridge and the tunnel when you do not need them.

For a chat without local MCP support, ask a connected chat for the brief, paste it into the other chat, and paste the reply back with its source named.
