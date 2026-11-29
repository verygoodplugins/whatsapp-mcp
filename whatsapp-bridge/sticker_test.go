package main

import (
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	waProto "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func vp8xHeader(flags byte, width, height uint32) []byte {
	data := make([]byte, 30)
	copy(data[0:4], "RIFF")
	copy(data[8:12], "WEBP")
	copy(data[12:16], "VP8X")
	data[20] = flags
	w, h := width-1, height-1
	data[24], data[25], data[26] = byte(w), byte(w>>8), byte(w>>16)
	data[27], data[28], data[29] = byte(h), byte(h>>8), byte(h>>16)
	return data
}

func TestWebpStickerInfo(t *testing.T) {
	cases := []struct {
		name         string
		data         []byte
		wantAnimated bool
		wantW, wantH uint32
	}{
		{"animated", vp8xHeader(0x12, 512, 512), true, 512, 512},
		{"static extended", vp8xHeader(0x10, 340, 339), false, 340, 339},
		{"simple VP8", append([]byte("RIFF\x00\x00\x00\x00WEBPVP8 "), make([]byte, 20)...), false, 0, 0},
		{"not webp", []byte("not a webp file at all, definitely"), false, 0, 0},
		{"truncated", []byte("RIFF"), false, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			animated, w, h := webpStickerInfo(tc.data)
			if animated != tc.wantAnimated || w != tc.wantW || h != tc.wantH {
				t.Fatalf("got (%v, %d, %d), want (%v, %d, %d)", animated, w, h, tc.wantAnimated, tc.wantW, tc.wantH)
			}
		})
	}
}

func TestSendStoredStickerRejectsNonSticker(t *testing.T) {
	original := downloadMediaForMessage
	t.Cleanup(func() { downloadMediaForMessage = original })
	downloadMediaForMessage = func(_ *whatsmeow.Client, _ *MessageStore, _ string, _ string) (bool, string, string, string, error) {
		return true, "image", "photo.jpg", "/store/photo.jpg", nil
	}

	ok, msg := sendStoredSticker(nil, nil, SendStickerRequest{Recipient: "123@s.whatsapp.net", MessageID: "id", ChatJID: "chat@g.us"})

	if ok || !strings.Contains(msg, "not a sticker") {
		t.Fatalf("got (%v, %q), want rejection", ok, msg)
	}
}

func TestSendStoredStickerReportsDownloadFailure(t *testing.T) {
	original := downloadMediaForMessage
	t.Cleanup(func() { downloadMediaForMessage = original })
	downloadMediaForMessage = func(_ *whatsmeow.Client, _ *MessageStore, _ string, _ string) (bool, string, string, string, error) {
		return false, "", "", "", errNotFoundForTest
	}

	ok, msg := sendStoredSticker(nil, nil, SendStickerRequest{Recipient: "123@s.whatsapp.net", MessageID: "id", ChatJID: "chat@g.us"})

	if ok || !strings.Contains(msg, "Failed to load sticker") {
		t.Fatalf("got (%v, %q), want download failure", ok, msg)
	}
}

func TestExtractMediaInfoUnwrapsAudioSticker(t *testing.T) {
	msg := &waProto.Message{
		AudioStickerMessage: &waProto.FutureProofMessage{
			Message: &waProto.Message{
				StickerMessage: &waProto.StickerMessage{
					URL:      proto.String("https://mmg.whatsapp.net/v/t62.15575-24/sticker.enc"),
					Mimetype: proto.String("image/webp"),
				},
			},
		},
	}

	mediaType, filename, url, _, _, _, _ := extractMediaInfo(msg, time.Unix(1700000000, 0), "AUDIO_STICKER_ID")

	if mediaType != "sticker" || !strings.HasSuffix(filename, ".webp") || url == "" {
		t.Fatalf("got (%q, %q, %q), want sticker media", mediaType, filename, url)
	}
}

func soundStickerMessage() *waProto.Message {
	return &waProto.Message{
		AudioStickerMessage: &waProto.FutureProofMessage{
			Message: &waProto.Message{
				StickerMessage: &waProto.StickerMessage{
					URL: proto.String("https://mmg.whatsapp.net/v/t62.15575-24/sticker.enc"),
					Audio: &waProto.StickerMessage_AudioMessage{AudioMessage: &waProto.AudioMessage{
						URL:      proto.String("https://mmg.whatsapp.net/v/t62.7114-24/sound.enc"),
						Mimetype: proto.String("audio/ogg; codecs=opus"),
						Seconds:  proto.Uint32(3),
					}},
				},
			},
		},
	}
}

func TestStickerAudioBytes(t *testing.T) {
	if got := stickerAudioBytes(&waProto.Message{StickerMessage: &waProto.StickerMessage{}}); got != nil {
		t.Fatalf("plain sticker returned %d bytes, want nil", len(got))
	}
	data := stickerAudioBytes(soundStickerMessage())
	audio := &waProto.AudioMessage{}
	if err := proto.Unmarshal(data, audio); err != nil || audio.GetSeconds() != 3 {
		t.Fatalf("got seconds=%d err=%v, want 3", audio.GetSeconds(), err)
	}
}

func newStickerTestStore(t *testing.T) *MessageStore {
	t.Helper()
	ms := newTestMessageStore(t)
	if err := ensureMessageStoreSchema(ms.db); err != nil {
		t.Fatalf("ensure schema: %v", err)
	}
	if err := ms.StoreChat("chat@g.us", "", time.Unix(1700000000, 0)); err != nil {
		t.Fatalf("store chat: %v", err)
	}
	if err := ms.StoreMessage("STICKER_ID", "chat@g.us", "123", "", time.Unix(1700000000, 0), false,
		"sticker", "s.webp", "https://mmg.whatsapp.net/x", []byte{1}, []byte{2}, []byte{3}, 10, ""); err != nil {
		t.Fatalf("store message: %v", err)
	}
	return ms
}

func TestStickerAudioStoreRoundTrip(t *testing.T) {
	ms := newStickerTestStore(t)

	if audio, err := ms.LoadStickerAudio("STICKER_ID", "chat@g.us"); err != nil || audio != nil {
		t.Fatalf("before store got (%v, %v), want (nil, nil)", audio, err)
	}
	if err := ms.StoreStickerAudio("STICKER_ID", "chat@g.us", stickerAudioBytes(soundStickerMessage())); err != nil {
		t.Fatalf("store sticker audio: %v", err)
	}
	if err := ms.StoreMessage("STICKER_ID", "chat@g.us", "123", "", time.Unix(1700000000, 0), false,
		"sticker", "s.webp", "https://mmg.whatsapp.net/x", []byte{1}, []byte{2}, []byte{3}, 10, ""); err != nil {
		t.Fatalf("replay store message: %v", err)
	}
	audio, err := ms.LoadStickerAudio("STICKER_ID", "chat@g.us")
	if err != nil || audio.GetURL() != "https://mmg.whatsapp.net/v/t62.7114-24/sound.enc" {
		t.Fatalf("got (%v, %v), want stored sound to survive replay", audio, err)
	}
}

func TestStickerAudioMessage(t *testing.T) {
	upload := whatsmeow.UploadResponse{URL: "https://u", DirectPath: "/d", MediaKey: []byte{1}, FileSHA256: []byte{2}, FileEncSHA256: []byte{3}, FileLength: 42}

	got := stickerAudioMessage(upload, &waProto.AudioMessage{})

	if got.GetMimetype() != "audio/ogg; codecs=opus" || got.GetSeconds() != 1 || got.GetURL() != "https://u" ||
		got.GetDirectPath() != "/d" || got.GetFileLength() != 42 || got.GetMediaKeyTimestamp() == 0 {
		t.Fatalf("unexpected audio message: %v", got)
	}
	if kept := stickerAudioMessage(upload, &waProto.AudioMessage{Seconds: proto.Uint32(7), Mimetype: proto.String("audio/mp4")}); kept.GetSeconds() != 7 || kept.GetMimetype() != "audio/mp4" {
		t.Fatalf("original seconds/mimetype not kept: %v", kept)
	}
}

func TestSendStoredStickerReportsSoundDownloadFailure(t *testing.T) {
	ms := newStickerTestStore(t)
	if err := ms.StoreStickerAudio("STICKER_ID", "chat@g.us", stickerAudioBytes(soundStickerMessage())); err != nil {
		t.Fatalf("store sticker audio: %v", err)
	}
	originalDownload, originalAudio := downloadMediaForMessage, downloadStickerAudio
	t.Cleanup(func() { downloadMediaForMessage, downloadStickerAudio = originalDownload, originalAudio })
	downloadMediaForMessage = func(_ *whatsmeow.Client, _ *MessageStore, _ string, _ string) (bool, string, string, string, error) {
		return true, "sticker", "s.webp", "/store/s.webp", nil
	}
	downloadStickerAudio = func(_ *whatsmeow.Client, _ *waProto.AudioMessage) ([]byte, error) {
		return nil, errNotFoundForTest
	}

	ok, msg := sendStoredSticker(nil, ms, SendStickerRequest{Recipient: "123@s.whatsapp.net", MessageID: "STICKER_ID", ChatJID: "chat@g.us"})

	if ok || !strings.Contains(msg, "Failed to download sticker sound") {
		t.Fatalf("got (%v, %q), want sound download failure", ok, msg)
	}
}

func TestApplyChatEphemeralSettingsSticker(t *testing.T) {
	msg := &waProto.Message{StickerMessage: &waProto.StickerMessage{Mimetype: proto.String("image/webp")}}

	applyChatEphemeralSettings(msg, ChatEphemeralSettings{Expiration: 604800, SettingTimestamp: 1700000000})

	if got := msg.GetStickerMessage().GetContextInfo().GetExpiration(); got != 604800 {
		t.Fatalf("sticker expiration = %d, want 604800", got)
	}
}

type testError string

func (e testError) Error() string { return string(e) }

const errNotFoundForTest = testError("failed to find message")
