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

