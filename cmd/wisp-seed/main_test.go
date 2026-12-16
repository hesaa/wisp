package main

import (
	"path/filepath"
	"testing"
	"time"

	"wa-go/internal/store"
	"wa-go/internal/whatsapp"
)

func TestSeedAndClean(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "wisp.db")
	const acct = "6281111111111"
	now := time.Unix(1765780000, 0)

	// Prepare an existing real chat so -account auto-detection finds acct and -clean leaves it alone.
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.InsertMessagesBatch([]store.Message{{
		ID: "real-1", ChatJID: "6289999999999@s.whatsapp.net", AccountID: acct,
		SenderJID: "6289999999999@s.whatsapp.net", Timestamp: 100, Type: "text", Body: "real", Status: store.StatusRead,
	}}); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	if err := run(dbPath, "", defaultSeedChat, defaultSeedName, false, false, true, now); err != nil {
		t.Fatalf("seed run: %v", err)
	}
	// Idempotent re-run must succeed cleanly.
	if err := run(dbPath, acct, defaultSeedChat, defaultSeedName, false, false, true, now); err != nil {
		t.Fatalf("seed re-run: %v", err)
	}

	db, err = store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	p0, err := db.GetChatMessages(acct, defaultSeedChat, 0)
	if err != nil {
		t.Fatal(err)
	}
	p1, err := db.GetChatMessages(acct, defaultSeedChat, 1)
	if err != nil {
		t.Fatal(err)
	}
	msgs := append(p0, p1...)
	if len(msgs) != 94 {
		t.Fatalf("seeded messages+labels = %d, want 94", len(msgs))
	}
	var pollMsg store.Message
	var sampleCount, labelCount int
	for _, m := range msgs {
		if m.Timestamp > now.Unix() {
			t.Fatalf("seeded message %s timestamp %d is in the future (> %d)", m.ID, m.Timestamp, now.Unix())
		}
		if len(m.ID) > 5 && m.ID[len(m.ID)-5:] == "-info" {
			labelCount++
			if m.Type != "system" || m.Body == "" {
				t.Fatalf("system label %s unexpected: %+v", m.ID, m)
			}
			continue
		}
		sampleCount++
		if m.Type != whatsapp.TypeUnsupported && m.Body == "" {
			t.Fatalf("seeded message %s (%s) has empty body", m.ID, m.Type)
		}
		switch m.Type {
		case whatsapp.TypeContact, whatsapp.TypeGroupInvite, whatsapp.TypeLocation, whatsapp.TypePoll,
			whatsapp.TypeCall, whatsapp.TypeEvent, whatsapp.TypeProduct, whatsapp.TypeOrder:
			if len(m.MediaMeta) == 0 {
				t.Fatalf("action card %s (%s) missing MediaMeta", m.ID, m.Type)
			}
		}
		if m.ID == "seed-poll-single" {
			pollMsg = m
		}
	}
	if sampleCount != 47 || labelCount != 47 {
		t.Fatalf("samples=%d label=%d, want 47 each", sampleCount, labelCount)
	}
	if pollMsg.Type != whatsapp.TypePoll || len(pollMsg.PollVotes) != 2 {
		t.Fatalf("seeded poll = %+v", pollMsg)
	}
	_ = db.Close()

	// Clean removes only the seeded chat and leaves the real chat untouched.
	if err := run(dbPath, acct, defaultSeedChat, defaultSeedName, true, false, true, now); err != nil {
		t.Fatalf("clean run: %v", err)
	}
	db, err = store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if after, err := db.GetChatMessages(acct, defaultSeedChat, 0); err != nil || len(after) != 0 {
		t.Fatalf("seeded chat not cleaned: %d, err=%v", len(after), err)
	}
	if realMsgs, err := db.GetChatMessages(acct, "6289999999999@s.whatsapp.net", 0); err != nil || len(realMsgs) != 1 {
		t.Fatalf("real chat affected by clean: %d, err=%v", len(realMsgs), err)
	}
}
