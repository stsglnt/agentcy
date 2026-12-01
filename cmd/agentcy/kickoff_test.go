package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeOperator records operator calls and answers them from canned JSON results.
type fakeOperator struct {
	results map[string]string
	failing map[string]error
	calls   []string
	bodies  []string
}

// Call records the action and its request, then decodes the canned result.
func (fake *fakeOperator) Call(_ context.Context, action string, request any, result any) error {
	body, _ := json.Marshal(request)
	fake.calls = append(fake.calls, action)
	fake.bodies = append(fake.bodies, string(body))
	if err := fake.failing[action]; err != nil {
		return err
	}
	return json.Unmarshal([]byte(fake.results[action]), result)
}

const createdResult = `{"conversation":"c1","invitations":[
	{"participant":"Lead","role":"lead","join_prompt":"LEAD PROMPT"},
	{"participant":"Tracer","role":"worker","join_prompt":"TRACER PROMPT"},
	{"participant":"Editor","role":"worker","join_prompt":"EDITOR PROMPT"}]}`

func newFakeOperator() *fakeOperator {
	return &fakeOperator{
		results: map[string]string{
			"operator_plugins": `{"plugins":[{"name":"glm","model":"m"}]}`,
			"operator_create":  createdResult,
			"operator_launch":  `{"assignment_id":"a1","state":"queued"}`,
		},
		failing: map[string]error{},
	}
}

func teamOptions() kickoffOptions {
	return kickoffOptions{
		directory: "/work", brief: "Title\n\nGoal.", lead: "Lead",
		workers: []workerSlot{{name: "Tracer", plugin: "glm"}, {name: "Editor"}},
	}
}

func TestKickoffCreatesLaunchesAndPrintsManualPrompts(t *testing.T) {
	fake := newFakeOperator()
	var stdout, stderr bytes.Buffer
	if status := kickoff(context.Background(), fake, teamOptions(), &stdout, &stderr); status != 0 {
		t.Fatalf("status %d, stderr %s", status, stderr.String())
	}
	if got := strings.Join(fake.calls, ","); got != "operator_plugins,operator_create,operator_launch" {
		t.Errorf("calls %s", got)
	}
	if fake.bodies[1] != `{"directory":"/work","brief":"Title\n\nGoal.","lead":"Lead","invitees":["Tracer","Editor"]}` {
		t.Errorf("create %s", fake.bodies[1])
	}
	if fake.bodies[2] != `{"directory":"/work","conversation":"c1","name":"Tracer","plugin":"glm"}` {
		t.Errorf("launch %s", fake.bodies[2])
	}
	output := stdout.String()
	for _, want := range []string{"Created conversation c1.", "Launched Tracer with plugin glm.", "LEAD PROMPT", "EDITOR PROMPT"} {
		if !strings.Contains(output, want) {
			t.Errorf("output lacks %q:\n%s", want, output)
		}
	}
	if strings.Contains(output, "TRACER PROMPT") {
		t.Errorf("output shows the launched slot's prompt:\n%s", output)
	}
}

func TestKickoffRejectsAnUnknownPluginBeforeCreating(t *testing.T) {
	fake := newFakeOperator()
	options := teamOptions()
	options.workers[0].plugin = "gemini"
	var stdout, stderr bytes.Buffer
	if status := kickoff(context.Background(), fake, options, &stdout, &stderr); status != 1 {
		t.Errorf("status %d", status)
	}
	if len(fake.calls) != 1 || !strings.Contains(stderr.String(), `Plugin "gemini" is not configured. Configured plugins: glm`) {
		t.Errorf("calls %v, stderr %s", fake.calls, stderr.String())
	}
}

func TestKickoffWithOnlyManualSlotsSkipsThePluginList(t *testing.T) {
	fake := newFakeOperator()
	options := teamOptions()
	options.workers = []workerSlot{{name: "Editor"}}
	var stdout, stderr bytes.Buffer
	if status := kickoff(context.Background(), fake, options, &stdout, &stderr); status != 0 {
		t.Errorf("status %d", status)
	}
	if strings.Join(fake.calls, ",") != "operator_create" {
		t.Errorf("calls %v", fake.calls)
	}
}

func TestKickoffReportsALaunchFailureAndStillPrintsPrompts(t *testing.T) {
	fake := newFakeOperator()
	fake.failing["operator_launch"] = errors.New("Plugin unavailable")
	var stdout, stderr bytes.Buffer
	if status := kickoff(context.Background(), fake, teamOptions(), &stdout, &stderr); status != 1 {
		t.Errorf("status %d", status)
	}
	if !strings.Contains(stderr.String(), "Cannot launch Tracer with glm: Plugin unavailable") {
		t.Errorf("stderr %s", stderr.String())
	}
	if !strings.Contains(stdout.String(), "LEAD PROMPT") || !strings.Contains(stdout.String(), "TRACER PROMPT") {
		t.Errorf("stdout %s", stdout.String())
	}
}

func TestKickoffReportsACreateFailure(t *testing.T) {
	fake := newFakeOperator()
	fake.failing["operator_create"] = errors.New("Invalid bridge arguments")
	var stdout, stderr bytes.Buffer
	if status := kickoff(context.Background(), fake, teamOptions(), &stdout, &stderr); status != 1 {
		t.Errorf("status %d", status)
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), "Cannot create the conversation: Invalid bridge arguments") {
		t.Errorf("stdout %q stderr %q", stdout.String(), stderr.String())
	}
}

func TestParseKickoffArgumentsReadsTheTeamAndTheBriefFromStdin(t *testing.T) {
	workspace := t.TempDir()
	options, err := parseKickoffArguments([]string{
		"--workspace", workspace, "--brief-file", "-", "--lead", "Planner",
		"--worker", "Tracer=glm", "--worker", "Editor",
	}, strings.NewReader("  Title\n\nGoal.\n"))
	if err != nil {
		t.Fatal(err)
	}
	resolved, _ := filepath.EvalSymlinks(workspace)
	if options.directory != resolved || options.brief != "Title\n\nGoal." || options.lead != "Planner" {
		t.Errorf("options %+v", options)
	}
	if len(options.workers) != 2 || options.workers[0] != (workerSlot{"Tracer", "glm"}) || options.workers[1] != (workerSlot{"Editor", ""}) {
		t.Errorf("workers %+v", options.workers)
	}
}

func TestParseKickoffArgumentsReadsABriefFile(t *testing.T) {
	briefPath := filepath.Join(t.TempDir(), "brief.txt")
	if err := os.WriteFile(briefPath, []byte("Title"), 0o600); err != nil {
		t.Fatal(err)
	}
	options, err := parseKickoffArguments([]string{"--workspace", t.TempDir(), "--brief-file", briefPath, "--open-invite"}, strings.NewReader(""))
	if err != nil || options.brief != "Title" || !options.openInvite || options.lead != "Lead" {
		t.Errorf("options %+v err %v", options, err)
	}
}

func TestParseKickoffArgumentsRejectsBadInput(t *testing.T) {
	workspace := t.TempDir()
	for name, arguments := range map[string][]string{
		"no brief":       {"--workspace", workspace, "--worker", "Tracer"},
		"no team":        {"--workspace", workspace, "--brief-file", "-"},
		"empty plugin":   {"--workspace", workspace, "--brief-file", "-", "--worker", "Tracer="},
		"empty name":     {"--workspace", workspace, "--brief-file", "-", "--worker", "=glm"},
		"extra argument": {"--workspace", workspace, "--brief-file", "-", "--worker", "Tracer", "extra"},
		"missing dir":    {"--workspace", filepath.Join(workspace, "missing"), "--brief-file", "-", "--worker", "Tracer"},
	} {
		if _, err := parseKickoffArguments(arguments, strings.NewReader("Title")); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := parseKickoffArguments([]string{"--workspace", workspace, "--brief-file", "-", "--worker", "T"}, strings.NewReader(" \n")); err == nil {
		t.Error("empty brief accepted")
	}
	oversized := strings.NewReader(strings.Repeat("x", maxBriefFileBytes+1))
	if _, err := parseKickoffArguments([]string{"--workspace", workspace, "--brief-file", "-", "--worker", "T"}, oversized); err == nil {
		t.Error("oversized brief accepted")
	}
	if _, err := parseKickoffArguments([]string{"--help"}, strings.NewReader("")); !errors.Is(err, flag.ErrHelp) {
		t.Errorf("help: %v", err)
	}
}

func TestKickoffUsageErrorExitsWithUsageStatus(t *testing.T) {
	if status := run([]string{"kickoff", "--worker", "Tracer"}); status != exitUsage {
		t.Errorf("status %d", status)
	}
}
