package whatsapp

import (
	"errors"
	"slices"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"

	"wa-go/internal/store"
)

func TestEditOwnRecentText(t *testing.T) {
	m, db := newTestManager(t)
	fa := &fakeClient{}
	m.add(acctA, fa)
	var got []any
	m.AddListener(func(e any) { got = append(got, e) })
	now := time.Now().Unix()
	own := store.Message{ID: "o1", AccountID: acctA, ChatJID: alice.String(), SenderJID: ownJID(acctA), FromMe: true,
		Timestamp: now, Type: TypeText, Body: "teh", Status: store.StatusSent}
	theirs := store.Message{ID: "t1", AccountID: acctA, ChatJID: alice.String(), SenderJID: alice.String(),
		Timestamp: now, Type: TypeText, Body: "hi", Status: store.StatusReceived}
	old := own
	old.ID, old.Timestamp = "o0", now-int64(EditWindow/time.Second)-1
	pic := own
	pic.ID, pic.Type = "o2", TypeImage
	for _, x := range []store.Message{own, theirs, old, pic} {
		if _, err := db.InsertMessage(x); err != nil {
			t.Fatal(err)
		}
	}

	for _, x := range []store.Message{theirs, old, pic} {
		if err := m.Edit(ctx, x, "new"); !errors.Is(err, ErrNotEditable) {
			t.Errorf("edit %s: %v, want ErrNotEditable", x.ID, err)
		}
	}
	if err := m.Edit(ctx, own, "the"); err != nil {
		t.Fatal(err)
	}
	if len(fa.sent) != 1 {
		t.Fatalf("sent %d messages, want 1", len(fa.sent))
	}
	pm := fa.sent[0].GetEditedMessage().GetMessage().GetProtocolMessage()
	if pm.GetType() != waE2E.ProtocolMessage_MESSAGE_EDIT || pm.GetKey().GetID() != "o1" || !pm.GetKey().GetFromMe() ||
		pm.GetKey().GetRemoteJID() != alice.String() || pm.GetEditedMessage().GetConversation() != "the" {
		t.Errorf("edit sent %v", pm)
	}
	if s, _, _ := db.GetMessage(acctA, alice.String(), "o1"); s.Body != "the" || !s.Edited {
		t.Errorf("stored %+v, want edited text", s)
	}
	if !slices.Contains(got, any(RevisedEvent{AccountID: acctA, ChatJID: alice.String(), ID: "o1"})) {
		t.Errorf("events %v lack the revise", got)
	}
}

func TestForward(t *testing.T) {
	m, db := newTestManager(t)
	fa := &fakeClient{}
	m.add(acctA, fa)
	bob := types.NewJID("6284444444444", types.DefaultUserServer)
	meta, err := proto.Marshal(&waE2E.ImageMessage{Caption: proto.String("look"), DirectPath: proto.String("/v/x"),
		MediaKey: []byte{1, 2, 3}, ContextInfo: &waE2E.ContextInfo{StanzaID: proto.String("q1")}})
	if err != nil {
		t.Fatal(err)
	}
	text := store.Message{ID: "t1", AccountID: acctA, ChatJID: alice.String(), SenderJID: alice.String(),
		Timestamp: 1000, Type: TypeText, Body: "hello"}
	img := store.Message{ID: "i1", AccountID: acctA, ChatJID: alice.String(), SenderJID: alice.String(),
		Timestamp: 1001, Type: TypeImage, Body: "look", MediaMeta: meta, MediaPath: "cache/i1.jpg"}
	noMeta := img
	noMeta.ID, noMeta.MediaMeta = "i0", nil
	revoked := text
	revoked.ID, revoked.Type = "r1", TypeRevoked

	for _, x := range []store.Message{noMeta, revoked} {
		if _, err := m.Forward(ctx, x, bob.String()); !errors.Is(err, ErrNotForwardable) {
			t.Errorf("forward %s: %v, want ErrNotForwardable", x.ID, err)
		}
	}
	for _, x := range []store.Message{text, img} {
		if _, err := m.Forward(ctx, x, bob.String()); err != nil {
			t.Fatalf("forward %s: %v", x.ID, err)
		}
	}
	if len(fa.sent) != 2 {
		t.Fatalf("sent %d messages, want 2", len(fa.sent))
	}
	if e := fa.sent[0].GetExtendedTextMessage(); e.GetText() != "hello" || !e.GetContextInfo().GetIsForwarded() {
		t.Errorf("text forward sent %v", fa.sent[0])
	}
	im := fa.sent[1].GetImageMessage()
	if im.GetDirectPath() != "/v/x" || im.GetCaption() != "look" || !im.GetContextInfo().GetIsForwarded() || im.GetContextInfo().GetStanzaID() != "" {
		t.Errorf("image forward sent %v", im)
	}
	page, err := db.GetChatMessages(acctA, bob.String(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(page) != 2 || !page[0].Forwarded || !page[1].Forwarded || !page[0].FromMe {
		t.Fatalf("stored %+v, want two forwarded messages", page)
	}
	for _, s := range page {
		if s.Type == TypeImage && s.MediaPath != "cache/i1.jpg" {
			t.Errorf("forwarded image media path %q", s.MediaPath)
		}
	}
}
