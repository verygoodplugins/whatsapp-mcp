package main

// Messages whose type extractTextContent and extractMediaInfo do not know
// (polls, events, newer business cards, ...) used to be dropped without a
// trace. describeUnhandled names such a message's type and finds any readable
// text in it, so the live and history-sync paths can log the type and store
// the message instead of losing it.

import (
	"sort"
	"strings"

	waProto "go.mau.fi/whatsmeow/binary/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Top-level Message fields that carry no message of their own: keys, receipts,
// edits, revokes, poll votes and the like (whatsmeow's proto names are
// camelCase). A message with only these stays unstored, as before.
var housekeepingFields = map[protoreflect.Name]bool{
	"messageContextInfo": true, "senderKeyDistributionMessage": true,
	"fastRatchetKeySenderKeyDistributionMessage": true, "protocolMessage": true,
	"reactionMessage": true, "encReactionMessage": true, "pollUpdateMessage": true,
	"pollAddOptionMessage": true, "encEventResponseMessage": true, "encCommentMessage": true,
	"secretEncryptedMessage": true, "keepInChatMessage": true, "pinInChatMessage": true,
	"call": true, "chat": true, "callLogMesssage": true, "bcallMessage": true,
	"placeholderMessage": true, "groupRootKeyShare": true, "rootSecretDistributeMessage": true,
	"stickerSyncRmrMessage": true, "messageHistoryBundle": true, "messageHistoryNotice": true,
	"acp2SettingMessage": true, "botPlatformRegistrationSuccessMessage": true,
}

// String fields that hold text a person would read.
var readableFields = map[protoreflect.Name]bool{
	"text": true, "caption": true, "conversation": true, "contentText": true,
	"hydratedContentText": true, "hydratedTitleText": true, "description": true,
	"title": true, "name": true, "optionName": true, "selectedDisplayText": true,
	"footerText": true, "hydratedFooterText": true, "displayName": true, "address": true,
}

// Subtrees never searched for text: quoted messages and other context would
// put someone else's words on this message.
var skipSubtrees = map[protoreflect.Name]bool{
	"contextInfo": true, "messageContextInfo": true, "quotedMessage": true,
}

// describeUnhandled returns the message's non-housekeeping top-level field names
// (empty when the message is only housekeeping) and the readable text found in
// those fields, joined by newlines, in field order.
func describeUnhandled(msg *waProto.Message) (kinds []string, text string) {
	msg = unwrapMessageContent(msg)
	if msg == nil {
		return nil, ""
	}
	var parts []string
	seen := map[string]bool{}
	msg.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if housekeepingFields[fd.Name()] {
			return true
		}
		kinds = append(kinds, string(fd.Name()))
		collectText(fd, v, 0, &parts, seen)
		return true
	})
	sort.Strings(kinds)
	return kinds, strings.Join(parts, "\n")
}

func collectText(fd protoreflect.FieldDescriptor, v protoreflect.Value, depth int, parts *[]string, seen map[string]bool) {
	if depth > 8 || skipSubtrees[fd.Name()] {
		return
	}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			*parts = append(*parts, s)
		}
	}
	switch {
	case fd.IsList():
		list := v.List()
		for i := 0; i < list.Len(); i++ {
			item := list.Get(i)
			if fd.Kind() == protoreflect.MessageKind {
				collectMessageText(item.Message(), depth+1, parts, seen)
			} else if fd.Kind() == protoreflect.StringKind && readableFields[fd.Name()] {
				add(item.String())
			}
		}
	case fd.IsMap():
		return
	case fd.Kind() == protoreflect.MessageKind:
		collectMessageText(v.Message(), depth+1, parts, seen)
	case fd.Kind() == protoreflect.StringKind && readableFields[fd.Name()]:
		add(v.String())
	}
}

func collectMessageText(m protoreflect.Message, depth int, parts *[]string, seen map[string]bool) {
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		collectText(fd, v, depth, parts, seen)
		return true
	})
}

// unhandledContent is what handleMessage stores for a message of unknown type:
// its readable text, or a placeholder naming the type when it has none.
func unhandledContent(kinds []string, text string) string {
	if text != "" {
		return text
	}
	return "[unsupported WhatsApp message: " + strings.Join(kinds, ", ") + "]"
}
