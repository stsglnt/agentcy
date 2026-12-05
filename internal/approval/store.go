package approval

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"time"

	_ "modernc.org/sqlite" // Registers the "sqlite" driver.
)

// Request states. A request leaves StatePending exactly once, in one UPDATE that checks
// the current state, so two decisions can never both win.
const (
	StatePending        = "pending"
	StateAllowed        = "allowed"
	StateDenied         = "denied"
	StateReleased       = "released"
	StateResolvedAtHost = "resolved_at_host"
	StateExpired        = "expired"
	StateInterrupted    = "interrupted"
	StateNotSent        = "not_sent"
)

// Delivery states of a Slack decision to the waiting hook.
const (
	DeliveryNone         = "none"
	DeliverySent         = "sent"
	DeliveryDelivered    = "delivered"
	DeliveryUnknown      = "unknown"
	DeliveryNotDelivered = "not_delivered"
)

// schema is the approval database. Times are Unix milliseconds.
const schema = `
CREATE TABLE IF NOT EXISTS approval_request (
	id TEXT PRIMARY KEY,
	ref TEXT NOT NULL UNIQUE,
	provider TEXT NOT NULL,
	session_id TEXT NOT NULL,
	turn_id TEXT NOT NULL,
	cwd TEXT NOT NULL,
	project TEXT NOT NULL,
	host TEXT NOT NULL,
	command TEXT,
	action_digest TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	deadline_at INTEGER NOT NULL,
	state TEXT NOT NULL,
	delivery TEXT NOT NULL DEFAULT 'none',
	outcome TEXT NOT NULL DEFAULT '',
	decided_at INTEGER,
	decided_team TEXT,
	decided_user TEXT,
	decided_app TEXT,
	slack_channel TEXT,
	slack_ts TEXT
);
CREATE TABLE IF NOT EXISTS approval_card_sync (
	id TEXT PRIMARY KEY,
	state TEXT NOT NULL,
	delivery TEXT NOT NULL,
	command_visible INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS approval_request_digest ON approval_request(action_digest, state);
`

// Record is one stored approval request.
type Record struct {
	ID           string
	Ref          string
	Action       Action
	Project      string
	Host         string
	ActionDigest string
	CreatedAt    time.Time
	DeadlineAt   time.Time
	State        string
	Delivery     string
	DecidedUser  string
	SlackChannel string
	SlackTS      string
}

// Clicker is the verified Slack identity behind a decision.
type Clicker struct {
	AppID  string
	TeamID string
	UserID string
}

// Store keeps approval requests in a private SQLite file.
type Store struct {
	db *sql.DB
}

// OpenStore opens or creates the approval database at path with owner-only permissions.
func OpenStore(ctx context.Context, path string) (*Store, error) {
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	file.Close()
	query := url.Values{}
	query.Add("_pragma", "busy_timeout(1000)")
	query.Add("_pragma", "journal_mode(WAL)")
	query.Set("_txlock", "immediate")
	location := url.URL{Scheme: "file", Path: path, RawQuery: query.Encode()}
	db, err := sql.Open("sqlite", location.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("create approval schema: %w", err)
	}
	return &Store{db: db}, nil
}

// Close closes the database.
func (store *Store) Close() error {
	return store.db.Close()
}

// Insert stores a new pending request.
func (store *Store) Insert(ctx context.Context, record Record) error {
	_, err := store.db.ExecContext(ctx, `
		INSERT INTO approval_request (id, ref, provider, session_id, turn_id, cwd, project, host, command,
			action_digest, created_at, deadline_at, state)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		record.ID, record.Ref, record.Action.Provider, record.Action.SessionID, record.Action.TurnID,
		record.Action.Cwd, record.Project, record.Host, record.Action.Command, record.ActionDigest,
		record.CreatedAt.UnixMilli(), record.DeadlineAt.UnixMilli(), StatePending)
	return err
}

// SetCard records the Slack message that shows a request.
func (store *Store) SetCard(ctx context.Context, id, channel, ts string) error {
	_, err := store.db.ExecContext(ctx,
		`UPDATE approval_request SET slack_channel = ?, slack_ts = ? WHERE id = ?`, channel, ts, id)
	return err
}

// Claim records a Slack decision when the request is still pending and before its
// deadline. It returns false when another decision, the host, or the deadline came
// first; the stored decision then stays as it was.
func (store *Store) Claim(ctx context.Context, id, state string, clicker Clicker, now time.Time) (bool, error) {
	if state != StateAllowed && state != StateDenied && state != StateReleased {
		return false, fmt.Errorf("claim with state %q", state)
	}
	result, err := store.db.ExecContext(ctx, `
		UPDATE approval_request
		SET state = ?, decided_at = ?, decided_app = ?, decided_team = ?, decided_user = ?
		WHERE id = ? AND state = 'pending' AND deadline_at > MAX(?, CAST(unixepoch('subsec') * 1000 AS INTEGER))`,
		state, now.UnixMilli(), clicker.AppID, clicker.TeamID, clicker.UserID, id, now.UnixMilli())
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	return changed == 1, err
}

// End moves a pending request to a final state without a Slack decision: the host
// resolved it, it expired, or its card could not be sent. It returns false when the
// request had already left pending.
func (store *Store) End(ctx context.Context, id, state string) (bool, error) {
	result, err := store.db.ExecContext(ctx,
		`UPDATE approval_request SET state = ? WHERE id = ? AND state = 'pending'`, state, id)
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	return changed == 1, err
}

// SetDelivery records how far a Slack decision reached the waiting hook.
func (store *Store) SetDelivery(ctx context.Context, id, delivery string) error {
	_, err := store.db.ExecContext(ctx, `UPDATE approval_request SET delivery = ? WHERE id = ? AND state IN ('allowed', 'denied')`, delivery, id)
	return err
}

// ForgetClosedCommands removes command text after the hold and retention windows.
func (store *Store) ForgetClosedCommands(ctx context.Context, cutoff time.Time) error {
	_, err := store.db.ExecContext(ctx, `
		UPDATE approval_request SET command = NULL
		WHERE command IS NOT NULL AND state <> 'pending'
			AND (state = 'not_sent' OR deadline_at <= ?)`, cutoff.UnixMilli())
	return err
}

// Unfinished returns requests whose hook or receipt may need recovery.
func (store *Store) Unfinished(ctx context.Context) ([]string, error) {
	rows, err := store.db.QueryContext(ctx, `SELECT id FROM approval_request WHERE state = 'pending'
		OR (state IN ('allowed', 'denied') AND delivery IN ('none', 'sent'))`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// RecoverOrphan resolves a request whose hook is no longer registered.
func (store *Store) RecoverOrphan(ctx context.Context, id string) error {
	_, err := store.db.ExecContext(ctx, `
		UPDATE approval_request
		SET state = CASE WHEN state = 'pending' THEN 'interrupted' ELSE state END,
			delivery = CASE WHEN delivery = 'sent' THEN 'unknown'
				WHEN state IN ('allowed', 'denied') AND delivery = 'none' THEN 'not_delivered'
				ELSE delivery END
		WHERE id = ?`, id)
	return err
}

// CardsToSync selects card snapshots that differ from their last successful update.
func (store *Store) CardsToSync(ctx context.Context) ([]Record, error) {
	rows, err := store.db.QueryContext(ctx, `SELECT `+recordColumns+` FROM approval_request
		WHERE slack_ts <> '' AND NOT EXISTS (
			SELECT 1 FROM approval_card_sync AS synced WHERE synced.id = approval_request.id
				AND synced.state = approval_request.state AND synced.delivery = approval_request.delivery
				AND synced.command_visible = (approval_request.command IS NOT NULL))
		ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanRecords(rows)
}

// CardSynced records exactly which snapshot was written to Slack.
func (store *Store) CardSynced(ctx context.Context, record Record) error {
	_, err := store.db.ExecContext(ctx, `
		INSERT INTO approval_card_sync (id, state, delivery, command_visible) VALUES (?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET state = excluded.state, delivery = excluded.delivery,
			command_visible = excluded.command_visible`,
		record.ID, record.State, record.Delivery, record.Action.Command != "")
	return err
}

// recordColumns lists the columns that scanRecord reads, in order.
const recordColumns = `id, ref, provider, session_id, turn_id, cwd, project, host, COALESCE(command, ''),
	action_digest, created_at, deadline_at, state, delivery, COALESCE(decided_user, ''),
	COALESCE(slack_channel, ''), COALESCE(slack_ts, '')`

// Get returns a request by ID.
func (store *Store) Get(ctx context.Context, id string) (Record, error) {
	return scanRecord(store.db.QueryRowContext(ctx, `SELECT `+recordColumns+` FROM approval_request WHERE id = ?`, id))
}

// GetByRef returns a request by the opaque reference its card buttons carry.
func (store *Store) GetByRef(ctx context.Context, ref string) (Record, error) {
	return scanRecord(store.db.QueryRowContext(ctx, `SELECT `+recordColumns+` FROM approval_request WHERE ref = ?`, ref))
}

// Recent returns the newest requests, newest first.
func (store *Store) Recent(ctx context.Context, limit int) ([]Record, error) {
	rows, err := store.db.QueryContext(ctx,
		`SELECT `+recordColumns+` FROM approval_request ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanRecords(rows)
}

// scanRecords reads a query whose columns match recordColumns.
func scanRecords(rows *sql.Rows) ([]Record, error) {
	var records []Record
	for rows.Next() {
		record, err := scanRecord(rows)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

// rowScanner is the Scan method shared by *sql.Row and *sql.Rows.
type rowScanner interface {
	Scan(dest ...any) error
}

// scanRecord reads one row of recordColumns.
func scanRecord(row rowScanner) (Record, error) {
	var record Record
	var created, deadline int64
	err := row.Scan(&record.ID, &record.Ref, &record.Action.Provider, &record.Action.SessionID,
		&record.Action.TurnID, &record.Action.Cwd, &record.Project, &record.Host, &record.Action.Command,
		&record.ActionDigest, &created, &deadline, &record.State, &record.Delivery,
		&record.DecidedUser, &record.SlackChannel, &record.SlackTS)
	if err != nil {
		return Record{}, err
	}
	record.CreatedAt = time.UnixMilli(created)
	record.DeadlineAt = time.UnixMilli(deadline)
	return record, nil
}
