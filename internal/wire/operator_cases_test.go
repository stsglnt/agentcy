package wire

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

// operatorCaseKey is the key that every operator case treats as the core's key.
const operatorCaseKey = "fake-operator-key-0001"

// answerOf maps a decode error to the text the core sends.
func answerOf(err error) string {
	if errors.Is(err, ErrOperatorKeyRejected) {
		return OperatorKeyRejected
	}
	return InvalidArguments
}

func TestDecodeIncomingReplaysEveryOperatorCase(t *testing.T) {
	cases := loadCases(t, "../../protocol/operator.v1.cases.json")
	if len(cases) < 2000 {
		t.Fatalf("expected the full case file, got %d cases", len(cases))
	}
	for _, entry := range cases {
		incoming, err := DecodeIncoming(entry.input())
		if (err == nil) != entry.Valid {
			t.Errorf("%s: valid=%v, decoder error=%v", entry.Name, entry.Valid, err)
			continue
		}
		if !entry.Valid {
			if entry.Error == nil || answerOf(err) != *entry.Error {
				t.Errorf("%s: answer %q, want %v", entry.Name, answerOf(err), entry.Error)
			}
			continue
		}
		if incoming.Operator == nil || incoming.Member != nil {
			t.Errorf("%s: decoded %+v, want one operator request", entry.Name, incoming)
			continue
		}
		keyMatches := incoming.Operator.OperatorKey() == operatorCaseKey
		if keyMatches != (entry.Error == nil) || (entry.Error != nil && *entry.Error != OperatorKeyRejected) {
			t.Errorf("%s: key match %v, but the core answers %v", entry.Name, keyMatches, entry.Error)
		}
		checkNormalised(t, entry, Encode(incoming.Operator))
	}
}

func TestDecodeIncomingAgreesWithDecodeRequestOnMemberCases(t *testing.T) {
	for _, entry := range loadMemberCases(t) {
		incoming, err := DecodeIncoming(entry.input())
		if (err == nil) != entry.Valid {
			t.Errorf("%s: valid=%v, decoder error=%v", entry.Name, entry.Valid, err)
			continue
		}
		if err != nil && answerOf(err) != InvalidArguments {
			t.Errorf("%s: member rejection answers %q", entry.Name, answerOf(err))
		}
		if err == nil && (incoming.Member == nil || incoming.Operator != nil) {
			t.Errorf("%s: decoded %+v, want one member request", entry.Name, incoming)
		}
	}
}

func TestDecodeIncomingAcceptsEveryOperatorExample(t *testing.T) {
	data, err := os.ReadFile("../../protocol/operator.v1.examples.json")
	if err != nil {
		t.Fatal(err)
	}
	var examples []struct {
		Action  string          `json:"action"`
		Request json.RawMessage `json:"request"`
	}
	if err := json.Unmarshal(data, &examples); err != nil {
		t.Fatal(err)
	}
	actions := map[string]bool{}
	for _, example := range examples {
		incoming, err := DecodeIncoming(example.Request)
		if err != nil || incoming.Operator == nil || incoming.Operator.Action() != example.Action {
			t.Errorf("%s: decoded %+v, error %v", example.Action, incoming, err)
			continue
		}
		actions[example.Action] = true
	}
	for action := range operatorRequests {
		if !actions[action] && !slices.Contains(additiveOperatorActions, action) {
			t.Errorf("no v1 example covers %s", action)
		}
	}
	for _, action := range additiveOperatorActions {
		if actions[action] {
			t.Errorf("the v1 examples cover the additive action %s", action)
		}
	}
}

// additiveOperatorActions are the operator actions that only the Go core knows. The v1
// examples leave them out; protocol/README.md describes them.
var additiveOperatorActions = []string{"operator_info", "operator_stores", "operator_station", "operator_set_goal"}

func TestOperatorInfoValidationAndCheckOrder(t *testing.T) {
	raw := `{"version":1,"key":"` + operatorCaseKey + `","action":"operator_info"}`
	incoming, err := DecodeIncoming([]byte(raw))
	if err != nil {
		t.Fatalf("operator_info valid payload failed: %v", err)
	}
	if incoming.Operator == nil || incoming.Operator.Action() != "operator_info" || incoming.Operator.OperatorKey() != operatorCaseKey {
		t.Fatalf("operator_info unexpected decode: %+v", incoming)
	}
	encoded := Encode(incoming.Operator).Compact()
	round, err := DecodeIncoming([]byte(encoded))
	if err != nil || Encode(round.Operator).Compact() != encoded {
		t.Fatalf("operator_info round-trip mismatch: encoded=%s err=%v", encoded, err)
	}

	for _, badKey := range []string{
		`{"version":99,"action":"operator_info","extra":1}`,
		`{"version":99,"key":"","action":"operator_info"}`,
		`{"version":99,"key":123,"action":"operator_info"}`,
		`{"version":99,"key":"` + strings.Repeat("k", 129) + `","action":"operator_info"}`,
	} {
		if _, err := DecodeIncoming([]byte(badKey)); !errors.Is(err, ErrOperatorKeyRejected) {
			t.Errorf("step 2 (%s): got %v, want ErrOperatorKeyRejected", badKey, err)
		}
	}
	badArg := `{"version":2,"key":"wrong-but-well-formed","action":"operator_info","extra":1}`
	if _, err := DecodeIncoming([]byte(badArg)); err == nil || errors.Is(err, ErrOperatorKeyRejected) {
		t.Errorf("step 3: got %v, want non-key validation error", err)
	}
}

func TestOperatorStoresTakesOnlyTheKey(t *testing.T) {
	raw := `{"version":1,"key":"` + operatorCaseKey + `","action":"operator_stores"}`
	incoming, err := DecodeIncoming([]byte(raw))
	if err != nil || incoming.Operator == nil || incoming.Operator.Action() != "operator_stores" {
		t.Fatalf("operator_stores decoded %+v, error %v", incoming, err)
	}
	if encoded := Encode(incoming.Operator).Compact(); encoded != `{"version":1,"key":"`+operatorCaseKey+`","action":"operator_stores"}` {
		t.Errorf("operator_stores encodes as %s", encoded)
	}
	withDirectory := `{"version":1,"key":"` + operatorCaseKey + `","action":"operator_stores","directory":"/work"}`
	if _, err := DecodeIncoming([]byte(withDirectory)); err == nil || errors.Is(err, ErrOperatorKeyRejected) {
		t.Errorf("operator_stores with a directory: got %v, want a validation error", err)
	}
	if _, err := DecodeIncoming([]byte(`{"version":1,"action":"operator_stores"}`)); !errors.Is(err, ErrOperatorKeyRejected) {
		t.Errorf("operator_stores without a key: got %v, want ErrOperatorKeyRejected", err)
	}
}

func TestAllIsOptionalAndSentOnlyWhenSet(t *testing.T) {
	lines := map[string]string{
		"operator_list":   `{"version":1,"key":"` + operatorCaseKey + `","action":"operator_list","directory":"/work"`,
		"operator_search": `{"version":1,"key":"` + operatorCaseKey + `","action":"operator_search","directory":"/work","query":"retry"`,
		"list_closed":     `{"workspace":"` + strings.Repeat("a", 64) + `","action":"list_closed"`,
		"read_closed":     `{"workspace":"` + strings.Repeat("a", 64) + `","action":"read_closed","conversation":"` + strings.Repeat("b", 24) + `"`,
	}
	for action, prefix := range lines {
		for suffix, wantAll := range map[string]bool{"}": false, `,"all":false}`: false, `,"all":true}`: true} {
			incoming, err := DecodeIncoming([]byte(prefix + suffix))
			if err != nil {
				t.Fatalf("%s%s: %v", action, suffix, err)
			}
			request := incoming.Member
			if request == nil {
				request = incoming.Operator
			}
			all, found := Encode(request).Get("all")
			if found != wantAll || (found && !all.Boolean) {
				t.Errorf("%s%s encodes all as %v (found %v), want it only when true", action, suffix, all, found)
			}
		}
	}
}

func TestOperatorEncodeRoundTrips(t *testing.T) {
	for _, entry := range loadCases(t, "../../protocol/operator.v1.cases.json") {
		if !entry.Valid {
			continue
		}
		first, err := DecodeIncoming(entry.input())
		if err != nil {
			t.Fatalf("%s: %v", entry.Name, err)
		}
		encoded := Encode(first.Operator).Compact()
		second, err := DecodeIncoming([]byte(encoded))
		if err != nil || Encode(second.Operator).Compact() != encoded {
			t.Errorf("%s: re-decoding %s gave error %v", entry.Name, encoded, err)
		}
	}
}
