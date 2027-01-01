package main

import (
	"database/sql"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waSyncAction"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

type storedCall struct {
	chatJID, result, callType, source string
	isFromMe, isGroup                 bool
	duration                          sql.NullInt64
	reason                            sql.NullString
	timestamp                         time.Time
}

func newCallStore(t *testing.T) *MessageStore {
	t.Helper()
	ms := newTestMessageStore(t)
	if err := ensureMessageStoreSchema(ms.db); err != nil {
		t.Fatalf("schema: %v", err)
	}
	return ms
}

func readCall(t *testing.T, ms *MessageStore, callID string) (storedCall, bool) {
	t.Helper()
	var c storedCall
	err := ms.db.QueryRow(
		`SELECT chat_jid, result, call_type, source, is_from_me, is_group, duration_sec, reason, timestamp
		 FROM calls WHERE call_id = ?`, callID,
	).Scan(&c.chatJID, &c.result, &c.callType, &c.source, &c.isFromMe, &c.isGroup, &c.duration, &c.reason, &c.timestamp)
	if err == sql.ErrNoRows {
		return c, false
	}
	if err != nil {
		t.Fatalf("read call %s: %v", callID, err)
	}
	return c, true
}

func selfIs(users ...string) func(types.JID) bool {
	return func(j types.JID) bool {
		for _, u := range users {
			if j.User == u {
				return true
			}
		}
		return false
	}
}

func TestCallLogRecordOverridesLiveRingTime(t *testing.T) {
	ms := newCallStore(t)
	start := time.Date(2026, 11, 30, 15, 59, 43, 0, time.UTC)
	peer := "86350596112@lid"
	// Live events for a call answered on the phone: the bridge only sees
	// 5 s of ringing.
	if err := ms.StoreCallOffer("C1", peer, peer, start, false, "voice", false); err != nil {
		t.Fatal(err)
	}
	if err := ms.MarkCallTerminated("C1", "accepted_elsewhere", start.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}

	rec := &waSyncAction.CallLogRecord{
		CallID:         proto.String("C1"),
		CallCreatorJID: proto.String("972500000001:3@s.whatsapp.net"),
		IsIncoming:     proto.Bool(true),
		CallResult:     waSyncAction.CallLogRecord_CONNECTED.Enum(),
		StartTime:      proto.Int64(start.Unix()),
		Duration:       proto.Int64(754),
	}
	row, ok := newCallLogRow(rec, selfIs("972599999999"))
	if !ok {
		t.Fatal("record skipped")
	}
	if err := ms.StoreCallLogRow(row); err != nil {
		t.Fatal(err)
	}

	got, found := readCall(t, ms, "C1")
	if !found {
		t.Fatal("call row missing")
	}
	if got.chatJID != peer {
		t.Errorf("chat_jid = %q, want the live row's %q kept", got.chatJID, peer)
	}
	if got.result != "ended" || got.duration.Int64 != 754 || got.source != callSourceCallLog {
		t.Errorf("got result=%s duration=%v source=%s, want ended/754/call_log", got.result, got.duration, got.source)
	}
	if got.reason.String != "accepted_elsewhere" {
		t.Errorf("reason = %q, want the live reason kept", got.reason.String)
	}
	var n int
	_ = ms.db.QueryRow("SELECT COUNT(*) FROM calls").Scan(&n)
	if n != 1 {
		t.Errorf("rows = %d, want 1 (update, not insert)", n)
	}
}

func TestCallLogRecordInsertsOutgoingCall(t *testing.T) {
	ms := newCallStore(t)
	start := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	rec := &waSyncAction.CallLogRecord{
		CallID:         proto.String("OUT1"),
		CallCreatorJID: proto.String("972599999999:5@s.whatsapp.net"),
		IsIncoming:     proto.Bool(false),
		IsVideo:        proto.Bool(true),
		CallResult:     waSyncAction.CallLogRecord_MISSED.Enum(),
		StartTime:      proto.Int64(start.UnixMilli()), // milliseconds
		Participants: []*waSyncAction.CallLogRecord_ParticipantInfo{
			{UserJID: proto.String("111111111111111@lid")}, // our own LID
			{UserJID: proto.String("972500000002@s.whatsapp.net")},
		},
	}
	row, ok := newCallLogRow(rec, selfIs("972599999999", "111111111111111"))
	if !ok {
		t.Fatal("record skipped")
	}
	if err := ms.StoreCallLogRow(row); err != nil {
		t.Fatal(err)
	}
	got, found := readCall(t, ms, "OUT1")
	if !found {
		t.Fatal("outgoing call not inserted")
	}
	if got.chatJID != "972500000002@s.whatsapp.net" || !got.isFromMe || got.isGroup || got.callType != "video" || got.result != "unanswered" {
		t.Errorf("got %+v", got)
	}
	if !got.timestamp.Equal(start) {
		t.Errorf("timestamp = %v, want %v (startTime in ms)", got.timestamp, start)
	}
}

func TestCallLogRecordSkipsUnattributable(t *testing.T) {
	if _, ok := newCallLogRow(&waSyncAction.CallLogRecord{IsIncoming: proto.Bool(true)}, nil); ok {
		t.Error("record without call ID was kept")
	}
	rec := &waSyncAction.CallLogRecord{CallID: proto.String("X"), IsIncoming: proto.Bool(false)}
	if _, ok := newCallLogRow(rec, nil); ok {
		t.Error("outgoing record without a peer was kept")
	}
}

func TestCallLogResultMapping(t *testing.T) {
	cases := []struct {
		r        waSyncAction.CallLogRecord_CallResult
		incoming bool
		want     string
	}{
		{waSyncAction.CallLogRecord_CONNECTED, false, "ended"},
		{waSyncAction.CallLogRecord_ACCEPTEDELSEWHERE, true, "ended"},
		{waSyncAction.CallLogRecord_REJECTED, true, "rejected"},
		{waSyncAction.CallLogRecord_MISSED, true, "missed"},
		{waSyncAction.CallLogRecord_CANCELLED, true, "missed"},
		{waSyncAction.CallLogRecord_CANCELLED, false, "unanswered"},
		{waSyncAction.CallLogRecord_FAILED, false, "failed"},
		{waSyncAction.CallLogRecord_UPCOMING, false, "scheduled"},
	}
	for _, c := range cases {
		if got := callLogResult(c.r.Enum(), c.incoming); got != c.want {
			t.Errorf("callLogResult(%v, incoming=%v) = %q, want %q", c.r, c.incoming, got, c.want)
		}
	}
	// Absent, not CONNECTED (the getter's zero value).
	if got := callLogResult(nil, true); got != "unknown" {
		t.Errorf("callLogResult(nil) = %q, want unknown", got)
	}
}

func countCalls(t *testing.T, ms *MessageStore) int {
	t.Helper()
	var n int
	if err := ms.db.QueryRow("SELECT COUNT(*) FROM calls").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func connectedRecord(callID, creator string, start time.Time, durationSec int64) *waSyncAction.CallLogRecord {
	return &waSyncAction.CallLogRecord{
		CallID:         proto.String(callID),
		CallCreatorJID: proto.String(creator),
		IsIncoming:     proto.Bool(true),
		CallResult:     waSyncAction.CallLogRecord_CONNECTED.Enum(),
		StartTime:      proto.Int64(start.Unix()),
		Duration:       proto.Int64(durationSec),
	}
}

func storeRecord(t *testing.T, ms *MessageStore, rec *waSyncAction.CallLogRecord) {
	t.Helper()
	row, ok := newCallLogRow(rec, selfIs("972599999999"))
	if !ok {
		t.Fatal("record skipped")
	}
	if err := ms.StoreCallLogRow(row); err != nil {
		t.Fatal(err)
	}
}

// After downtime, app-state patches and offline call stanzas interleave, so
// live events can land after the call-log record.
func TestLiveEventsAfterCallLogKeepTalkTime(t *testing.T) {
	ms := newCallStore(t)
	start := time.Date(2026, 11, 30, 15, 59, 43, 0, time.UTC)
	peer := "86350596112@lid"
	if err := ms.StoreCallOffer("C1", peer, peer, start, false, "voice", false); err != nil {
		t.Fatal(err)
	}
	storeRecord(t, ms, connectedRecord("C1", "972500000001@s.whatsapp.net", start, 754))
	if err := ms.MarkCallAnswered("C1"); err != nil {
		t.Fatal(err)
	}
	if err := ms.MarkCallTerminated("C1", "accepted_elsewhere", start.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	got, _ := readCall(t, ms, "C1")
	if got.result != "ended" || got.duration.Int64 != 754 || got.source != callSourceCallLog {
		t.Errorf("got result=%s duration=%v source=%s, want ended/754/call_log", got.result, got.duration, got.source)
	}
}

// The record names the peer by phone JID, live events by LID: still one row.
func TestCallLogBeforeLiveOfferKeepsOneRow(t *testing.T) {
	ms := newCallStore(t)
	start := time.Date(2026, 11, 30, 15, 59, 43, 0, time.UTC)
	peer := "86350596112@lid"
	storeRecord(t, ms, connectedRecord("C1", "972500000001@s.whatsapp.net", start, 754))
	if err := ms.StoreCallOffer("C1", peer, peer, start, false, "voice", false); err != nil {
		t.Fatal(err)
	}
	if err := ms.MarkCallTerminated("C1", "timeout", start.Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}
	if n := countCalls(t, ms); n != 1 {
		t.Fatalf("rows = %d, want 1", n)
	}
	got, _ := readCall(t, ms, "C1")
	if got.result != "ended" || got.duration.Int64 != 754 {
		t.Errorf("got result=%s duration=%v, want ended/754 (no phantom missed call)", got.result, got.duration)
	}
}

func TestCallLogMillisecondUnitsApplyToDuration(t *testing.T) {
	start := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	gotStart, gotDur := callLogTimes(start.UnixMilli(), 60_000)
	if !gotStart.Equal(start) || gotDur != 60 {
		t.Errorf("ms record: got %v / %d s, want %v / 60 s", gotStart, gotDur, start)
	}
	gotStart, gotDur = callLogTimes(start.Unix(), 60)
	if !gotStart.Equal(start) || gotDur != 60 {
		t.Errorf("s record: got %v / %d s, want %v / 60 s", gotStart, gotDur, start)
	}
}

// Live timestamps arrive in the host's zone; they must be stored in UTC so
// text order matches the UTC call-log rows.
func TestLiveCallTimestampsStoredInUTC(t *testing.T) {
	ms := newCallStore(t)
	zone := time.FixedZone("IST", 2*60*60)
	start := time.Date(2026, 11, 30, 17, 0, 0, 0, zone)
	if err := ms.StoreCallOffer("C1", "x@lid", "x@lid", start, false, "voice", false); err != nil {
		t.Fatal(err)
	}
	if err := ms.MarkCallTerminated("C1", "timeout", start.Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}
	var ts, ended string
	if err := ms.db.QueryRow("SELECT CAST(timestamp AS TEXT), CAST(ended_at AS TEXT) FROM calls WHERE call_id = 'C1'").Scan(&ts, &ended); err != nil {
		t.Fatal(err)
	}
	if ts != "2026-11-30 15:00:00+00:00" || ended != "2026-11-30 15:00:30+00:00" {
		t.Errorf("stored %q / %q, want UTC text", ts, ended)
	}
	_, dur, _, _ := queryCallResult(ms, "C1", "x@lid")
	if dur.Int64 != 30 {
		t.Errorf("duration = %v, want 30", dur)
	}
}

// A record without a duration must not read as a call with zero talk time.
func TestStoreCallLogRow_MissingDurationIsNull(t *testing.T) {
	for name, tc := range map[string]struct {
		duration *int64
		want     sql.NullInt64
	}{
		"missing": {nil, sql.NullInt64{}},
		"zero":    {proto.Int64(0), sql.NullInt64{Valid: true}},
	} {
		t.Run(name, func(t *testing.T) {
			ms := newTestMessageStore(t)
			rec := connectedRecord("D1", "15550000001@s.whatsapp.net", time.Unix(1764500000, 0), 0)
			rec.Duration = tc.duration
			row, ok := newCallLogRow(rec, nil)
			if !ok {
				t.Fatal("record was skipped")
			}
			if err := ms.StoreCallLogRow(row); err != nil {
				t.Fatal(err)
			}
			var got sql.NullInt64
			if err := ms.db.QueryRow("SELECT duration_sec FROM calls WHERE call_id = 'D1'").Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("duration_sec = %v, want %v", got, tc.want)
			}
		})
	}
}
