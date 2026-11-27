package ui

import (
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
