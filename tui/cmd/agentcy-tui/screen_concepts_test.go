package main

import (
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// testConcepts returns a verified stable concept and a newer unverified draft whose
// title holds terminal control characters.
func testConcepts() []Concept {
	message := int64(42)
	resource, commit, excerpt := "internal/worker/retry.go#L40", "abc1234", "if !job.Idempotent {"
	description := "The worker retries only idempotent jobs."
	return []Concept{
		{
			ConceptSummary: ConceptSummary{Path: "decisions/retry", Type: "Decision", Title: "Retry only idempotent jobs", Status: "stable", Updated: 1700000000, Trust: "human-reviewed"},
			Description:    &description,
			Body:           "Non-idempotent jobs fail fast.[^m42]", Tags: []string{"worker"}, Author: "Lead",
			Revision: 1, Generated: 1700000000,
			Sources: []ConceptSource{
				{ID: "m42", Message: &message},
				{ID: "retry-go", Resource: &resource, Excerpt: &excerpt, Commit: &commit},
			},
			Verifications: []ConceptVerification{{By: "Human", At: 1700000100}},
		},
		{
			ConceptSummary: ConceptSummary{Path: "playbooks/release", Type: "Playbook", Title: "Release \x1b[31msteps\x1b[0m\x07", Status: "draft", Updated: 1700000200, Trust: "unverified"},
			Body:           "1. Tag.\x1b]0;evil\x07",
			Tags:           []string{}, Author: "Lead", Revision: 2, Generated: 1700000200,
			Sources: []ConceptSource{{ID: "m42", Message: &message}}, Verifications: []ConceptVerification{},
		},
	}
}

// conceptsModel opens the chat and its concepts window with ctrl+g.
func conceptsModel(t *testing.T, fake *fakeOperator) model {
	t.Helper()
	m := sized(chatModel(t, fake), 100, 40)
	next, command := m.Update(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	return drive(t, next.(model), command)
}

// conceptsView returns the screen without styles.
func conceptsView(m model) string {
	return ansi.Strip(m.View().Content)
}

// openConceptDetail opens the selected document and delivers its asynchronous reply.
func openConceptDetail(t *testing.T, m model) model {
	t.Helper()
	next, command := press(t, m, "enter")
	return drive(t, next, command)
}

func TestConceptsWindowListsTheChatsConcepts(t *testing.T) {
	fake := &fakeOperator{concepts: testConcepts()}
	m := conceptsModel(t, fake)
	if len(fake.conceptCall) != 1 || fake.conceptCall[0].Conversation != testConversation || fake.conceptCall[0].Directory != "/work" {
		t.Fatalf("concept requests = %+v", fake.conceptCall)
	}
	view := conceptsView(m)
	for _, want := range []string{"Concepts", "decisions/retry  Retry only idempotent jobs · Decision · stable · human-reviewed",
		"*playbooks/release  Release"} {
		if !strings.Contains(view, want) {
			t.Fatalf("view lacks %q:\n%s", want, view)
		}
	}
	if strings.ContainsAny(m.View().Content, "\x07") || strings.Contains(m.View().Content, "\x1b[31m") {
		t.Fatalf("a control sequence of agent text reached the screen")
	}
	if !strings.Contains(view, "Release \uFFFD[31msteps") {
		t.Fatalf("the cleaned title does not show the replaced control character:\n%s", view)
	}
}

func TestConceptsWindowShowsTheEmptyState(t *testing.T) {
	m := conceptsModel(t, &fakeOperator{concepts: []Concept{}})
	if view := conceptsView(m); !strings.Contains(view, conceptsEmpty) {
		t.Fatalf("view lacks the empty state:\n%s", view)
	}
	m, _ = press(t, m, "esc")
	if m.concepts.open {
		t.Fatal("esc does not close the window")
	}
}

func TestConceptDetailShowsEveryFieldAndStripsControls(t *testing.T) {
	fake := &fakeOperator{concepts: testConcepts()}
	m := conceptsModel(t, fake)
	m = openConceptDetail(t, m)
	view := conceptsView(m)
	for _, want := range []string{"decisions/retry", "Type: Decision · Status: stable · Trust: human-reviewed",
		"Description: The worker retries only idempotent jobs.", "Tags: worker", "Author: Lead", "Body",
		"Non-idempotent jobs fail fast.[^m42]", "[m42] message 42", "[retry-go] internal/worker/retry.go#L40 at commit abc1234",
		"if !job.Idempotent {", "Verifications", "Human at "} {
		if !strings.Contains(view, want) {
			t.Fatalf("detail lacks %q:\n%s", want, view)
		}
	}
	m, _ = press(t, m, "esc")
	m, _ = press(t, m, "down")
	m = openConceptDetail(t, m)
	if view := conceptsView(m); !strings.Contains(view, "1. Tag.\uFFFD]0;evil\uFFFD") || !strings.Contains(view, "Not verified yet.") {
		t.Fatalf("second detail:\n%s", view)
	}
	if strings.ContainsAny(m.View().Content, "\x07") || strings.Contains(m.View().Content, "\x1b]0;evil") {
		t.Fatalf("a control sequence of agent text reached the detail view")
	}
	m, _ = press(t, m, "esc")
	if !m.concepts.open || m.concepts.detail {
		t.Fatal("esc in the details does not go back to the list")
	}
}

func TestVerifyAsksThenSendsTheSelectedPath(t *testing.T) {
	concepts := testConcepts()
	verified := concepts[1]
	verified.Status, verified.Trust = "stable", "human-reviewed"
	verified.Verifications = []ConceptVerification{{By: "Human", At: 1700000300}}
	fake := &fakeOperator{
		concepts:   concepts,
		verifyFunc: func(VerifyConceptRequest) (Concept, error) { return verified, nil },
	}
	m := conceptsModel(t, fake)
	m, _ = press(t, m, "down")
	m = openConceptDetail(t, m)
	m, _ = press(t, m, "v")
	if view := conceptsView(m); !strings.Contains(view, "Verify and mark stable?") {
		t.Fatalf("no confirmation:\n%s", view)
	}
	if len(fake.verifies) != 0 {
		t.Fatal("verified before the confirmation")
	}
	m, command := press(t, m, "enter")
	m = drive(t, m, command)
	if len(fake.verifies) != 1 || fake.verifies[0].Path != "playbooks/release" || fake.verifies[0].Revision != 2 || fake.verifies[0].Conversation != testConversation {
		t.Fatalf("verify requests = %+v", fake.verifies)
	}
	if m.concepts.items[1].Status != "stable" || !strings.Contains(conceptsView(m), "Concept verified: playbooks/release") {
		t.Fatalf("the list does not show the verified concept:\n%s", conceptsView(m))
	}
}

func TestVerifyCancelSendsNothingAndErrorsShow(t *testing.T) {
	fake := &fakeOperator{
		concepts:   testConcepts(),
		verifyFunc: func(VerifyConceptRequest) (Concept, error) { return Concept{}, errors.New("Unknown concept") },
	}
	m := conceptsModel(t, fake)
	m = openConceptDetail(t, m)
	m, _ = press(t, m, "v")
	m, _ = press(t, m, "esc")
	if len(fake.verifies) != 0 || !m.concepts.open {
		t.Fatalf("esc did not cancel: %+v", fake.verifies)
	}
	m, _ = press(t, m, "v")
	m, command := press(t, m, "enter")
	m = drive(t, m, command)
	if view := conceptsView(m); !strings.Contains(view, "Unknown concept") {
		t.Fatalf("the error does not show:\n%s", view)
	}
	fake.conceptsErr = errors.New("Unknown conversation")
	m, _ = press(t, m, "esc")
	m, command = press(t, m, "r")
	m = drive(t, m, command)
	if view := conceptsView(m); !strings.Contains(view, "Unknown conversation") {
		t.Fatalf("the refresh error does not show:\n%s", view)
	}
}
