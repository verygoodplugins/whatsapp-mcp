package main

import (
	"database/sql"
	"fmt"
	"strings"
	"time"

	waProto "go.mau.fi/whatsmeow/binary/proto"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
)

// handleGroupInfo applies a live group change notification to the chats table.
func handleGroupInfo(store *MessageStore, v *events.GroupInfo, logger waLog.Logger) {
	if v.Name != nil {
		at := v.Name.NameSetAt
		if at.Unix() <= 0 {
			at = v.Timestamp
		}
		if err := store.RenameGroup(v.JID, v.Name.Name, at); err != nil {
			logger.Warnf("Failed to store group name for %s: %v", v.JID, err)
		}
	}
	if v.Ephemeral != nil {
		expiration := uint32(0)
		if v.Ephemeral.IsEphemeral {
			expiration = v.Ephemeral.DisappearingTimer
		}
		if err := store.UpdateChatEphemeralSettings(v.JID.String(), expiration, v.Timestamp.Unix()); err != nil {
			logger.Warnf("Failed to store group ephemeral settings for %s: %v", v.JID, err)
		}
	}
}

// usableGroupName rejects blank names and the numeric fallbacks GetChatName
// stores, so neither can replace a real name.
func usableGroupName(name string, jid types.JID) bool {
	return jid.Server == types.GroupServer &&
		strings.TrimSpace(name) != "" && !isPlaceholderChatName(name, jid)
}

// RenameGroup applies a live rename to an existing chat row. A rename older than
// one already applied by this process is ignored. It never creates a row or
// moves last_message_time.
func (store *MessageStore) RenameGroup(jid types.JID, name string, at time.Time) error {
	if !usableGroupName(name, jid) {
		return nil
	}
	store.renameMu.Lock()
	defer store.renameMu.Unlock()
	if at.Before(store.renamedAt[jid.String()]) {
		return nil
	}
	if _, err := store.db.Exec("UPDATE chats SET name = ? WHERE jid = ?", name, jid.String()); err != nil {
		return fmt.Errorf("rename group: %w", err)
	}
	if store.renamedAt == nil {
		store.renamedAt = make(map[string]time.Time)
	}
	store.renamedAt[jid.String()] = at
	return nil
}

// historyNameIsCurrent reports whether a history-sync chunk is recent enough to
// name the chat: its newest message must be at least as new as both the newest
// one already stored and the last live rename.
func (store *MessageStore) historyNameIsCurrent(jid string, newest time.Time) (bool, error) {
	store.renameMu.Lock()
	renamedAt := store.renamedAt[jid]
	store.renameMu.Unlock()
	if newest.Before(renamedAt) {
		return false, nil
	}
	var last sql.NullTime
	err := store.db.QueryRow("SELECT last_message_time FROM chats WHERE jid = ?", jid).Scan(&last)
	if err == sql.ErrNoRows {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read last message time: %w", err)
	}
	return !last.Valid || !newest.Before(last.Time), nil
}

// historyChatName returns the name to store for a history-sync conversation.
// GetChatName keeps any stored real group name, so without this a rename the
// bridge missed is never picked up. No network call.
func historyChatName(store *MessageStore, jid types.JID, conversation *waProto.Conversation, resolved string, newest time.Time, logger waLog.Logger) string {
	// Same precedence as GetChatName.
	name := conversation.GetDisplayName()
	if name == "" {
		name = conversation.GetName()
	}
	if !usableGroupName(name, jid) {
		return resolved
	}
	current, err := store.historyNameIsCurrent(jid.String(), newest)
	if err != nil {
		logger.Warnf("Failed to refresh group name for %s: %v", jid, err)
	}
	if !current {
		return resolved
	}
	return name
}
