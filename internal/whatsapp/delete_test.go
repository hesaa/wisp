package whatsapp

import (
	"errors"
	"slices"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"wa-go/internal/store"
)

func TestRevokeOwnRecentMessage(t *testing.T) {
	m, db := newTestManager(t)
	fa := &fakeClient{}
	m.add(acctA, fa)
	var got []any
	m.AddListener(func(e any) { got = append(got, e) })
	now := time.Now().Unix()
	own := store.Message{ID: "o1", AccountID: acctA, ChatJID: alice.String(), SenderJID: ownJID(acctA), FromMe: true,
		Timestamp: now, Type: TypeText, Body: "oops", Status: store.StatusSent}
	theirs := store.Message{ID: "t1", AccountID: acctA, ChatJID: alice.String(), SenderJID: alice.String(),
		Timestamp: now, Type: TypeText, Body: "hi", Status: store.StatusReceived}
	old := own
	old.ID, old.Timestamp = "o0", now-int64(RevokeWindow/time.Second)-1
	for _, x := range []store.Message{own, theirs, old} {
		if _, err := db.InsertMessage(x); err != nil {
			t.Fatal(err)
		}
	}

	for _, x := range []store.Message{theirs, old} {
		if err := m.Revoke(ctx, x); !errors.Is(err, ErrNotRevocable) {
			t.Errorf("revoke %s: %v, want ErrNotRevocable", x.ID, err)
		}
	}
	if err := m.Revoke(ctx, own); err != nil {
		t.Fatal(err)
	}
	if len(fa.sent) != 1 {
		t.Fatalf("sent %d messages, want 1", len(fa.sent))
	}
	pm := fa.sent[0].GetProtocolMessage()
	if pm.GetType() != waE2E.ProtocolMessage_REVOKE || pm.GetKey().GetID() != "o1" || !pm.GetKey().GetFromMe() || pm.GetKey().GetRemoteJID() != alice.String() {
		t.Errorf("revoke sent %v", pm)
	}
	if s, _, _ := db.GetMessage(acctA, alice.String(), "o1"); s.Type != TypeRevoked || s.Body != revokedBody {
		t.Errorf("stored %+v, want revoked", s)
	}
	if !slices.Contains(got, any(RevisedEvent{AccountID: acctA, ChatJID: alice.String(), ID: "o1"})) {
		t.Errorf("events %v lack the revise", got)
	}
}

func TestDeleteForMe(t *testing.T) {
	m, db := newTestManager(t)
	fa := &fakeClient{}
	m.add(acctA, fa)
	var got []any
	m.AddListener(func(e any) { got = append(got, e) })
	group := types.NewJID("120363000000000000", types.GroupServer)
	msg := store.Message{ID: "g1", AccountID: acctA, ChatJID: group.String(), SenderJID: alice.String(),
		Timestamp: 1000, Type: TypeText, Body: "hi", Status: store.StatusReceived}
	mine := store.Message{ID: "d1", AccountID: acctA, ChatJID: alice.String(), SenderJID: ownJID(acctA), FromMe: true,
		Timestamp: 1001, Type: TypeText, Body: "x", Status: store.StatusSent}
	for _, x := range []store.Message{msg, mine} {
		if _, err := db.InsertMessage(x); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.SetReactions(acctA, []store.Reaction{{ChatJID: group.String(), MessageID: "g1", SenderJID: alice.String(), Emoji: "👍", TS: 1}}); err != nil {
		t.Fatal(err)
	}

	if err := m.DeleteForMe(ctx, msg); err != nil {
		t.Fatal(err)
	}
	if len(fa.patches) != 1 || len(fa.patches[0].Mutations) != 1 {
		t.Fatalf("patches %+v", fa.patches)
	}
	mu := fa.patches[0].Mutations[0]
	if want := []string{appstate.IndexDeleteMessageForMe, group.String(), "g1", "0", alice.String()}; !slices.Equal(mu.Index, want) {
		t.Errorf("index %q, want %q", mu.Index, want)
	}
	if a := mu.Value.GetDeleteMessageForMeAction(); a.GetMessageTimestamp() != 1000 || a.GetDeleteMedia() {
		t.Errorf("action %v", a)
	}
	if _, ok, _ := db.GetMessage(acctA, group.String(), "g1"); ok {
		t.Error("message still stored")
	}
	if !slices.Contains(got, any(DeletedEvent{AccountID: acctA, ChatJID: group.String(), ID: "g1"})) {
		t.Errorf("events %v lack the delete", got)
	}

	// own message in a direct chat: from-me flag set, sender "0"
	if err := m.DeleteForMe(ctx, mine); err != nil {
		t.Fatal(err)
	}
	if want := []string{appstate.IndexDeleteMessageForMe, alice.String(), "d1", "1", "0"}; !slices.Equal(fa.patches[1].Mutations[0].Index, want) {
		t.Errorf("own index %q, want %q", fa.patches[1].Mutations[0].Index, want)
	}
}

func TestDeleteForMeFromAnotherDevice(t *testing.T) {
	m, db := newTestManager(t)
	fa := &fakeClient{}
	m.add(acctA, fa)
	var got []any
	m.AddListener(func(e any) { got = append(got, e) })
	if _, err := db.InsertMessage(store.Message{ID: "e1", AccountID: acctA, ChatJID: alice.String(), SenderJID: alice.String(),
		Timestamp: 1000, Type: TypeText, Body: "hi", Status: store.StatusReceived}); err != nil {
		t.Fatal(err)
	}
	evt := &events.DeleteForMe{ChatJID: alice, MessageID: "e1"}
	for range 2 { // the repeat finds nothing and tells nobody
		if err := m.handleEvent(ctx, acctA, fa, evt); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok, _ := db.GetMessage(acctA, alice.String(), "e1"); ok {
		t.Error("message still stored")
	}
	if len(got) != 1 || got[0] != any(DeletedEvent{AccountID: acctA, ChatJID: alice.String(), ID: "e1"}) {
		t.Errorf("events %v", got)
	}
}

func TestIncomingRevokePreservesDeletedOriginal(t *testing.T) {
	m, db := newTestManager(t)
	fa := &fakeClient{}
	if _, err := db.InsertMessage(store.Message{
		ID: "in-1", AccountID: acctA, ChatJID: alice.String(), SenderJID: alice.String(),
		Timestamp: 1000, Type: TypeText, Body: "meet at 5", Status: store.StatusReceived,
	}); err != nil {
		t.Fatal(err)
	}
	rev := incoming(alice, "rev-evt", "")
	rev.Message = &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
		Type: waE2E.ProtocolMessage_REVOKE.Enum(),
		Key:  &waCommon.MessageKey{ID: proto.String("in-1")},
	}}
	if err := m.handleEvent(ctx, acctA, fa, rev); err != nil {
		t.Fatal(err)
	}
	got, ok, err := db.GetMessage(acctA, alice.String(), "in-1")
	if err != nil || !ok {
		t.Fatalf("GetMessage = (%+v, %v, %v)", got, ok, err)
	}
	if got.Type != TypeRevoked || got.Body != revokedBody ||
		got.DeletedOriginalType != TypeText || got.DeletedOriginalBody != "meet at 5" {
		t.Fatalf("unexpected revoked row: %+v", got)
	}
}
