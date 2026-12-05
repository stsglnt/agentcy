package approval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// SlackAPIBase is the Slack Web API root.
const SlackAPIBase = "https://slack.com/api/"

// maxSlackResponseBytes caps a Web API response or Socket Mode frame.
const maxSlackResponseBytes = 1 << 20

// RateLimitError is a Web API answer of HTTP 429 with the wait Slack asked for.
type RateLimitError struct {
	RetryAfter time.Duration
}

// Error describes the rate limit.
func (err *RateLimitError) Error() string {
	return fmt.Sprintf("slack rate limited, retry after %s", err.RetryAfter)
}

// SlackClient calls the Slack Web API with the bot and app tokens. It never logs them.
type SlackClient struct {
	BaseURL string
	Tokens  Tokens
	HTTP    *http.Client
	socket  atomic.Pointer[socketSessionState]
}

// socketSessionState is one verified Slack connection's lifetime.
type socketSessionState struct {
	context.Context
}

// SocketContext returns the currently verified connection, if one is active.
func (client *SlackClient) SocketContext() context.Context {
	if active := client.socket.Load(); active != nil && active.Err() == nil {
		return active.Context
	}
	return nil
}

// NewSlackClient returns a client for the real Slack Web API.
func NewSlackClient(tokens Tokens) *SlackClient {
	return &SlackClient{BaseURL: SlackAPIBase, Tokens: tokens, HTTP: &http.Client{Timeout: 15 * time.Second}}
}

// call posts a JSON body to a Web API method with token and decodes the answer into out.
// A response with "ok": false becomes an error that names Slack's error code only.
func (client *SlackClient) call(ctx context.Context, method, token string, body any, out any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, client.BaseURL+method, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json; charset=utf-8")
	request.Header.Set("Authorization", "Bearer "+token)
	return client.readResponse(request, method, out)
}

// readResponse reads a bounded Slack Web API response.
func (client *SlackClient) readResponse(request *http.Request, method string, out any) error {
	response, err := client.HTTP.Do(request)
	if err != nil {
		return fmt.Errorf("slack %s: transport failed", method)
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusTooManyRequests {
		seconds, _ := strconv.ParseInt(response.Header.Get("Retry-After"), 10, 64)
		return &RateLimitError{RetryAfter: time.Duration(min(max(seconds, 1), int64((1<<63-1)/time.Second))) * time.Second}
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxSlackResponseBytes))
	if err != nil {
		return fmt.Errorf("slack %s: transport failed", method)
	}
	var status struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(data, &status); err != nil {
		return fmt.Errorf("slack %s: HTTP %d, unreadable answer", method, response.StatusCode)
	}
	if !status.OK {
		return fmt.Errorf("slack %s: %s", method, slackErrorCode(status.Error))
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// slackErrorCode accepts only Slack's error-code shape and bounds its length.
func slackErrorCode(code string) string {
	if code == "" || len(code) > 64 {
		return "API request failed"
	}
	for _, character := range code {
		if (character < 'a' || character > 'z') && character != '_' {
			return "API request failed"
		}
	}
	return code
}

// AuthIdentity is what auth.test reports for the bot token.
type AuthIdentity struct {
	TeamID string `json:"team_id"`
	UserID string `json:"user_id"`
	BotID  string `json:"bot_id"`
}

// AuthTest returns the installation behind the bot token.
func (client *SlackClient) AuthTest(ctx context.Context) (AuthIdentity, error) {
	var identity AuthIdentity
	err := client.call(ctx, "auth.test", client.Tokens.BotToken, map[string]any{}, &identity)
	return identity, err
}

// VerifyInstallation binds the posting token to the configured workspace and app.
func (client *SlackClient) VerifyInstallation(ctx context.Context, expected SlackIdentity) error {
	identity, err := client.AuthTest(ctx)
	if err != nil {
		return err
	}
	if identity.TeamID != expected.TeamID || identity.BotID == "" {
		return errors.New("Slack bot token is outside the configured installation")
	}

	query := url.Values{"bot": {identity.BotID}}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, client.BaseURL+"bots.info?"+query.Encode(), nil)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+client.Tokens.BotToken)
	var response struct {
		Bot struct {
			ID      string `json:"id"`
			AppID   string `json:"app_id"`
			Deleted bool   `json:"deleted"`
		} `json:"bot"`
	}
	if err := client.readResponse(request, "bots.info", &response); err != nil {
		return err
	}
	if response.Bot.ID != identity.BotID || response.Bot.AppID != expected.AppID || response.Bot.Deleted {
		return errors.New("Slack bot token is outside the configured installation")
	}
	return nil
}

// OpenDM opens the bot's direct message channel with one user and returns its ID.
func (client *SlackClient) OpenDM(ctx context.Context, userID string) (string, error) {
	var answer struct {
		Channel struct {
			ID string `json:"id"`
		} `json:"channel"`
	}
	err := client.call(ctx, "conversations.open", client.Tokens.BotToken, map[string]any{"users": userID}, &answer)
	return answer.Channel.ID, err
}

// PostCard posts a card to channel with link unfurls off and returns the message's
// channel and timestamp.
func (client *SlackClient) PostCard(ctx context.Context, channel string, card Card) (string, string, error) {
	var answer struct {
		Channel string `json:"channel"`
		TS      string `json:"ts"`
	}
	err := client.call(ctx, "chat.postMessage", client.Tokens.BotToken, map[string]any{
		"channel": channel, "text": card.Text, "blocks": card.Blocks,
		"unfurl_links": false, "unfurl_media": false,
	}, &answer)
	return answer.Channel, answer.TS, err
}

// UpdateCard replaces the message at channel and ts with card.
func (client *SlackClient) UpdateCard(ctx context.Context, channel, ts string, card Card) error {
	return client.call(ctx, "chat.update", client.Tokens.BotToken, map[string]any{
		"channel": channel, "ts": ts, "text": card.Text, "blocks": card.Blocks,
	}, nil)
}

// openSocketURL asks Slack for a Socket Mode WebSocket URL with the app token.
func (client *SlackClient) openSocketURL(ctx context.Context) (string, error) {
	var answer struct {
		URL string `json:"url"`
	}
	err := client.call(ctx, "apps.connections.open", client.Tokens.AppToken, map[string]any{}, &answer)
	return answer.URL, err
}

// Click is one button press from a Slack block_actions payload, with the fields that
// bind it to an installation, a person, a message and a request.
type Click struct {
	AppID     string
	TeamID    string
	UserID    string
	ChannelID string
	MessageTS string
	ActionID  string
	Value     string
}

// blockActions is the part of a block_actions payload that the broker reads.
type blockActions struct {
	Type     string `json:"type"`
	APIAppID string `json:"api_app_id"`
	Team     struct {
		ID string `json:"id"`
	} `json:"team"`
	User struct {
		ID string `json:"id"`
	} `json:"user"`
	Container struct {
		ChannelID string `json:"channel_id"`
		MessageTS string `json:"message_ts"`
	} `json:"container"`
	Actions []struct {
		ActionID string `json:"action_id"`
		Value    string `json:"value"`
	} `json:"actions"`
}

// ParseClick reads a block_actions payload with exactly one action.
func ParseClick(payload json.RawMessage) (Click, error) {
	var actions blockActions
	if err := json.Unmarshal(payload, &actions); err != nil {
		return Click{}, err
	}
	if actions.Type != "block_actions" || len(actions.Actions) != 1 {
		return Click{}, errors.New("not a single button action")
	}
	return Click{
		AppID:     actions.APIAppID,
		TeamID:    actions.Team.ID,
		UserID:    actions.User.ID,
		ChannelID: actions.Container.ChannelID,
		MessageTS: actions.Container.MessageTS,
		ActionID:  actions.Actions[0].ActionID,
		Value:     actions.Actions[0].Value,
	}, nil
}

// socketEnvelope is one Socket Mode message.
type socketEnvelope struct {
	Type       string          `json:"type"`
	EnvelopeID string          `json:"envelope_id"`
	Payload    json.RawMessage `json:"payload"`
}

// RunSocketMode keeps a Socket Mode connection open until ctx ends and passes each
// interactive payload to handle. It acknowledges an envelope only after handle
// returns, so handle must persist the click first and finish within Slack's three
// second limit. It reconnects with backoff after errors and on Slack's disconnect.
func (client *SlackClient) RunSocketMode(ctx context.Context, appID string, handle func(context.Context, json.RawMessage) error) {
	backoff := time.Second
	for ctx.Err() == nil {
		started := time.Now()
		err := client.socketSession(ctx, appID, handle)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > time.Minute {
			backoff = time.Second
		}
		delay := backoff
		var limited *RateLimitError
		if errors.As(err, &limited) {
			delay = max(delay, limited.RetryAfter)
		}
		log.Printf("approvals: socket mode reconnecting in %s: %v", delay, err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		backoff = min(backoff*2, time.Minute)
	}
}

// CheckSocketMode verifies the receiving token without processing interactions.
func (client *SlackClient) CheckSocketMode(ctx context.Context, appID string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	connection, err := client.connectSocket(ctx, appID)
	if err != nil {
		return err
	}
	return connection.CloseNow()
}

// connectSocket verifies the app identity before returning a connection.
func (client *SlackClient) connectSocket(ctx context.Context, appID string) (*websocket.Conn, error) {
	address, err := client.openSocketURL(ctx)
	if err != nil {
		return nil, err
	}
	connection, _, err := websocket.Dial(ctx, address, &websocket.DialOptions{HTTPClient: client.HTTP})
	if err != nil {
		return nil, errors.New("Slack Socket Mode handshake failed")
	}
	connection.SetReadLimit(maxSlackResponseBytes)
	helloContext, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, data, err := connection.Read(helloContext)
	var hello struct {
		Type       string `json:"type"`
		Connection struct {
			AppID string `json:"app_id"`
		} `json:"connection_info"`
	}
	if err != nil || json.Unmarshal(data, &hello) != nil || hello.Type != "hello" ||
		appID == "" || hello.Connection.AppID != appID {
		connection.CloseNow()
		return nil, errors.New("Slack Socket Mode did not verify the configured app")
	}
	return connection, nil
}

// socketSession handles interactions on one verified Slack connection.
func (client *SlackClient) socketSession(ctx context.Context, appID string, handle func(context.Context, json.RawMessage) error) error {
	connection, err := client.connectSocket(ctx, appID)
	if err != nil {
		return err
	}
	defer connection.CloseNow()
	sessionContext, cancel := context.WithCancel(ctx)
	state := &socketSessionState{Context: sessionContext}
	client.socket.Store(state)
	defer func() {
		cancel()
		client.socket.CompareAndSwap(state, nil)
	}()
	go watchSocket(sessionContext, connection, cancel)
	log.Printf("approvals: socket mode connected")
	return readSocket(sessionContext, connection, handle)
}

// watchSocket ends a stalled session when the remote peer stops responding.
func watchSocket(ctx context.Context, connection *websocket.Conn, cancel context.CancelFunc) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pingContext, stop := context.WithTimeout(ctx, 5*time.Second)
			err := connection.Ping(pingContext)
			stop()
			if err != nil {
				cancel()
				return
			}
		}
	}
}

// readSocket processes envelopes within Slack's acknowledgement budget.
func readSocket(ctx context.Context, connection *websocket.Conn, handle func(context.Context, json.RawMessage) error) error {
	for {
		_, data, err := connection.Read(ctx)
		if err != nil {
			return errors.New("Slack Socket Mode read failed")
		}
		var envelope socketEnvelope
		if err := json.Unmarshal(data, &envelope); err != nil {
			continue
		}
		if envelope.Type == "disconnect" {
			return errors.New("Slack requested a Socket Mode reconnect")
		}
		if err := acknowledgeEnvelope(ctx, connection, envelope, handle); err != nil {
			return err
		}
	}
}

// acknowledgeEnvelope acknowledges accepted and permanently rejected events.
func acknowledgeEnvelope(ctx context.Context, connection *websocket.Conn, envelope socketEnvelope,
	handle func(context.Context, json.RawMessage) error) error {
	ackContext, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	if envelope.Type == "interactive" {
		if err := handle(ackContext, envelope.Payload); err != nil {
			log.Printf("approvals: interactive envelope could not be persisted: %v", err)
			return nil
		}
	}
	if envelope.EnvelopeID == "" || ackContext.Err() != nil {
		return nil
	}
	ack, _ := json.Marshal(map[string]string{"envelope_id": envelope.EnvelopeID})
	if err := connection.Write(ackContext, websocket.MessageText, ack); err != nil {
		return errors.New("Slack Socket Mode acknowledgement failed")
	}
	return nil
}
