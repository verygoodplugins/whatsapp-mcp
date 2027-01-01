package main

import (
	"strings"
	"testing"
	"time"

	waProto "go.mau.fi/whatsmeow/binary/proto"
	"google.golang.org/protobuf/proto"
)

func TestDescribeUnhandledHousekeepingOnly(t *testing.T) {
	msg := &waProto.Message{
		SenderKeyDistributionMessage: &waProto.SenderKeyDistributionMessage{GroupID: proto.String("g")},
		MessageContextInfo:           &waProto.MessageContextInfo{},
	}
	if kinds, _ := describeUnhandled(msg); len(kinds) != 0 {
		t.Fatalf("housekeeping message reported as unhandled: %v", kinds)
	}
	if kinds, _ := describeUnhandled(nil); len(kinds) != 0 {
		t.Fatalf("nil message reported as unhandled: %v", kinds)
	}
}

func TestDescribeUnhandledPollKeepsText(t *testing.T) {
	msg := &waProto.Message{
		PollCreationMessageV3: &waProto.PollCreationMessage{
			Name: proto.String("Pizza or curry?"),
			Options: []*waProto.PollCreationMessage_Option{
				{OptionName: proto.String("Pizza")},
			},
		},
		SenderKeyDistributionMessage: &waProto.SenderKeyDistributionMessage{GroupID: proto.String("g")},
	}
	kinds, text := describeUnhandled(msg)
	if len(kinds) != 1 || kinds[0] != "pollCreationMessageV3" {
		t.Fatalf("kinds = %v", kinds)
	}
	if text != "Pizza or curry?\nPizza" {
		t.Fatalf("text = %q", text)
	}
	if got := unhandledContent(kinds, text); got != text {
		t.Fatalf("content = %q", got)
	}
}

func TestDescribeUnhandledSkipsQuotedText(t *testing.T) {
	msg := &waProto.Message{
		PollCreationMessageV3: &waProto.PollCreationMessage{
			ContextInfo: &waProto.ContextInfo{
				QuotedMessage: &waProto.Message{Conversation: proto.String("someone else's words")},
			},
		},
	}
	kinds, text := describeUnhandled(msg)
	if text != "" {
		t.Fatalf("quoted text leaked: %q", text)
	}
	if got := unhandledContent(kinds, text); !strings.HasPrefix(got, "[unsupported WhatsApp message: pollCreationMessageV3") {
		t.Fatalf("placeholder = %q", got)
	}
}

func TestDescribeUnhandledUnwrapsEphemeral(t *testing.T) {
	msg := &waProto.Message{
		EphemeralMessage: &waProto.FutureProofMessage{Message: &waProto.Message{
			EventMessage: &waProto.EventMessage{Name: proto.String("Quiz night")},
		}},
	}
	kinds, text := describeUnhandled(msg)
	if len(kinds) != 1 || kinds[0] != "eventMessage" || text != "Quiz night" {
		t.Fatalf("kinds = %v, text = %q", kinds, text)
	}
}

func TestHandleMessage_UnhandledTypeIsStoredWithItsText(t *testing.T) {
	t.Setenv("WEBHOOK_ENABLED", "false")
	client := newTestClient(&mockLIDStore{})
	ms := newTestMessageStore(t)
	ev := textEvent("poll-1", "", time.Unix(1710000000, 0))
	ev.Message = &waProto.Message{
		PollCreationMessageV3:        &waProto.PollCreationMessage{Name: proto.String("Pizza or curry?")},
		SenderKeyDistributionMessage: &waProto.SenderKeyDistributionMessage{GroupID: proto.String("g")},
	}

	handleMessage(client, ms, ev, testLogger())

	var content string
	if err := ms.db.QueryRow("SELECT content FROM messages WHERE id = ?", "poll-1").Scan(&content); err != nil {
		t.Fatalf("unhandled message type must be stored: %v", err)
	}
	if content != "Pizza or curry?" {
		t.Fatalf("content = %q", content)
	}
}

func TestHandleMessage_HousekeepingOnlyStaysUnstored(t *testing.T) {
	t.Setenv("WEBHOOK_ENABLED", "false")
	client := newTestClient(&mockLIDStore{})
	ms := newTestMessageStore(t)
	ev := textEvent("skdm-1", "", time.Unix(1710000000, 0))
	ev.Message = &waProto.Message{
		SenderKeyDistributionMessage: &waProto.SenderKeyDistributionMessage{GroupID: proto.String("g")},
	}

	handleMessage(client, ms, ev, testLogger())

	var n int
	if err := ms.db.QueryRow("SELECT COUNT(*) FROM messages WHERE id = ?", "skdm-1").Scan(&n); err != nil || n != 0 {
		t.Fatalf("housekeeping-only message must not be stored: n=%d err=%v", n, err)
	}
}
