package ui

import (
	"slices"
	"strings"
	"testing"

	"wa-go/internal/store"
)

func TestReactionLabel(t *testing.T) {
	r := func(sender, emoji string) store.Reaction { return store.Reaction{SenderJID: sender, Emoji: emoji} }
	for _, c := range []struct {
		rs   []store.Reaction
		want string
	}{
		{[]store.Reaction{r("a", "👍")}, "👍"},
		{[]store.Reaction{r("a", "👍"), r("b", "👍")}, "👍 2"},
		{[]store.Reaction{r("a", "😂"), r("b", "❤️"), r("c", "❤️")}, "❤️😂 3"}, // most used first
		{[]store.Reaction{r("a", "1"), r("b", "2"), r("c", "3"), r("d", "4")}, "123 4"},
	} {
		if got := reactionLabel(c.rs); got != c.want {
			t.Errorf("reactionLabel(%v) = %q, want %q", c.rs, got, c.want)
		}
	}
}

func TestOwnReaction(t *testing.T) {
	m := store.Message{AccountID: "62811", Reactions: []store.Reaction{
		{SenderJID: "62822@s.whatsapp.net", Emoji: "👍"}, {SenderJID: "62811@s.whatsapp.net", Emoji: "❤️"},
	}}
	if got := ownReaction(&m); got != "❤️" {
		t.Fatalf("ownReaction = %q", got)
	}
	m.Reactions = m.Reactions[:1]
	if got := ownReaction(&m); got != "" {
		t.Fatalf("ownReaction without one = %q", got)
	}
}

func TestReactionChipMakesRoomBelowTheBubble(t *testing.T) {
	plain := []store.Message{
		{ID: "1", Type: "text", Body: "one", SenderJID: alice},
		{ID: "2", Type: "text", Body: "two", FromMe: true, Status: store.StatusSent},
	}
	reacted := []store.Message{plain[0], plain[1]}
	reacted[0].Reactions = []store.Reaction{{SenderJID: alice, Emoji: "👍"}}
	reacted[1].Reactions = []store.Reaction{{SenderJID: alice, Emoji: "👍"}, {SenderJID: "x", Emoji: "😂"}}
	a, b := layOut(t, false, plain...), layOut(t, false, reacted...)
	in, out := b.cache["1"], b.cache["2"]
	if in.reacts.Width == 0 || in.reacts.Y >= in.box.Height || in.height() <= in.box.Height {
		t.Fatalf("incoming chip %+v, box %+v", in.reacts, in.box)
	}
	if in.reacts.X != in.box.X+bubblePadX || out.reacts.X+out.reacts.Width != out.box.X+out.box.Width-bubblePadX {
		t.Errorf("chips not at the bubbles' outer sides: in %+v out %+v", in.reacts, out.reacts)
	}
	if b.tops[1]-a.tops[1] != in.height()-in.box.Height || b.total-a.total != in.height()-in.box.Height+out.height()-out.box.Height {
		t.Errorf("chips got no room: tops %v vs %v, totals %d vs %d", a.tops, b.tops, a.total, b.total)
	}
	if a.cache["1"].box != in.box {
		t.Errorf("a reaction changed the bubble itself: %+v vs %+v", a.cache["1"].box, in.box)
	}
}

func TestSnippetShowsANewerReaction(t *testing.T) {
	var d *Directory
	c := store.Chat{JID: "62822@s.whatsapp.net", LastType: "text", Snippet: "later", ReactEmoji: "😴", ReactFromMe: true, ReactType: "text", ReactBody: "konten.com"}
	if got := snippetLine(c, d); got != `You reacted 😴 to: "konten.com"` {
		t.Errorf("own: %q", got)
	}
	c.ReactFromMe, c.ReactType = false, ""
	if got := snippetLine(c, d); got != "Reacted 😴 to: a message" {
		t.Errorf("partner, target not stored: %q", got)
	}
	c.JID, c.ReactSender, c.ReactType, c.ReactBody = "1@g.us", "62833@s.whatsapp.net", "image", ""
	if got := snippetLine(c, d); got != `+62833 reacted 😴 to: "Photo"` {
		t.Errorf("group member, photo: %q", got)
	}
	m := NewSidebarModel()
	m.SetChats("62811", []store.Chat{c})
	m.ApplyMessage(store.Message{AccountID: "62811", ChatJID: "1@g.us", ID: "n", Type: "text", Body: "new", Timestamp: 5, Status: store.StatusRead})
	if got := snippetLine(m.chats[0], d); strings.Contains(got, "reacted") {
		t.Errorf("a new message kept the reaction: %q", got)
	}
}

func TestMessagePopupModel(t *testing.T) {
	m := store.Message{AccountID: "62811", Type: "text", Reactions: []store.Reaction{
		{SenderJID: "62811@s.whatsapp.net", Emoji: "😂"}, {SenderJID: "62822@s.whatsapp.net", Emoji: "👍"},
	}}
	pm := messagePopupModel(m, bubble{kind: kindText}, func(jid string) string { return "Bob" }, msgActs{})
	var labels []string
	for _, it := range pm.items {
		labels = append(labels, it.label)
	}
	if got := strings.Join(labels, "|"); got != "Reply|Copy|Select|React|Delete for me|😂  You|👍  Bob" {
		t.Fatalf("items %q", got)
	}
	if !pm.items[5].disabled || pm.own != "😂" || len(pm.bar) != len(quickReactions) {
		t.Fatalf("model %+v", pm)
	}
	if it, ok := pm.barItem(1); !ok || it.action != popupReactWith || it.raw != quickReactions[1] {
		t.Errorf("bar cell 1: %+v", it)
	}
	if it, ok := pm.barItem(len(quickReactions)); !ok || it.action != popupReact {
		t.Errorf("bar +: %+v", it)
	}
	if _, ok := pm.barItem(len(quickReactions) + 1); ok {
		t.Error("past the bar picked something")
	}
	m.Type, m.Reactions = "revoked", nil
	if pm := messagePopupModel(m, bubble{kind: kindText}, nil, msgActs{}); len(pm.bar) != 0 || len(pm.items) != 4 {
		t.Errorf("a deleted message takes reactions: %+v", pm)
	}
	m.Type = "text"
	if pm := messagePopupModel(m, bubble{kind: kindText}, nil, msgActs{revocable: true}); pm.items[len(pm.items)-1].action != popupDeleteForAll {
		t.Errorf("a revocable message lacks Delete for everyone: %+v", pm.items)
	}
	if pm := messagePopupModel(m, bubble{kind: kindSystem}, nil, msgActs{}); slices.ContainsFunc(pm.items, func(it popupItem) bool { return it.action == popupDeleteForMe }) {
		t.Errorf("a system notice offers a delete: %+v", pm.items)
	}
	labels = nil
	for _, it := range messagePopupModel(m, bubble{kind: kindText}, nil, msgActs{editable: true, forward: 1}).items[:4] {
		labels = append(labels, it.label)
	}
	if got := strings.Join(labels, "|"); got != "Reply|Forward|Edit|Copy" {
		t.Errorf("own message items %q", got)
	}
	if pm := messagePopupModel(m, bubble{kind: kindText}, nil, msgActs{forward: 3}); pm.items[1].label != "Forward 3 messages" {
		t.Errorf("picked forward: %+v", pm.items[1])
	}
}
