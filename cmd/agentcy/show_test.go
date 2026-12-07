package main

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

const showConversation = "0123456789abcdef01234567"

func TestShowReadsEveryPageAndPrintsTheTranscript(t *testing.T) {
	fake := &pagedOperator{pages: []string{
		`{"conversation":"c","title":"Retry review","brief":"Retry review\n\nCheck the rule.","archived":false,
		  "status":{"open":true},"messages":[{"id":1,"label":"Lead","body":"Start.","created":0,"kind":"note"}],
		  "more":true,"cursor":1}`,
		`{"conversation":"c","title":"Retry review","brief":"ignored","status":{"open":true},
		  "messages":[{"id":2,"label":"Worker","body":"Found \u001b[31mit\u001b[0m.","created":0,"kind":"done","to":"Lead","reply_to":1}],
		  "more":false,"cursor":2}`,
	}}
	var stdout, stderr bytes.Buffer
	options := showOptions{directory: "/work", conversation: showConversation}
	if status := show(context.Background(), fake, options, &stdout, &stderr); status != 0 {
		t.Fatalf("status %d, stderr %q", status, stderr.String())
	}
	if len(fake.bodies) != 2 || !strings.Contains(fake.bodies[1], `"after":1`) {
		t.Fatalf("requests = %v", fake.bodies)
	}
	output := stdout.String()
	for _, want := range []string{
		"# Retry review", "Conversation: " + showConversation, "State: open", "Messages: 2",
		"Check the rule.", "### #1 Lead (note)", "### #2 Worker (done, to Lead, reply to #1)", "Found [31mit[0m.",
	} {
		if !strings.Contains(output, want) {
			t.Errorf("output lacks %q:\n%s", want, output)
		}
	}
	if strings.ContainsRune(output, '\x1b') {
		t.Error("output keeps an escape character")
	}
}

func TestShowPrintsOneLinePerSharedFile(t *testing.T) {
	fake := &pagedOperator{pages: []string{
		`{"conversation":"c","title":"Files","brief":"Files","status":{"open":true},
		  "messages":[{"id":1,"label":"Worker","body":"See the picture.","created":0,"kind":"note",
		  "files":[{"id":3,"name":"screen\u001b[2Jshot\nnext.png","media_type":"image/png","size":245760},
		           {"id":4,"name":"log.txt","media_type":"text/plain","size":900,"expired":true}]}],
		  "more":false,"cursor":1}`,
	}}
	var stdout, stderr bytes.Buffer
	options := showOptions{directory: "/work", conversation: showConversation}
	if status := show(context.Background(), fake, options, &stdout, &stderr); status != 0 {
		t.Fatalf("status %d, stderr %q", status, stderr.String())
	}
	want := "See the picture.\n\n[file #3 screen[2Jshot next.png, 240 KB]\n[file #4 log.txt, 900 B, expired]\n"
	if output := stdout.String(); !strings.HasSuffix(output, want) {
		t.Errorf("output does not end with %q:\n%s", want, output)
	}
}

func TestShowReportsACoreError(t *testing.T) {
	fake := &pagedOperator{failure: errors.New("Conversation not found")}
	var stdout, stderr bytes.Buffer
	options := showOptions{directory: "/work", conversation: showConversation}
	if status := show(context.Background(), fake, options, &stdout, &stderr); status != 1 {
		t.Fatalf("status = %d", status)
	}
	if !strings.Contains(stderr.String(), "Conversation not found") || stdout.Len() != 0 {
		t.Fatalf("stdout %q stderr %q", stdout.String(), stderr.String())
	}
}

func TestParseShowArgumentsUsesTheCurrentFolder(t *testing.T) {
	folder := t.TempDir()
	t.Chdir(folder)
	resolved, _ := filepath.EvalSymlinks(folder)
	options, err := parseShowArguments([]string{showConversation})
	if err != nil || options.conversation != showConversation || options.directory != resolved {
		t.Fatalf("options %+v, error %v, want directory %s", options, err, resolved)
	}
}

func TestParseShowArgumentsRejectsTheWorkspaceFlag(t *testing.T) {
	folder := t.TempDir()
	for _, arguments := range [][]string{
		{showConversation, "--workspace", folder},
		{"--workspace=" + folder, showConversation},
	} {
		if _, err := parseShowArguments(arguments); err == nil || err.Error() != workspaceFlagRemoved {
			t.Errorf("%v: error %v", arguments, err)
		}
	}
}

func TestParseShowArgumentsRejectsBadIDs(t *testing.T) {
	for _, arguments := range [][]string{
		{}, {"short"}, {strings.ToUpper(showConversation)}, {showConversation, showConversation},
	} {
		if _, err := parseShowArguments(arguments); err == nil {
			t.Errorf("%v accepted", arguments)
		}
	}
}

// pagedOperator answers operator_show with one canned page per call.
type pagedOperator struct {
	pages   []string
	failure error
	bodies  []string
}

// Call records the request and decodes the next page.
func (fake *pagedOperator) Call(_ context.Context, _ string, request any, result any) error {
	recorder := &fakeOperator{results: map[string]string{}, failing: map[string]error{}}
	if fake.failure != nil {
		return fake.failure
	}
	recorder.results["operator_show"] = fake.pages[len(fake.bodies)]
	err := recorder.Call(context.Background(), "operator_show", request, result)
	fake.bodies = append(fake.bodies, recorder.bodies[0])
	return err
}
