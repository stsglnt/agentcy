package main

import (
	"strings"
	"testing"

	"github.com/witseko/agentcy/internal/paths"
)

const testRunCommand = "/opt/agentcy/bin/agentcy run --"

func TestHeavyReasonFindsHeavyCommands(t *testing.T) {
	cases := []struct {
		command string
		part    string
	}{
		{"go test ./...", "go test ./..."},
		{"go build -o bin/x ./cmd/x", "go build -o bin/x ./cmd/x"},
		{"make", "make"},
		{"gmake check", "gmake check"},
		{"ninja -C build", "ninja -C build"},
		{"cmake --build build", "cmake --build build"},
		{"ctest --output-on-failure", "ctest --output-on-failure"},
		{"pytest -q tests", "pytest -q tests"},
		{"py.test", "py.test"},
		{"python -m pytest tests", "python -m pytest tests"},
		{"python3 -m pytest", "python3 -m pytest"},
		{"tox -e py312", "tox -e py312"},
		{"nox", "nox"},
		{"uv run pytest", "uv run pytest"},
		{"cargo nextest run", "cargo nextest run"},
		{"cargo clippy --all-targets", "cargo clippy --all-targets"},
		{"npm test", "npm test"},
		{"pnpm build", "pnpm build"},
		{"yarn run lint", "yarn run lint"},
		{"bun run typecheck", "bun run typecheck"},
		{"npx vitest run", "npx vitest run"},
		{"pnpm exec playwright test", "pnpm exec playwright test"},
		{"yarn jest", "yarn jest"},
		{"jest --ci", "jest --ci"},
		{"tsc --noEmit", "tsc --noEmit"},
		{"mvn verify", "mvn verify"},
		{"./gradlew check", "./gradlew check"},
		{"bazel test //...", "bazel test //..."},
		{"xcodebuild test -scheme App", "xcodebuild test -scheme App"},
		{"swift test", "swift test"},
		{"dotnet build", "dotnet build"},
		{"docker build .", "docker build ."},
		{"docker compose build", "docker compose build"},
		{"golangci-lint run", "golangci-lint run"},
		{"mypy src", "mypy src"},
		{"pyright", "pyright"},
		{"/usr/local/go/bin/go test ./...", "/usr/local/go/bin/go test ./..."},
		{"go test ./... > out.log 2>&1", "go test ./... > out.log 2>&1"},
	}
	for _, testCase := range cases {
		reason, heavy := heavyReason(testCase.command, testRunCommand)
		if !heavy {
			t.Errorf("%q is not heavy", testCase.command)
			continue
		}
		wrapped := "`" + testRunCommand + " " + testCase.part + "`"
		if !strings.Contains(reason, wrapped) {
			t.Errorf("%q: the reason does not give %s: %s", testCase.command, wrapped, reason)
		}
	}
}

func TestHeavyReasonKeepsPrefixesBeforeTheWrapper(t *testing.T) {
	cases := []struct {
		command string
		wrapped string
	}{
		{"CGO_ENABLED=0 go test ./...", "CGO_ENABLED=0 " + testRunCommand + " go test ./..."},
		{"A=1 B=2 make -j4", "A=1 B=2 " + testRunCommand + " make -j4"},
		{"time go test ./...", "time " + testRunCommand + " go test ./..."},
		{"nice -n 5 cargo test", "nice -n 5 " + testRunCommand + " cargo test"},
		{"env GOFLAGS=-count=1 go test ./...", "env GOFLAGS=-count=1 " + testRunCommand + " go test ./..."},
		{"command pytest", "command " + testRunCommand + " pytest"},
	}
	for _, testCase := range cases {
		reason, heavy := heavyReason(testCase.command, testRunCommand)
		if !heavy || !strings.Contains(reason, "`"+testCase.wrapped+"`") {
			t.Errorf("%q: heavy %v, reason %s", testCase.command, heavy, reason)
		}
	}
}

func TestHeavyReasonNamesTheHeavyPartOfACompoundLine(t *testing.T) {
	cases := []struct {
		command string
		part    string
	}{
		{"cd sub && go test ./...", "go test ./..."},
		{"git status; npm test", "npm test"},
		{"go test ./... | tee log.txt", "go test ./..."},
		{"false || make check", "make check"},
		{"echo start\npytest -x", "pytest -x"},
		{"cargo build & wait", "cargo build"},
	}
	for _, testCase := range cases {
		reason, heavy := heavyReason(testCase.command, testRunCommand)
		if !heavy {
			t.Errorf("%q is not heavy", testCase.command)
			continue
		}
		if !strings.Contains(reason, "`"+testCase.part+"`") || !strings.Contains(reason, "Put `"+testRunCommand+"` in front") {
			t.Errorf("%q: the reason does not name %q: %s", testCase.command, testCase.part, reason)
		}
	}
}

func TestHeavyReasonLeavesOtherCommandsAlone(t *testing.T) {
	commands := []string{
		"",
		"ls -la",
		"git commit -m 'go test'",
		`echo "go test ./..."`,
		"echo go test",
		"go fmt ./...",
		"go mod tidy",
		"cargo fmt",
		"npm install",
		"npm run dev",
		"python script.py",
		"python -c 'print(1)'",
		"docker ps",
		"agentcy run -- go test ./...",
		"/Users/me/agentcy/bin/agentcy run -- go test ./...",
		"'/opt/My Agents/agentcy' run -- make",
		"cd sub && /opt/agentcy/bin/agentcy run -- pytest | tee log",
		"FOO=bar",
		"time",
	}
	for _, command := range commands {
		if reason, heavy := heavyReason(command, testRunCommand); heavy {
			t.Errorf("%q is heavy: %s", command, reason)
		}
	}
}

func TestHeavyReasonGivesUpOnSyntaxItCannotRead(t *testing.T) {
	commands := []string{
		"go test 'unbalanced",
		`go test "unbalanced`,
		"echo $(go test ./...)",
		"go test `pwd`",
		`echo "$(make)"`,
		"(cd sub && go test ./...)",
		"cat <<EOF\ngo test\nEOF",
		"go test \\",
	}
	for _, command := range commands {
		if reason, heavy := heavyReason(command, testRunCommand); heavy {
			t.Errorf("%q is heavy: %s", command, reason)
		}
	}
}

func TestHeavyReasonGivesTheGuidance(t *testing.T) {
	reason, heavy := heavyReason("go test ./...", testRunCommand)
	if !heavy {
		t.Fatal("go test is not heavy")
	}
	for _, expected := range []string{"shared with other agents", heavyGuidance} {
		if !strings.Contains(reason, expected) {
			t.Errorf("the reason does not say %q: %s", expected, reason)
		}
	}
}

func TestHookRunCommandQuotesThePath(t *testing.T) {
	cases := map[string]string{
		"/opt/agentcy/bin/agentcy": "/opt/agentcy/bin/agentcy run --",
		"/opt/My Agents/agentcy":   "'/opt/My Agents/agentcy' run --",
		"relative/agentcy":         "",
		"/tmp/agent'cy":            "",
		"":                         "",
	}
	for executable, expected := range cases {
		if got := paths.RunCommand(executable); got != expected {
			t.Errorf("paths.RunCommand(%q) = %q, want %q", executable, got, expected)
		}
	}
}
