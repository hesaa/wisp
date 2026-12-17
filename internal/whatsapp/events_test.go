package whatsapp

import (
	"context"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waAdv"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waSyncAction"
	"go.mau.fi/whatsmeow/proto/waWeb"
	wastore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"wa-go/internal/store"
)

func unreadOf(t *testing.T, db *spyStore, acct string) int {
	t.Helper()
	chats, err := db.ListChats(acct)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, c := range chats {
		n += c.Unread
	}
	return n
}

func TestReadElsewhereLowersOnlyThatAccount(t *testing.T) {
	m, db := newTestManager(t)
	fa, fb := &fakeClient{}, &fakeClient{}
	m.add(acctA, fa)
	m.add(acctB, fb)
	for i, id := range []string{"in1", "in2", "in3"} {
		for acct, cli := range map[string]*fakeClient{acctA: fa, acctB: fb} {
			evt := incoming(alice, id, "yo")
			evt.Info.Timestamp = time.Unix(int64(1000+i), 0)
			if err := m.handleEvent(ctx, acct, cli, evt); err != nil {
				t.Fatal(err)
			}
		}
	}
	var got []any
	m.AddListener(func(e any) { got = append(got, e) })

	// read on the phone with read receipts off: a read-self receipt from the user's own device
	self := &events.Receipt{MessageSource: types.MessageSource{Chat: alice, Sender: types.NewJID(acctA, types.DefaultUserServer), IsFromMe: true},
		MessageIDs: []string{"in1"}, Type: types.ReceiptTypeReadSelf}
	if err := m.handleEvent(ctx, acctA, fa, self); err != nil {
		t.Fatal(err)
	}
	if ev, ok := got[0].(ReceiptEvent); !ok || !ev.FromMe || ev.AccountID != acctA || ev.Status != store.StatusRead {
		t.Fatalf("read-self event %#v", got[0])
	}
	if a, b := unreadOf(t, db, acctA), unreadOf(t, db, acctB); a != 2 || b != 3 {
		t.Fatalf("after read-self: A unread %d (want 2), B unread %d (want 3)", a, b)
	}

	// the chat marked read on another device up to in2 (app state): in3 stays unread
	mark := &events.MarkChatAsRead{JID: alice, Timestamp: time.Unix(5000, 0), Action: &waSyncAction.MarkChatAsReadAction{
		Read: proto.Bool(true), MessageRange: &waSyncAction.SyncActionMessageRange{LastMessageTimestamp: proto.Int64(1001)}}}
	if err := m.handleEvent(ctx, acctA, fa, mark); err != nil {
		t.Fatal(err)
	}
	if ev, ok := got[len(got)-1].(ChatReadEvent); !ok || ev.AccountID != acctA || ev.ChatJID != alice.String() {
		t.Fatalf("mark-read event %#v", got[len(got)-1])
	}
	if a, b := unreadOf(t, db, acctA), unreadOf(t, db, acctB); a != 1 || b != 3 {
		t.Fatalf("after MarkChatAsRead: A unread %d (want 1), B unread %d (want 3)", a, b)
	}

	// marked unread elsewhere: nothing changes here
	n := len(got)
	unmark := &events.MarkChatAsRead{JID: alice, Action: &waSyncAction.MarkChatAsReadAction{Read: proto.Bool(false)}}
	if err := m.handleEvent(ctx, acctA, fa, unmark); err != nil || len(got) != n || unreadOf(t, db, acctA) != 1 {
		t.Fatalf("mark-unread changed something: err %v events %d", err, len(got)-n)
	}

	// no range: everything up to when it was marked
	mark.Action.MessageRange = nil
	if err := m.handleEvent(ctx, acctA, fa, mark); err != nil || unreadOf(t, db, acctA) != 0 || unreadOf(t, db, acctB) != 3 {
		t.Fatalf("mark-read without range: err %v A %d B %d", err, unreadOf(t, db, acctA), unreadOf(t, db, acctB))
	}

	// a contact's read receipt on the user's own message is not "read elsewhere"
	if err := m.handleEvent(ctx, acctA, fa, &events.Receipt{MessageSource: types.MessageSource{Chat: alice, Sender: alice},
		MessageIDs: []string{"in3"}, Type: types.ReceiptTypeRead}); err != nil {
		t.Fatal(err)
	}
	if ev := got[len(got)-1].(ReceiptEvent); ev.FromMe {
		t.Fatalf("contact's receipt marked as from me: %#v", ev)
	}
}

func TestGroupNamesFromGroupEvents(t *testing.T) {
	m, db := newTestManager(t)
	fa, fb := &fakeClient{}, &fakeClient{}
	m.add(acctA, fa)
	m.add(acctB, fb)
	var got []any
	m.AddListener(func(e any) { got = append(got, e) })
	group := types.NewJID("120363000000000001", types.GroupServer)

	joined := &events.JoinedGroup{GroupInfo: types.GroupInfo{JID: group, GroupName: types.GroupName{Name: "Team"}}}
	if err := m.handleEvent(ctx, acctA, fa, joined); err != nil {
		t.Fatal(err)
	}
	if n, _ := db.ChatName(acctA, group.String()); n != "Team" {
		t.Fatalf("joined group named %q", n)
	}
	if n, _ := db.ChatName(acctB, group.String()); n != "" {
		t.Fatalf("B's chat named %q", n)
	}
	renamed := &events.GroupInfo{JID: group, Name: &types.GroupName{Name: "Team 2"}}
	if err := m.handleEvent(ctx, acctA, fa, renamed); err != nil {
		t.Fatal(err)
	}
	if n, _ := db.ChatName(acctA, group.String()); n != "Team 2" {
		t.Fatalf("renamed group named %q", n)
	}
	other := &events.GroupInfo{JID: group, Topic: &types.GroupTopic{Topic: "x"}} // no name change
	if err := m.handleEvent(ctx, acctA, fa, other); err != nil {
		t.Fatal(err)
	}
	want := []any{ChatNamedEvent{AccountID: acctA, ChatJID: group.String(), Name: "Team"},
		ChatNamedEvent{AccountID: acctA, ChatJID: group.String(), Name: "Team 2"}}
	if !slices.Equal(got, want) {
		t.Fatalf("events %#v", got)
	}
}

func TestGroupInfoUserRemovedCreatesSystemMessage(t *testing.T) {
	m, db := newTestManager(t)
	var got []any
	m.AddListener(func(e any) { got = append(got, e) })
	ctx := context.Background()
	fa := &fakeClient{}
	group := types.NewJID("120363000000000001", types.GroupServer)
	admin := types.NewJID("6289999999999", types.DefaultUserServer)
	me := types.NewJID(acctA, types.DefaultUserServer)

	// Save admin in people cache
	m.peopleMu.Lock()
	m.people[acctA+" "+admin.String()] = store.Person{PushName: "Jun - HollaTeam"}
	m.peopleMu.Unlock()

	leaveEvt := &events.GroupInfo{
		JID:       group,
		Sender:    &admin,
		Leave:     []types.JID{me},
		Timestamp: time.Unix(1000, 0),
	}
	if err := m.handleEvent(ctx, acctA, fa, leaveEvt); err != nil {
		t.Fatal(err)
	}

	msgs, err := db.GetChatMessages(acctA, group.String(), 0)
	if err != nil || len(msgs) == 0 {
		t.Fatalf("expected stored system message, got %v, err=%v", msgs, err)
	}
	sys := msgs[len(msgs)-1]
	if sys.Type != "system" || sys.Body != "~ Jun - HollaTeam removed you" {
		t.Fatalf("unexpected system message: %+v", sys)
	}
}

func TestUnnamedGroupNamedOnceFromWhatsApp(t *testing.T) {
	m, db := newTestManager(t)
	group := types.NewJID("120363000000000002", types.GroupServer)
	fa := &fakeClient{groupNames: map[types.JID]string{group: "Family"}}
	m.add(acctA, fa)
	named := make(chan ChatNamedEvent, 4)
	m.AddListener(func(e any) {
		if ev, ok := e.(ChatNamedEvent); ok {
			named <- ev
		}
	})
	for _, id := range []string{"g1", "g2"} {
		if err := m.handleEvent(ctx, acctA, fa, incoming(group, id, "hi")); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case ev := <-named:
		if ev != (ChatNamedEvent{AccountID: acctA, ChatJID: group.String(), Name: "Family"}) {
			t.Fatalf("event %#v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the group was never named")
	}
	if n, _ := db.ChatName(acctA, group.String()); n != "Family" {
		t.Fatalf("group named %q", n)
	}
	if err := m.handleEvent(ctx, acctA, fa, incoming(group, "g3", "again")); err != nil {
		t.Fatal(err)
	}
	m.groupFetches.Wait()
	if calls := fa.groupCalls(); calls != 1 {
		t.Fatalf("GetGroupInfo called %d times, want once", calls)
	}
}

func TestPushNameSettingAsksForPresence(t *testing.T) {
	m, _ := newTestManager(t)
	fa := &fakeClient{}
	m.add(acctA, fa)
	var got []any
	m.AddListener(func(e any) { got = append(got, e) })
	if err := m.handleEvent(ctx, acctA, fa, &events.PushNameSetting{Action: &waSyncAction.PushNameSetting{Name: proto.String("Me")}}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []any{PushNameEvent{AccountID: acctA}}) {
		t.Fatalf("events %#v", got)
	}
}

func TestDisappearingMessagesCarryTheirExpiry(t *testing.T) {
	m, db := newTestManager(t)
	fa := &fakeClient{}
	m.add(acctA, fa)
	bob := types.NewJID("6284444444444", types.DefaultUserServer)
	evt := incoming(alice, "e1", "")
	evt.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("poof"),
		ContextInfo: &waE2E.ContextInfo{Expiration: proto.Uint32(86400)}}}
	evt.IsEphemeral = true
	if err := m.handleEvent(ctx, acctA, fa, evt); err != nil {
		t.Fatal(err)
	}
	page, _ := db.GetChatMessages(acctA, alice.String(), 0)
	if len(page) != 1 || page[0].ExpiresAt != 1000+86400 {
		t.Fatalf("stored %+v", page)
	}

	// a reply in that chat disappears too, for everyone
	sent, err := m.SendText(ctx, acctA, alice.String(), "ok", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ext := fa.sent[0].GetExtendedTextMessage()
	if ext.GetText() != "ok" || ext.GetContextInfo().GetExpiration() != 86400 || sent.ExpiresAt != 2000+86400 || sent.Body != "ok" {
		t.Fatalf("sent %v stored %+v", fa.sent[0], sent)
	}
	// a chat without a timer gets a plain message
	plain, err := m.SendText(ctx, acctA, bob.String(), "hi", nil, nil)
	if err != nil || fa.sent[1].GetConversation() != "hi" || plain.ExpiresAt != 0 {
		t.Fatalf("plain send %v stored %+v err %v", fa.sent[1], plain, err)
	}
}

func TestStartListsAccountsBeforeConnecting(t *testing.T) {
	m, _ := newTestManager(t)
	dev := m.container.NewDevice()
	dev.ID = &types.JID{User: acctA, Device: 7, Server: types.DefaultUserServer}
	sig, key := make([]byte, 64), make([]byte, 32) // a stored session needs these; nothing reads them here
	dev.Account = &waAdv.ADVSignedDeviceIdentity{Details: []byte{0}, AccountSignature: sig, AccountSignatureKey: key, DeviceSignature: sig}
	if err := m.container.PutDevice(ctx, dev); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	m.connect = func(*whatsmeow.Client) error {
		defer wg.Done()
		<-release // a slow handshake
		return nil
	}
	done := make(chan error, 1)
	go func() { done <- m.Start(context.Background()) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Start waited for the connection")
	}
	if got := m.Accounts(); !slices.Equal(got, []string{acctA}) {
		t.Fatalf("accounts %v", got)
	}
	close(release)
	wg.Wait()
}

func TestDownloadedMediaCarriesTheMarkOfTheWeb(t *testing.T) {
	m, db := newTestManager(t)
	fa := &fakeClient{download: []byte("%PDF")}
	m.add(acctA, fa)
	evt := incoming(alice, "doc1", "")
	evt.Message = &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{FileName: proto.String("invoice.pdf"),
		Mimetype: proto.String("application/pdf"), DirectPath: proto.String("/x"), MediaKey: []byte("k")}}
	if err := m.handleEvent(ctx, acctA, fa, evt); err != nil {
		t.Fatal(err)
	}
	page, _ := db.GetChatMessages(acctA, alice.String(), 0)
	path, err := m.DownloadMedia(ctx, page[0])
	if err != nil {
		t.Fatal(err)
	}
	if zone, err := os.ReadFile(path + ":Zone.Identifier"); err != nil || string(zone) != "[ZoneTransfer]\r\nZoneId=3\r\n" {
		t.Fatalf("no Mark of the Web on %s: %q %v", path, zone, err)
	}
}

func TestMarkReadSelfOnly(t *testing.T) {
	m, db := newTestManager(t)
	fa := &fakeClient{}
	m.add(acctA, fa)
	msg := store.Message{ID: "a1", ChatJID: alice.String(), AccountID: acctA, SenderJID: alice.String(), Timestamp: 1, Status: store.StatusReceived}
	if err := db.InsertMessagesBatch([]store.Message{msg}); err != nil {
		t.Fatal(err)
	}
	if err := m.MarkRead(ctx, []store.Message{msg}, true); err != nil {
		t.Fatal(err)
	}
	if err := m.MarkRead(ctx, []store.Message{msg}, false); err != nil {
		t.Fatal(err)
	}
	if len(fa.receipts) != 2 || fa.receipts[0].typ != types.ReceiptTypeReadSelf || fa.receipts[1].typ != types.ReceiptTypeRead {
		t.Fatalf("receipts %+v", fa.receipts)
	}
}

func TestLogReceivedMessage(t *testing.T) {
	info := types.MessageInfo{
		ID:        "msg123",
		Timestamp: time.Unix(1700000000, 0),
		PushName:  "Bob",
		MessageSource: types.MessageSource{
			Chat:   alice,
			Sender: alice,
		},
	}
	m := &waE2E.Message{Conversation: proto.String("hello debug")}
	logReceivedMessage(acctA, info, alice, "", m)
	logReceivedMessage(acctA, info, alice, "", nil)

	rm := &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{Text: proto.String("👍")}}
	logReceivedMessage(acctA, info, alice, "", rm)
}

func TestArchiveFromAnotherDevice(t *testing.T) {
	m, db := newTestManager(t)
	fa := &fakeClient{}
	m.add(acctA, fa)
	var got []any
	m.AddListener(func(e any) { got = append(got, e) })
	ctx := context.Background()
	alice := types.NewJID("628111", types.DefaultUserServer)
	if _, err := db.InsertMessage(store.Message{AccountID: acctA, ChatJID: alice.String(), ID: "m1", Timestamp: 100, Type: "text", Body: "hi"}); err != nil {
		t.Fatal(err) // archived chats without messages are not listed
	}
	for _, archived := range []bool{true, false} {
		evt := &events.Archive{JID: alice, Action: &waSyncAction.ArchiveChatAction{Archived: proto.Bool(archived)}}
		if err := m.handleEvent(ctx, acctA, fa, evt); err != nil {
			t.Fatal(err)
		}
		if ev, ok := got[len(got)-1].(ChatArchivedEvent); !ok || ev.ChatJID != alice.String() || ev.Archived != archived {
			t.Fatalf("archive event %#v, want archived=%t", got[len(got)-1], archived)
		}
		chats, err := db.ListChats(acctA)
		if err != nil || len(chats) != 1 || chats[0].Archived != archived {
			t.Fatalf("chats %+v (%v), want alice archived=%t", chats, err, archived)
		}
	}
}

func TestIdentityChangeCreatesSecuritySystemMessage(t *testing.T) {
	m, db := newTestManager(t)
	var got []any
	m.AddListener(func(e any) { got = append(got, e) })
	ctx := context.Background()
	fa := &fakeClient{}
	budi := types.NewJID("6281234567890", types.DefaultUserServer)

	m.peopleMu.Lock()
	m.people[acctA+" "+budi.String()] = store.Person{PushName: "Budi Santoso"}
	m.peopleMu.Unlock()

	if err := m.handleEvent(ctx, acctA, fa, &events.IdentityChange{
		JID:       budi,
		Timestamp: time.Unix(2000, 0),
	}); err != nil {
		t.Fatal(err)
	}
	msgs, err := db.GetChatMessages(acctA, budi.String(), 0)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("expected 1 security system message, got %+v (err=%v)", msgs, err)
	}
	want := "Your security code with Budi Santoso changed. Click to learn more."
	if msgs[0].Type != "system" || msgs[0].Body != want || msgs[0].Status != store.StatusRead {
		t.Fatalf("unexpected security system message: %+v", msgs[0])
	}
	if len(got) == 0 {
		t.Fatal("expected emitted MessageEvent")
	}
}

func TestHistorySyncSecurityStubsCreateSystemMessages(t *testing.T) {
	m, db := newTestManager(t)
	ctx := context.Background()
	fa := &fakeClient{}
	budi := types.NewJID("6281234567890", types.DefaultUserServer)

	m.peopleMu.Lock()
	m.people[acctA+" "+budi.String()] = store.Person{PushName: "Budi"}
	m.peopleMu.Unlock()

	hist := &events.HistorySync{
		Data: &waHistorySync.HistorySync{
			Conversations: []*waHistorySync.Conversation{{
				ID: proto.String(budi.String()),
				Messages: []*waHistorySync.HistorySyncMsg{
					{Message: &waWeb.WebMessageInfo{
						Key:              &waCommon.MessageKey{ID: proto.String("stub-e2e"), RemoteJID: proto.String(budi.String())},
						MessageTimestamp: proto.Uint64(100),
						MessageStubType:  waWeb.WebMessageInfo_E2E_ENCRYPTED.Enum(),
					}},
					{Message: &waWeb.WebMessageInfo{
						Key:              &waCommon.MessageKey{ID: proto.String("stub-id"), RemoteJID: proto.String(budi.String())},
						MessageTimestamp: proto.Uint64(101),
						MessageStubType:  waWeb.WebMessageInfo_E2E_IDENTITY_CHANGED.Enum(),
					}},
					{Message: &waWeb.WebMessageInfo{
						Key:              &waCommon.MessageKey{ID: proto.String("stub-dev"), RemoteJID: proto.String(budi.String())},
						MessageTimestamp: proto.Uint64(102),
						MessageStubType:  waWeb.WebMessageInfo_E2E_DEVICE_CHANGED.Enum(),
					}},
					{Message: &waWeb.WebMessageInfo{
						Key:              &waCommon.MessageKey{ID: proto.String("stub-trust"), RemoteJID: proto.String(budi.String())},
						MessageTimestamp: proto.Uint64(103),
						MessageStubType:  waWeb.WebMessageInfo_IDENTITY_TRUST_MARKED.Enum(),
					}},
				},
			}},
		},
	}
	if err := m.ingestHistory(ctx, acctA, fa, hist); err != nil {
		t.Fatal(err)
	}
	msgs, err := db.GetChatMessages(acctA, budi.String(), 0)
	if err != nil || len(msgs) != 4 {
		t.Fatalf("got %d messages (%v): %+v", len(msgs), err, msgs)
	}
	wantBodies := []string{
		"You verified Budi's security code. Click to learn more.",
		"Budi changed their device or security code. Click to learn more.",
		"Your security code with Budi changed. Click to learn more.",
		"Messages and calls are end-to-end encrypted. Click to learn more.",
	}
	for i, want := range wantBodies {
		if msgs[i].Type != "system" || msgs[i].Body != want {
			t.Fatalf("msg[%d] = (%q, %q), want (%q, %q)", i, msgs[i].Type, msgs[i].Body, "system", want)
		}
	}
}

func TestDedupeDevicesKeepsHighestDevicePerUser(t *testing.T) {
	j66 := types.NewJID(acctA, types.DefaultUserServer)
	j66.Device = 66
	j68 := types.NewJID(acctA, types.DefaultUserServer)
	j68.Device = 68
	other := types.NewJID(acctB, types.DefaultUserServer)
	other.Device = 2

	got := dedupeDevices([]*wastore.Device{
		{ID: &j66},
		{ID: &other},
		{ID: &j68},
		{},
	})
	if len(got) != 2 || got[0].ID.Device != 68 || got[1].ID.Device != 2 {
		t.Fatalf("dedupeDevices = %+v", got)
	}
}

func TestUndecryptableViewOnceCreatesNotice(t *testing.T) {
	m, db := newTestManager(t)
	ctx := context.Background()
	fa := &fakeClient{}
	rafli := types.NewJID("6285163675175", types.DefaultUserServer)

	if err := m.handleEvent(ctx, acctA, fa, &events.UndecryptableMessage{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: rafli, Sender: rafli},
			ID:            "vo-1",
			Timestamp:     time.Unix(2000, 0),
		},
		IsUnavailable:   true,
		UnavailableType: events.UnavailableTypeViewOnce,
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.handleEvent(ctx, acctA, fa, &events.UndecryptableMessage{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: rafli, Sender: rafli},
			ID:            "retry-1",
			Timestamp:     time.Unix(2001, 0),
		},
	}); err != nil {
		t.Fatal(err)
	}
	msgs, err := db.GetChatMessages(acctA, rafli.String(), 0)
	if err != nil || len(msgs) != 1 || msgs[0].Type != "system" || msgs[0].Body != "View-once message (open on your phone)" {
		t.Fatalf("msgs = %+v, err=%v", msgs, err)
	}
}
