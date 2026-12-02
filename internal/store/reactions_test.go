package store

import (
	"slices"
	"strings"
	"testing"
)

func TestReactionsReplaceRemoveAndIgnoreOlder(t *testing.T) {
	db := openTest(t)
	// a reaction may arrive before its message
	set := func(sender, emoji string, ts int64) int64 {
		t.Helper()
		n, err := db.SetReactions(acct, []Reaction{{ChatJID: "c", MessageID: "m0", SenderJID: sender, Emoji: emoji, TS: ts}})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if set("a@x", "👍", 10) != 1 || set("b@x", "😂", 11) != 1 {
		t.Fatal("new reactions not counted as changed")
	}
	if err := db.InsertMessagesBatch(msgs(acct, "c", 2, false)); err != nil {
		t.Fatal(err)
	}
	got := func(id string) []Reaction {
		t.Helper()
		m, ok, err := db.GetMessage(acct, "c", id)
		if err != nil || !ok {
			t.Fatalf("GetMessage: ok=%v err=%v", ok, err)
		}
		slices.SortFunc(m.Reactions, func(x, y Reaction) int { return strings.Compare(x.SenderJID, y.SenderJID) })
		return m.Reactions
	}
	want := []Reaction{{SenderJID: "a@x", Emoji: "👍"}, {SenderJID: "b@x", Emoji: "😂"}}
	if r := got("m0"); !slices.Equal(r, want) {
		t.Fatalf("reactions = %+v, want %+v", r, want)
	}
	if r := got("m1"); len(r) != 0 {
		t.Fatalf("unreacted message has reactions %+v", r)
	}
	if set("a@x", "❤️", 12) != 1 { // a newer one replaces theirs
		t.Fatal("replacement not counted")
	}
	if set("a@x", "👍", 5) != 0 || set("a@x", "❤️", 12) != 0 { // older, or a repeat: no change
		t.Fatal("older or repeated reaction counted as changed")
	}
	if set("b@x", "", 13) != 1 { // removal
		t.Fatal("removal not counted")
	}
	if set("b@x", "😂", 11) != 0 { // a late older reaction cannot undo the removal
		t.Fatal("late reaction revived a removed one")
	}
	if r := got("m0"); !slices.Equal(r, []Reaction{{SenderJID: "a@x", Emoji: "❤️"}}) {
		t.Fatalf("reactions = %+v", r)
	}
	page, err := db.GetChatMessages(acct, "c", 0) // pages carry them too
	if err != nil || len(page) != 2 || len(page[1].Reactions) != 1 {
		t.Fatalf("page reactions: %+v err=%v", page, err)
	}
	chats, err := db.ListChats(acct)
	if err != nil || len(chats) != 1 || chats[0].Unread != 2 {
		t.Fatalf("reactions touched the chat list: %+v err=%v", chats, err)
	}
}


func TestListChatsShowsANewerReaction(t *testing.T) {
	db := openTest(t)
	if err := db.InsertMessagesBatch(msgs(acct, "c", 2, false)); err != nil { // timestamps 1000, 1001
		t.Fatal(err)
	}
	react := func(sender, emoji string, ts int64) {
		t.Helper()
		if _, err := db.SetReactions(acct, []Reaction{{ChatJID: "c", MessageID: "m0", SenderJID: sender, Emoji: emoji, TS: ts}}); err != nil {
			t.Fatal(err)
		}
	}
	chat := func() Chat {
		t.Helper()
		chats, err := db.ListChats(acct)
		if err != nil || len(chats) != 1 {
			t.Fatalf("chats %+v err=%v", chats, err)
		}
		return chats[0]
	}
	react("b@x", "😮", 900_000) // older than the last message: not shown
	if c := chat(); c.ReactEmoji != "" {
		t.Fatalf("older reaction shown: %+v", c)
	}
	react(acct+"@s.whatsapp.net", "😴", 1_002_000)
	c := chat()
	if c.ReactEmoji != "😴" || !c.ReactFromMe || c.ReactType != "text" || c.ReactBody != "body 0" || c.Snippet != "body 1" || c.LastMessageTS != 1001 {
		t.Fatalf("newer reaction: %+v", c)
	}
	react(acct+"@s.whatsapp.net", "", 1_003_000) // taken back: the message again
	if c := chat(); c.ReactEmoji != "" {
		t.Fatalf("removed reaction shown: %+v", c)
	}
}
