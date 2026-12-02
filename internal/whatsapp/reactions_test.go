package whatsapp

import (
	"slices"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// reactionsOf returns the stored reactions of message id as sorted "sender=emoji" pairs.
func reactionsOf(t *testing.T, db *spyStore, chat, id string) []string {
	t.Helper()
	m, ok, err := db.GetMessage(acctA, chat, id)
	if err != nil || !ok {
		t.Fatalf("GetMessage %s: ok=%v err=%v", id, ok, err)
	}
	var out []string
	for _, r := range m.Reactions {
		out = append(out, r.SenderJID+"="+r.Emoji)
	}
	slices.Sort(out)
	return out
}

func reaction(chat, sender types.JID, fromMe bool, target, emoji string, ms int64) *events.Message {
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chat, Sender: sender, IsFromMe: fromMe},
			ID:            "r" + target + emoji, Timestamp: time.UnixMilli(ms),
		},
		Message: &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{
			Key: &waCommon.MessageKey{ID: proto.String(target)}, Text: proto.String(emoji), SenderTimestampMS: proto.Int64(ms),
		}},
	}
}

func TestLiveReactionsAttachToTheirMessage(t *testing.T) {
	m, db := newTestManager(t)
	bobLID := types.NewJID("123456789012345", types.HiddenUserServer)
	bob := types.NewJID("6284444444444", types.DefaultUserServer)
	fa := &fakeClient{pns: map[types.JID]types.JID{bobLID: bob}}
	m.add(acctA, fa)
	group := types.NewJID("120363000000000000", types.GroupServer)
	fa.groupNames = map[types.JID]string{group: "G"}
	var emitted []ReactionEvent
	m.AddListener(func(e any) {
		if r, ok := e.(ReactionEvent); ok {
			emitted = append(emitted, r)
		}
	})
	if err := m.handleEvent(ctx, acctA, fa, incoming(group, "g1", "hi")); err != nil {
		t.Fatal(err)
	}
	own := types.NewJID(acctA, types.DefaultUserServer)
	for _, e := range []*events.Message{
		reaction(group, bobLID, false, "g1", "👍", 10),
		reaction(group, own, true, "g1", "😂", 11), // from the user's phone
		reaction(group, bobLID, false, "g1", "❤️", 12),
		reaction(group, alice, false, "g1", "🙏", 13),
		reaction(group, alice, false, "g1", "", 14), // removed again
	} {
		if err := m.handleEvent(ctx, acctA, fa, e); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{own.String() + "=😂", bob.String() + "=❤️"}
	if got := reactionsOf(t, db, group.String(), "g1"); !slices.Equal(got, want) {
		t.Fatalf("reactions %v, want %v", got, want)
	}
	if len(emitted) != 5 || emitted[0] != (ReactionEvent{acctA, group.String(), "g1"}) {
		t.Fatalf("events %+v", emitted)
	}
	page, _ := db.GetChatMessages(acctA, group.String(), 0)
	chats, _ := db.ListChats(acctA)
	if len(page) != 1 || len(chats) != 1 || chats[0].Unread != 1 || chats[0].Snippet != "hi" {
		t.Fatalf("reactions became messages: page %+v chats %+v", page, chats)
	}
}

func TestHistoryReactionsStored(t *testing.T) {
	m, db := newTestManager(t)
	dev := m.container.NewDevice()
	dev.ID = &types.JID{User: acctA, Server: types.DefaultUserServer}
	cli := liveClient{whatsmeow.NewClient(dev, nil)} // offline: only ParseWebMessage is used
	group := types.NewJID("120363000000000000", types.GroupServer)
	key := func(id string, fromMe bool, participant string) *waCommon.MessageKey {
		k := &waCommon.MessageKey{RemoteJID: proto.String(group.String()), FromMe: proto.Bool(fromMe), ID: proto.String(id)}
		if participant != "" {
			k.Participant = proto.String(participant)
		}
		return k
	}
	conv := &waHistorySync.Conversation{ID: proto.String(group.String()), Name: proto.String("G"), Messages: []*waHistorySync.HistorySyncMsg{
		{Message: &waWeb.WebMessageInfo{
			Key: key("h1", false, alice.String()), MessageTimestamp: proto.Uint64(1000),
			Message: &waE2E.Message{Conversation: proto.String("old")},
			Reactions: []*waWeb.Reaction{
				{Key: key("x1", true, ""), Text: proto.String("👍"), SenderTimestampMS: proto.Int64(5)},
				{Key: key("x2", false, alice.String()), Text: proto.String("🔥"), SenderTimestampMS: proto.Int64(6)},
			},
		}},
		{Message: &waWeb.WebMessageInfo{ // a reaction archived as a message of its own
			Key: key("x3", false, alice.String()), MessageTimestamp: proto.Uint64(1001),
			Message: &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{
				Key: key("h1", false, alice.String()), Text: proto.String("😮"), SenderTimestampMS: proto.Int64(7),
			}},
		}},
	}}
	if err := m.handleEvent(ctx, acctA, cli, &events.HistorySync{Data: &waHistorySync.HistorySync{Conversations: []*waHistorySync.Conversation{conv}}}); err != nil {
		t.Fatal(err)
	}
	want := []string{acctA + "@s.whatsapp.net=👍", alice.String() + "=😮"} // alice's 🔥 was replaced
	if got := reactionsOf(t, db, group.String(), "h1"); !slices.Equal(got, want) {
		t.Fatalf("reactions %v, want %v", got, want)
	}
	if page, _ := db.GetChatMessages(acctA, group.String(), 0); len(page) != 1 {
		t.Fatalf("stored %+v", page)
	}
}

func TestReactSendsAndStoresOwnReaction(t *testing.T) {
	m, db := newTestManager(t)
	fa := &fakeClient{}
	m.add(acctA, fa)
	group := types.NewJID("120363000000000000", types.GroupServer)
	fa.groupNames = map[types.JID]string{group: "G"}
	in := incoming(group, "g1", "hi")
	in.Info.Sender = types.NewJID("123456789012345", types.HiddenUserServer) // arrived as an LID
	if err := m.handleEvent(ctx, acctA, fa, in); err != nil {
		t.Fatal(err)
	}
	msg, _, _ := db.GetMessage(acctA, group.String(), "g1")
	if err := m.React(ctx, msg, "👍"); err != nil {
		t.Fatal(err)
	}
	rm := fa.sent[0].GetReactionMessage()
	k := rm.GetKey()
	if rm.GetText() != "👍" || k.GetID() != "g1" || k.GetFromMe() || k.GetRemoteJID() != group.String() ||
		!strings.HasSuffix(k.GetParticipant(), "@lid") || rm.GetSenderTimestampMS() == 0 {
		t.Fatalf("sent %v", fa.sent[0])
	}
	if got := reactionsOf(t, db, group.String(), "g1"); !slices.Equal(got, []string{acctA + "@s.whatsapp.net=👍"}) {
		t.Fatalf("reactions %v", got)
	}
	if err := m.React(ctx, msg, ""); err != nil {
		t.Fatal(err)
	}
	if got := reactionsOf(t, db, group.String(), "g1"); len(got) != 0 {
		t.Fatalf("reaction not removed: %v", got)
	}
}
