package main

import (
	"testing"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

func TestResolveLIDChat_NilClientFallsBackToLID(t *testing.T) {
	lid := types.JID{User: "184125298348272", Server: types.HiddenUserServer}

	// No alt hint and no client: must not panic, must return the LID unchanged.
	got := resolveLIDChat(nil, lid, types.EmptyJID, types.EmptyJID, false)
	if got != lid {
		t.Fatalf("expected unresolved LID %s, got %s", lid, got)
	}

	// A client whose store has no LID map behaves the same way.
	got = resolveLIDChat(&whatsmeow.Client{}, lid, types.EmptyJID, types.EmptyJID, false)
	if got != lid {
		t.Fatalf("expected unresolved LID %s with empty client, got %s", lid, got)
	}
}

// In a LID chat the fallback name is the resolved phone number, not the LID.
// PushName must replace that placeholder, but never a real stored name.
func TestHandleMessage_PushNameInLIDChat(t *testing.T) {
	lid := types.NewJID("100000000000001", types.HiddenUserServer)
	phone := types.NewJID("15550000001", types.DefaultUserServer)

	for _, tc := range []struct {
		name, stored, want string
	}{
		{name: "new contact", want: "Alex Doe"},
		{name: "stored placeholder", stored: phone.User, want: "Alex Doe"},
		{name: "stored real name", stored: "Sam Roe", want: "Sam Roe"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ms := newTestMessageStore(t)
			if tc.stored != "" {
				if err := ms.StoreChatName(phone.String(), tc.stored); err != nil {
					t.Fatal(err)
				}
			}
			msg := buildTextMessage(lid, lid, phone, types.EmptyJID, false, "hello")
			msg.Info.PushName = "Alex Doe"

			handleMessage(newTestClient(&mockLIDStore{}), ms, msg, testLogger())

			if got, _ := queryChat(ms, phone.String()); got != tc.want {
				t.Fatalf("chat name = %q, want %q", got, tc.want)
			}
		})
	}
}
