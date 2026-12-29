package main

import (
	"testing"
	"time"

	wa "go.mau.fi/whatsmeow/binary/proto"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func TestHistoryReplayPreservesDownloadableAttachment(t *testing.T) {
	ms := newTestMessageStore(t)
	client := newTestClientWithSelf(&mockLIDStore{}, selfPhone)
	jid := phonePN.String()
	if err := ms.StoreChatName(jid, "test"); err != nil {
		t.Fatal(err)
	}
	if err := ms.StoreMessage("doc", jid, jid, "old", time.Unix(1710000000, 0), false,
		"document", "invoice.pdf", "https://example.invalid/original", []byte("key"), []byte("sha"), []byte("enc"), 42, ""); err != nil {
		t.Fatal(err)
	}

	// History can include a direct path but omit the URL required by downloadMedia.
	doc := &wa.DocumentMessage{
		DirectPath: proto.String("/invoice"), Caption: proto.String("new caption"),
		MediaKey: []byte("other key"), FileSHA256: []byte("other sha"),
		FileEncSHA256: []byte("other enc"), FileLength: proto.Uint64(84),
	}
	row := &wa.HistorySyncMsg{Message: &wa.WebMessageInfo{
		Key:              &waCommon.MessageKey{ID: proto.String("doc"), FromMe: proto.Bool(false)},
		MessageTimestamp: proto.Uint64(1710000000), Message: &wa.Message{DocumentMessage: doc},
	}}
	sync := &events.HistorySync{Data: &wa.HistorySync{
		SyncType:      wa.HistorySync_ON_DEMAND.Enum(),
		Conversations: []*wa.Conversation{{ID: proto.String(jid), Messages: []*wa.HistorySyncMsg{row}}},
	}}
	handleHistorySync(client, ms, sync, testLogger())
	kind, name, url, key, sha, enc, size, err := ms.GetMediaInfo("doc", jid)
	if err != nil {
		t.Fatal(err)
	}
	if kind != "document" || name != "invoice.pdf" || url != "https://example.invalid/original" ||
		string(key) != "key" || string(sha) != "sha" || string(enc) != "enc" || size != 42 {
		t.Fatal("partial replay replaced stored download metadata")
	}
	var caption string
	if err := ms.db.QueryRow("SELECT content FROM messages WHERE id=? AND chat_jid=?", "doc", jid).Scan(&caption); err != nil {
		t.Fatal(err)
	}
	if caption != "new caption" {
		t.Fatalf("caption did not update: %q", caption)
	}
}

func TestStoreMessageMediaReplay(t *testing.T) {
	for _, tc := range []struct {
		name, kind, url, key, sha, enc string
		size                           uint64
	}{
		{"missing key", "image", "new", "", "s", "e", 2},
		{"missing hash", "image", "new", "k", "", "e", 2},
		{"missing encrypted hash", "image", "new", "k", "s", "", 2},
		{"missing length", "image", "new", "k", "s", "e", 0},
		{"text only", "", "", "", "", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ms := newTestMessageStore(t)
			save := func(kind, name, url, key, sha, enc string, size uint64) {
				t.Helper()
				if err := ms.StoreMessage("msg", "chat", "sender", "caption", time.Now(), false,
					kind, name, url, []byte(key), []byte(sha), []byte(enc), size, ""); err != nil {
					t.Fatal(err)
				}
			}
			check := func(want string) {
				t.Helper()
				kind, name, url, key, sha, enc, size, err := ms.GetMediaInfo("msg", "chat")
				if err != nil {
					t.Fatal(err)
				}
				if kind != "image" || name != want+".jpg" || url != want || string(key) != want || string(sha) != want || string(enc) != want || size != 1 {
					t.Fatalf("expected complete %s attachment, got %q %q %q", want, kind, name, url)
				}
			}
			save("", "", "", "", "", "", 0)
			save("image", "first.jpg", "first", "first", "first", "first", 1)
			check("first")
			save(tc.kind, "partial", tc.url, tc.key, tc.sha, tc.enc, tc.size)
			check("first")
			save("image", "fresh.jpg", "fresh", "fresh", "fresh", "fresh", 1)
			check("fresh")
		})
	}
}
