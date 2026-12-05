package sessiontitle

import (
	"strings"
	"testing"
)

func TestFormatPutsIDNameAndRoleBeforeSubject(t *testing.T) {
	cases := []struct {
		conversation, name, role, text, want string
	}{
		{"", "Reviewer", "worker", "Review the retry behavior\nmore", "Reviewer (worker) - Review the retry behavior"},
		{"", "Lead", "lead", "Ship it", "Lead - Ship it"},
		{"", "", "worker", "Ship it", "worker - Ship it"},
		{"", "Reviewer", "worker", "  \n ", "Reviewer (worker)"},
		{"", "", "", "Ship it", "Ship it"},
		{"", "", "", "", ""},
		{"0123456789abcdef0123abcd", "Lead", "lead", "Ship it", "[abcd] Lead - Ship it"},
		{"abc", "Lead", "lead", "Ship it", "[abc] Lead - Ship it"},
		{"0123abcd", "", "", "", ""},
	}
	for _, test := range cases {
		if got := Format(test.conversation, test.name, test.role, test.text); got != test.want {
			t.Errorf("Format(%q, %q, %q, %q) = %q, want %q", test.conversation, test.name, test.role, test.text, got, test.want)
		}
	}
}

func TestSubjectUsesFirstLineAndShortensLongOnes(t *testing.T) {
	if got := Subject("\n  \n  fix   the\tbug  \nsecond"); got != "fix the bug" {
		t.Errorf("Subject = %q", got)
	}
	long := strings.Repeat("я", 70)
	if got := Subject(long); got != strings.Repeat("я", 57)+"..." {
		t.Errorf("Subject of a long line = %q", got)
	}
}
