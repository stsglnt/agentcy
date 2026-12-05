package approval

import (
	"context"
	"errors"
	"log"
	"time"
)

const maintenanceInterval = time.Second
const commandRetention = 15 * time.Minute

// waitingCard returns a placeholder that cannot authorize anything if posting
// succeeds without a usable API response.
func waitingCard() Card {
	return Card{Text: notificationText, Blocks: []any{
		map[string]any{"type": "section", "text": plainText("Approval controls are being prepared. Use the original app if they do not appear.")},
	}}
}

// wakeMaintenance requests a pass after a change. SQLite also retains outstanding work.
func (broker *Broker) wakeMaintenance() {
	select {
	case broker.wake <- struct{}{}:
	default:
	}
}

// maintain recovers abandoned requests and synchronizes card snapshots in order.
func (broker *Broker) maintain(ctx context.Context) {
	ticker := time.NewTicker(maintenanceInterval)
	defer ticker.Stop()
	var retryAt time.Time
	for ctx.Err() == nil {
		broker.reconcile(ctx)
		if !broker.now().Before(retryAt) {
			retryAt = broker.syncCards(ctx)
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		case <-broker.wake:
		}
	}
}

// reconcile resolves incomplete receipts with no live hook and scrubs retained commands.
func (broker *Broker) reconcile(ctx context.Context) {
	ids, err := broker.store.Unfinished(ctx)
	if err != nil {
		log.Printf("approvals: cannot list unfinished requests: %v", err)
		return
	}
	for _, id := range ids {
		if broker.liveDecision(id) != nil {
			continue
		}
		if broker.retryReceipt(ctx, id) {
			continue
		}
		if err := broker.store.RecoverOrphan(ctx, id); err != nil {
			log.Printf("approvals: cannot recover request %s: %v", id, err)
		}
	}
	if err := broker.store.ForgetClosedCommands(ctx, broker.now().Add(-commandRetention)); err != nil {
		log.Printf("approvals: cannot clear retained commands: %v", err)
	}
}

// retryReceipt preserves a known local handoff result across temporary write failures.
func (broker *Broker) retryReceipt(ctx context.Context, id string) bool {
	broker.mutex.Lock()
	delivery, found := broker.receipts[id]
	broker.mutex.Unlock()
	if !found {
		return false
	}
	if broker.recordDelivery(ctx, id, delivery) {
		broker.mutex.Lock()
		delete(broker.receipts, id)
		broker.mutex.Unlock()
	}
	return true
}

// syncCards publishes unsynchronized snapshots and returns Slack's next retry time.
func (broker *Broker) syncCards(ctx context.Context) time.Time {
	records, err := broker.store.CardsToSync(ctx)
	if err != nil {
		log.Printf("approvals: cannot list cards to update: %v", err)
		return time.Time{}
	}
	for _, record := range records {
		if ctx.Err() != nil {
			break
		}
		if record.State == StatePending && (broker.liveDecision(record.ID) == nil || !broker.now().Before(record.DeadlineAt)) {
			continue
		}
		if err := broker.syncCard(ctx, record); err != nil {
			var limited *RateLimitError
			if errors.As(err, &limited) {
				return broker.now().Add(limited.RetryAfter)
			}
			log.Printf("approvals: cannot update card %s: %v", record.ID, err)
		}
	}
	return time.Time{}
}

// syncCard records which snapshot reached Slack so concurrent changes stay queued.
func (broker *Broker) syncCard(ctx context.Context, record Record) error {
	if err := broker.slack.UpdateCard(ctx, record.SlackChannel, record.SlackTS, RenderCard(record, broker.machine)); err != nil {
		return err
	}
	return broker.store.CardSynced(ctx, record)
}
