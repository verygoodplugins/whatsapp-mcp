package main

import (
	"database/sql"
	"fmt"
	"sync/atomic"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waSyncAction"
	"go.mau.fi/whatsmeow/types"
	waLog "go.mau.fi/whatsmeow/util/log"
)

// WhatsApp's own call log, as the phone syncs it to linked devices.
//
// Live call events (events.CallOffer and friends) only reach a linked device
// for incoming calls. When such a call is picked up on the phone, the bridge
// sees the end of the ringing, not of the conversation, so the live row's
// duration_sec is ring time. The phone also syncs call-log records, through
// the call_log app-state index (and history sync's callLogRecords at
// pairing). Those records carry the real outcome and talk time, so they
// overwrite what the live events inferred. In practice a phone has been seen
// to sync records only for calls it placed: incoming calls answered on the
// phone keep their live row. The `source` column says which of the two a row
// reflects.

const (
	callSourceLive    = "live"
	callSourceCallLog = "call_log"
)

// Call-log records skipped by this process, from app state and history sync
// alike, to cap how many are logged.
var (
	callLogRecordsSkipped atomic.Int64
	// callLogSampleLogged makes the first stored record log raw at Info, so
	// the startTime / duration units can be checked against a live row.
	callLogSampleLogged atomic.Bool
)

// callLogSkipLogLimit caps the skipped records logged raw at Info.
const callLogSkipLogLimit = 5

func ensureCallLogColumns(db *sql.DB) error {
	if err := ensureColumn(db, "calls", "source", "TEXT NOT NULL DEFAULT 'live'"); err != nil {
		return fmt.Errorf("failed to ensure calls.source column: %w", err)
	}
	return nil
}

// callLogRow is a call-log record mapped onto the calls table.
type callLogRow struct {
	callID      string
	chatJID     string
	fromJID     string
	timestamp   time.Time
	isFromMe    bool
	callType    string
	isGroup     bool
	result      string
	durationSec sql.NullInt64 // NULL when the record has no duration
}

// callLogTimes reads a record's startTime and duration. The unit isn't
// documented. A startTime past year 5138 in seconds is taken as
// milliseconds, and the duration is assumed to use the same unit: a
// threshold on the duration itself can't tell a 60 s call in milliseconds
// from a 16-hour one in seconds.
func callLogTimes(start, duration int64) (time.Time, int64) {
	if duration < 0 {
		duration = 0
	}
	switch {
	case start <= 0:
		return time.Time{}, duration
	case start > 1e11:
		return time.UnixMilli(start).UTC(), duration / 1000
	default:
		return time.Unix(start, 0).UTC(), duration
	}
}

// callLogResult maps the phone's outcome onto the live state machine's
// vocabulary, plus "unanswered" (an outgoing call nobody picked up),
// "failed", "scheduled" and "unknown". A missing result is "unknown", not
// CONNECTED, the enum's zero value its getter would return.
func callLogResult(r *waSyncAction.CallLogRecord_CallResult, incoming bool) string {
	if r == nil {
		return "unknown"
	}
	switch *r {
	case waSyncAction.CallLogRecord_CONNECTED, waSyncAction.CallLogRecord_ACCEPTEDELSEWHERE:
		return "ended"
	case waSyncAction.CallLogRecord_ONGOING:
		return "answered"
	case waSyncAction.CallLogRecord_REJECTED:
		return "rejected"
	case waSyncAction.CallLogRecord_MISSED, waSyncAction.CallLogRecord_CANCELLED:
		if incoming {
			return "missed"
		}
		return "unanswered"
	case waSyncAction.CallLogRecord_UPCOMING:
		return "scheduled"
	default: // INVALID, UNAVAILABLE, FAILED, ABANDONED
		return "failed"
	}
}

func nonADJIDString(raw string) string {
	if raw == "" {
		return ""
	}
	jid, err := types.ParseJID(raw)
	if err != nil {
		return raw
	}
	return jid.ToNonAD().String()
}

// newCallLogRow maps a record. isSelf reports whether a JID's user is the
// paired account (phone or LID form). A record without a call ID or a peer
// is skipped: it can't be matched or attributed.
func newCallLogRow(rec *waSyncAction.CallLogRecord, isSelf func(types.JID) bool) (callLogRow, bool) {
	if rec == nil || rec.GetCallID() == "" {
		return callLogRow{}, false
	}
	incoming := rec.GetIsIncoming()
	start, duration := callLogTimes(rec.GetStartTime(), rec.GetDuration())
	row := callLogRow{
		callID:      rec.GetCallID(),
		fromJID:     nonADJIDString(rec.GetCallCreatorJID()),
		timestamp:   start,
		isFromMe:    !incoming,
		callType:    "voice",
		result:      callLogResult(rec.CallResult, incoming),
		durationSec: sql.NullInt64{Int64: duration, Valid: rec.Duration != nil},
	}
	if rec.GetIsVideo() {
		row.callType = "video"
	}
	// The participant list can include us, so only other people count
	// towards a group call.
	others := 0
	for _, p := range rec.GetParticipants() {
		if jid, err := types.ParseJID(p.GetUserJID()); err == nil && !jid.IsEmpty() && (isSelf == nil || !isSelf(jid)) {
			others++
		}
	}
	row.isGroup = rec.GetGroupJID() != "" || others > 1

	switch {
	case rec.GetGroupJID() != "":
		row.chatJID = nonADJIDString(rec.GetGroupJID())
	case incoming && row.fromJID != "":
		row.chatJID = row.fromJID
	default:
		// Outgoing 1:1 call: the peer is the participant that isn't us.
		for _, p := range rec.GetParticipants() {
			jid, err := types.ParseJID(p.GetUserJID())
			if err != nil || jid.IsEmpty() || (isSelf != nil && isSelf(jid)) {
				continue
			}
			row.chatJID = jid.ToNonAD().String()
			break
		}
	}
	if row.chatJID == "" {
		return callLogRow{}, false
	}
	return row, true
}

// StoreCallLogRow writes a call-log record onto the row for the same call,
// adding one when the bridge never saw the call (outgoing calls, calls from
// before it was linked). Both statements match on call ID alone, like the
// live path (StoreCallOffer), so a call has one row even when the record
// names the peer by phone JID and the live events by LID. Each statement is
// atomic, so a live offer racing in between can't add a second row. An
// existing row keeps its chat_jid and reason. ended_at is start + talk time,
// when known.
func (store *MessageStore) StoreCallLogRow(row callLogRow) error {
	var ts, endedAt interface{}
	if !row.timestamp.IsZero() {
		ts = row.timestamp
		if row.durationSec.Int64 > 0 {
			endedAt = row.timestamp.Add(time.Duration(row.durationSec.Int64) * time.Second)
		}
	}
	if _, err := store.db.Exec(
		`INSERT INTO calls
		 (call_id, chat_jid, from_jid, timestamp, is_from_me, call_type, is_group,
		  result, duration_sec, ended_at, source)
		 SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?
		 WHERE NOT EXISTS (SELECT 1 FROM calls WHERE call_id = ?)`,
		row.callID, row.chatJID, row.fromJID, ts, row.isFromMe, row.callType, row.isGroup,
		row.result, row.durationSec, endedAt, callSourceCallLog, row.callID,
	); err != nil {
		return err
	}
	_, err := store.db.Exec(
		`UPDATE calls SET
			from_jid = COALESCE(NULLIF(?, ''), from_jid),
			timestamp = COALESCE(?, timestamp),
			is_from_me = ?, call_type = ?, is_group = ?, result = ?,
			duration_sec = ?, ended_at = ?, source = ?
		 WHERE call_id = ?`,
		row.fromJID, ts, row.isFromMe, row.callType, row.isGroup, row.result,
		row.durationSec, endedAt, callSourceCallLog, row.callID,
	)
	return err
}

// selfJIDMatcher reports whether a JID is the paired account, in its phone
// or LID form.
func selfJIDMatcher(client *whatsmeow.Client) func(types.JID) bool {
	if client == nil || client.Store == nil {
		return nil
	}
	var users []string
	if client.Store.ID != nil {
		users = append(users, client.Store.ID.User)
	}
	if lid := client.Store.GetLID(); !lid.IsEmpty() {
		users = append(users, lid.User)
	}
	return func(jid types.JID) bool {
		for _, u := range users {
			if jid.User == u {
				return true
			}
		}
		return false
	}
}

// storeCallLogRecords stores records from an app-state mutation or a
// history sync. It returns how many were stored.
func storeCallLogRecords(client *whatsmeow.Client, store *MessageStore, records []*waSyncAction.CallLogRecord, logger waLog.Logger) int {
	isSelf := selfJIDMatcher(client)
	stored := 0
	for _, rec := range records {
		row, ok := newCallLogRow(rec, isSelf)
		if !ok {
			// Logged raw (a few times) rather than at Debug: if the phone's
			// records lack a field this mapping needs, every call would be
			// dropped and nobody would notice.
			if n := callLogRecordsSkipped.Add(1); n <= callLogSkipLogLimit {
				logger.Infof("Skipping call-log record without call ID or peer (%d): %v", n, rec)
			}
			continue
		}
		if err := store.StoreCallLogRow(row); err != nil {
			logger.Warnf("Failed to store call-log record %s: %v", row.callID, err)
			continue
		}
		if callLogSampleLogged.CompareAndSwap(false, true) {
			logger.Infof("First call-log record stored: %v", rec)
		}
		stored++
	}
	return stored
}
