package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
)

const (
	groupMemberCacheTTL = 10 * time.Minute
	groupInfoTimeout    = 5 * time.Second
)

// receiptTimes holds the three receipt stages for one recipient; a zero Time
// means the stage has not been seen.
type receiptTimes struct {
	delivered, read, played time.Time
}

func nullUTC(t time.Time) sql.NullTime {
	if t.IsZero() {
		return sql.NullTime{}
	}
	return sql.NullTime{Time: t.UTC(), Valid: true}
}

// receiptUpsertSQL keeps the earliest time per stage. SQLite's two-argument
// MIN yields NULL when either side is NULL, hence the COALESCE.
const receiptUpsertSQL = `
	INSERT INTO message_receipts (message_id, chat_jid, recipient_jid, delivered_at, read_at, played_at)
	VALUES (?, ?, ?, ?, ?, ?)
	ON CONFLICT(message_id, recipient_jid) DO UPDATE SET
		delivered_at = COALESCE(MIN(delivered_at, excluded.delivered_at), delivered_at, excluded.delivered_at),
		read_at      = COALESCE(MIN(read_at, excluded.read_at), read_at, excluded.read_at),
		played_at    = COALESCE(MIN(played_at, excluded.played_at), played_at, excluded.played_at)`

// UpsertReceipt records one receipt stage for a recipient. When foldLID is a
// different JID than recipientJID, any row already stored for that LID is
// merged into the recipient's row and removed, so one person is one row.
func (store *MessageStore) UpsertReceipt(messageID, chatJID, recipientJID, foldLID string, kind types.ReceiptType, at time.Time) error {
	if at.IsZero() {
		at = time.Now()
	}
	var tm receiptTimes
	switch kind {
	case types.ReceiptTypeDelivered:
		tm.delivered = at
	case types.ReceiptTypeRead:
		tm.read = at
	case types.ReceiptTypePlayed:
		tm.played = at
	default:
		return nil
	}

	tx, err := store.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(receiptUpsertSQL, messageID, chatJID, recipientJID,
		nullUTC(tm.delivered), nullUTC(tm.read), nullUTC(tm.played)); err != nil {
		return err
	}

	if foldLID != "" && foldLID != recipientJID {
		var d, r, p sql.NullTime
		err := tx.QueryRow(`SELECT delivered_at, read_at, played_at FROM message_receipts
			WHERE message_id = ? AND recipient_jid = ?`, messageID, foldLID).Scan(&d, &r, &p)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		if err == nil {
			if _, err := tx.Exec(receiptUpsertSQL, messageID, chatJID, recipientJID, d, r, p); err != nil {
				return err
			}
			if _, err := tx.Exec(`DELETE FROM message_receipts WHERE message_id = ? AND recipient_jid = ?`,
				messageID, foldLID); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// InsertSnapshot records the group members a sent message went to, as
// receipt rows with no times yet, plus the snapshot marker. Existing rows are
// left alone, so a receipt that arrived first is not overwritten.
func (store *MessageStore) InsertSnapshot(messageID, chatJID string, members []string, at time.Time) error {
	tx, err := store.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	for _, m := range members {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO message_receipts (message_id, chat_jid, recipient_jid)
			VALUES (?, ?, ?)`, messageID, chatJID, m); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT OR IGNORE INTO message_recipient_snapshots
		(message_id, chat_jid, recorded_at, member_count) VALUES (?, ?, ?, ?)`,
		messageID, chatJID, at.UTC(), len(members)); err != nil {
		return err
	}
	return tx.Commit()
}

// isOwnIdentity reports whether j is one of our own identities (phone or LID).
func isOwnIdentity(client *whatsmeow.Client, j types.JID) bool {
	if client == nil || client.Store == nil || j.User == "" {
		return false
	}
	if client.Store.ID != nil && client.Store.ID.User == j.User {
		return true
	}
	return !client.Store.LID.IsEmpty() && client.Store.LID.User == j.User
}

// handleReceipt processes an incoming receipt: it keeps the unread tracking
// for our own reads, and records delivered/read/played for other recipients
// of our messages.
func handleReceipt(client *whatsmeow.Client, messageStore *MessageStore, v *events.Receipt, logger waLog.Logger) {
	// Persist read state so consumers can distinguish genuine unread
	// from "latest message is inbound". Only our own reads count.
	if isSelfReadReceipt(v) {
		chatJID := resolveLIDChat(client, v.Chat, v.SenderAlt, v.RecipientAlt, v.IsFromMe).String()
		// Prefer the acknowledged messages' timestamps over the
		// receipt event time so out-of-order delivery cannot advance
		// the marker past an unread message.
		readAt := v.Timestamp
		ids := make([]string, len(v.MessageIDs))
		for i, id := range v.MessageIDs {
			ids[i] = string(id)
		}
		if ts, ok, err := messageStore.MaxMessageTimestamp(chatJID, ids); err != nil {
			logger.Warnf("Failed to look up read receipt message times for %s: %v", chatJID, err)
		} else if ok {
			readAt = ts
		}
		if err := messageStore.MarkChatRead(chatJID, readAt); err != nil {
			logger.Warnf("Failed to mark chat %s read: %v", chatJID, err)
		}
	}

	switch v.Type {
	case types.ReceiptTypeDelivered, types.ReceiptTypeRead, types.ReceiptTypePlayed:
	default:
		return
	}
	// IsFromMe is not reliable for batched group receipts (whatsmeow sets it
	// before the participant is known), so compare the sender as well.
	if v.IsFromMe || isOwnIdentity(client, v.Sender) {
		return
	}
	// Status and broadcast lists have no per-chat recipient to attribute.
	if v.Chat.Server == types.BroadcastServer {
		return
	}

	var recipient, fold types.JID
	chat := v.Chat
	if v.Chat.Server == types.GroupServer {
		recipient = resolveUserJID(client, v.Sender, v.SenderAlt).ToNonAD()
		if sender := v.Sender.ToNonAD(); sender.Server == types.HiddenUserServer {
			fold = sender
		}
	} else {
		chat = resolveLIDChat(client, v.Chat, v.SenderAlt, v.RecipientAlt, v.IsFromMe)
		recipient = chat.ToNonAD()
		if v.Chat.Server == types.HiddenUserServer {
			fold = v.Chat.ToNonAD()
		}
	}
	if recipient.IsEmpty() {
		return
	}
	for _, id := range v.MessageIDs {
		if err := messageStore.UpsertReceipt(string(id), chat.String(), recipient.String(), fold.String(), v.Type, v.Timestamp); err != nil {
			logger.Warnf("Failed to store receipt for %s: %v", id, err)
		}
	}
}

type groupMemberEntry struct {
	members []types.JID
	at      time.Time
}

// groupMemberFetch is one lookup in flight; waiters share its result.
type groupMemberFetch struct {
	done    chan struct{}
	members []types.JID
	err     error
}

// groupMemberCache keeps group member lists for a few minutes so a burst of
// sends costs one lookup.
type groupMemberCache struct {
	mu      sync.Mutex
	entries map[types.JID]groupMemberEntry
	flying  map[types.JID]*groupMemberFetch
	fetch   func(ctx context.Context, client *whatsmeow.Client, group types.JID) ([]types.JID, error)
	now     func() time.Time
}

func newGroupMemberCache() *groupMemberCache {
	return &groupMemberCache{
		entries: map[types.JID]groupMemberEntry{},
		flying:  map[types.JID]*groupMemberFetch{},
		now:     time.Now,
		fetch: func(ctx context.Context, client *whatsmeow.Client, group types.JID) ([]types.JID, error) {
			info, err := client.GetGroupInfo(ctx, group)
			if err != nil {
				return nil, err
			}
			members := make([]types.JID, 0, len(info.Participants))
			for _, p := range info.Participants {
				members = append(members, resolveUserJID(client, p.JID, p.PhoneNumber))
			}
			return members, nil
		},
	}
}

func (c *groupMemberCache) Members(client *whatsmeow.Client, group types.JID) ([]types.JID, error) {
	c.mu.Lock()
	if e, ok := c.entries[group]; ok && c.now().Sub(e.at) < groupMemberCacheTTL {
		c.mu.Unlock()
		return e.members, nil
	}
	if f, ok := c.flying[group]; ok {
		c.mu.Unlock()
		<-f.done
		return f.members, f.err
	}
	f := &groupMemberFetch{done: make(chan struct{})}
	c.flying[group] = f
	c.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), groupInfoTimeout)
	defer cancel()
	// Settle in a defer so a panicking fetch cannot leave waiters hanging.
	completed := false
	defer func() {
		if !completed {
			f.err = errors.New("group member fetch did not complete")
		}
		c.mu.Lock()
		delete(c.flying, group)
		if f.err == nil && f.members != nil {
			c.entries[group] = groupMemberEntry{members: f.members, at: c.now()}
		}
		c.mu.Unlock()
		close(f.done)
	}()
	f.members, f.err = c.fetch(ctx, client, group)
	completed = true
	return f.members, f.err
}

func (c *groupMemberCache) Invalidate(group types.JID) {
	c.mu.Lock()
	delete(c.entries, group)
	c.mu.Unlock()
}

// recordGroupSnapshot stores who a group message went to, excluding us. It
// only logs on failure: a missing snapshot just means "recipients unknown".
func recordGroupSnapshot(client *whatsmeow.Client, store *MessageStore, cache *groupMemberCache, messageID string, group types.JID, logger waLog.Logger) {
	if store == nil || cache == nil || messageID == "" {
		return
	}
	members, err := cache.Members(client, group)
	if err != nil {
		logger.Warnf("Could not list members of %s for message %s: %v", group, messageID, err)
		return
	}
	seen := map[string]bool{}
	var out []string
	for _, m := range members {
		m = m.ToNonAD()
		if m.IsEmpty() || isOwnIdentity(client, m) || seen[m.String()] {
			continue
		}
		seen[m.String()] = true
		out = append(out, m.String())
	}
	if err := store.InsertSnapshot(messageID, group.String(), out, time.Now()); err != nil {
		logger.Warnf("Failed to store recipient snapshot for %s: %v", messageID, err)
	}
}

var groupMembers = newGroupMemberCache()

// snapshotGroupSend records recipients in the background so a send or the
// event loop never waits on it.
func snapshotGroupSend(client *whatsmeow.Client, store *MessageStore, messageID string, chat types.JID, logger waLog.Logger) {
	if chat.Server != types.GroupServer || client == nil || !client.IsConnected() {
		return
	}
	cache := groupMembers
	go func() {
		defer func() {
			if r := recover(); r != nil {
				logger.Warnf("Recipient snapshot for %s panicked: %v", messageID, fmt.Sprint(r))
			}
		}()
		recordGroupSnapshot(client, store, cache, messageID, chat, logger)
	}()
}

// ownGroupSnapshotWindow bounds how old a live own group message may be and
// still get a snapshot: the member list is read now, so for a message sent
// long ago (a phone send replayed after the bridge was offline) it could be
// wrong, and no snapshot is better than a wrong complete one.
const ownGroupSnapshotWindow = 2 * time.Minute

func shouldSnapshotOwnGroupMessage(msgTime, now time.Time) bool {
	return now.Sub(msgTime) <= ownGroupSnapshotWindow
}
