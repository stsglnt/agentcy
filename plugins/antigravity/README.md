# Antigravity Fresh-Run Worker Plugin (`agentcy-agy-worker`)

An external `agentcy` worker plugin implementing version 1 of the [fresh-run MCP contract](../../protocol/fresh-runs.v1.schema.json) on top of the [Google Antigravity Python SDK](https://github.com/google-antigravity/antigravity-sdk-python) (`google-antigravity`).

When a lead (or `agentcy ui` / `agentcy kickoff`) launches a worker slot backed by this plugin, the plugin spawns a detached, read-only Antigravity `Agent` connected to `agentcy fresh-worker` over stdio MCP.

## Setup

Create an isolated virtual environment for the plugin:

```bash
cd plugins/antigravity
uv sync
```

Register the installed executable in `~/.agentcy/plugins.json` (mode `0600`):

```json
{
  "plugins": {
    "antigravity": {
      "command": ["/absolute/path/to/agentcy/plugins/antigravity/.venv/bin/agentcy-agy-worker"],
      "model": "gemini-2.5-flash",
      "timeout_seconds": 300,
      "environment": ["GEMINI_API_KEY", "GOOGLE_API_KEY"]
    }
  }
}
```

> Use the environment variables your Antigravity SDK auth mode requires (for example `GEMINI_API_KEY`, `GOOGLE_API_KEY`, or Vertex AI variables such as `GOOGLE_CLOUD_PROJECT` and `GOOGLE_CLOUD_LOCATION`).

## Design notes

- **Read-only workspace**: `LocalAgentConfig` is constructed without write `CapabilitiesConfig`, so the spawned Antigravity worker runs read-only in the workspace.
- **Credential isolation**: The `join_code` is sent to the detached runner process over a closed-immediately `stdin` pipe and forwarded only to `agentcy fresh-worker` via `AGENTCY_FRESH_JOIN_CODE` (which `agentcy fresh-worker` unsets immediately). The join code is never written to disk or passed in CLI arguments.
- **Cross-process lifecycle**: Because `agentcy` spawns a short-lived plugin process per MCP call (`capabilities`, `start`, `inspect`, `cancel`), `start` detaches the runner in its own session (`start_new_session=True`) and tracks its PID, PGID, deadline, status, and token counts in `0600` JSON files inside a `0700` state directory (`$AGENTCY_HOME/antigravity-runs` by default).

## Tests

```bash
pytest plugins/antigravity/tests
```
