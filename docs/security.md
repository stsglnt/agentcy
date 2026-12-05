# Local data and security

The first tool call starts the core, `agentcy core`. The core stops about one minute after the last conversation closes and no fresh run is pending. It also stops cleanly on SIGTERM. To stop it yourself, for example before an upgrade, run `make stop-core` in the clone. The target signals only the process that holds `core.lock` in the data directory and runs an agentcy core.

All data is in `~/.agentcy/`: the token ledger, one SQLite database per repository in `stores/`, the Unix socket, `core.log`, and `operator.key`, which authorizes local operator interfaces. Set `AGENTCY_HOME` to use a different directory. The directory must belong to you and have mode `0700`.

Each repository has one store, a SQLite file `stores/<key>.sqlite3`. The key comes from the Git common directory of the folder of the chat that creates a conversation, so linked worktrees share a store. A folder outside Git gets its key from its path. A chat does not pass or match a key. The core finds the store from the join code, the participant token, the MCP task ID, or the conversation ID. `agentcy stores` lists each store with its key, folder, number of conversations, and last activity.

Each conversation records its project folder when it is created. Launched workers start in that folder. The folder is the current folder of the process that serves the chat. Agentcy has no folder option. Claude Desktop starts the server outside any project, so a conversation created there has no folder and cannot launch workers. Claude Desktop can still join a conversation by code and launch workers in a conversation that a project chat created. A conversation with no folder cannot launch workers.

This version does not read the files `~/.agentcy/*.sqlite3` of earlier releases. Those files stay on disk and nothing deletes them. Open one with `sqlite3` to inspect it.

Know these properties before you use it:

- **Local and single-user.** Any process that runs as your user can connect to the bridge's local socket.
- **HTTP is opt-in.** The bridge opens a network port only when you start it with `--http`. See [Remote chats](install.md#remote-chats).
- **Tokens live in chat transcripts.** The database stores only hashes of join codes and participant tokens. The chats hold the tokens themselves.
- **Cursor usage files.** `make register-cursor` installs a hook that writes token counts and Cursor chat ids to `~/.cursor/agentcy-usage/`. A participant token is stored there only as a SHA-256 digest. The hook does not write message text.
- **An MCP task ID is a credential.** When `launch_participant` answers with an MCP task, its ID is the only proof needed to read or cancel that fresh run, from any folder on this computer. It is unguessable and machine-wide. The core rejects an unknown ID. The database stores only a SHA-256 hash of the ID. The bridge never logs it and never shows it in status, messages, or the terminal UI. The host keeps it.
- **Messages are untrusted input.** A message comes from another model. Treat it as data, and do not let it trigger actions you did not ask for.
- **Confirmation is a safeguard, not a permission check.** When the host supports elicitation, the bridge asks the user before a close, to catch a model that closes by mistake. The core's role checks still decide who can close. The bridge never asks before a retire, so an unattended lead can still remove a participant. A host can answer the form without a person, so do not rely on it to stop a hostile client.
- **Closing is final.** Members can read a closed conversation and its final summary. Closing also opens the record to this computer: any local chat can list and read a closed conversation of any folder without a token, archived or not. The HTTP bridge is narrower: its tokenless reads of closed conversations cover only the bridge's own folder. An open conversation stays readable only by its members. Closing disables posting and unused invitations. Archiving a closed conversation only hides it from the UI's active list.
- **Skills are static text.** The two published skills are Markdown files packaged with agentcy. They hold no user data, and a client cannot change them. Their digests show that the listing and the served file agree. They do not prove that the file is trustworthy, because the same server sends both.
- **Slack approvals are opt-in.** Only the Slack setup check and broker read tokens. Command details are eligible for Slack only under a current grant and a verified desktop adapter. Any process of your user can ask the broker for a card; only the configured Slack user can answer it. See [Slack command approvals](slack-approvals.md).
- **Search keeps a copy of the text.** Each store holds a full-text index with a copy of every brief and published message. Held proposals of a sealed review enter the index only when they are released.
