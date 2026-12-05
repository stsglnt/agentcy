package approval

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestSocketModeAcknowledgesAfterHandlingTheClick(t *testing.T) {
	acks := make(chan string, 1)
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/api/apps.connections.open":
			if request.Header.Get("Authorization") != "Bearer xapp-test" {
				t.Errorf("socket URL requested without the app token")
			}
			writer.Write([]byte(`{"ok":true,"url":"ws` + strings.TrimPrefix(server.URL, "http") + `/socket"}`))
		case "/socket":
			connection, err := websocket.Accept(writer, request, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer connection.CloseNow()
			ctx := request.Context()
			connection.Write(ctx, websocket.MessageText, []byte(`{"type":"hello","connection_info":{"app_id":"A0TESTAPP1"}}`))
			connection.Write(ctx, websocket.MessageText, []byte(`{"type":"interactive","envelope_id":"failed","payload":{"simulate":"persistence failure"}}`))
			connection.Write(ctx, websocket.MessageText, []byte(`{"type":"interactive","envelope_id":"env-1","payload":{"type":"block_actions"}}`))
			_, data, err := connection.Read(ctx)
			if err == nil {
				acks <- string(data)
			}
			connection.Write(ctx, websocket.MessageText, []byte(`{"type":"disconnect","reason":"refresh_requested"}`))
			connection.Read(ctx)
		}
	}))
	defer server.Close()
	client := &SlackClient{BaseURL: server.URL + "/api/", Tokens: Tokens{AppToken: "xapp-test", BotToken: "xoxb-test"}, HTTP: server.Client()}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	handled := make(chan struct{}, 1)
	go client.RunSocketMode(ctx, "A0TESTAPP1", func(_ context.Context, payload json.RawMessage) error {
		if string(payload) == `{"simulate":"persistence failure"}` {
			return errors.New("temporary storage failure")
		}
		if string(payload) != `{"type":"block_actions"}` {
			t.Errorf("payload %s", payload)
		}
		handled <- struct{}{}
		return nil
	})
	select {
	case <-handled:
	case <-time.After(3 * time.Second):
		t.Fatal("the interactive payload was not handled")
	}
	select {
	case ack := <-acks:
		if ack != `{"envelope_id":"env-1"}` {
			t.Fatalf("ack %s", ack)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the envelope was not acknowledged")
	}
}

func TestWebAPIErrorsAndRateLimits(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/api/chat.update":
			writer.Header().Set("Retry-After", "7")
			writer.WriteHeader(http.StatusTooManyRequests)
		case "/api/chat.postMessage":
			var body map[string]any
			json.NewDecoder(request.Body).Decode(&body)
			if body["unfurl_links"] != false || body["unfurl_media"] != false {
				t.Errorf("unfurls not disabled: %v", body)
			}
			writer.Write([]byte(`{"ok":true,"channel":"D1","ts":"1.2"}`))
		default:
			writer.Write([]byte(`{"ok":false,"error":"invalid_auth"}`))
		}
	}))
	defer server.Close()
	client := &SlackClient{BaseURL: server.URL + "/api/", Tokens: Tokens{AppToken: "xapp-secret", BotToken: "xoxb-secret"}, HTTP: server.Client()}
	ctx := context.Background()
	err := client.UpdateCard(ctx, "D1", "1.2", Card{})
	var limited *RateLimitError
	if !errors.As(err, &limited) || limited.RetryAfter != 7*time.Second {
		t.Fatalf("got %v, want a 7 s rate limit", err)
	}
	if channel, ts, err := client.PostCard(ctx, "D1", Card{Text: "t"}); err != nil || channel != "D1" || ts != "1.2" {
		t.Fatalf("post: %s %s %v", channel, ts, err)
	}
	_, err = client.AuthTest(ctx)
	if err == nil || !strings.Contains(err.Error(), "invalid_auth") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("auth error %v must name Slack's code and no token", err)
	}
}

func TestParseClickNeedsExactlyOneButton(t *testing.T) {
	if _, err := ParseClick([]byte(`{"type":"block_actions","actions":[]}`)); err == nil {
		t.Fatal("accepted a payload without an action")
	}
	if _, err := ParseClick([]byte(`{"type":"view_submission","actions":[{"action_id":"a"}]}`)); err == nil {
		t.Fatal("accepted another payload type")
	}
}

func TestVerifyInstallationRequiresBotAppIdentity(t *testing.T) {
	for _, appID := range []string{"", "A0OTHERAPP", "A0TESTAPP1"} {
		t.Run("bot app "+appID, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				switch request.URL.Path {
				case "/auth.test":
					writer.Write([]byte(`{"ok":true,"team_id":"T0TESTTEAM","bot_id":"B0TESTBOT"}`))
				case "/bots.info":
					if request.Method != http.MethodGet || request.URL.Query().Get("bot") != "B0TESTBOT" {
						t.Errorf("unexpected bot lookup: %s %s", request.Method, request.URL)
					}
					json.NewEncoder(writer).Encode(map[string]any{
						"ok": true, "bot": map[string]string{"id": "B0TESTBOT", "app_id": appID},
					})
				default:
					t.Errorf("unexpected endpoint %s", request.URL.Path)
					writer.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			client := &SlackClient{BaseURL: server.URL + "/", HTTP: server.Client()}
			err := client.VerifyInstallation(t.Context(), SlackIdentity{TeamID: "T0TESTTEAM", AppID: "A0TESTAPP1"})
			if (err == nil) != (appID == "A0TESTAPP1") {
				t.Fatalf("app %q: verification returned %v", appID, err)
			}
		})
	}
}

func TestSocketModeRejectsAnotherApp(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/apps.connections.open" {
			writer.Write([]byte(`{"ok":true,"url":"ws` + strings.TrimPrefix(server.URL, "http") + `/socket"}`))
			return
		}
		connection, err := websocket.Accept(writer, request, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer connection.CloseNow()
		connection.Write(request.Context(), websocket.MessageText, []byte(`{"type":"hello","connection_info":{"app_id":"A0OTHERAPP"}}`))
	}))
	defer server.Close()
	client := &SlackClient{BaseURL: server.URL + "/", HTTP: server.Client()}
	if err := client.CheckSocketMode(t.Context(), "A0TESTAPP1"); err == nil {
		t.Fatal("Socket Mode accepted a different app")
	}
}

func TestSocketHandshakeErrorOmitsConnectionTicket(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/apps.connections.open" {
			writer.Write([]byte(`{"ok":true,"url":"wss://bad host/?ticket=fixture-value"}`))
			return
		}
		writer.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()
	client := &SlackClient{BaseURL: server.URL + "/", HTTP: server.Client()}
	err := client.CheckSocketMode(t.Context(), testApp)
	if err == nil || strings.Contains(err.Error(), "fixture-value") || strings.Contains(err.Error(), "ticket") {
		t.Fatalf("unexpected handshake error: %v", err)
	}
}
