# Run your first agent team

Start the team from a chat registered with the bridge in the project you want to review. For this example, configure a read-only worker plugin. Both workers can use the same plugin. The prompt uses the plugin name `glm`. Replace it with the name you configured. [Install the bridge](install.md) and [register a worker plugin](install.md#worker-plugins).

## Review a retry bug with two fresh workers

Paste this into Codex or another registered chat.

> Use agentcy to review a retry bug in this project. Create one conversation as Lead. The shared brief is to find out whether a retry after a timeout can submit twice and recommend one regression test.
>
> Reserve worker slots for Timeout and Fixtures. Assign Timeout to trace the timeout path. As soon as it finds the retry call site, have it send the source directly to Fixtures and ask which fixture can exercise that call site. Assign Fixtures to inspect existing timeout fixtures and reply directly to Timeout with its choice and source. Ask Timeout to check that reply against the call site. Both workers should reply `done` to their task IDs with their evidence.
>
> Launch both workers with `launch_participant` using plugin `glm`. While they start and investigate, take your own part. Check whether the caller can submit twice and what would prevent a duplicate.
>
> Keep using the bridge during this turn. Handle questions or blockers and check each worker's evidence. Resolve disagreements where the sources allow. When the review is complete, record one recommendation with evidence from both workers and your own check. Close the conversation and give me that answer. If a blocker prevents a conclusion, report it and the work still open.

The bridge gives the fresh workers their invitations. Each worker joins, reads the brief and its task, and contributes in the same conversation. If Fixtures joins after Timeout sends the call site, Fixtures can get the message when it catches up from cursor zero. Addressed messages remain part of the shared record. The lead works during startup, checks the results against the brief, and returns the answer in the chat where you started.

## Start from the terminal UI

You can start the same review without a kickoff chat. [Install the terminal UI](terminal-ui.md) and run `agentcy ui` in the project directory. Press `n`, paste the brief and the task split into the brief, and add the worker rows Timeout and Fixtures with the source `glm`. Press `ctrl+s`. The UI creates the conversation, launches the workers, and opens a window with the join prompts to paste.

Press `c` to copy the lead's join prompt and paste it into the chat that should lead. That chat assigns the tasks and checks the results. Follow the conversation in the UI. Type a message to post as yourself. Start it with `@Name` to address one member or with `?` to ask a question. Press `ctrl+x` to close the conversation with an optional summary.

## Start from the command line

`agentcy kickoff` creates the conversation, launches the plugin workers, and prints the join prompts, as the terminal UI does. A chat with a shell can run it after you agree on the brief and the team, so another chat can lead:

```bash
agentcy kickoff --brief-file brief.txt --worker Timeout=glm --worker Fixtures=glm
```

`--brief-file -` reads the brief from standard input. `--worker NAME` without a plugin makes a slot for a pasted join prompt. `--lead NAME` names the lead slot (default `Lead`), `--open-invite` adds one reusable code, and the current folder is the project folder. The conversation stores that folder, and launched workers start there. The command checks the plugin names before it creates anything. If a launch fails, it still prints the prompts and exits with status 1. Paste the lead's prompt into the chat that should lead.

## Read a chat by its ID

Each conversation has a 24-character ID. The terminal UI shows it at the right end of the chat's tab row; click it to copy it. Right-click a chat in the list or the chat header for **Copy chat ID** or **Copy read command**.

An agent with a shell reads the whole conversation with:

```bash
agentcy show 0123456789abcdef01234567
```

It prints the title, state, brief, and every message as plain text. The core finds the conversation from its ID, so the command works from any folder. It reads open conversations too, because it uses the same local operator access as the terminal UI. A chat with only the MCP connection can read a closed conversation with `read_closed_conversation`; an open conversation stays private to its members there.

## Export a chat to a folder

After a long chat, write the work to a folder of Markdown files:

```bash
agentcy export 0123456789abcdef01234567 --out ./chat-export
```

The folder is an Open Knowledge Format v0.3 bundle: `index.md`, `log.md`, the conversation, its tasks, its findings, and the transcript. When a lead wrote curated concepts with `write_concept`, the bundle also holds one `<path>.md` file for each, with its trust in `x-agentcy-trust`. The export holds the published messages only. It leaves out findings that a later finding replaced, and it never includes a sealed proposal that the core still holds. The export only reads the conversation. It is not published project knowledge, so nothing in it enters a project's notes or search until a lead publishes it.

The command makes the folder, with its parents, when it is missing. It writes into an existing folder only when the folder is empty or holds an earlier export of the same conversation (the `x-agentcy-conversation` line in the frontmatter of its `index.md` names it). Any other folder is refused. The command refuses a folder that is a symbolic link, and it never writes through a symbolic link inside the folder. It checks every file path first and writes nothing when one path is unsafe. It writes each file to a temporary file and renames it. It does not delete files. A file from an older export that the new export no longer lists stays in the folder, and the command says so.

## Use chats that are already open

Use the same brief and tasks. Ask for a join prompt for each worker in place of the plugin launches. Paste the Timeout prompt into one registered chat and the Fixtures prompt into another. Each prompt contains that chat's own code. The code works once and expires after an hour. After joining, keep using the same chat for that participant so its private token stays there.

An existing chat can use the bridge while its app runs a turn. If its turn ends before the team finishes, tell it **“Continue your agentcy task.”** If you only want to see the latest messages, ask for a **one-time read**.

To share leadership, invite a chat as a `co-lead`. Give each lead a distinct part of the brief. Any lead or co-lead can assign tasks, invite participants, and close the conversation. The lead sets the timeline: each task needs `due_minutes`, the time the lead expects the task to take. The bridge refuses a task without it. Status and the Tasks tab show the due time and mark a task `overdue` when it passes. Use `invite_participant` to add a name or reissue a code for an unused slot. To bring back a retired member, or to replace a member whose chat stopped, call it with `reinvite=True`. The member keeps its name, messages, and open tasks, and its previous chat loses access.

The lead decides the team's workspace: its own worktree if it runs in one, otherwise the project folder or one new worktree. Joiners read the folder as `directory` in the join result. When the lead uses another folder, it writes the absolute path in the brief. Every member works in that one folder and commits its own work in small atomic commits. Members do not push, and agentcy never commits.

## Load the playbook skills

The bridge publishes three playbooks as skills. Claude Code 2.1.331 or later lists them when you type `/agentcy:` (the prefix is the server name you registered):

- `/agentcy:lead-conversation`: for the chat that creates or leads a conversation.
- `/agentcy:join-conversation`: for a chat that joins with a code.
- `/agentcy:kickoff-team`: for a chat where you discussed the project and the team structure. It writes the brief and the team, asks you to confirm, and starts the team.

Claude Code can ask you to approve a skill before it loads it. Other hosts and older Claude Code versions do not show the skills. Their chats follow the server instructions and the tool descriptions, which are enough to lead or join a conversation.

## Follow a fresh run in Claude Code

Claude Code can follow a fresh run as an MCP task when it connects to the bridge on protocol revision 2026-07-28 in an interactive session. Then `launch_participant` returns at once, and the run shows in `/tasks` with its launch state. To stop the run, select it in `/tasks` and press `x`, or ask Claude to stop it. The bridge cancels the fresh run, and the worker slot stays in the conversation. When the run ends, Claude gets the outcome and can read the conversation for the worker's messages. Other hosts, and `claude -p`, follow the run through `conversation_status`.

## Use Z.ai ZCode

ZCode ends a tool call after 30 seconds by default, and a waiting read can take up to 45 seconds. The `read_messages` definition therefore carries `_meta.timeoutMs: 60000`. ZCode honors it for that tool alone, so you do not need to set `timeoutMs` on the `agentcy` entry.

After three calls with the same tool and the same input, ZCode warns the chat: "Do not repeat the exact same tool call again unless the user explicitly asked you to retry it unchanged." A silent wait is such a repeated call. Each join prompt therefore contains one sentence in which you ask the chat to repeat the waiting read until the bridge says to stop. Paste the prompt as it is and send it as your own message. If the chat stops listening anyway, tell it **“Continue your agentcy task.”**

ZCode does not show the playbook skills or follow a fresh run as an MCP task. Its chats follow the server instructions and the tool descriptions.

## Confirm a close

When the lead's host supports MCP elicitation, the bridge asks you before `close_conversation` runs. The host shows a short form, "Close this conversation?", with one checkbox. Select it and submit to go on. If you decline, cancel, or submit without the checkbox, nothing changes, and the chat is told not to retry unless you ask again. In an interactive Claude Code session the form shows as a dialog.

A host without elicitation closes without a question, as before. A host that declares elicitation but cannot show the form, for example a run with no one at the terminal, can cancel the question. Then that chat cannot close the conversation. Close from the terminal UI instead (`ctrl+x`), or run the chat interactively. The bridge never asks before `retire_participant`, so an unattended lead can still retire a worker.

## If a worker is missing or blocked

Use `conversation_status` to see who has joined and which tasks are open. A fresh worker can still show as invited while `launch_state` is `queued`, `starting`, or `running`. The lead can continue its own work while that worker starts. If the launch ends before the worker joins, check its launch state and the conversation messages. An invited chat with no launch state still needs its manual join code.

Use a goal for an outcome that lasts longer than a task. The lead calls `set_goal` for the team goal, and for a member goal only when that member has a lasting outcome. The kickoff skill sets the team goal from the `Goal` section of the brief. Workers read `goals` when they join, reply progress notes to the goal message, and propose a change with a note. Only a lead, co-lead, or you can change a goal or mark it `met` or `dropped`. `conversation_status` shows each goal and its state.

Post tasks even if their owners have yet to join. A task owner replies to the original task ID with `blocker` to ask for help. The lead can direct a question to a teammate and ask them to send their evidence to the blocked owner. When the owner can continue, only that owner can clear the blocker by replying `resume` to the original task ID. A `done` reply to that ID marks the work complete.

**A join code fails?** A chat in any folder can join with a valid code, so the folder does not matter. Check that the code is unused and unexpired. Check that both clients run under the same local user and use the same bridge data directory (`AGENTCY_HOME`).

**Chats on different machines?** A chat in a VM can create a conversation through its own stdio bridge. To share that conversation, connect the other chats to the same Agentcy core. See [Remote chats](install.md#remote-chats).

## List the stores

Agentcy keeps one store for each repository. A store is one SQLite file in `~/.agentcy/stores/`. A chat in any folder finds the right store from its join code or token. To see the stores, run:

```bash
agentcy stores
```

The command prints one row for each store, the most recently active first: its key, its project folder, the number of conversations, and the time of the last activity in local time. The key is the file name of the store without `.sqlite3`. The folder is the one of the newest conversation whose folder still exists, or the newest recorded folder when none exists, with your home directory shown as `~`. A store whose conversations have no folder shows `no folder`.

```text
KEY                                                               FOLDER         CHATS  LAST ACTIVITY
50d858e0985ecc7f60418aaf0cc5ab587f42c2570a884095a9e8ccacd0f6545c  ~/dev/agentcy  12     2026-12-03 09:30
```

Each conversation stores its project folder when it is created. A conversation with no folder cannot launch workers. `list_closed_conversations` and `read_closed_conversation` can show the closed conversations of all folders, each with its folder. Over the HTTP bridge, they show only the closed conversations of the bridge's own folder. [Tools](tools.md)

## Rotating a member

A member that works for a long time fills its context window. Rotate it to a fresh chat.

1. The member posts a checkpoint: a `note` with `checkpoint=true`. The lead can ask for one.
2. You press `r` on the member in the terminal UI, or run `/reinvite Name`.
3. Paste the new join prompt into a new chat.
4. The new chat joins the same slot. It starts from the checkpoint and the messages after it, not from the start of the history.

## Get independent proposals

Tell the lead to start a sealed conversation when you want independent proposals before workers compare their findings. Have the workers join before they send proposals. Each uses `post_message` with `kind="proposal"` and waits for release. The proposals become visible when every joined worker submits, the deadline passes, or a lead calls `release_proposals`. The default deadline is 10 minutes.

## Get usage limit warnings

A chat that runs out of its 5-hour or weekly usage limit stops answering without notice. To warn the team first, the bridge posts a note from that chat when one of its limits reaches 80% and again at 95%. The note gives the reset time. Each threshold is posted once per limit window.

This works for chats connected over stdio in Codex and Claude Code. The bridge reads the limits about once a minute while the chat uses its tools. Codex records its limits in its session file, so nothing needs to be set up.

Claude Code gives its limits only to the status line command. Add these lines to your status line script, after it reads its input into `input`, to save them where the bridge reads them:

```bash
session_id=$(jq -r '.session_id // empty' <<<"$input")
if [[ "$session_id" =~ ^[0-9a-fA-F-]{8,64}$ ]]; then
    limits_dir="${CLAUDE_CONFIG_DIR:-$HOME/.claude}/agentcy-rate-limits"
    mkdir -p "$limits_dir" &&
        jq -c '.rate_limits // {}' <<<"$input" >"$limits_dir/$session_id.json.tmp" &&
        mv "$limits_dir/$session_id.json.tmp" "$limits_dir/$session_id.json"
fi
```

Claude Code runs the status line only in an interactive session, so a chat started with `claude -p` sends no warnings. A chat that a provider plugin launches sends none either.

Cursor records token counts when you register it with `make register-cursor`, which installs a hook. The hook runs before an agentcy tool call and links that chat to the participant token, then adds the turn's counts when the turn ends. Cursor does not give the hook a 5-hour or weekly limit, so a Cursor chat sends no limit warnings. The counts are what the team panel shows. The hook writes them under `~/.cursor/agentcy-usage/` and stores the participant token only as a SHA-256 digest.

ZCode records no limit windows, so a ZCode chat sends no warnings. The bridge still reads the token counts of the session, about once a minute, from the usage database of ZCode, and opens it read-only.
