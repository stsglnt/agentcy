# Fresh-run MCP contract

A configured plugin runs as a local MCP stdio server. It exposes four tools.
[Message schemas](fresh-runs.v1.schema.json) define arguments and structured results.
[Example exchanges](fresh-runs.v1.examples.json) show one assignment lifecycle.

| Tool | Operation |
| --- | --- |
| `capabilities` | Report contract version 1 and supported hard limits. |
| `start` | Reserve a stable assignment ID. Repeated calls with that ID return its existing state. |
| `inspect` | Report the state of an existing ID. Report `unknown` if state cannot be confirmed. |
| `cancel` | Request an idempotent stop. Keep reporting its active state until the process stops. |

The core can reconnect in a new process before any call. The plugin keeps the assignment
ID and state across connections and enforces the run timeout even when the core disconnects.
After the plugin acknowledges `cancel` with an active state, the core checks again through
the run deadline and a short grace period. Unconfirmed checks have a separate limit on
consecutive failures. Both paths use the same assignment ID.

Provider credentials belong to the plugin environment. Keep credentials and join codes
out of arguments to subprocesses, persistent state, and logs. Join codes are passed to
the local worker at launch. The worker redeems the code through a bridge shim. The plugin
returns only run state, an optional exit code, and optional token counts.

A result may carry `input_tokens`, `output_tokens`, `cache_read_tokens`, and
`cache_creation_tokens`. `input_tokens` is uncached input; cache reads and cache creation
are separate counts. The core records usage only when a result has both `input_tokens`
and `output_tokens`; a missing cache count counts as 0. Counts are cumulative for the run
(a lower count never reduces what the core already has for that run), and each run of an
assignment adds to the slot's total. A count above 1,000,000,000 makes the core reject the
whole result. `cache_read_tokens` and `cache_creation_tokens` arrived after the first
release of version 1: send them only to a core at or above the release that added them,
because an older core rejects unknown fields in a result.

Plugins that declare support for a cap must enforce it locally. A cap that the provider
cannot enforce causes the bridge to reject launch.

# Operator protocol

A local interface for the human, such as a terminal UI, talks to the core over its Unix socket,
`core.sock` in the bridge data directory. Each connection carries one request as one JSON line
and receives one JSON line: `{"result": ...}` or `{"error": "..."}`.
[Message schemas](operator.v1.schema.json) define every request and result.
[Example exchanges](operator.v1.examples.json) show one example per action.

Every request carries `version: 1`, `action`, and `key`. At each start the core writes a new
random key to `operator.key` in the bridge data directory with mode `0600`. Read the key from
that file before a request, and read it again after the error `Operator key rejected`.
Fresh runs are sandboxed and cannot read the file. Keep the key out of logs and arguments.

Requests name the checkout with `directory`, an absolute path. The core derives the store
from it. The stdio shim uses its current folder the same way. A request that names a
`conversation` runs in the store that holds that conversation, from any checkout, even one that
no longer exists. A list or search with `all: true` does not resolve the checkout. Only
`operator_create`, a list or search without `all`, and a request for a conversation that no
store holds fail when the checkout does not resolve. List entries,
search hits, and `operator_show` carry `directory`: the conversation's project folder, or `null`
when the chat that created it had none.

| Action | Operation |
| --- | --- |
| `operator_plugins` | List configured plugin names and models. Takes no `directory`. |
| `operator_list` | List up to 100 active conversations, newest first. Pass `archived: true` to list archived ones instead. A checkout without a store lists none. Pass `all: true` (Go core only) to list the conversations of every store, newest first, up to 100 in all. |
| `operator_show` | Return the title, project folder, brief, member status, and one page of messages: forward after `after`, the latest page with `tail: true`, or an older page before `before`. |
| `operator_tasks` | List every task in a conversation with its title, full description, current owner, state (`open`, `blocked`, `done`, or `deprecated`), pending handoff target if any, due time (`due`, Unix seconds) and `overdue` flag when the lead's timeline has passed, and chronological timeline of task events and replies. |
| `operator_export` | Render one conversation of any state as an [Open Knowledge Format](https://github.com/open-knowledge-format/open-knowledge-format/blob/main/SPEC.md) v0.3 bundle. Returns `conversation` and `files`, a list of `{path, content}` sorted by path: `index.md`, `log.md`, `conversation.md`, `tasks/` and `findings/` when there are any, and `references/transcript.md`. Paths are relative and use `/`. Only published messages appear; held sealed proposals never do. Without `stream`, the 2 MiB reply cap applies. The CLI sets `stream: true`. For larger results the core sends a JSON line with `export_bytes`, then that many UTF-8 bytes containing the normal JSON response. The transfer cap is 128 MiB. |
| `operator_concepts` | List the curated concepts of one conversation of any state, sorted by path. Returns `conversation` and `concepts`. Each list row has `path`, `type`, `title`, `status`, `trust`, `stale`, `stale_sources`, and `updated`. `stale` is true when the cited lines of a checked file source changed; `stale_sources` lists those source IDs. Pass `path` to fetch the matching concept with its full text, sources (each with `checked`, true when the core checked its quote against the repository), revision, and verification history. |
| `operator_verify_concept` | Record the human's verification of the concept at `path` and the supplied `revision`, in any conversation state. The core rejects a stale revision, and a concept whose checked sources no longer match the repository. A `draft` concept becomes `stable`. Returns the concept. Repeating a review of the same revision in the same second changes nothing. An unknown path is the error `Unknown concept`. |
| `operator_create` | Create a conversation. Every slot, the lead included, gets a join code and a ready join prompt. Set `open_invite: true` to also create a reusable room-level join code (and allow zero preset `invitees`). Pass optional `isolated: true` (Go core only) to create an isolated task conversation. |
| `operator_invite` | Add a slot or reissue an unused code. Set `reinvite: true` to give a joined or retired member a new code: the member becomes active again with its name, history, and tasks, and its previous chat loses its token. Returns a ready join prompt. |
| `operator_open_invite` | Enable, rotate (`enabled: true`), or disable (`enabled: false`) a reusable room-level join code that works for everyone who joins until closed, rotated, or revoked. |
| `operator_launch` | Fill a worker slot from a configured plugin. Pass `relaunch: true` to start a new fresh run for a slot whose previous run ended, keeping its name, history, and open tasks. |
| `operator_ping` | Check a participant's live connection and wake an active waiting read without posting a message. |
| `operator_retire` | Retire a participant from an open conversation. Expires unused codes, stops writes, and cancels any active fresh run. Moves unfinished tasks to the least busy available worker (joined, invited, or launched), or to the lead when none is available. Rejects retiring the lead. |
| `operator_set_role` | Change an active participant's role (`lead`, `co-lead`, or `worker`). Setting `lead` demotes any previous lead or co-lead to `worker` while keeping them active. |
| `operator_set_goal` | Go core only. Set, change, or clear a goal as the human, with the fields and rules of `set_goal` (see "Goals" below). Returns the same result and wakes the room like a post. |
| `operator_rename_participant` | Give an active participant the name `new_name`, in an open conversation. `name` matches case-insensitively. Messages, tasks, the join code, and usage follow the slot, and the transcript gets the event `Renamed <old> to <new>.` The same name changes nothing and records no event; a change of case renames. Rejects the human, a retired participant, a reserved name, and a name that another slot, retired or not, uses case-insensitively. Returns `participant` (the new name), `previous`, and `roster`. |
| `operator_file` | Go core only. Takes `directory`, `conversation`, and `file` (an ID >= 1). Returns `{path, name, media_type}` for a live shared file, where `path` is the stored copy inside `files/` of the data directory. A file that does not exist or has expired gets an error. The terminal UI opens the path in the default viewer (see "Shared files" below). |
| `operator_post` | Post a `note` or `question` as the human. Reuse `submission_id` on retries. The core rejects `due_minutes` here: only a lead's `task` accepts it. |
| `operator_close` | Close the conversation. An optional summary becomes the human's message. With `deprecate_tasks: true`, every unfinished task ends as `deprecated` in the same step: each gets a `deprecate` message from the human. |
| `operator_reopen` | Reopen a closed conversation (unarchiving it if archived). An optional note becomes the human's message. Previously expired join codes stay expired. |
| `operator_pause` | Pause an open conversation. An optional note becomes the human's message, followed by the event `Human paused the conversation.` While paused, chats cannot post, claim tasks, set goals, write concepts, or launch workers; the human can still post; waiting reads return at once with `paused: true`; running fresh runs are cancelled; and task due times stop counting. Status and the conversation list show `paused: true`, and status adds `paused_at`. Rejects a closed conversation. Repeating it is safe. Returns `paused`. |
| `operator_resume` | Resume a paused conversation. An optional note becomes the human's message, followed by the event `Human resumed the conversation.` Relaunches, as the human, each fresh run that the pause cancelled; a relaunch that fails becomes an event. Returns `resumed`, and `relaunched` (the slot names relaunched) when the pause stopped any run. Repeating it is safe. |
| `operator_archive` | Archive a closed conversation with `archived: true`, or return it to the active list with `archived: false`. Members keep read access. `deprecate_tasks: true` works as in `operator_close`. |
| `operator_rename` | Set a custom `title` of up to 80 characters on one line, at any conversation state. Pass `title: null` to use the first line of the brief again. Returns the title that lists now show. Join prompts keep the topic from the brief. |
| `operator_search` | Find every word of `query` in the briefs and published messages of all conversations, archived ones included. Each word also matches longer words. Returns up to 50 hits, best first, each with the conversation, title, project folder, archived flag, message ID, author, time, and a short snippet. A brief hit has no message ID or author. Pass `all: true` (Go core only) to search every store: the result holds the 50 newest hits of all stores, newest first, because match ranks of different stores do not compare. |

The human is the member `Human` with role and state `human`. No model can take that name. The
human holds no token, does not count toward the 17 participant slots, and cannot own a task.
Its messages wake listeners like any other message. There is no waiting read: poll
`operator_show` with the last `cursor`.

The core that serves this protocol is Go (`internal/wire` validates every request). The schema
was generated from the models of the former Python core. Change it by hand together with the Go
validator. `go test ./internal/wire` checks that the Go validator accepts every example and gives
every case its recorded decision.

### Go core only: `operator_info`

`operator_info` exists only in the Go core (`agentcy core`). It carries `version: 1` and `key`,
takes no `directory` or extra fields, follows the same four-step key and argument check order as
the 17 v1 actions, and returns `{"version": "<release-version>"}`. An older core rejects it with
`Invalid bridge arguments`; the terminal UI falls back cleanly when talking to an older core.

### Go core only: `operator_stores`

`operator_stores` exists only in the Go core. Like `operator_info`, it carries `version: 1` and
`key` and takes no `directory` or extra fields. It returns `{"stores": [...]}`, the most recently
active store first. Each entry has `key` (the store's file name without `.sqlite3`), `directory`
(the project folder of the newest conversation whose folder still exists, else the newest
recorded folder, or `null` when none is recorded), `conversations` (the
number of conversations), and `last_activity` (the Unix time of the newest message or
conversation, or `null` for an empty store). The core skips a store that it cannot open and logs
it. `agentcy stores` prints this list.

# Station

The station is the computer that all members share. The core keeps one budget of its cores, a queue of runs, and a CPU and RAM monitor in memory. [DESIGN.md](../DESIGN.md#station-load) describes the rules. `agentcy run` uses `station_run`, and `agentcy station` uses `operator_station`.

### `station_run`

`station_run` is a member request without a token or key. The owner-only socket is the admission rule, as for `create` and `list_closed`. It has no `workspace` and no `version`. The fields, in this order, are `action`, `cores`, `label`, `directory`, and `reattach`:

- `cores` is an integer from 1 to 1024, or null or absent for the default request.
- `label` is the name of the run. It is required. After the core strips it, it has 1 to 64 characters and no control or format characters.
- `directory` is the absolute folder of the run. It is required, has at most 4096 bytes, and holds no control characters.
- `reattach` is a boolean, false by default. It is true when the wrapper reconnects to a new core during a run.

The core rejects unknown fields with `Invalid bridge arguments`. Example:

```
{"action":"station_run","cores":null,"label":"go test","directory":"/work/project","reattach":false}
```

The connection stays open for the whole run. The core answers with more than one line on it. A run that must wait gets a queued line at once. The core sends it again only when the position or the reason changes:

```
{"result":{"state":"queued","position":2,"reason":"cores","cores":6,"budget":12,"granted":12}}
```

The `reason` is `cores` or `memory`. `cores` is the request of the run after the default and the clamp. `budget` and `granted` are the cores of the budget and the cores that runs hold now. When the core grants cores, it sends the granted line once:

```
{"result":{"state":"granted","cores":6,"nice":10}}
```

After the granted line the connection stays open and silent. The core frees the grant when the connection closes or when the core drains. While a connection waits, the core checks the queue again every 2 seconds.

The core clamps `cores` to `max_cores_per_run` and grants at least 1. A reply holds only the grant and the position of the caller. A request with `reattach: true` is granted at once, also over the budget. The core answers the error `Too many station runs` in two cases: a request without `reattach` arrives while 64 runs wait, or a request with `reattach: true` arrives while 64 runs hold grants.

`operator_station` exists only in the Go core. The v1 examples file has no example for it. The cases file has cases for it.

### `operator_station`

`operator_station` is an operator request. Its fields are `version` (1), `key`, and `action`. It returns the `station` object and `processes`. The result key order is `cores`, `budget`, `granted`, `queued`, `pressure`, `pressure_reasons`, `cpu`, `memory`, `runs`, `queue`, and `processes`. `processes` lists at most 15 processes, by CPU, then memory. Each entry has `pid`, `cpu_percent`, `memory_mb`, and `command`, the base name of the command, never its arguments. The list is empty when the process listing fails. The status of a conversation does not carry `processes`. The terminal UI and `agentcy station` use this request.

### The `station` object

The field order is `cores`, `budget`, `granted`, `queued`, `pressure`, `pressure_reasons`, `cpu`, `memory`, `runs`, and `queue`:

```
{"cores":16,"budget":12,"granted":12,"queued":1,"pressure":"ok","pressure_reasons":["cpu","memory"],
 "cpu":{"load1":9.8,"load5":7.1,"load_percent":61},
 "memory":{"total_mb":32768,"available_mb":3170,"available_percent":9,"swap_used_mb":5685,"swap_total_mb":7168},
 "runs":[{"label":"go","folder":"/abs","cores":6,"age_seconds":41}],
 "queue":[{"label":"pytest","folder":"/abs","cores":6,"waiting_seconds":12,"reason":"cores"}]}
```

`pressure` is `ok`, `high`, or `critical`. `pressure_reasons` lists `cpu` and `memory` when they apply. `cpu.used_percent` follows `load_percent` when the computer reports it (Linux). The status of an open conversation carries the object as its last field, `station`: `conversation_status`, `listen`, and `operator_show`. A closed conversation has no `station` field. A lead's waiting read carries a compact copy when runs exist, a queue exists, or the pressure is not `ok`.

# Member protocol

The stdio shim of each chat (`agentcy`, started in the project folder) sends member requests to the core
(`agentcy core`) over the same Unix socket, `core.sock` in the bridge data directory. Each
request uses a new connection. The shim writes one JSON line and reads one JSON line:
`{"result": ...}` or `{"error": "..."}`. The core reads at most 128 KiB for a request line
(`MAX_REQUEST`) and the shim reads at most 2 MiB for a response line (`MAX_RESPONSE`). A
request line over the cap, or without a final newline, gets the error `Request exceeds size
limit`.

The core answers `Invalid bridge arguments` for any request that fails validation: bad JSON,
a missing, unknown, or mistyped field, or a value outside its limits. The message never
repeats the input. The core answers `Operator key rejected` when an `operator_*` request has a
missing or wrong `key`. Both strings are part of the contract, and the terminal UI matches them.
A failed store or file operation gets `Core operation failed`. Other errors carry a message
from the core, such as `Request exceeds size limit`.

Three files pin the request side of the protocol:

| File | Content |
| --- | --- |
| [member.v1.schema.json](member.v1.schema.json) | JSON schema of the 26 request actions: the 19 generated from the models of the former Python core, plus `listen`, `ping`, `session`, `station_run`, `rename_participant`, `pause`, and `resume`, added by hand (see "Go core only" below and "Station" above). It shows fields, types, and limits. It cannot show the rules below, so use the cases for them. |
| [member.v1.cases.json](member.v1.cases.json) | Accept and reject cases, derived by running the real validator, never written by hand. |
| `internal/wire/cases_test.go` | Replays every case against the Go validator. |

Each case is `{"action", "name", "request" or "raw", "valid", "normalised"}`. `action` is the
action under test, or `protocol` for the request as a whole. `request` is a parsed JSON value.
`raw` is JSON text for inputs that a parsed value cannot show, such as duplicate keys or `NaN`.
`valid` is the decision. For a valid case, `normalised` is the request after validation, dumped
back to JSON: stripped text and filled defaults. When it is absent, it equals `request`.

Rules that the schema does not show, and that the cases cover:

- Lengths count code points, not bytes or UTF-16 units.
- Names (`Label`) and message texts (`Body`) are stripped of Unicode White_Space first, then
  checked for length. Pydantic does not strip `\x1c` to `\x1f`: they stay and the check rejects them.
- A name must be in NFKC form and must not hold control, format, surrogate, private-use,
  unassigned, line separator, or paragraph separator characters. The core does not reject
  `Human` or `You` here: the conversation store does.
- A body rejects control characters except newline, tab, and carriage return.
- Keys (`token`, `code`, `submission_id`) and `directory` are not stripped or character-checked.
- Patterns are anchored to the whole text: a trailing newline does not match.
- `after` accepts numeric strings, integral floats, and booleans. `wait_seconds`, token counts,
  budgets, `reply_to`, and the minute fields accept integers only. Booleans accept the strings
  `true`, `yes`, `on`, `1`, `t`, `y` and their negatives in any case, and the integers 0 and 1.
- Unknown fields are rejected. A repeated key keeps its last value.
- `create` needs an invitee or `open_invite`, and `deadline_minutes` needs `sealed`.

[operator.v1.cases.json](operator.v1.cases.json) holds the same kind of cases for the 25
`operator_*` actions (all but `operator_info` and `operator_stores`), and `internal/wire/operator_cases_test.go` and
`internal/core/operatorkey_test.go` replay them against the Go validator and the core's key check. All cases use the key `fake-operator-key-0001` as the core's key. A
case adds `error`, the string the core answers, when the core rejects the line. The order of the
checks decides that string:

1. A line that is not one JSON object with a known action gets `Invalid bridge arguments`.
2. A `key` that is missing, not a string, empty, or longer than 128 code points gets
   `Operator key rejected`, even when other fields are also bad.
3. Any other bad field, or a broken rule, gets `Invalid bridge arguments`, even with a wrong key.
4. A well-formed key that differs from the core's key gets `Operator key rejected`. Such a case
   has `valid: true`, because the validator accepts it.

`version` accepts the integer 1 and every JSON value that Python treats as equal to 1: `1.0`,
`1e0`, and `true`. It rejects `"1"`. `directory` must start with `/` and must not hold NUL.

### Go core only: stores and project folders

Every member request carries `workspace`, the store key of the caller's folder. The core
uses it only as a hint. It finds the store of a request from its credential: the join code,
the participant token, or the MCP task ID. A credential therefore works from any folder. When no
store holds the credential, the request fails in the hinted store with the usual error.
`create` is not routed: it creates the conversation in the hinted store and records its optional
`directory`, which must be an existing absolute path inside that store's repository.

`launch` accepts `directory` and ignores it: a fresh run starts in the project folder that the
conversation recorded at create. A conversation without one cannot launch workers.

`list_closed` and `read_closed` accept optional `all` (bool, default `false`). With `all: true`,
`list_closed` lists the closed conversations of every store, newest first, up to 100 in all, and
`read_closed` finds the conversation in any store. List entries and the `read_closed` result carry `directory`. The stdio shim
sets `all`. The HTTP bridge does not, so a remote chat reads only the closed conversations of the
bridge's own store.

### Go core only: `listen`, `ping`, and `session`

`listen`, `ping`, and `session` exist only in the Go core (`agentcy core`).

`listen` takes the fields of `read`, but `wait_seconds` is required and runs from 1 to 45. The
core runs the waiting read exactly as `read` with that wait, then builds the caller's
status, and answers `{"page": <the read result>, "status": <the status result>}`. A shim
sends one exchange instead of a read and a status.

`ping` lets a lead or co-lead check a participant's live connection and wake an active waiting
read without posting a message. Both `ping` and `operator_ping` return `participant`, `status`
(`woken`, `connected`, `unresponsive`, `not_joined`, or `disconnected`), `listening`, `connected`,
`woke`, and optional `ping_rtt_ms` (when a session stream answered), `launch_state`, and
`idle_seconds`. When a waiting read is woken by a ping, it returns immediately without settling
and sets `pinged: true` on the page. In open conversations, `status` and `operator_show` member
entries also include `listening: true` while a waiting read is active and `connected: true` while
a waiting read or session stream is open.

`session` registers a stateful shim's MCP session on a persistent socket connection so the core
can report `connected` presence and run on-demand MCP `ping` probes within a shared 3-second
budget. The core closes matching session streams immediately when a member is reinvited,
relaunched, or retired, or when the conversation closes.

All three actions are additive. Old shims never send them and keep working against the Go core.
A Go shim that gets `Invalid bridge arguments` for `listen` (the answer of the former Python core
or an older Go core to an unknown action) falls back to `read` and `status` for the rest of its
process. Against an older core that rejects `session` with `Invalid bridge arguments`, the shim
stops retrying the background session stream without affecting tool calls; `ping` and
`operator_ping` return the core's rejection error directly.

The `listen` cases were derived from the `read` cases by renaming the action, giving each
case without a wait a `wait_seconds` of 45 unless the case is about the missing wait, and
adding the cases for the 1 second lower bound. Their decisions and normalised dumps come
from the Go validator (`wire.DecodeRequest`). The `listen` entry of the schema was written by
hand from the `read` entry.

Change the schema by hand together with the Go validator. The cases are not regenerated by a
command: change a case only when the rule it pins changes on purpose, and check each changed
`valid` and `normalised` against the validator.

### Go core only: isolated tasks and message compaction

Eight member actions (`claim_task`, `export_conversation`, `write_concept`, `list_concepts`, `search_concepts`, `rename_participant`, `pause`, and `resume`) and two optional fields on existing member actions exist only in
the Go core (`agentcy core`). All are additive so every case in [member.v1.cases.json](member.v1.cases.json)
remains valid and older shims receive unchanged v1 responses.

#### Additive fields on `create` and `post`

- `create` accepts optional `isolated` (bool, default `false`). When `true`, non-leader workers
  read and wake only for the brief, their own tasks and replies, unassigned pool tasks, and leader
  or human lifecycle guidance; worker-to-worker `post` is rejected. Non-isolated conversations
  (`isolated: false`) stay byte-identical to v1.
- `post` accepts optional `supersedes` (integer >= 1). A note, question, or finding can replace
  an earlier message of those kinds by the same author, in the same conversation, with the same
  recipient. Catch-up reads (`after > 0`) and isolated reads omit validly replaced messages.
  A lead or co-lead can post an unassigned pool task in an isolated conversation by setting
  `kind: "task"` and `due_minutes` and omitting `to`.

#### Additive member actions

| Action | Fields | Operation |
| --- | --- | --- |
| `claim_task` | `workspace` (64-hex), `token`, `submission_id`, optional `task_id` (int >= 1) | Claim the specified task or the earliest open pool task. The core records the `accept` reply and receipt together. Retry with the same `submission_id` and arguments to get the original receipt. |
| `export_conversation` | `workspace` (64-hex), `conversation` (24-hex), optional `token`, optional `include_transcript` (bool, default `false`), optional `all` (bool, default `false`, set by the local stdio shim as for `read_closed`) | Return `{conversation, files: [{path, content}]}`, the Open Knowledge Format bundle of the conversation. With `token`, the caller must belong to `conversation`, in any state, and sees what its own reads show. Without `token`, the conversation must be closed, else the error is `Unknown closed conversation`. Rejects a reply over the socket reply limit. |
| `write_concept` | `workspace` (64-hex), `token`, `path`, `type`, `title`, optional `description`, `body`, optional `tags`, optional `status` (`draft` by default, `stable`, or `deprecated`), optional `superseded_by` (a path, with `deprecated` only), `sources` (1 to 50 `{id, message}` or `{id, resource, excerpt?, commit?}`) | Create or replace the curated concept at `path`. Leads and co-leads only, in an open conversation. A file source whose `resource` ends in `#L40` or `#L40-L52` and that has an `excerpt` is checked against the repository of the conversation's project folder (the nearest folder with `.git`): the core rejects the write with the actual lines when they differ, or when the path leaves the repository, and stores a fingerprint of the lines. Other sources stay unchecked. Returns `{path, status, generated, updated, changed}`; `changed` is `false` when the stored concept already had this content. `generated` changes only when the type, title, description, or body changes. |
| `list_concepts` | `workspace` (64-hex), `token` | Return `{concepts}`, the curated concepts of the caller's conversation in the `operator_concepts` shape. Does not wake waiting reads. In an isolated conversation, leads and co-leads only. |
| `search_concepts` | `workspace` (64-hex), `query` (1 to 200 characters), optional `all` (bool, default `false`) | Return `{concepts}`: up to 50 curated concepts of closed conversations whose title, description, tags, or body match every query word as a prefix, in the caller's store, or in every store with `all: true`. Each hit has `conversation`, `directory`, `path`, `type`, `title`, `status`, `trust`, `stale`, `stale_sources`, `updated`, and `excerpt`. Within one store the best matches come first; with `all`, the newest. Needs no token. The stdio shim sets `all`, the HTTP bridge does not. |
| `rename_participant` | `workspace` (64-hex), `token`, `name`, `new_name` | Give an active participant a new name, as `operator_rename_participant` does for the human, with the same rules and result. Leads and co-leads only, in an open conversation. |
| `pause` | `workspace` (64-hex), `token`, optional `note` | Pause the open conversation, as `operator_pause` does for the human, with the same rules and result. Leads and co-leads only. A `read` or `listen` page of a paused conversation has `paused: true` and returns at once. |
| `resume` | `workspace` (64-hex), `token`, optional `note` | Resume the paused conversation, as `operator_resume` does for the human, and relaunch the stopped fresh runs with the caller's authority. Leads and co-leads only. |
| `share_file` | `workspace` (64-hex), `token`, `upload` (1 to 128 characters), `offset` (int >= 0), `data` (base64 of at most 65,536 bytes), optional `final` (bool, default `false`), optional `name` | Send one chunk of a file. Each chunk starts where the last one ended. The chunk with `final: true` ends the upload. The core then checks the type and the caps and returns `{file_id, name, media_type, size}`. See "Shared files" below. |
| `read_file` | `workspace` (64-hex), `token`, `file_id` (int >= 1), optional `offset` (int >= 0, default 0) | Read a shared file that the caller can see. See "Shared files" below. |

The shim and the fresh worker serve the MCP tool for `claim_task` (the shim also serves `export_conversation`, `write_concept`, `list_concepts`, `search_concepts`, `rename_participant`, `pause_conversation`, and `resume_conversation`), and the new `isolated` and `supersedes` tool arguments, from [mcp-tools.additions.golden.json](mcp-tools.additions.golden.json) and [mcp-tools.fresh-worker.additions.golden.json](mcp-tools.fresh-worker.additions.golden.json), appended to the recorded tool lists of both eras. `go test ./internal/shim` checks their limits against the wire limits.

The shim applies the `descriptions` updates in its additions file to both eras. The `create_conversation` description supports creation through the configured bridge, including stdio in a VM. It also says that on a local stdio bridge the result holds `run_command`, the wrapper for heavy commands (see "Station" above).

A `meta` member of the additions file maps a tool name to the `_meta` object of its definition. `read_messages` carries `timeoutMs: 60000` there, which asks the host to allow one full waiting read: ZCode ends a tool call after 30 seconds unless the tool asks for longer.

An older core rejects these additive actions or fields with `Invalid bridge arguments`. `go test ./internal/wire` replays every case in `member.v1.cases.json` and `operator.v1.cases.json` unchanged alongside dedicated unit tests for the isolated-task requests.

#### Additive fields on `report_usage`

- `report_usage` accepts optional `cache_read_tokens` and `cache_creation_tokens` (integers from 0 to 1,000,000,000, default 0) and an optional `session` (null or 1 to 128 characters matching the `model` pattern). `input_tokens` means uncached input. A request without the new fields encodes as before.
- Usage is stored per session and summed per slot. Inside one session each count keeps its highest reported value, so a lower report never reduces the total. The core stores a given `session` as `agent:<session>`. Without `session` it stores `join:` followed by the first 16 characters of the member's token hash, which changes on every join, so a reinvited agent that restarts from zero adds to the slot.
- `report_usage` also accepts optional `context_tokens` and `context_window` (integers from 0 to 1,000,000,000, default 0): the tokens in the member's context window at its latest response and the window size. A report with `context_tokens` above 0 replaces the member's stored fill; the latest value wins, not the highest. A report without it keeps the stored fill. A reinvite, and a relaunch that reinvites the slot, clear it. Over stdio the shim sends both from a Claude Code or Codex host session; Cursor's hooks carry no context fill, so a Cursor capture sends neither.
- Every status member's `usage` object (in `status`, `listen`, `report_usage`, and the operator's `operator_show` status) carries `context_percent`, an integer from 0 to 100, once the member reported a fill: `context_tokens * 100 / window` rounded down and capped at 100, where the window is the reported `context_window` when it is at least 1,000, else the `context_window` setting of `tokens.json` (1,000 to 1,000,000,000, default 200,000). That setting is the window assumed for a host that states none, such as Claude Code; set it to 1,000,000 for Claude chats with the 1M window. It is absent when unknown, which includes a fill above the assumed window when no window was reported. A lead's waiting read carries it in `team.<name>.usage.context_percent`, and every waiting read carries the caller's own fill as a top-level `context_percent`.
- `report_usage` also accepts optional `five_hour_used_percent` and `weekly_used_percent` (integers from 0 to 100) and `five_hour_resets_at` and `weekly_resets_at` (Unix seconds from 0 to 253,402,300,799). Only the stdio shim's own capture sends them; the model's tool arguments do not include them. When a window with a future reset time reaches 80% or 95%, the core posts a note from the member once per threshold and window. A request without these fields encodes as before.
- The shim serves the new arguments and the "adds per session" and context descriptions from [mcp-tools.additions.golden.json](mcp-tools.additions.golden.json). The recorded goldens stay unchanged. An older core rejects the new fields with `Invalid bridge arguments`.

#### Checkpoints: `post.checkpoint`, the join result, and member status

- `post` accepts optional `checkpoint` (bool, default `false`). It is valid only with `kind: "note"` and no `to`; any other message with `checkpoint: true` is rejected with `Only a kind='note' without 'to' can be a checkpoint`. The core records the stored note's ID as the author's slot checkpoint. A later checkpoint wins (the ID only moves forward, so a late retry of an older post cannot replace a newer one), and a reinvite or relaunch keeps it. A note that `supersedes` the current checkpoint becomes the checkpoint with or without `checkpoint: true`; it has no `to`, because `supersedes` keeps the recipient. A question or finding that supersedes the checkpoint is rejected with `Only a kind='note' can replace your checkpoint`. A request without the field encodes as before.
- Every status member entry (in `status`, `listen`, and the operator's `operator_show` at `result.status.members.<name>.checkpoint`) carries `checkpoint`, the integer message ID, once the member set one. It is absent otherwise.
- A `join` that redeems the code of a slot with a checkpoint adds, after `token`: `checkpoint`, the note as a message object, and `open_tasks`, a preview of up to one page of the slot's open tasks outside the first page. When the preview is incomplete, the reply includes `more_open_tasks: true`. With no tasks to preview, `open_tasks` is omitted. Its `messages` page starts after the checkpoint and also shows the slot's own messages; `cursor` is the checkpoint ID when that page is empty. The shim adds `next` to such a join result; when `more` is true, `next` also says to read on after the cursor with `wait_seconds=0` until `more` is false and to check `conversation_status` for open tasks. Later pages include previous-session messages through the join boundary. To load a task outside the preview, get its ID from `status` and call `read` with `task_id` and no cursor or wait. It returns `{task}` only to the current owner of an open task. A slot without a checkpoint joins exactly as before, and a `read` from cursor zero still returns the whole history.
- The shim serves the `checkpoint` argument of `post_message` from [mcp-tools.additions.golden.json](mcp-tools.additions.golden.json) in both eras. The fresh worker does not serve it: a fresh run is not reinvited by a user, and a relaunch hands it its task. An older core rejects the field with `Invalid bridge arguments`.

#### Goals: `set_goal`, `operator_set_goal`, the `goals` field, and status

A goal states an outcome that lasts longer than a task. A conversation has at most one team goal and at most one goal for each member, and every goal can change while the conversation is open. Both actions are Go core only. An older core rejects them with `Invalid bridge arguments`.

- `set_goal` takes `workspace`, `token`, optional `member`, `text`, and optional `state`, in that field order. Omit `member` (or send `null`) for the team goal. `text` has 1 to 2,000 characters after stripping and no control or format characters (a newline counts as a control character). An empty `text` clears the goal and cannot carry a `state`. `state` is `active`, `met`, or `dropped`, and an omitted `state` means `active`. `operator_set_goal` takes the operator header, then `member`, `text`, and `state` with the same rules.
- Only a lead, a co-lead, or the human can change a goal or its state. A worker gets `Only a lead, co-lead or the human can set goals`; it proposes a change with a note that replies to the goal message. The core rejects an unknown member (`Unknown participant in this conversation`), the human (`Cannot set a goal for Human`), and a retired member (`Participant is retired: <name>`). The conversation must be open. The last change wins, whoever made the earlier one.
- A change that leaves the goal as it is (the same text and state, or clearing a goal that is not set) writes nothing, so a retry is safe.
- The result of a set is `{"message_id", "goal"}`, where `goal` is the goal object below. The result of a clear is `{"cleared": true, "message_id"}`; `message_id` is left out when no goal was set.
- Each change stores the goal and one message of kind `goal` in one transaction. The author is the person who made the change. The body is `<state>: <text>`, for example `active: Ship the retry fix`, or `cleared`. A member goal is addressed to that member and wakes it and the leads. A team goal has no addressee, wakes all listeners, and in an isolated conversation reaches every worker. A note can reply to a goal message with `reply_to`. The `post` action does not accept the kind `goal`.
- A goal object has `member` (left out for the team goal), `text`, `state`, `author` (the name of the person who made the latest change), `updated` (Unix seconds), and `message` (the ID of the latest goal message, the one a note replies to).
- A join result (after `brief`), and a read from cursor zero (after `brief`), carry `goals` when the reader sees a goal: for a worker `{"team", "mine"}`, each left out when the worker has no such goal; for a lead, a co-lead, or the human `{"team", "members"}`, where `members` is a list of the goals of every member that is not retired, in slot order. A checkpoint join carries the same field. A goal stays with its slot through a reinvite and a relaunch.
- A status carries `goal` and `goal_state` (the team goal) after `participant`, and each member entry carries `goal` and `goal_state` after `checkpoint`, once the goal is set. This holds for `status`, `listen`, and the operator's `operator_show`. In an isolated conversation a worker's status shows the team goal and its own goal only.
- The shim serves the MCP tool `set_goal` from [mcp-tools.additions.golden.json](mcp-tools.additions.golden.json). The fresh worker does not serve it, because a fresh worker is a worker.

#### Shared files: `share_file`, `read_file`, `post.files`, and `operator_file`

Two member actions, one field on `post`, and one operator action exist only in the Go core. An older core rejects them with `Invalid bridge arguments`.

- The shim reads the source file on the caller's computer and sends it to the core in `share_file` chunks of at most 64 KiB. Each `share_file` call of the shim uses a new `upload` ID. A chunk is never sent twice: the core refuses a chunk whose `offset` is not the end of the upload, and the caller then starts a new upload. The core writes the bytes to `files/` in the data directory, which has owner-only permissions. Only the core writes that folder.
- The core accepts PNG, JPEG, GIF, and WebP images of at most 2 MiB and 2000 pixels on the longest side, and UTF-8 text of at most 512 KiB. It refuses a larger image with a hint to downscale it and never resizes it. A conversation holds at most 64 live files and 64 MiB. The files directory holds at most 512 MiB.
- `read_file` on a text file returns `{file_id, name, media_type, size, offset, text, next_offset}`. A page has at most 24 KiB. It ends after the last line break in that range, or on a character boundary when the range has no line break. `next_offset` is left out on the last page. `read_file` on an image returns one part: the same fields with `data` (base64) in place of `text`, in parts of at most 1 MiB. The shim joins the parts and answers the MCP call with a text block of the metadata and an image block.
- `post` accepts optional `files`: up to 4 unique file IDs (integers >= 1) that the caller uploaded to this conversation and no message carries yet. A retry of the same submission accepts the same files. A sealed proposal and a post of the human cannot carry files.
- A message object carries `files`, a list of `{id, name, media_type, size}` with `expired: true` when the file is gone. It is left out when the message carries no file. `read`, `listen`, the join result, checkpoints, and the transcript carry it. The export keeps only this metadata. Search does not index files.
- A file is visible to its uploader, to participants who can see the message that carries it, and to the current owner of an open task that carries it. A missing file and a hidden file give the same `Unknown file #N` error. A file expires 24 hours after it was shared or when the conversation closes. An hourly sweep removes expired files. `operator_show` includes the age deadline of each live file as Unix seconds in `expires_at`. After a close removes files, it also returns `files_removed_through`, the highest removed file ID in the conversation. The terminal UI uses both fields to expire files in its loaded pages.
- The shim serves the MCP tools `share_file` and `read_file`, and the `files` argument of `post_message`, from [mcp-tools.additions.golden.json](mcp-tools.additions.golden.json). The fresh worker serves them too, from [mcp-tools.fresh-worker.additions.golden.json](mcp-tools.fresh-worker.additions.golden.json). Over HTTP, `share_file` is absent, because its path names another computer.
