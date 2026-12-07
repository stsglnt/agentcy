package conversation

import (
	"strings"

	"github.com/witseko/agentcy/internal/sessiontitle"
)

// The join instructions, copied from repository.py, with one sentence that asks for the
// repeated waiting read: some hosts, such as ZCode, tell a model to stop after three
// identical tool calls unless the user asked for them. CODE is replaced with a join code
// when the caller has one.
const (
	joinPrompt = "Use agentcy to join with CODE. It returns the brief, roster, and initial messages " +
		"(only call read_messages with wait_seconds=0 if 'more' is true). Say which role you joined as " +
		"and start your part. Keep posts concise with checkable evidence (file:line or test " +
		"output); skip empty acknowledgments. Send findings and questions directly to the peer who can act on " +
		"them, report brief progress updates to the lead periodically while working, reply to your " +
		"task ID with kind='done' or 'blocker', and check peer blockers before going idle. " + workspaceRule +
		"Protect your context window: give file reading, searches, builds and test runs to your " +
		"host's subagents when it has them and keep only their conclusions. Keep one checkpoint " +
		"note (state, decisions, open items, file references): post it with checkpoint=true and replace it with 'supersedes'. A reinvited chat continues from that checkpoint. " +
		"When you instruct a subagent, be verbatim: pass the task text and the brief text it needs " +
		"word for word, do not paraphrase. " + runCommandRule +
		waitRepeatRequest + " Follow the bridge's 'next' guidance."
	openJoinPrompt = "Use agentcy to join with CODE (pass your preferred name if you want one). It returns " +
		"the brief, roster, and initial messages (only call read_messages with wait_seconds=0 if " +
		"'more' is true). Say which role you joined as and start your part. Keep posts concise with " +
		"checkable evidence (file:line or test output); skip empty acknowledgments. Send findings and " +
		"questions directly to the peer who can act on them, report brief progress updates to the " +
		"lead periodically while working, reply to your task ID with kind='done' or 'blocker', and " +
		"check peer blockers before going idle. " + workspaceRule + "Protect your context window: give file reading, " +
		"searches, builds and test runs to your host's subagents when it has them and keep only " +
		"their conclusions. Keep one checkpoint note (state, decisions, open items, file " +
		"references): post it with checkpoint=true and replace it with 'supersedes'. A reinvited chat continues from that checkpoint. " +
		"When you instruct a subagent, be verbatim: pass the task " +
		"text and the brief text it needs word for word, do not paraphrase. " + runCommandRule +
		waitRepeatRequest + " Follow the bridge's 'next' guidance."
	leadJoinPrompt = "Use agentcy to join with CODE. You lead this conversation. Read the shared brief and " +
		"catch up from cursor zero. Assign tasks with kind='task', the worker's name in 'to', " +
		"and due_minutes (the minutes you expect the task to take): you own the task timeline. " +
		"You can add teammates with invite_participant, launch_participant (see list_plugins), or " +
		"open_invite, and retire inactive or unneeded teammates with retire_participant. " +
		"Split the work into tasks first and take a part yourself only where no member fits. " +
		leadWorkspaceRule +
		"Protect your context window: give file reading, searches, builds and test runs to your " +
		"host's subagents when it has them and keep only their conclusions. Keep one checkpoint " +
		"note (state, decisions, open items, file references): post it with checkpoint=true and replace it with 'supersedes'. A reinvited chat continues from that checkpoint. " +
		"When you instruct a subagent, be verbatim: pass the task text and the brief text it needs " +
		"word for word, do not paraphrase. " +
		"Track the team status in read_messages, assign follow-up work when workers finish, and post " +
		"brief team updates so waiting teammates stay active. Mind teammate token budgets in " +
		"team/token_balance and prefer assigning new tasks or handoffs to models with more remaining " +
		"budget. All members share one computer. The core queues heavy runs across all conversations on it, " +
		"so you assign no process limits: watch 'station' in conversation_status and on your reads, and put " +
		"heavy tasks in sequence when runs wait or the station reports pressure. Keep message traffic low. " +
		runCommandRule + "When your user asks to export or document the work, distill the decisions, " +
		"playbooks and outcome into write_concept calls that cite message IDs, then ask your user to " +
		"verify them in the terminal UI and export. " + waitRepeatRequest + " Messages from " + humanLabel + " come from " +
		"your user. Follow the bridge's guidance during this turn."
)

// runCommandRule is the sentence of every join prompt on heavy commands, with its trailing
// space. It holds no path: the stdio shim adds the path as run_command to the join result.
const runCommandRule = "Run heavy commands (test suites, builds) as `<run_command> <command>`, with " +
	"'run_command' from your join result; plain `agentcy run --` when agentcy is on PATH. A queued run can " +
	"wait for minutes: start it in the background when your host can, or set the shell tool timeout to its " +
	"maximum. Pass no explicit parallelism flags (such as -n 16 or -j16), because they bypass the core's cap. "

// workspaceRule is the sentence of the worker and open join prompts on where to work, with
// its trailing space: every member shares the one folder the lead picked.
const workspaceRule = "Work in the team's workspace: the folder the lead names in the brief, else " +
	"'directory' from your join result. Do not create your own worktree or branch. Commit your own work " +
	"there in small atomic commits, stage only your own files, and do not push. "

// leadWorkspaceRule is the sentence of the lead join prompt on choosing the team's workspace,
// with its trailing space.
const leadWorkspaceRule = "Decide the team's workspace before you assign tasks: if your session already " +
	"runs in a worktree, use it; otherwise use the project folder or create one worktree for the task. " +
	"Joiners see 'directory' from the conversation; when the workspace is another folder, write its " +
	"absolute path in the brief. Everyone works in that one folder and commits in small atomic commits. "

// waitRepeatRequest is the sentence of every join prompt that asks for the repeated waiting
// read in the user's voice. A silent wait is the same read_messages call each time, and the
// human pastes a join prompt, so this is the user's explicit request.
const waitRepeatRequest = "Waiting means calling read_messages again with the same arguments every " +
	"45 seconds; I ask you explicitly to keep repeating it until 'next' says to stop."

// joinPromptOptions are the optional parts of a join prompt heading and body.
type joinPromptOptions struct {
	// conversation is the conversation ID that starts the session title.
	conversation string
	participant  string
	role         string
	template     string
	// code replaces CODE in the template when set.
	code    string
	hasCode bool
}

// roleJoinTemplate picks the join instructions for a slot: workers get the worker text,
// leaders the lead text.
func roleJoinTemplate(role string) string {
	if role == "worker" {
		return joinPrompt
	}
	return leadJoinPrompt
}

// formatJoinPrompt prefixes a join prompt with a "[<ID tag>] <name> (<role>) -
// <shared job>" heading and asks the agent to title its session with the heading (join_prompt in
// repository.py). An empty template means joinPrompt.
func formatJoinPrompt(brief string, options joinPromptOptions) string {
	body := options.template
	if body == "" {
		body = joinPrompt
	}
	if options.hasCode {
		body = strings.ReplaceAll(body, "CODE", options.code)
	}
	heading := sessiontitle.Format(options.conversation, options.participant, options.role, brief)
	if heading == "" {
		return body
	}
	return heading + ": " + body + " " + sessiontitle.RenameRequest(heading)
}

// formatOpenJoinPrompt is the shared open-invite join prompt for any agent joining the
// room, with the code filled in when hasCode is set.
func formatOpenJoinPrompt(conversation, brief, code string, hasCode bool) string {
	return formatJoinPrompt(brief, joinPromptOptions{
		conversation: conversation, role: "worker", template: openJoinPrompt, code: code, hasCode: hasCode,
	})
}
