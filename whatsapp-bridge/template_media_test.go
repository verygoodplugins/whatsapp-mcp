package main

import (
	"testing"
	"time"

	waProto "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func TestExtractMediaInfoTemplateDocumentHeader(t *testing.T) {
	doc := &waProto.DocumentMessage{FileName: proto.String("invoice.pdf"), URL: proto.String("https://mmg.whatsapp.net/x")}
	msg := &waProto.Message{TemplateMessage: &waProto.TemplateMessage{
		HydratedTemplate: &waProto.TemplateMessage_HydratedFourRowTemplate{
			Title: &waProto.TemplateMessage_HydratedFourRowTemplate_DocumentMessage{DocumentMessage: doc},
		},
	}}
	mt, fn, url, _, _, _, _ := extractMediaInfo(msg, time.Now(), "id1")
	if mt != "document" || fn != "invoice.pdf" || url == "" {
		t.Fatalf("got %q %q %q", mt, fn, url)
	}
}
