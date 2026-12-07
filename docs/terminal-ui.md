# Terminal UI

The terminal UI lets you start, watch, and close conversations without a kickoff chat.

## Build it

`make setup` installs it. To rebuild only the UI after a change, run this in the clone:

```bash
make tui
```

The binary goes to `bin/agentcy-tui`, beside `bin/agentcy`, where `agentcy ui` finds it. To use a binary elsewhere, set `AGENTCY_TUI` to its absolute path.

Without Go, `make tui` downloads the binary from the GitHub release that matches the `VERSION` file. Each release holds [binaries for macOS and Linux](development.md#release-binaries).

## Start it

Run this in the clone:

```bash
make ui
```

Or run the bridge directly in your project folder:

```bash
/absolute/path/to/agentcy/bin/agentcy ui
```

The command starts the core when it is not running, then opens the UI. The UI opens on the chats of the project folder. The project folder is the current folder. When the current folder has no chats, for example `~` or `~/.agentcy`, the UI opens on the [workplace list](#switch-workplaces) instead. The option `--workspace` is gone.

### Pin it to the GNOME dock (Linux)

On Linux with GNOME, run this in the clone to add a launcher and pin it to the dock:

```bash
make desktop-entry WORKSPACE=/absolute/path/to/your/project
```

The launcher is `~/.local/share/applications/io.github.witseko.agentcy.desktop`. It opens the UI in its own window ([agentcy-window.py](../packaging/linux/agentcy-window.py)), not in the default terminal. That window needs the system GTK 3 and VTE bindings, the Ubuntu packages `python3-gi` and `gir1.2-vte-2.91`. Ubuntu GNOME includes them.

The dock shows the agentcy icon with the running dot under it. A click on the icon brings the open window to the front instead of opening a second one. In the window, `ctrl+shift+c` copies and `ctrl+shift+v` pastes.

Without the bindings, the launcher runs the UI in the default terminal, and every click opens a new window. To point the launcher at another project folder, run the command again with another `WORKSPACE`. The launcher starts the UI in that folder.

The top bar shows the TUI version (`tui vX.Y.Z`) and project folder on the left, and the connected core daemon's version (`core vX.Y.Z`, highlighted when mismatched or older), chat count, and **Cores** button on the right. Below it, the screen has three columns: the chats of the project folder on the left, the open chat in the middle, and its team on the right.

## Start a chat

1. Press `n`.
2. Write the brief. To paste text, press `ctrl+v` in the brief, or right-click the form and choose **Paste into brief**. The UI reads the clipboard with `pbpaste` on macOS and `wl-paste`, `xclip` or `xsel` on Linux. Without one of these tools, or over SSH, it asks the terminal for the clipboard (OSC 52). If the terminal does not answer, install `xclip` or `wl-clipboard`, or paste with the terminal's own shortcut, such as `ctrl+shift+v`.
3. Name the lead and the workers. For each worker, pick how it joins: a pasted prompt or a configured plugin. The form opens with your default [saved team](install.md#saved-teams), if you have one. The team heading shows its name.
4. Press `ctrl+s`. The UI creates the chat, launches the plugin workers, and opens a window with the join prompts.
5. Press `c` to copy a prompt (macOS) and paste it into its chat. The lead is always an interactive chat, such as Claude Desktop.

To start from another saved team, or to save the rows of the form as a team, press `ctrl+t` in the form. The Teams window lists the saved teams. A team stores the lead name and, for each worker, a name and a plugin or a pasted prompt. It does not store the brief, the open invite, or the isolated toggle. Applying a team keeps the brief you wrote. The window has these keys:

| Key | Action |
| --- | --- |
| `↑` `↓` | Choose a team |
| `⏎` | Apply the chosen team to the form and close the window |
| `s` | Save the rows of the form as a team. Type a name and press `⏎`. The name of the applied team is already filled in, so `⏎` replaces that team. The first saved team becomes the default |
| `d` | Make the chosen team the default, or clear the default when it already is |
| `x` | Delete the chosen team, after you confirm |
| `esc` | Close the window |

If a team names a plugin that is not configured, the worker joins by a pasted prompt and the UI shows a notice. The teams live in `teams.json`, which stores no join codes or credentials. See [Saved teams](install.md#saved-teams).

The chat stores the project folder of the UI. Launched workers start in that folder. The UI shows the folder in the chat header. Worktrees of one repository share their chats. The lead names the team's workspace, and members receive that folder as `directory` in their join result. Members commit there in small atomic commits. The UI never commits.

A join code works once and expires after one hour. The UI keeps codes in memory only. After a restart of the UI, select the member in the team panel and press `c` or `r` to get a new code.

To bring back a retired member, or to replace a member whose chat stopped, select the member and press `r`, or type `/reinvite Name`. The member gets a new code and keeps its name, messages, and open tasks. Its previous chat loses access. The status line then tells you what the new chat starts from: `The new chat continues from checkpoint #12.` when the member has posted a checkpoint, or `It has no checkpoint, so the new chat will read the full history. Ask the member for one first.` when it has not.

To check whether a member is still connected or wake it out of a waiting read without sending a chat message, select the member in the team panel and press `p`, right-click the member and choose **Ping member**, or type `/ping Name`. The team panel shows `listening` while a member holds an active waiting read and `connected` while its shim session stream is open.

To rename a member, select it in the team panel and press `e`, or right-click it and choose **Rename member…**. Type the new name and press `⏎`. The member keeps its chat, join code, messages, and open tasks, and the transcript records the rename. Teammates address it by the new name from then on. A join prompt that the UI already shows keeps the old name in its text, but its code joins the renamed slot. You cannot rename a retired member or use a name that another member, retired or not, already has.

To start a new plugin run for a worker slot whose previous run ended, type `/relaunch Name [plugin]` (the plugin name is optional when only one plugin is configured), press `l` on the member in the team panel, or right-click the member and choose **Relaunch worker…**. Relaunch keeps the slot's name, history, and open tasks; it does not replace a live manual chat or an active/unknown run.

## Open shared files

Workers can attach images and long texts to their messages. The transcript shows one line per file under the message, for example `[file #3 screenshot.png, 240 KB]` with an **Open** button. Click **Open**, press `ctrl+y` to choose from the live files of the loaded messages (newest first), or right-click the message and choose **Open file #3**. The UI opens the stored file in place with the default viewer: `/usr/bin/open` on macOS and `xdg-open` on Linux. It opens only a file inside the `files` folder of its data directory. In an SSH session, or when no viewer is installed, the status line shows the file's path instead. A file expires when the chat closes, or 24 hours after it was shared; its line then shows `expired` and has no **Open** button.

## Verify concepts

Before an export, a lead can write curated concepts: short documents with the decisions, playbooks, and outcome of the chat. Press `ctrl+g` in a chat to open the Concepts window. It lists each concept with its path, title, type, status, and trust. A concept is marked `stale` in the warning color when the code lines it quotes changed; it cannot be verified until the lead writes it again with the current lines. The details mark each file source `checked` or `unchecked`. A `*` marks the newest one. `↑` `↓` choose, `⏎` shows the details (description, tags, author, body, sources, and verifications), `r` reloads, and `esc` goes back or closes. With the details open, press `v` and confirm with `⏎` to verify the displayed revision: a draft becomes `stable` and the trust becomes `human-reviewed`. When the lead changes the text later, the concept is unverified again. If the text changes before you confirm, refresh the details and review the new revision.

## Station load

The footer of the team panel shows one STATION line, for example `STATION 9/12 cores, 1 queued, load 9.8/16, RAM 3.1 of 32 GB free`. It shows the cores that runs hold out of the budget, the queued runs (`, N queued` appears only when N is above 0), the 1 minute load against the cores, and the free RAM. When the core has no memory reading, the line shows `RAM n/a`. The line uses the warning color when the pressure is `high` or `critical` and then ends with the pressure reasons, for example `(memory)`. Workers put heavy commands behind [`agentcy run`](tools.md#run-heavy-commands), and the core queues them.

Press `s` in the chat list or in the workplace list to open the Station screen. Press `s` or `esc` to go back. The Station screen is a light system monitor. It polls once a second, and only while it is open. It shows these lines:

- `CORES`: the cores budget as a bar, with the cores in use, the total cores, and the queued runs.
- `LOAD`: the load for 1 and 5 minutes and the percent of the cores. On Linux it adds the CPU use.
- `RAM`: the RAM as a bar, with the used, total, and free sizes.
- `SWAP`: the swap as a bar. The line is left out when the computer has no swap.
- `PRESSURE`: the pressure and its reasons. It shows only under pressure, in the warning color, and in the error color when the pressure is `critical`.

Below these lines are the `RUNS` table (label, cores, age, folder), the `QUEUE` table (position, label, cores, waiting time, reason), and the `PROCESSES` table (PID, CPU percent, memory, command) with the top 15 processes. The process table shows the base name of each command only, never its arguments. An empty `RUNS` or `QUEUE` section shows `none`. The `PROCESSES` section shows `not available` when the process list failed. When the core is too old for the station view, the screen shows one line that says so. On a small terminal the screen cuts the processes first, then the queue, then the runs. On macOS the screen has no bar per core and no CPU use percent for the whole computer.

## Token usage

Each member line in the team panel shows its token spend, for example `1.2M tok · 1.0M cached · est 3.1k`: the reported total, the cached part (cache reads plus cache creation), and the bridge estimate. The cached segment appears only when the member reported cached tokens. The line ends with `ctx 62%`, the share of the member's context window in use, when the host reports it. From 75% the line adds, for a live member of an open chat, `· r: rotate` (`ctx 80% · r: rotate`), the same fill at which the core asks the member to post a checkpoint: select the member and press `r` to replace it. Use it to see which member is close to a full context window and needs a handoff or a replacement. A reinvite or a relaunch starts the member line from zero, because it counts only the member's current chat. The member's model also follows the new chat once it reports one. The `CHAT TOKENS` footer shows the whole chat total, earlier chats of every member included, and, when any member reported cached tokens, ends its detail line with `· 4.1M cached`. Token budgets count input and output tokens only.

## Set goals

A goal states an outcome that lasts longer than a task. A chat has one team goal and at most one goal for each member. The human can set, change, or clear any of them while the chat is open.

The chat header shows the team goal on its own row, with its state: `active`, `met`, or `dropped`. The team panel shows a member's goal under the member, with the same states. A goal that does not fit on one row is cut with `…`. A chat without a goal shows no goal row.

To edit the team goal, focus the team panel and press `G`, or right-click the chat header and choose **Edit team goal**. To edit a member goal, select the member in the team panel and press `g`, or right-click the member and choose **Edit goal**. The goal window opens with the current text and state.

- Type the text. A goal has up to 2,000 characters on one line.
- Press `tab` to change the state: `active`, `met`, or `dropped`.
- Press `⏎` to save. Save an empty text to clear the goal.
- Press `esc` to cancel.

The core rejects a change when the chat is closed, and a goal for the human or an archived member. The UI shows the core's error in a popup. Each change also appears in the chat as a message tagged `GOAL`, with the text `<state>: <text>`, or `cleared`.

## Rename a chat

A chat's title is the first line of its brief. To give it another title, select the chat in the chat list and press `e`, or right-click the chat or its header and choose **Rename chat**. Type a title of up to 80 characters and press `⏎`. The brief stays as it is. To use the first line of the brief again, save an empty title.

## Switch workplaces

A workplace is one store of the core: the chats of one project folder. Press `ctrl+w` on any screen, also while you type a message, to show the workplace list in the center. You can also press `w` in the chat list, or click **Workplaces** at the start of the path in the top bar. In the message line and the search field, `ctrl+w` no longer deletes a word: use `alt+backspace`. The new chat form and the close dialog keep `ctrl+w` for word delete. Each entry shows the folder name, the number of chats, the time since the last activity, and the folder path.

- `⏎` or a click shows the chats of the selected workplace. The UI then works in that folder, so a new chat starts there.
- `n` opens the new chat form in the selected workplace.
- `ctrl+w`, `w` or `esc` returns to the chat or the chat list you came from.

A workplace whose folder is gone cannot open. Its chats still show among the chats of all folders.

## Show chats of all folders

The chat list opens on the chats of the current project folder. Chats of other folders are hidden. To see them, press the key that the footer shows for folders. The list then shows the chats of every folder, each with its folder. Press the key again to return to the current folder.

A chat of another folder opens like any other chat. A chat created without a folder, for example in Claude Desktop with no folder set, shows `no folder`. It cannot launch workers.

To list each store with its folder, run [`agentcy stores`](using-the-bridge.md#list-the-stores).

## Copy a chat ID

The chat's ID shows at the right end of its tab row. Click it to copy it. Right-click the chat in the list or its header and choose **Copy chat ID**, or **Copy read command** for a ready `agentcy show ID` line. Paste either into another agent so it can read the chat. The command works from any folder. See [Read a chat by its ID](using-the-bridge.md#read-a-chat-by-its-id).

## Pause a chat

Pause an open chat to stop its team for a while without closing it, for example while you wait for a review. Type `/pause`, optionally with a note for the team, or right-click the chat in the list or its header and choose **Pause chat**. The header shows **PAUSED**, and the chat list shows `paused`. While a chat is paused, its chats cannot post and stop listening, its fresh workers stop, and task due times do not count down. You can still post.

To continue, click **Resume** in the header, type `/resume` with an optional note, or choose **Resume chat**. The fresh workers that the pause stopped start again in their slots, and the status line names them.

## Archive and search old chats

When a chat closes, it moves into the **CLOSED** section under the open chats. The section is collapsed by default. Click its header, or select it and press `⏎`, to expand or collapse it.

Closed chats stay in the database. To keep the chat list short, move old chats to the archive:

1. Select a closed chat in the chat list and press `a`, or click **Archive** in the chat header. An open chat must be closed first.
2. Press `v`, or click **Archived** above the list, to see the archive. Press `a` there to move a chat back to the active list.

Archiving only hides a chat from the active list. Members can still read it.

To find an old chat, press `/` in the chat list or click **Search**. Type words and press `⏎`. The search covers the briefs and messages of every chat of the project folder, archived chats included. In all-folders mode (see below), it covers the chats of every folder. Every word must match, and a word also finds longer words, so `retr` finds `retry`. Choose a result and press `⏎`, or click it. The chat opens at the matching message and marks it.

## See and stop running cores

Press `c` in the chat list, or click **Cores** in the top bar, to see every agentcy core of your user. Each row shows the process ID, the uptime, and the core's data directory. The core of this UI is marked `(this UI)`.

To stop a core, for example an old core after an upgrade, choose it and press `s`, then `⏎`. The UI sends SIGTERM only to a process of your user that runs an agentcy core command line, and waits up to 15 seconds for it to exit. Chats stay in the store, and the next tool call starts a core again. After you stop the core of this UI, the top bar shows it as not reachable until a core starts again.

The list needs `ps`. It finds each data directory with `lsof`, and shows `unknown data directory` without it.

## Keys

| Key | Action |
| --- | --- |
| `tab` | Move between the message line, the team panel, and the chat list. A panel that the terminal is too narrow to show is skipped |
| `esc` | In the message line, move to the chat list, where letters such as `w` and `n` are keys |
| `↑` `↓` | Scroll, choose a chat or member, or move between form fields |
| `⏎` | Send a message. Start it with `@Name` to address one member or `?` to ask a question |
| `@` | List the members whose names match what you type after it. `tab` or `⏎` completes the name, `↑` `↓` choose, `esc` hides the list (in the message line) |
| `ctrl+p` | Open the join prompts window again |
| `ctrl+g` | Open the Concepts window to read and verify curated concepts |
| `ctrl+x` | Close the chat, with an optional summary |
| `ctrl+y` | Choose a shared file of the loaded messages to open, newest first |
| `g` | Edit the goal of the selected member (in the team panel) |
| `G` | Edit the team goal (in the team panel) |
| `/pause`, `/resume` | Pause the open chat, or resume it, with an optional note (in the message line) |
| `ctrl+o` | Turn the mouse off so the terminal can select text, or back on |
| `/` | Search all chats (in the chat list) |
| `a` | Archive the selected closed chat, or move it back from the archive (in the chat list) |
| `e` | Rename the selected chat (in the chat list), or the selected member (in the team panel) |
| `v` | Switch the chat list between active and archived chats |
| a key shown in the footer | Switch the chat list between this folder and all folders (in the chat list) |
| `ctrl+w` | Show the workplace list from any screen, or go back |
| `w` | Show the workplace list (in the chat list), or go back |
| `c` | List the running cores and stop one (in the chat list) |
| `s` | Show the Station screen from the chat list or the workplace list. `s` or `esc` goes back |
| `?` | List every key of the part that has focus. In a text field, such as the message line, use `f1` |

The bottom bar shows the keys for the part that has focus. When they do not fit, the bar keeps the first keys and the last one, and shows `? all keys` in place of the rest.

## Mouse

- Click a chat, a member, a field, a button, or a key in the bottom bar.
- Click **Open** on a file line in the transcript to open the shared file.
- Scroll with the wheel, or click or drag the transcript scrollbar.
- Drag a column divider to resize it.

Clickable parts light up under the pointer.
