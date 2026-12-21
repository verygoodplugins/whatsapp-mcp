package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

const (
	selfPN    = "15550000000@s.whatsapp.net"
	ownLIDStr = "99900000000@lid"
	peerPN    = "15550000001@s.whatsapp.net"
	peerLID   = "11100000001@lid"
	otherPN   = "15550000002@s.whatsapp.net"
	groupJID  = "120363000000000001@g.us"
	receiptT0 = "2026-01-02T10:00:00Z"
)

func mustJID(t *testing.T, s string) types.JID {
	t.Helper()
	j, err := types.ParseJID(s)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func receiptClient(t *testing.T, lids *mockLIDStore) *whatsmeow.Client {
	t.Helper()
	c := newTestClientWithSelf(lids, mustJID(t, selfPN))
	c.Store.LID = mustJID(t, ownLIDStr)
	return c
}

type receiptRow struct {
	chat                    string
	delivered, read, played sql.NullTime
}

func receiptRows(t *testing.T, ms *MessageStore, msgID string) map[string]receiptRow {
	t.Helper()
	rows, err := ms.db.Query(`SELECT recipient_jid, chat_jid, delivered_at, read_at, played_at
		FROM message_receipts WHERE message_id = ?`, msgID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]receiptRow{}
	for rows.Next() {
		var r receiptRow
		var rcpt string
		if err := rows.Scan(&rcpt, &r.chat, &r.delivered, &r.read, &r.played); err != nil {
			t.Fatal(err)
		}
		out[rcpt] = r
	}
	return out
}

func at(t *testing.T, s string) time.Time {
	t.Helper()
	ts, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return ts
}

func TestReceiptUpsertKeepsEarliestPerStageAndNeverLowers(t *testing.T) {
	ms := newTestMessageStore(t)
	t0 := at(t, receiptT0)
	// read arrives before delivered: both stages must end up present.
	must(t, ms.UpsertReceipt("m1", peerPN, peerPN, "", types.ReceiptTypeRead, t0.Add(10*time.Second)))
	must(t, ms.UpsertReceipt("m1", peerPN, peerPN, "", types.ReceiptTypeDelivered, t0))
	// A later duplicate must not move a time forward; an earlier one moves it back.
	must(t, ms.UpsertReceipt("m1", peerPN, peerPN, "", types.ReceiptTypeRead, t0.Add(60*time.Second)))
	must(t, ms.UpsertReceipt("m1", peerPN, peerPN, "", types.ReceiptTypeDelivered, t0.Add(-5*time.Second)))

	r := receiptRows(t, ms, "m1")[peerPN]
	if !r.read.Valid || !r.read.Time.Equal(t0.Add(10*time.Second)) {
		t.Errorf("read = %v, want earliest %v", r.read, t0.Add(10*time.Second))
	}
	if !r.delivered.Valid || !r.delivered.Time.Equal(t0.Add(-5*time.Second)) {
		t.Errorf("delivered = %v, want %v", r.delivered, t0.Add(-5*time.Second))
	}
	if r.played.Valid {
		t.Errorf("played should stay NULL, got %v", r.played)
	}
}

func TestReceiptZeroTimestampUsesNow(t *testing.T) {
	ms := newTestMessageStore(t)
	must(t, ms.UpsertReceipt("m1", peerPN, peerPN, "", types.ReceiptTypeDelivered, time.Time{}))
	r := receiptRows(t, ms, "m1")[peerPN]
	if !r.delivered.Valid || time.Since(r.delivered.Time) > time.Minute || r.delivered.Time.Year() < 2025 {
		t.Errorf("zero timestamp not replaced by now: %v", r.delivered)
	}
}

func TestReceiptArrivesBeforeMessageRow(t *testing.T) {
	ms := newTestMessageStore(t)
	client := receiptClient(t, &mockLIDStore{})
	handleReceipt(client, ms, &events.Receipt{
		MessageSource: types.MessageSource{Chat: mustJID(t, peerPN), Sender: mustJID(t, peerPN)},
		MessageIDs:    []types.MessageID{"early"},
		Timestamp:     at(t, receiptT0),
		Type:          types.ReceiptTypeDelivered,
	}, testLogger())
	if r, ok := receiptRows(t, ms, "early")[peerPN]; !ok || !r.delivered.Valid {
		t.Fatalf("receipt without a stored message was dropped: %+v", r)
	}
}

func TestReceiptIgnoresSelfAndOtherTypes(t *testing.T) {
	ms := newTestMessageStore(t)
	client := receiptClient(t, &mockLIDStore{})
	send := func(id string, chat, sender string, fromMe bool, typ types.ReceiptType) {
		r := &events.Receipt{
			MessageSource: types.MessageSource{Chat: mustJID(t, chat), Sender: mustJID(t, sender), IsFromMe: fromMe},
			MessageIDs:    []types.MessageID{types.MessageID(id)},
			Timestamp:     at(t, receiptT0),
			Type:          typ,
		}
		handleReceipt(client, ms, r, testLogger())
	}
	send("dm-self", peerPN, selfPN, true, types.ReceiptTypeRead)
	send("grp-self-flag", groupJID, selfPN, true, types.ReceiptTypeDelivered)
	// Batched group receipts arrive with IsFromMe=false but Sender = us.
	send("grp-self-pn", groupJID, selfPN, false, types.ReceiptTypeDelivered)
	send("grp-self-lid", groupJID, ownLIDStr, false, types.ReceiptTypeRead)
	for _, typ := range []types.ReceiptType{
		types.ReceiptTypeSender, types.ReceiptTypeRetry, types.ReceiptTypeReadSelf, types.ReceiptTypePlayedSelf,
		types.ReceiptTypeServerError, types.ReceiptTypeInactive, types.ReceiptTypePeerMsg, types.ReceiptTypeHistorySync,
	} {
		send("typ-"+string(typ), peerPN, peerPN, false, typ)
	}
	var n int
	must(t, ms.db.QueryRow("SELECT COUNT(*) FROM message_receipts").Scan(&n))
	if n != 0 {
		t.Fatalf("expected no receipt rows, got %d", n)
	}
}

func TestReceiptGroupRecipientResolvesLIDAndFoldsExistingRow(t *testing.T) {
	ms := newTestMessageStore(t)
	lidJID, pnJID := mustJID(t, peerLID), mustJID(t, peerPN)
	client := receiptClient(t, &mockLIDStore{pnByLID: map[types.JID]types.JID{lidJID: pnJID}})
	t0 := at(t, receiptT0)
	// An earlier receipt was stored under the LID before the mapping was known.
	must(t, ms.UpsertReceipt("g1", groupJID, peerLID, "", types.ReceiptTypeDelivered, t0))
	must(t, ms.UpsertReceipt("g1", groupJID, peerPN, "", types.ReceiptTypeDelivered, t0.Add(time.Minute)))

	handleReceipt(client, ms, &events.Receipt{
		MessageSource: types.MessageSource{Chat: mustJID(t, groupJID), Sender: mustJID(t, peerLID+"")},
		MessageIDs:    []types.MessageID{"g1"},
		Timestamp:     t0.Add(2 * time.Minute),
		Type:          types.ReceiptTypeRead,
	}, testLogger())

	rows := receiptRows(t, ms, "g1")
	if len(rows) != 1 {
		t.Fatalf("expected LID row folded into phone row, got %v", rows)
	}
	r := rows[peerPN]
	if !r.delivered.Time.Equal(t0) || !r.read.Time.Equal(t0.Add(2*time.Minute)) {
		t.Errorf("merged row wrong: %+v", r)
	}
}

func TestReceiptDMResolvedFromLIDChat(t *testing.T) {
	ms := newTestMessageStore(t)
	client := receiptClient(t, &mockLIDStore{})
	handleReceipt(client, ms, &events.Receipt{
		MessageSource: types.MessageSource{Chat: mustJID(t, peerLID), Sender: mustJID(t, peerLID), SenderAlt: mustJID(t, peerPN)},
		MessageIDs:    []types.MessageID{"d1"},
		Timestamp:     at(t, receiptT0),
		Type:          types.ReceiptTypePlayed,
	}, testLogger())
	if r, ok := receiptRows(t, ms, "d1")[peerPN]; !ok || !r.played.Valid {
		t.Fatalf("played receipt not recorded under phone JID: %v", receiptRows(t, ms, "d1"))
	}
}

func TestSelfReadReceiptStillMarksChatRead(t *testing.T) {
	ms := newTestMessageStore(t)
	client := receiptClient(t, &mockLIDStore{})
	must(t, ms.StoreChat(peerPN, "Peer", at(t, receiptT0)))
	handleReceipt(client, ms, &events.Receipt{
		MessageSource: types.MessageSource{Chat: mustJID(t, peerPN), Sender: mustJID(t, selfPN), IsFromMe: true},
		MessageIDs:    []types.MessageID{"x"},
		Timestamp:     at(t, receiptT0),
		Type:          types.ReceiptTypeReadSelf,
	}, testLogger())
	var lr sql.NullTime
	must(t, ms.db.QueryRow("SELECT last_read_time FROM chats WHERE jid = ?", peerPN).Scan(&lr))
	if !lr.Valid {
		t.Fatal("read-self receipt no longer marks the chat read")
	}
	var n int
	must(t, ms.db.QueryRow("SELECT COUNT(*) FROM message_receipts").Scan(&n))
	if n != 0 {
		t.Fatalf("self read recorded as recipient receipt")
	}
}

func fakeMemberCache(members []types.JID, err error, calls *int) *groupMemberCache {
	c := newGroupMemberCache()
	c.fetch = func(context.Context, *whatsmeow.Client, types.JID) ([]types.JID, error) {
		*calls++
		return members, err
	}
	return c
}

func TestSnapshotExcludesSelfAndKeepsExistingReceipt(t *testing.T) {
	ms := newTestMessageStore(t)
	client := receiptClient(t, &mockLIDStore{})
	t0 := at(t, receiptT0)
	must(t, ms.UpsertReceipt("s1", groupJID, peerPN, "", types.ReceiptTypeRead, t0))
	var calls int
	cache := fakeMemberCache([]types.JID{
		mustJID(t, selfPN), mustJID(t, ownLIDStr), mustJID(t, peerPN), mustJID(t, otherPN), mustJID(t, otherPN),
	}, nil, &calls)

	recordGroupSnapshot(client, ms, cache, "s1", mustJID(t, groupJID), testLogger())

	rows := receiptRows(t, ms, "s1")
	if len(rows) != 2 {
		t.Fatalf("want 2 recipients (self excluded, deduped), got %v", rows)
	}
	if !rows[peerPN].read.Valid {
		t.Error("snapshot overwrote an existing receipt row")
	}
	if rows[otherPN].delivered.Valid || rows[otherPN].read.Valid {
		t.Error("new snapshot rows should have no times")
	}
	var count int
	must(t, ms.db.QueryRow("SELECT member_count FROM message_recipient_snapshots WHERE message_id = 's1'").Scan(&count))
	if count != 2 {
		t.Errorf("member_count = %d, want 2", count)
	}
}

func TestSnapshotFailureRecordsNothing(t *testing.T) {
	ms := newTestMessageStore(t)
	var calls int
	cache := fakeMemberCache(nil, errors.New("boom"), &calls)
	recordGroupSnapshot(receiptClient(t, &mockLIDStore{}), ms, cache, "s2", mustJID(t, groupJID), testLogger())
	var n int
	must(t, ms.db.QueryRow("SELECT COUNT(*) FROM message_recipient_snapshots").Scan(&n))
	if n != 0 {
		t.Fatal("snapshot recorded despite member lookup failure")
	}
}

func TestSnapshotMemberCacheReusesInvalidatesAndExpires(t *testing.T) {
	var calls int
	cache := fakeMemberCache([]types.JID{mustJID(t, peerPN)}, nil, &calls)
	now := at(t, receiptT0)
	cache.now = func() time.Time { return now }
	g := mustJID(t, groupJID)
	for i := 0; i < 2; i++ {
		if _, err := cache.Members(nil, g); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("second lookup should hit the cache, fetches=%d", calls)
	}
	cache.Invalidate(g)
	_, _ = cache.Members(nil, g)
	if calls != 2 {
		t.Fatalf("invalidated entry should refetch, fetches=%d", calls)
	}
	now = now.Add(groupMemberCacheTTL + time.Second)
	_, _ = cache.Members(nil, g)
	if calls != 3 {
		t.Fatalf("expired entry should refetch, fetches=%d", calls)
	}
}

func TestSendResponseIncludesMessageID(t *testing.T) {
	b, _ := json.Marshal(SendMessageResponse{Success: true, Message: "ok", MessageID: "ABC123"})
	var m map[string]any
	must(t, json.Unmarshal(b, &m))
	if m["message_id"] != "ABC123" {
		t.Errorf("message_id missing from send response: %s", b)
	}
	b, _ = json.Marshal(SendMessageResponse{Success: false, Message: "no"})
	m = map[string]any{}
	must(t, json.Unmarshal(b, &m))
	if _, ok := m["message_id"]; ok {
		t.Errorf("failed send should omit message_id: %s", b)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestReceiptIgnoresBroadcastAndStatusChats(t *testing.T) {
	ms := newTestMessageStore(t)
	client := receiptClient(t, &mockLIDStore{})
	for _, chat := range []string{"status@broadcast", "12345@broadcast"} {
		handleReceipt(client, ms, &events.Receipt{
			MessageSource: types.MessageSource{Chat: mustJID(t, chat), Sender: mustJID(t, peerPN)},
			MessageIDs:    []types.MessageID{"bc-" + chat},
			Timestamp:     at(t, receiptT0),
			Type:          types.ReceiptTypeRead,
		}, testLogger())
		if n := len(receiptRows(t, ms, "bc-"+chat)); n != 0 {
			t.Errorf("%s: broadcast receipt recorded %d rows", chat, n)
		}
	}
}

func TestGroupMemberCacheSharesOneInFlightFetch(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	cache := newGroupMemberCache()
	cache.fetch = func(context.Context, *whatsmeow.Client, types.JID) ([]types.JID, error) {
		calls.Add(1)
		<-release
		return []types.JID{mustJID(t, peerPN)}, nil
	}
	g := mustJID(t, groupJID)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m, err := cache.Members(nil, g)
			if err != nil || len(m) != 1 {
				t.Errorf("members=%v err=%v", m, err)
			}
		}()
	}
	// Let the callers pile up behind the first fetch.
	for calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	if n := calls.Load(); n != 1 {
		t.Fatalf("concurrent lookups fetched %d times, want 1", n)
	}
}

func TestGroupMemberCachePanickingFetchGivesWaitersAnError(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	cache := newGroupMemberCache()
	cache.fetch = func(context.Context, *whatsmeow.Client, types.JID) ([]types.JID, error) {
		calls.Add(1)
		<-release
		panic("boom")
	}
	g := mustJID(t, groupJID)
	panicked := make(chan any, 1)
	go func() {
		defer func() { panicked <- recover() }()
		_, _ = cache.Members(nil, g)
	}()
	for calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	type result struct {
		members []types.JID
		err     error
	}
	got := make(chan result, 1)
	go func() {
		m, err := cache.Members(nil, g)
		got <- result{m, err}
	}()
	// Let the waiter queue behind the in-flight fetch.
	time.Sleep(20 * time.Millisecond)
	close(release)
	if r := <-panicked; r == nil {
		t.Fatal("the fetching caller should still see the panic")
	}
	if r := <-got; r.err == nil {
		t.Fatalf("waiter got members=%v err=nil after a panicking fetch, want an error", r.members)
	}
}

func TestSnapshotOnlyForRecentOwnGroupMessages(t *testing.T) {
	now := at(t, receiptT0)
	cases := map[string]struct {
		msgTime time.Time
		want    bool
	}{
		"recent":      {now.Add(-10 * time.Second), true},
		"old":         {now.Add(-3 * time.Minute), false},
		"future skew": {now.Add(30 * time.Second), true},
	}
	for name, c := range cases {
		if got := shouldSnapshotOwnGroupMessage(c.msgTime, now); got != c.want {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}
}

func TestReceiptDMStoresResolvedChatNotLID(t *testing.T) {
	ms := newTestMessageStore(t)
	client := receiptClient(t, &mockLIDStore{})
	handleReceipt(client, ms, &events.Receipt{
		MessageSource: types.MessageSource{Chat: mustJID(t, peerLID), Sender: mustJID(t, peerLID), SenderAlt: mustJID(t, peerPN)},
		MessageIDs:    []types.MessageID{"d2"},
		Timestamp:     at(t, receiptT0),
		Type:          types.ReceiptTypeRead,
	}, testLogger())
	if r := receiptRows(t, ms, "d2")[peerPN]; r.chat != peerPN {
		t.Fatalf("chat_jid = %q, want %q", r.chat, peerPN)
	}
}

func TestReceiptGroupMembersGetSeparateRows(t *testing.T) {
	ms := newTestMessageStore(t)
	client := receiptClient(t, &mockLIDStore{})
	for _, who := range []string{peerPN, otherPN} {
		handleReceipt(client, ms, &events.Receipt{
			MessageSource: types.MessageSource{Chat: mustJID(t, groupJID), Sender: mustJID(t, who)},
			MessageIDs:    []types.MessageID{"g2"},
			Timestamp:     at(t, receiptT0),
			Type:          types.ReceiptTypeRead,
		}, testLogger())
	}
	rows := receiptRows(t, ms, "g2")
	if len(rows) != 2 || !rows[peerPN].read.Valid || !rows[otherPN].read.Valid {
		t.Fatalf("want two read rows, got %v", rows)
	}
}
