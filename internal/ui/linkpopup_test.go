package ui

import (
	"testing"

	"github.com/lxn/walk"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"

	"wa-go/internal/store"
	"wa-go/internal/ui/icons"
	"wa-go/internal/whatsapp"
)

func TestLinkPopupItems(t *testing.T) {
	// Link mode: Open link + Copy link
	lm := newLinkPopupModel("https://example.com/docs")
	if len(lm.items) != 2 {
		t.Fatalf("link mode items = %d, want 2", len(lm.items))
	}
	if lm.items[0].label != "Open link" || lm.items[0].icon != icons.IconExternal || lm.items[0].disabled {
		t.Errorf("link item 0 = %+v, want Open link with IconExternal", lm.items[0])
	}
	if lm.items[1].label != "Copy link" || lm.items[1].icon != icons.IconCopy || lm.items[1].disabled {
		t.Errorf("link item 1 = %+v, want Copy link with IconCopy", lm.items[1])
	}
	if lm.cur != 0 {
		t.Errorf("link initial cur = %d, want 0", lm.cur)
	}
	if it, ok := lm.activate(); !ok || it.action != popupOpenLink || it.url != "https://example.com/docs" {
		t.Errorf("activate(0) = %+v, %v", it, ok)
	}
	lm.move(1)
	if lm.cur != 1 {
		t.Errorf("after move(1), cur = %d, want 1", lm.cur)
	}
	if it, ok := lm.activate(); !ok || it.action != popupCopyLink || it.url != "https://example.com/docs" {
		t.Errorf("activate(1) = %+v, %v", it, ok)
	}

	// Phone mode: starts with disabled Checking WhatsApp... + Copy phone number
	pm := newPhonePopupModel("+62 882-0007-83234")
	if len(pm.items) != 2 {
		t.Fatalf("phone initial items = %d, want 2", len(pm.items))
	}
	if pm.items[0].label != "Checking WhatsApp..." || !pm.items[0].disabled {
		t.Errorf("phone item 0 = %+v, want disabled Checking WhatsApp...", pm.items[0])
	}
	if pm.items[1].label != "Copy phone number" || pm.items[1].icon != icons.IconCopy || pm.items[1].disabled {
		t.Errorf("phone item 1 = %+v, want Copy phone number", pm.items[1])
	}
	if pm.cur != 1 {
		t.Errorf("phone initial cur = %d, want 1 (skip disabled row)", pm.cur)
	}
	pm.move(-1)
	if pm.cur != 1 {
		t.Errorf("move(-1) landed on disabled row: cur = %d", pm.cur)
	}

	// Registered = true inserts Chat with <display>
	if !pm.applyPhoneCheck(true, "+62 882-0007-83234", "62882000783234@s.whatsapp.net") {
		t.Fatal("applyPhoneCheck(true) returned false")
	}
	if len(pm.items) != 2 {
		t.Fatalf("registered phone items = %d, want 2", len(pm.items))
	}
	if pm.items[0].label != "Chat with +62 882-0007-83234" || pm.items[0].disabled || pm.items[0].icon != icons.IconChat {
		t.Errorf("registered item 0 = %+v", pm.items[0])
	}
	if pm.cur != 0 {
		t.Errorf("registered cur = %d, want 0", pm.cur)
	}
	if it, ok := pm.activate(); !ok || it.action != popupChatWith || it.jid != "62882000783234@s.whatsapp.net" {
		t.Errorf("activate Chat with = %+v, %v", it, ok)
	}

	// Registered = false or error removes Checking row leaving only Copy phone number
	pmUnreg := newPhonePopupModel("08123456789")
	if !pmUnreg.applyPhoneCheck(false, "", "") {
		t.Fatal("applyPhoneCheck(false) returned false")
	}
	if len(pmUnreg.items) != 1 || pmUnreg.items[0].label != "Copy phone number" || pmUnreg.cur != 0 {
		t.Fatalf("unregistered items = %+v, cur = %d", pmUnreg.items, pmUnreg.cur)
	}
	if it, ok := pmUnreg.activate(); !ok || it.action != popupCopyPhone || it.raw != "08123456789" {
		t.Errorf("activate Copy phone = %+v, %v", it, ok)
	}

	// Closed popup ignores late async phone check
	pmClosed := newPhonePopupModel("+62 882-0007-83234")
	pmClosed.close()
	if pmClosed.applyPhoneCheck(true, "+62 882-0007-83234", "62882000783234@s.whatsapp.net") {
		t.Error("closed popup applied late phone check")
	}
	if len(pmClosed.items) != 2 || !pmClosed.items[0].disabled {
		t.Errorf("closed popup items mutated: %+v", pmClosed.items)
	}
}

func TestPlacePopupAtPointStaysInWorkArea(t *testing.T) {
	work := walk.Rectangle{X: 0, Y: 0, Width: 1920, Height: 1040}
	sz := walk.Size{Width: 240, Height: 80}

	got := placePopupAtPoint(walk.Point{X: 100, Y: 100}, sz, work)
	if got != (walk.Rectangle{X: 100, Y: 100, Width: 240, Height: 80}) {
		t.Errorf("normal placement = %+v", got)
	}

	edge := placePopupAtPoint(walk.Point{X: 1850, Y: 1010}, sz, work)
	if edge.X+edge.Width > work.Width || edge.Y+edge.Height > work.Height || edge.X < 0 || edge.Y < 0 {
		t.Errorf("edge placement escaped work area: %+v", edge)
	}
}

func TestLinkPopupRowHighlightSuppressesDualSelection(t *testing.T) {
	items := []popupItem{
		{label: "Open link"},
		{label: "Copy link"},
	}

	// Hovering row 1 while keyboard cursor is on row 0 highlights only row 1.
	if rowHighlighted(0, items[0], 1, 0) {
		t.Error("row 0 remained highlighted while hovering row 1")
	}
	if !rowHighlighted(1, items[1], 1, 0) {
		t.Error("hovered row 1 was not highlighted")
	}

	// When no row is hovered (hover == -1), keyboard cursor row is highlighted.
	if !rowHighlighted(0, items[0], -1, 0) || rowHighlighted(1, items[1], -1, 0) {
		t.Error("keyboard cursor row highlight failed when hover == -1")
	}

	// Disabled items are never highlighted even if hovered or selected.
	disabled := popupItem{label: "Checking WhatsApp...", disabled: true}
	if rowHighlighted(0, disabled, 0, 0) || rowHighlighted(0, disabled, -1, 0) {
		t.Error("disabled item was highlighted")
	}
}

func TestDispatchUIMarshalsOffThread(t *testing.T) {
	ranDirect := false
	synced := false
	dispatchUI(true, func(f func()) { synced = true; f() }, func() { ranDirect = true })
	if !ranDirect || synced {
		t.Errorf("sameThread=true: ranDirect=%v synced=%v, want true/false", ranDirect, synced)
	}

	ranViaSync := false
	synced = false
	dispatchUI(false, func(f func()) { synced = true; f() }, func() { ranViaSync = true })
	if !synced || !ranViaSync {
		t.Errorf("sameThread=false: synced=%v ranViaSync=%v, want true/true", synced, ranViaSync)
	}

	// nil widget safely runs inline without panicking
	ranNil := false
	runOnUI(nil, func() { ranNil = true })
	if !ranNil {
		t.Error("runOnUI(nil) did not execute callback")
	}
}

func TestActionCardPopupsAndLayout(t *testing.T) {
	// Contact popup model with two phone checks
	cm, phones := newContactPopupModel([]whatsapp.ContactEntry{{
		DisplayName: "Budi",
		Phones:      []string{"+628111", "+628222"},
	}})
	if len(phones) != 2 || len(cm.items) != 4 {
		t.Fatalf("contact popup = phones:%v items:%d", phones, len(cm.items))
	}
	if !cm.applyContactPhoneCheck("+628111", true, "Budi", "628111@s.whatsapp.net") {
		t.Fatal("applyContactPhoneCheck(true) returned false")
	}
	if !cm.applyContactPhoneCheck("+628222", false, "", "") {
		t.Fatal("applyContactPhoneCheck(false) returned false")
	}
	if len(cm.items) != 3 || cm.items[0].action != popupChatWith || cm.items[0].label != "Chat with Budi" {
		t.Fatalf("contact popup items = %+v", cm.items)
	}

	// Group invite link popup & GroupInvite popup
	glm := newLinkPopupModel("https://chat.whatsapp.com/Abc123")
	if len(glm.items) != 3 || glm.items[0].action != popupChecking {
		t.Fatalf("group link popup initial = %+v", glm.items)
	}
	if !glm.applyLinkGroupPreview("Abc123", whatsapp.GroupPreview{JID: "g@g.us", Name: "Team", MemberCount: 8}, nil) {
		t.Fatal("applyLinkGroupPreview failed")
	}
	if glm.items[0].action != popupJoinGroup || glm.items[0].label != "Join Team (8)" {
		t.Fatalf("group link popup resolved = %+v", glm.items[0])
	}

	gim := newGroupInvitePopupModel("g@g.us", "inv@s.whatsapp.net", "Code1", "Old", 99)
	if !gim.applyGroupInvitePreview(whatsapp.GroupPreview{JID: "g@g.us", Name: "New Name", MemberCount: 5}, nil) {
		t.Fatal("applyGroupInvitePreview failed")
	}
	if gim.items[1].action != popupJoinGroup || gim.items[1].label != "Join New Name" {
		t.Fatalf("group invite popup resolved = %+v", gim.items)
	}

	// Location popup
	locm := newLocationPopupModel(-6.2, 106.8, "https://maps.google.com/?q=-6.200000,106.800000")
	if len(locm.items) != 3 || locm.items[2].action != popupCopyCoords {
		t.Fatalf("location popup = %+v", locm.items)
	}

	// Poll selection toggle
	tallies := []whatsapp.PollOptionTally{
		{Name: "A", Count: 1, Voted: true},
		{Name: "B", Count: 0, Voted: false},
	}
	if got := togglePollSelection(tallies, 1, "B"); len(got) != 1 || got[0] != "B" {
		t.Fatalf("single-choice switch = %v", got)
	}
	if got := togglePollSelection(tallies, 1, "A"); len(got) != 0 {
		t.Fatalf("single-choice unvote = %v", got)
	}
	if got := togglePollSelection(tallies, 0, "B"); len(got) != 2 || got[0] != "A" || got[1] != "B" {
		t.Fatalf("multi-choice add = %v", got)
	}

	// Action card layout + copytext
	locMeta, _ := proto.Marshal(&waE2E.Message{LocationMessage: &waE2E.LocationMessage{
		Name: proto.String("Monas"), DegreesLatitude: proto.Float64(-6.17539), DegreesLongitude: proto.Float64(106.82715),
	}})
	msg := store.Message{Type: "location", Body: "Location: Monas\nhttps://maps.google.com/?q=-6.175390,106.827150", MediaMeta: locMeta}
	info, err := parseMedia(&msg)
	if err != nil || !info.actionCard || kindOf(&msg, info) != kindCard {
		t.Fatalf("parseMedia/kindOf(location) = %+v, kind=%v, err=%v", info, kindOf(&msg, info), err)
	}
	if needsDownload(msg) {
		t.Fatal("location action card must not require media download")
	}
	if got := messageText(msg); got != msg.Body {
		t.Fatalf("messageText(location) = %q, want %q", got, msg.Body)
	}

	// Event, product, order, and call cards
	evtMeta, _ := proto.Marshal(&waE2E.Message{EventMessage: &waE2E.EventMessage{
		Name: proto.String("Demo"), JoinLink: proto.String("https://call.whatsapp.com/xyz"),
	}})
	evtMsg := store.Message{Type: "event", Body: "Event: Demo", MediaMeta: evtMeta}
	evtInfo, err := parseMedia(&evtMsg)
	if err != nil || !evtInfo.actionCard || kindOf(&evtMsg, evtInfo) != kindCard || !isClickableCard("event") {
		t.Fatalf("event card = %+v, err=%v", evtInfo, err)
	}
	em := newEventPopupModel("https://call.whatsapp.com/xyz", evtMsg.Body)
	if len(em.items) != 3 || em.items[0].action != popupOpenLink {
		t.Fatalf("event popup = %+v", em.items)
	}

	callMeta, _ := proto.Marshal(&waE2E.Message{CallLogMesssage: &waE2E.CallLogMessage{
		IsVideo: proto.Bool(true), CallOutcome: waE2E.CallLogMessage_MISSED.Enum(),
	}})
	callMsg := store.Message{Type: "call", Body: "Video call · Missed", MediaMeta: callMeta}
	callInfo, err := parseMedia(&callMsg)
	if err != nil || !callInfo.actionCard || !callInfo.video || kindOf(&callMsg, callInfo) != kindCard || isClickableCard("call") {
		t.Fatalf("call card = %+v, err=%v", callInfo, err)
	}

	// Security notice popup & poll selectable mode hint
	secNotice := "Your security code with Budi Santoso changed. Click to learn more."
	if !isSecuritySystemNotice(secNotice) || isSecuritySystemNotice("Ordinary system notice") {
		t.Fatal("isSecuritySystemNotice mismatch")
	}
	sm := newSecurityInfoPopupModel(secNotice)
	if len(sm.items) != 4 || sm.cur != 3 || sm.items[3].action != popupCopyCoords || sm.items[3].raw != secNotice {
		t.Fatalf("security popup = %+v (cur=%d)", sm.items, sm.cur)
	}
	pmPoll := newPollPopupModel("p1", "Lunch?", 1, tallies)
	if pmPoll.items[0].label != "Lunch? · Select one" {
		t.Fatalf("poll popup header = %q", pmPoll.items[0].label)
	}

	// Code token extraction & message popup Copy code action
	codes := extractCodeTokens("Use `482910` or `Morning` and ignore `482910`")
	if len(codes) != 2 || codes[0] != "482910" || codes[1] != "Morning" {
		t.Fatalf("extractCodeTokens = %v", codes)
	}
	otpMsg := store.Message{Type: "text", Body: "Your OTP\n- *Copy code*: `482910`"}
	otpMenu := messagePopupModel(otpMsg, bubble{kind: kindText}, nil, msgActs{})
	foundCopyOTP := false
	for _, it := range otpMenu.items {
		if it.action == popupCopyCoords && it.label == "Copy 482910" && it.raw == "482910" {
			foundCopyOTP = true
		}
	}
	if !foundCopyOTP {
		t.Fatalf("expected Copy 482910 item in message popup: %+v", otpMenu.items)
	}

	// Rich layout: inline poll rows + footer buttons + ListMessage drawer
	pollMeta, _ := proto.Marshal(&waE2E.Message{PollCreationMessageV3: &waE2E.PollCreationMessage{
		Name:                   proto.String("Lunch?"),
		SelectableOptionsCount: proto.Uint32(1),
		Options:                []*waE2E.PollCreationMessage_Option{{OptionName: proto.String("Ramen")}, {OptionName: proto.String("Pizza")}},
	}})
	pollMsg := store.Message{
		ID: "p-ui", AccountID: "acct1", ChatJID: "g@g.us", Type: "poll",
		Body: "Poll: Lunch?\n• Ramen\n• Pizza", MediaMeta: pollMeta,
		PollVotes: []store.PollVote{{VoterJID: "acct1@s.whatsapp.net", OptionHashes: whatsapp.PollOptionHashes([]string{"Ramen"})}},
	}
	listMeta, _ := proto.Marshal(&waE2E.Message{ListMessage: &waE2E.ListMessage{
		Title: proto.String("Support"), Description: proto.String("Pick a topic"), ButtonText: proto.String("View options"),
		Sections: []*waE2E.ListMessage_Section{{
			Title: proto.String("Billing"),
			Rows:  []*waE2E.ListMessage_Row{{Title: proto.String("Invoice"), Description: proto.String("PDF")}},
		}},
	}})
	listMsg := store.Message{ID: "l-ui", Type: "text", Body: "fallback", MediaMeta: listMeta}
	payMeta, _ := proto.Marshal(&waE2E.Message{RequestPaymentMessage: &waE2E.RequestPaymentMessage{
		CurrencyCodeIso4217: proto.String("USD"), Amount1000: proto.Uint64(25000),
		NoteMessage: &waE2E.Message{Conversation: proto.String("Dinner")},
	}})
	payMsg := store.Message{ID: "pay-ui", Type: "text", Body: "*Payment request: USD 25*", MediaMeta: payMeta}

	var lay chatLayout
	lay.update([]store.Message{pollMsg, listMsg, payMsg}, 640, 96, &monoMeasurer{})
	pb := lay.cache["p-ui"]
	if len(pb.pollRows) != 2 || !pb.pollRows[0].voted || pb.pollRows[0].fillW <= 0 || !pb.pollRows[0].single || len(pb.actions) != 1 || pb.actions[0].label != "View votes" {
		t.Fatalf("poll layout = rows:%+v actions:%+v", pb.pollRows, pb.actions)
	}
	lb := lay.cache["l-ui"]
	if lb.kind != kindText || len(lb.actions) != 1 || lb.actions[0].kind != actionListMenu || lb.actions[0].label != "View options" {
		t.Fatalf("list layout = kind:%v actions:%+v", lb.kind, lb.actions)
	}
	lmList := newListMenuPopupModel(*lb.info.rich)
	if len(lmList.items) != 3 || lmList.items[2].raw != "Invoice" || lmList.items[2].label != "Invoice — PDF" {
		t.Fatalf("list menu popup = %+v", lmList.items)
	}
	payB := lay.cache["pay-ui"]
	if payB.kind != kindCard || len(payB.actions) != 2 || payB.actions[0].label != "Pay" || payB.actions[1].label != "Decline" {
		t.Fatalf("payment layout = kind:%v actions:%+v", payB.kind, payB.actions)
	}

	// StatusQuotedMessage renders real quotedBox header instead of markdown blockquote
	sqMeta, _ := proto.Marshal(&waE2E.Message{StatusQuotedMessage: &waE2E.StatusQuotedMessage{Text: proto.String("Where was this photo taken?")}})
	sqMsg := store.Message{ID: "sq-ui", Type: "text", Body: "fallback", MediaMeta: sqMeta}
	lay.update([]store.Message{sqMsg}, 640, 96, &monoMeasurer{})
	sqB := lay.cache["sq-ui"]
	if sqB.quotedBox.Width <= 0 || sqB.quotedSender != "Status" {
		t.Fatalf("StatusQuotedMessage quotedBox = %+v sender=%q", sqB.quotedBox, sqB.quotedSender)
	}

	// Deleted original popup & View original menu item
	revPlain := store.Message{ID: "r-plain", Type: "revoked", Body: "This message was deleted"}
	if hasDeletedOriginal(revPlain) {
		t.Fatal("plain revoked message must not report hasDeletedOriginal")
	}
	revOrig := store.Message{
		ID: "r-orig", Type: "revoked", Body: "This message was deleted",
		DeletedOriginalType: "image", DeletedOriginalBody: "Secret photo caption", DeletedOriginalPath: "cache/pic.jpg",
	}
	if !hasDeletedOriginal(revOrig) {
		t.Fatal("expected hasDeletedOriginal(revOrig) to be true")
	}
	pmOrig := messagePopupModel(revOrig, bubble{kind: kindText}, nil, msgActs{})
	hasViewOrig := false
	for _, it := range pmOrig.items {
		if it.action == popupViewOriginal && it.label == "View original" {
			hasViewOrig = true
		}
	}
	if !hasViewOrig {
		t.Fatalf("expected View original in message popup: %+v", pmOrig.items)
	}
	dm := newDeletedOriginalPopupModel(revOrig, true)
	if len(dm.items) < 5 || dm.items[0].label != "Original deleted image" ||
		dm.items[1].label != "Secret photo caption" ||
		dm.items[2].action != popupCopyCoords || dm.items[2].raw != "Secret photo caption" ||
		dm.items[3].action != popupOpenDeletedFile || dm.items[4].action != popupShowDeletedInFolder {
		t.Fatalf("deleted original popup = %+v", dm.items)
	}
}
