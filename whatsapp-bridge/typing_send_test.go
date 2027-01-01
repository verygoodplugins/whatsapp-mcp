package main

import (
	"context"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"
)

func TestTypeForZeroReturnsAtOnce(t *testing.T) {
	start := time.Now()
	typeFor(context.Background(), nil, "12025551234", 0)
	if time.Since(start) > 50*time.Millisecond {
		t.Fatal("typeFor(0) waited")
	}
}

func TestTypeForStopsWhenContextEnds(t *testing.T) {
	client := newTestClient(&mockLIDStore{})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	typeFor(ctx, client, "12025551234", 30)
	if time.Since(start) > time.Second {
		t.Fatal("typeFor kept waiting after the context ended")
	}
}

func TestTypingTargetsIncludesLID(t *testing.T) {
	pn := types.JID{User: "12025551234", Server: types.DefaultUserServer}
	lid := types.JID{User: "123456789012345", Server: types.HiddenUserServer}
	client := newTestClient(&mockLIDStore{lidByPN: map[types.JID]types.JID{pn: lid}})

	got, err := typingTargets(client, "12025551234")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != lid || got[1] != pn {
		t.Fatalf("typingTargets = %v, want [%v %v]", got, lid, pn)
	}

	group := "120363000000000000@g.us"
	got, err = typingTargets(client, group)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].String() != group {
		t.Fatalf("typingTargets(group) = %v, want [%s]", got, group)
	}
}
