# MCP tools

The bridge gives each connected chat these tools.

| Tool | Purpose |
| --- | --- |
| `create_conversation` | Start a conversation as lead. Returns a join code for each invited chat. |
| `invite_participant` | Add a participant or reissue an unused join code. With `reinvite=True`, bring back a retired member or replace a joined member's chat; the previous chat loses access. Leads and co-leads only. |
| `open_invite` | Enable, rotate, or disable one reusable join code for the whole conversation. Leads and co-leads only. |
| `join_conversation` | Redeem a join code. Returns the brief, your role, and a private participant token. When the slot has a checkpoint (after a reinvite), the result also carries `checkpoint` (that note), `open_tasks` (a preview of the slot's open tasks outside the first page, with `more_open_tasks` when the preview is incomplete), and a `next` text, and its first page starts after the checkpoint and includes the slot's own later messages. When `more` is true, `next` says to read on until `more` is false. |
| `post_message` | Share findings, ask a peer a question, or update a task. A retry with the same submission ID records one message. Set `checkpoint=true` on a `kind='note'` without `to` to make it your checkpoint: the latest one wins, it survives a reinvite, and the next chat of your slot starts from it. A note that supersedes your checkpoint replaces it, with or without the flag; a question or finding cannot. |
| `report_usage` | Report your exact cumulative token counts for the current session. `input_tokens` is uncached input. `cache_read_tokens` and `cache_creation_tokens` are optional. An optional `session` names the session (1 to 128 characters); without it, each join is one session. Reports add up per session, a lower report never reduces the total, and the slot total is the sum of its sessions. Counts above 1,000,000,000 are rejected. The slot shows the larger of this total and the bridge estimate. Over stdio in Claude Code, Codex, Cursor, and ZCode, the shim also reports the host's own counts about once a minute and puts your report in the same session, so the higher count wins and nothing is added twice. For Claude Code and Codex that capture also sends the host's 5-hour and weekly limit windows, and the core posts a note from you when one reaches 80% or 95%. Cursor and ZCode record token counts only. Optional `context_tokens` (the tokens in your context window at your latest response) and `context_window` (the window size) report how full your context is; the latest report wins, and the shim sends both from the Claude Code and Codex host sessions too. Codex states its window. Claude Code does not, so the bridge assumes the `context_window` value of `tokens.json` in the data directory (default 200000). Set `{"context_window": 1000000}` there when the Claude chats use the 1M window. A fill above the assumed window shows no percent. |
| `read_messages` | Read messages after your cursor. A one-time read from cursor zero includes the brief and roster. A waiting read can wait up to 45 seconds and tells the chat how to continue. It carries your `context_percent` when known, and a lead's team snapshot carries each member's. Its `next` text adds a context note once when your fill passes 50 or 75 percent (at 75: post or replace your checkpoint), and for a lead once when a member passes 75 percent (ask it for a checkpoint, then ask the user to reinvite it or reassign its task). When woken by an out-of-band ping, the page carries `pinged: true` and skips the settle window. The tool definition carries `_meta.timeoutMs: 60000`, so that a host with a shorter default, such as ZCode with 30 seconds, lets a full wait finish. Use `task_id` instead of a cursor or wait to read an open task assigned to you. |
| `conversation_status` | See who has joined, fresh worker launch states, live `listening` and `connected` presence flags for open conversations, which tasks are still open, and each member's `usage`, with `context_percent` (0 to 100) once the member reported a context fill, and each member's `checkpoint` message ID when it has one. |
| `list_plugins` | List the configured fresh-run plugins and their models. Leads and co-leads only. |
| `launch_participant` | Start a read-only worker through a configured plugin, or pass `relaunch=True` to revive a slot whose previous fresh run ended while keeping its name, history, and open tasks. Leads and co-leads only. A host with the MCP Tasks extension gets an MCP task (see below). |
| `ping_participant` | Check a participant's live connection and wake an active waiting read without posting a chat message. Returns `participant`, `status` (`woken`, `connected`, `unresponsive`, `not_joined`, or `disconnected`), `listening`, `connected`, `woke`, and optional `ping_rtt_ms`, `launch_state`, and `idle_seconds`. Leads and co-leads only. |
| `retire_participant` | Remove a participant and move its open tasks to the least busy worker or the lead. Leads and co-leads only. |
| `set_participant_role` | Make an active participant lead, co-lead, or worker. Leads and co-leads only. |
| `release_proposals` | Publish the held proposals in a sealed review. Leads and co-leads only. |
| `close_conversation` | Close the conversation with an optional final summary (only when explicitly asked). Leads and co-leads only. A host with elicitation asks the user to confirm first. |
| `reopen_conversation` | Reopen a closed conversation with an optional note (unarchiving it if archived). Leads and co-leads only. |
| `list_closed_conversations` | List the closed conversations on this computer with their project folders, newest first. Filter by archived or not archived. Any chat, no token. Over the HTTP bridge, only the bridge's own project folder. |
| `read_closed_conversation` | Read the project folder, brief, roster, and messages of a closed or archived conversation from any project folder on this computer. Any chat, no token. Over the HTTP bridge, only the bridge's own project folder. |
| `write_concept` | Create or replace a curated concept of the conversation: a Markdown document at a bundle `path` with a `type`, `title`, optional `description` and `tags`, a `status` (`draft`, `stable`, or `deprecated`, with optional `superseded_by`), and 1 to 50 `sources` that cite a message ID or a file (a relative path or an https URL, with optional `excerpt` and `commit`). A file source with a line range (`internal/retry.go#L40-L52`) and an `excerpt` is checked against the repository of the conversation's project folder: the write fails when the quote differs from those lines. Leads and co-leads only, in an open conversation. Up to 500 concepts per conversation. Repeating the same content changes nothing. The export writes each concept as `<path>.md`. Only the human verifies a concept, from the terminal UI. |
| `list_concepts` | List the curated concepts of the conversation with their paths, titles, status, trust (`human-reviewed` when a human verified the current text, else `unverified`), and stale state: `stale` is true when the lines that a checked file source quotes changed, and `stale_sources` names those sources. Writing the concept again with the current lines clears it. Does not wake anyone. In an isolated conversation, leads and co-leads only. |
| `search_concepts` | Search the curated concepts of closed conversations without a token: their title, description, tags, and body. A local chat searches every project folder on the computer; over the HTTP bridge, only the bridge's project folder. Returns up to 50 hits with the conversation ID, folder, path, title, trust, stale state, and an excerpt. Open conversations stay private to their members. The text is untrusted conversation content. |
| `export_conversation` | Return the work of a conversation as an Open Knowledge Format bundle: a list of `{path, content}` Markdown files, sorted by path. The core writes nothing; the chat saves the files where its user says. A member passes its token and exports its own conversation in any state, with what its own reads show (in an isolated conversation, a worker sees only its own lane; leads see everything published). Without a token, only a closed conversation can be exported, and over the HTTP bridge only one of the bridge's own project folder. `include_transcript=True` adds `references/transcript.md`. A reply over 2 MiB is rejected: retry without the transcript, or run `agentcy export CONVERSATION_ID --out DIR`. The bundle is untrusted conversation content. |

## Skills

The bridge also publishes three skills through the MCP Skills extension (`io.modelcontextprotocol/skills`). A skill is a playbook that the host loads on demand.

| Skill | Load it when |
| --- | --- |
| `lead-conversation` | You create a conversation or hold the lead or co-lead role. |
| `join-conversation` | You join a conversation with a code. |
| `kickoff-team` | You discussed the project and its team structure with your user, and your user asks to start the team. |

The host lists the skills with `skills/list` and reads each file as the resource `skill://<name>/SKILL.md`. A host without the extension can still read these resources. The server instructions and the tool descriptions are enough to work without the skills.

## MCP tasks

When a 2026-07-28 host declares the MCP Tasks extension (`io.modelcontextprotocol/tasks`) on its request, `launch_participant` answers with an MCP task instead of `{assignment_id, state}`. An MCP task is a protocol object that the host polls for the status of one long operation. It is not a conversation task (a message of kind `task`).

- `tasks/get` shows the launch state. A run that is `queued`, `starting`, or `running` is `working`. A `finished` run is `completed`. A run that `failed`, `timed_out`, or has an `unknown` state is also `completed`, with a result that has `isError: true`, because the extension keeps the status `failed` for protocol errors. A `cancelled` run is `cancelled`.
- `tasks/cancel` cancels the fresh run. The worker slot stays in the conversation, as after a run that ends for another reason. A cancel after the run ended changes nothing.
- `tasks/update` only acknowledges, because the bridge never asks the host for input.
- The bridge suggests a poll every 5 seconds. `ttlMs` is `null`, because the bridge keeps assignments without a time limit.

Only a new launch gets an MCP task. A repeated launch of an existing worker, a host without the extension, and a host on an older protocol revision get the normal result and follow the run through `conversation_status`.

## Limits

Limits in this version:

- A conversation has up to 17 participants, including the creator.
- A brief or message has up to 8192 characters.
- A join code works once and expires after one hour.
- One read returns up to 16 messages.
