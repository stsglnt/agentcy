package conversation

import (
	"strings"
	"testing"
)

// Every join prompt tells the member how to run heavy commands, and the lead prompt
// tells the lead to watch the station in place of assigning process limits.
func TestJoinPromptsTeachTheRunCommand(t *testing.T) {
	for name, prompt := range map[string]string{"worker": joinPrompt, "open": openJoinPrompt, "lead": leadJoinPrompt} {
		for _, want := range []string{"`<run_command> <command>`", "'run_command' from your join result", "`agentcy run --`",
			"in the background", "no explicit parallelism flags"} {
			if !strings.Contains(prompt, want) {
				t.Errorf("%s join prompt lacks %q", name, want)
			}
		}
	}
	for _, want := range []string{"queues heavy runs", "watch 'station'", "put heavy tasks in sequence", "no process limits"} {
		if !strings.Contains(leadJoinPrompt, want) {
			t.Errorf("lead join prompt lacks %q", want)
		}
	}
	if strings.Contains(leadJoinPrompt, "limit of parallel processes") {
		t.Error("lead join prompt still assigns process limits")
	}
}

// A filled-in join prompt keeps the run command rule intact: the code replaces only CODE.
func TestJoinCodeLeavesTheRunCommandRuleAlone(t *testing.T) {
	prompt := formatJoinPrompt("Fix it", joinPromptOptions{role: "worker", code: "secret", hasCode: true})
	if !strings.Contains(prompt, runCommandRule) {
		t.Errorf("join prompt with a code lost the run command rule: %q", prompt)
	}
}
