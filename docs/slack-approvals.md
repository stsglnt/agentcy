# Slack command approvals (pilot)

The pilot targets pending Bash permission prompts in Codex Desktop and in the Claude Desktop Code tab on one workstation. This build keeps Slack approvals disabled until each desktop route has passed live acceptance for a specific build and permission mode. The setup check can verify the Slack installation.

## Proposed desktop flow

Both apps run a synchronous `PermissionRequest` hook just before they ask for permission. The hook is `agentcy approval-hook`. It sends the request over a private Unix socket to the broker, `agentcy approvals serve`, and waits. The broker posts a placeholder to your Slack DM. It adds the controls after it saves the message binding. The first authorized Socket Mode decision goes only to that waiting hook.

| Event | Result |
| --- | --- |
| You click **Allow once** or **Deny** | The broker forwards the decision to the waiting hook. A hook receipt confirms that the hook wrote its response. The app outcome remains unknown. |
| You click **Answer in app**, or the card expires | The hook prints nothing. The app's own dialog decides. |
| You answer in the app first, interrupt the turn, or close the app | The app ends the hook process. The card says **Resolved in** the app, and its buttons stop working. |
| A second click, a click from another Slack user, workspace or app, a copied card, or a click after the request ended | Nothing changes. |
| The hook goes away after the decision left the broker | The card says **Outcome unknown**. |
| The broker or Slack interaction connection is unavailable | The hook falls back to the app. A paused broker cannot extend the hook past its configured hold. |

The two apps differ in one way:

- **Claude Desktop** runs the hook and shows its own dialog at the same time. The first answer applies, so the dialog stays usable during the whole card lifetime.
- **Codex Desktop** shows its dialog only after the hook returns. While the card is open, the Codex thread shows the hook as running. To use the Codex dialog, click **Answer in app** or wait for the hold to end. The hold is 2 minutes by default (`hold_seconds`). Interrupting the turn in Codex also ends the request.

A request is eligible only for a verified desktop build and permission mode. The provider must be enabled, the physical working directory must be enrolled, and the card must be able to show the full Bash execution scope. A command over 2,500 bytes, or one that contains control or invisible formatting characters, stays in the app. Slack shows the command as plain text, and notification previews show only a generic line.

## Requirements

- Builds investigated: Claude Desktop 18.35363.2 with bundled Claude Code 2.1.335, and the Codex app in ChatGPT for macOS 26.1123.101703 with bundled Codex 0.173.0-alpha.4.1. Check the Claude Code version with `/status` in the Code tab.
- An agentcy build with `agentcy approvals` (`make build`).
- A Slack workspace where you may install a private app.

## 1. Create the Slack app

1. Open <https://api.slack.com/apps>, choose **Create New App**, then **From a manifest**, and pick the workspace.
2. Paste this manifest:

   ```yaml
   display_information:
     name: agentcy approvals
   features:
     bot_user:
       display_name: agentcy approvals
       always_online: false
   oauth_config:
     scopes:
       bot:
         - chat:write
         - im:write
         - users:read
   settings:
     interactivity:
       is_enabled: true
     socket_mode_enabled: true
     org_deploy_enabled: false
     token_rotation_enabled: false
   ```

3. Under **Basic Information**, in **App-Level Tokens**, generate a token with the `connections:write` scope. It starts with `xapp-`.
4. Under **Install App**, install the app to the workspace. Copy the **Bot User OAuth Token**. It starts with `xoxb-`.
5. Note three IDs: the **App ID** (Basic Information), the workspace ID (`T…`), and your own member ID (`U…`, from your Slack profile menu: **Copy member ID**).

## 2. Configure agentcy

Create the two files in `~/.agentcy/approvals/` (or `$AGENTCY_HOME/approvals/`). Both must be owned by you with mode `0600`. The folder must have mode `0700`.

`config.json`:

```json
{
  "enabled": true,
  "machine": "my-workstation",
  "slack": {
    "app_id": "A0123456789",
    "team_id": "T0123456789",
    "approver_user_id": "U0123456789"
  },
  "projects": ["/Users/me/dev/my-project"],
  "providers": {
    "claude": {"enabled": true},
    "codex": {"enabled": true, "hold_seconds": 120}
  }
}
```

`slack-tokens.json`:

```json
{"app_token": "xapp-…", "bot_token": "xoxb-…"}
```

```bash
chmod 700 ~/.agentcy/approvals && chmod 600 ~/.agentcy/approvals/config.json ~/.agentcy/approvals/slack-tokens.json
```

Only commands from enrolled `projects` folders are eligible. A change to the approval configuration invalidates the running broker's grants when it next checks them. Restart the broker to activate the new configuration. A Slack DM is kept under the workspace's retention policy.

Check the setup. The command uses the bot token and `bots.info` to verify the configured workspace and app. It verifies the Socket Mode app identity separately, then sends a test DM.

```bash
bin/agentcy approvals check
```

## 3. Run the broker

Run it in a terminal tab and leave it open:

```bash
bin/agentcy approvals serve
```

It logs request IDs and states, never tokens or command text. Stop it with Ctrl-C. Stopping it is the quick way to disable Slack approvals: waiting prompts return to their app. The broker retries any outstanding card updates on restart.

## 4. Register the hooks

Use the absolute path of your `agentcy` binary in both apps.

### Claude Desktop (Code tab)

Add to `~/.claude/settings.json`, merging with any `hooks` you already have:

```json
{
  "hooks": {
    "PermissionRequest": [
      {"matcher": "Bash", "hooks": [{"type": "command", "command": "/ABSOLUTE/PATH/bin/agentcy approval-hook --provider claude", "timeout": 330}]}
    ]
  }
}
```

Start a new Code-tab session afterwards. The hook recognizes the Claude Desktop entry point. The broker still requires independent verification of the build, mode, and prompt type.

### Codex Desktop

Add to `~/.codex/hooks.json`, merging with any hooks you already have:

```json
{
  "hooks": {
    "PermissionRequest": [
      {"matcher": "^Bash$", "hooks": [{"type": "command", "command": "/ABSOLUTE/PATH/bin/agentcy approval-hook --provider codex", "timeout": 330}]}
    ]
  }
}
```

Codex runs a new or changed hook only after you trust it. In the Codex app, open **Settings > Hooks**, review the agentcy permission hook, and trust it. Then start a new thread.

Codex hooks currently have no verified way to distinguish Desktop from the standalone CLI. Both stay on the native permission path in this build.

## Check what happened

```bash
bin/agentcy approvals status
```

It lists the last 20 requests with their state and delivery to the hook. The database is `~/.agentcy/approvals/approvals.sqlite3`. The broker clears failed offers on its next maintenance pass. It clears other closed commands 15 minutes after their original expiry. Card updates resume from SQLite when the broker restarts.

## Security notes

- The broker trusts processes of your OS user, like the rest of agentcy. Any of them can connect to the socket, and so can ask for a card. Only the configured Slack user can answer one.
- The Slack tokens stay in the broker. The hook, the apps and their agents never see them.
- Each click must match the configured app, workspace, approver, DM channel, message, and the request's unguessable reference. One database update moves a request out of pending, so only the first decision counts.
- A decision goes only to the hook connection that opened the request. It never carries over to a later matching command, an app restart, or a broker restart.
