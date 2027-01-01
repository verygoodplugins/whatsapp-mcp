package main

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	waProto "go.mau.fi/whatsmeow/binary/proto"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

var renameGroup = types.NewJID("120363000000000001", types.GroupServer)

var renameBase = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func seedGroup(t *testing.T, ms *MessageStore, name string) {
	t.Helper()
	if err := ms.StoreChat(renameGroup.String(), name, renameBase); err != nil {
		t.Fatalf("seed group: %v", err)
	}
}

func assertChatName(t *testing.T, ms *MessageStore, want string) {
	t.Helper()
	var got sql.NullString
	if err := ms.db.QueryRow("SELECT name FROM chats WHERE jid = ?", renameGroup.String()).Scan(&got); err != nil {
		t.Fatalf("read name: %v", err)
	}
	if got.String != want {
		t.Fatalf("chat name = %q, want %q", got.String, want)
	}
}

func renameEvent(name string, at time.Time) *events.GroupInfo {
	return &events.GroupInfo{
		JID:       renameGroup,
		Timestamp: at,
		Name:      &types.GroupName{Name: name, NameSetAt: at},
	}
}

// groupHistory is a history-sync chunk with one text message sent at ts.
func groupHistory(name string, ts time.Time) *events.HistorySync {
	return &events.HistorySync{Data: &waProto.HistorySync{
		Conversations: []*waProto.Conversation{{
			ID:   proto.String(renameGroup.String()),
			Name: proto.String(name),
			Messages: []*waProto.HistorySyncMsg{{Message: &waProto.WebMessageInfo{
				Key: &waCommon.MessageKey{
					ID:     proto.String(fmt.Sprintf("hist-%d", ts.Unix())),
					FromMe: proto.Bool(true),
				},
				MessageTimestamp: proto.Uint64(uint64(ts.Unix())),
				Message:          &waProto.Message{Conversation: proto.String("hello")},
			}}},
		}},
	}}
}

func syncHistory(ms *MessageStore, name string, ts time.Time) {
	client := newTestClientWithSelf(&mockLIDStore{}, selfPhone)
	handleHistorySync(client, ms, groupHistory(name, ts), testLogger())
}

func TestGroupInfoRenameUpdatesStoredName(t *testing.T) {
	ms := newTestMessageStore(t)
	seedGroup(t, ms, "Garden Club")

	handleGroupInfo(ms, renameEvent("Allotment Club", renameBase.Add(time.Hour)), testLogger())

	assertChatName(t, ms, "Allotment Club")
	got, _, _ := readLastMessageTime(t, ms, renameGroup.String())
	if !got.Equal(renameBase) {
		t.Fatalf("rename moved last_message_time to %v", got)
	}
}

func TestGroupInfoRenameIgnoresUnusableAndOlderNames(t *testing.T) {
	ms := newTestMessageStore(t)
	seedGroup(t, ms, "Garden Club")
	handleGroupInfo(ms, renameEvent("Allotment Club", renameBase.Add(2*time.Hour)), testLogger())

	for _, name := range []string{"", "  ", renameGroup.User, "Group " + renameGroup.User} {
		handleGroupInfo(ms, renameEvent(name, renameBase.Add(3*time.Hour)), testLogger())
		assertChatName(t, ms, "Allotment Club")
	}
	handleGroupInfo(ms, renameEvent("Garden Club", renameBase.Add(time.Hour)), testLogger())
	assertChatName(t, ms, "Allotment Club")
}

func TestGroupInfoRenameDoesNotCreateChat(t *testing.T) {
	ms := newTestMessageStore(t)
	handleGroupInfo(ms, renameEvent("Allotment Club", renameBase), testLogger())
	if _, _, found := readLastMessageTime(t, ms, renameGroup.String()); found {
		t.Fatal("a rename alone must not add a chat")
	}
}

func TestHistorySyncRefreshesStaleGroupName(t *testing.T) {
	ms := newTestMessageStore(t)
	seedGroup(t, ms, "Garden Club")

	syncHistory(ms, "Allotment Club", renameBase.Add(time.Hour))

	assertChatName(t, ms, "Allotment Club")
}

func TestHistorySyncKeepsNewerGroupName(t *testing.T) {
	later := renameBase.Add(time.Hour)
	for label, tc := range map[string]struct {
		name string
		ts   time.Time
	}{
		"older chunk":      {"Old Club", renameBase.Add(-time.Hour)},
		"blank name":       {"", later},
		"numeric name":     {renameGroup.User, later},
		"placeholder name": {"Group " + renameGroup.User, later},
	} {
		t.Run(label, func(t *testing.T) {
			ms := newTestMessageStore(t)
			seedGroup(t, ms, "Garden Club")
			syncHistory(ms, tc.name, tc.ts)
			assertChatName(t, ms, "Garden Club")
		})
	}
}

// A chunk built before a rename can carry the latest stored message and still
// hold the previous name.
func TestHistorySyncDoesNotRevertLiveRename(t *testing.T) {
	ms := newTestMessageStore(t)
	seedGroup(t, ms, "Garden Club")
	handleGroupInfo(ms, renameEvent("Allotment Club", renameBase.Add(time.Hour)), testLogger())

	syncHistory(ms, "Garden Club", renameBase)

	assertChatName(t, ms, "Allotment Club")
}
