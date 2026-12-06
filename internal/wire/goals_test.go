package wire

import (
	"strings"
	"testing"
)

const goalWorkspace = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// goalRequest builds a set_goal request line with the given extra members.
func goalRequest(extra string) string {
	return `{"workspace":"` + goalWorkspace + `","token":"tok","action":"set_goal"` + extra + `}`
}

func TestSetGoalDecodesAndEncodesInFieldOrder(t *testing.T) {
	request, err := DecodeRequest([]byte(goalRequest(`,"member":" Worker A ","text":"  Fix the flaky test ","state":"met"`)))
	if err != nil {
		t.Fatal(err)
	}
	goal, ok := request.(*SetGoal)
	if !ok || goal.Member == nil || *goal.Member != "Worker A" || goal.Text != "Fix the flaky test" || *goal.State != "met" {
		t.Fatalf("decoded %+v", request)
	}
	want := `{"workspace":"` + goalWorkspace + `","token":"tok","action":"set_goal","member":"Worker A","text":"Fix the flaky test","state":"met"}`
	if got := Encode(request).Compact(); got != want {
		t.Errorf("encoded\n got %s\nwant %s", got, want)
	}
	team, err := DecodeRequest([]byte(goalRequest(`,"text":"Ship it"`)))
	if err != nil {
		t.Fatal(err)
	}
	if got := Encode(team).Compact(); !strings.HasSuffix(got, `"member":null,"text":"Ship it","state":null}`) {
		t.Errorf("the team goal encodes as %s", got)
	}
}

func TestSetGoalValidation(t *testing.T) {
	valid := map[string]string{
		"2000 characters":    goalRequest(`,"text":"` + strings.Repeat("a", 2000) + `"`),
		"multibyte limit":    goalRequest(`,"text":"` + strings.Repeat("é", 2000) + `"`),
		"clear the team":     goalRequest(`,"text":""`),
		"clear after strip":  goalRequest(`,"member":"Worker A","text":"   "`),
		"state dropped":      goalRequest(`,"text":"x","state":"dropped"`),
		"null member, state": goalRequest(`,"member":null,"text":"x","state":null`),
	}
	for name, line := range valid {
		if _, err := DecodeRequest([]byte(line)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	invalid := map[string]string{
		"2001 characters":      goalRequest(`,"text":"` + strings.Repeat("a", 2001) + `"`),
		"missing text":         goalRequest(``),
		"null text":            goalRequest(`,"text":null`),
		"newline":              goalRequest(`,"text":"one\ntwo"`),
		"tab":                  goalRequest(`,"text":"one\ttwo"`),
		"control character":    goalRequest(`,"text":"a\u0007b"`),
		"zero width space":     goalRequest(`,"text":"a​b"`),
		"unknown state":        goalRequest(`,"text":"x","state":"paused"`),
		"state with no text":   goalRequest(`,"text":"","state":"met"`),
		"empty member":         goalRequest(`,"member":"","text":"x"`),
		"member over 64":       goalRequest(`,"member":"` + strings.Repeat("m", 65) + `","text":"x"`),
		"unknown field":        goalRequest(`,"text":"x","due":5`),
		"missing token":        `{"workspace":"` + goalWorkspace + `","action":"set_goal","text":"x"}`,
		"goal kind in a post":  `{"workspace":"` + goalWorkspace + `","token":"tok","action":"post","submission_id":"s","body":"x","kind":"goal"}`,
		"goal kind to a human": `{"version":1,"key":"k","action":"operator_post","directory":"/work","conversation":"0123456789abcdef01234567","submission_id":"s","body":"x","kind":"goal"}`,
	}
	for name, line := range invalid {
		if _, err := DecodeIncoming([]byte(line)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestOperatorSetGoalDecodesAndEncodesInFieldOrder(t *testing.T) {
	line := `{"version":1,"key":"` + operatorCaseKey + `","directory":"/work","conversation":"0123456789abcdef01234567","action":"operator_set_goal","member":"Worker A","text":"Fix it","state":"active"}`
	incoming, err := DecodeIncoming([]byte(line))
	if err != nil || incoming.Operator == nil {
		t.Fatalf("decode: %+v, %v", incoming, err)
	}
	if got := Encode(incoming.Operator).Compact(); got != line {
		t.Errorf("encoded\n got %s\nwant %s", got, line)
	}
	for name, bad := range map[string]string{
		"state with no text": strings.Replace(line, `"text":"Fix it"`, `"text":""`, 1),
		"unknown state":      strings.Replace(line, `"active"`, `"paused"`, 1),
		"control character":  strings.Replace(line, `Fix it`, `Fix\nit`, 1),
	} {
		if _, err := DecodeIncoming([]byte(bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
