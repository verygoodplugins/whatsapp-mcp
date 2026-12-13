package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

// maxTypingSeconds caps how long one /api/send may hold "typing…".
const maxTypingSeconds = 60

// typingRefresh: WhatsApp drops the composing state after 10-25 s, so a
// longer wait says it again.
const typingRefresh = 8 * time.Second

// typingTargets returns where "typing…" has to go for a recipient. Most
// chats now live under the contact's LID, and composing sent only to the
// phone-number JID never shows there; send resolves the LID by itself,
// presence does not. Both get it, since an older chat may sit under the
// number.
func typingTargets(client *whatsmeow.Client, recipient string) ([]types.JID, error) {
	var jid types.JID
	if strings.Contains(recipient, "@") {
		parsed, err := types.ParseJID(recipient)
		if err != nil {
			return nil, fmt.Errorf("parse recipient: %w", err)
		}
		jid = parsed
	} else {
		jid = types.JID{User: recipient, Server: types.DefaultUserServer}
	}
	targets := []types.JID{}
	if jid.Server == types.DefaultUserServer {
		if lid, err := client.Store.LIDs.GetLIDForPN(context.Background(), jid); err == nil && !lid.IsEmpty() {
			targets = append(targets, lid)
		}
	}
	return append(targets, jid), nil
}

// typeFor shows "typing…" in the recipient's chat for the given time, the
// way a person writing the message would, and returns when it is over (or
// when ctx ends). The indicator is decoration: when WhatsApp refuses it the
// wait still happens, so the message never arrives early.
func typeFor(ctx context.Context, client *whatsmeow.Client, recipient string, seconds float64) {
	if seconds <= 0 {
		return
	}
	if seconds > maxTypingSeconds {
		seconds = maxTypingSeconds
	}
	targets, err := typingTargets(client, recipient)
	if err != nil {
		fmt.Printf("typing: %v\n", err)
	}
	compose := func(state types.ChatPresence) {
		for _, t := range targets {
			if err := client.SendChatPresence(ctx, t, state, types.ChatPresenceMediaText); err != nil {
				fmt.Printf("typing to %s not sent: %v\n", t, err)
			}
		}
	}
	deadline := time.Now().Add(time.Duration(seconds * float64(time.Second)))
	for {
		left := time.Until(deadline)
		if left <= 0 {
			return
		}
		compose(types.ChatPresenceComposing)
		step := typingRefresh
		if left < step {
			step = left
		}
		select {
		case <-ctx.Done():
			compose(types.ChatPresencePaused)
			return
		case <-time.After(step):
		}
	}
}
