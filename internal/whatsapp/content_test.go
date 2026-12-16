package whatsapp

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"wa-go/internal/linkify"
	"wa-go/internal/store"
)

func TestVideoNoteMarkSurvivesStorageAndIsStripped(t *testing.T) {
	orig := &waE2E.VideoMessage{Caption: proto.String("hey")}
	_, _, media, _ := content(&waE2E.Message{PtvMessage: orig})
	if len(orig.ProtoReflect().GetUnknown()) != 0 {
		t.Fatal("incoming message was modified")
	}
	meta, err := proto.Marshal(media)
	if err != nil {
		t.Fatal(err)
	}
	var stored waE2E.VideoMessage
	if err := proto.Unmarshal(meta, &stored); err != nil || !IsVideoNote(&stored) {
		t.Fatalf("mark lost: %v", err)
	}
	if len(stored.ProtoReflect().GetUnknown()) != 0 || IsVideoNote(&stored) || stored.GetCaption() != "hey" {
		t.Fatal("mark not stripped, or content lost")
	}
	if IsVideoNote(&waE2E.VideoMessage{}) {
		t.Fatal("plain video taken for a note")
	}
	q := quotedMessage(&store.Message{Type: TypeVideo, MediaMeta: meta})
	if q.GetPtvMessage() == nil || q.GetVideoMessage() != nil || len(q.GetPtvMessage().ProtoReflect().GetUnknown()) != 0 {
		t.Fatalf("quote of a video note: %v", q)
	}
}

func TestContentMapsFormerlyUnsupportedKinds(t *testing.T) {
	for _, tc := range []struct {
		name     string
		m        *waE2E.Message
		typ      string
		body     string
		wantSkip bool
	}{
		{"location", &waE2E.Message{LocationMessage: &waE2E.LocationMessage{Name: proto.String("Monas")}}, TypeLocation, "Location: Monas", false},
		{"bare location", &waE2E.Message{LocationMessage: &waE2E.LocationMessage{}}, TypeLocation, "Location", false},
		{"contact", &waE2E.Message{ContactMessage: &waE2E.ContactMessage{DisplayName: proto.String("Budi")}}, TypeContact, "Contact: Budi", false},
		{"poll v3", &waE2E.Message{PollCreationMessageV3: &waE2E.PollCreationMessage{Name: proto.String("Lunch?")}}, TypePoll, "Poll: Lunch?", false},
		{"video call", &waE2E.Message{CallLogMesssage: &waE2E.CallLogMessage{IsVideo: proto.Bool(true)}}, TypeCall, "Video call", false},
		{"button reply", &waE2E.Message{ButtonsResponseMessage: &waE2E.ButtonsResponseMessage{
			Response: &waE2E.ButtonsResponseMessage_SelectedDisplayText{SelectedDisplayText: "Yes"}}}, TypeText, "Yes", false},
		{"ptv", &waE2E.Message{PtvMessage: &waE2E.VideoMessage{Caption: proto.String("hey")}}, TypeVideo, "hey", false},
		{"wrapped text", &waE2E.Message{GroupMentionedMessage: &waE2E.FutureProofMessage{
			Message: &waE2E.Message{Conversation: proto.String("hi")}}}, TypeText, "hi", false},
		{"enc reaction", &waE2E.Message{EncReactionMessage: &waE2E.EncReactionMessage{}}, "signal", "", true},
		{"sd image parent", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("tiba"),
			ContextInfo: &waE2E.ContextInfo{PairedMediaType: waE2E.ContextInfo_SD_IMAGE_PARENT.Enum()}}}, TypeImage, "tiba", false},
		{"hd image child", &waE2E.Message{AssociatedChildMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{
			ImageMessage: &waE2E.ImageMessage{Caption: proto.String("tiba"),
				ContextInfo: &waE2E.ContextInfo{PairedMediaType: waE2E.ContextInfo_HD_IMAGE_CHILD.Enum()}}}}}, TypeImage, "tiba", true},
		{"hd video child", &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
			ContextInfo: &waE2E.ContextInfo{PairedMediaType: waE2E.ContextInfo_HD_VIDEO_CHILD.Enum()}}}, TypeVideo, "", true},
		{"bot forwarded wrapper", &waE2E.Message{BotForwardedMessage: &waE2E.FutureProofMessage{
			Message: &waE2E.Message{Conversation: proto.String("wrapped bot")}}}, TypeText, "wrapped bot", false},
		{"comment wrapper", &waE2E.Message{CommentMessage: &waE2E.CommentMessage{
			Message: &waE2E.Message{Conversation: proto.String("nice post")}}}, TypeText, "nice post", false},
		{"placeholder unsupported", &waE2E.Message{PlaceholderMessage: &waE2E.PlaceholderMessage{}}, TypeUnsupported, "", false},
		{"fast ratchet skipped", &waE2E.Message{FastRatchetKeySenderKeyDistributionMessage: &waE2E.SenderKeyDistributionMessage{}}, "signal", "", true},
		{"group invite", &waE2E.Message{GroupInviteMessage: &waE2E.GroupInviteMessage{
			GroupName: proto.String("Dev Team"), Caption: proto.String("Welcome")}}, TypeGroupInvite, "Group invite: Dev Team\nWelcome", false},
		{"contact with vcard", &waE2E.Message{ContactMessage: &waE2E.ContactMessage{
			DisplayName: proto.String("Siti"),
			Vcard:       proto.String("BEGIN:VCARD\nVERSION:3.0\nFN:Siti\nTEL;TYPE=CELL:+62 812-3456-7890\nEND:VCARD")}},
			TypeContact, "Contact: Siti\n+62 812-3456-7890", false},
		{"location coords", &waE2E.Message{LocationMessage: &waE2E.LocationMessage{
			Name: proto.String("Office"), DegreesLatitude: proto.Float64(-6.2), DegreesLongitude: proto.Float64(106.8)}},
			TypeLocation, "Location: Office\nhttps://maps.google.com/?q=-6.200000,106.800000", false},
		{"poll with options", &waE2E.Message{PollCreationMessageV3: &waE2E.PollCreationMessage{
			Name:    proto.String("Dinner?"),
			Options: []*waE2E.PollCreationMessage_Option{{OptionName: proto.String("Pizza")}, {OptionName: proto.String("Sushi")}}}},
			TypePoll, "Poll: Dinner?\n• Pizza\n• Sushi", false},
		{"missed call", &waE2E.Message{CallLogMesssage: &waE2E.CallLogMessage{
			CallOutcome: waE2E.CallLogMessage_MISSED.Enum()}}, TypeCall, "Voice call · Missed", false},
		{"answered call", &waE2E.Message{CallLogMesssage: &waE2E.CallLogMessage{
			IsVideo: proto.Bool(true), CallOutcome: waE2E.CallLogMessage_CONNECTED.Enum(), DurationSecs: proto.Int64(75)}},
			TypeCall, "Video call · Answered · 1m 15s", false},
		{"event invite", &waE2E.Message{EventInviteMessage: &waE2E.EventInviteMessage{
			EventTitle: proto.String("Standup"), CallLink: proto.String("https://call.whatsapp.com/abc")}},
			TypeEvent, "Event invite: Standup\nhttps://call.whatsapp.com/abc", false},
		{"newsletter follower invite", &waE2E.Message{NewsletterFollowerInviteMessageV2: &waE2E.NewsletterFollowerInviteMessage{
			NewsletterName: proto.String("Tech News"), Caption: proto.String("Subscribe!")}},
			TypeText, "*Channel invite: Tech News*\n> _Subscribe!_", false},
		{"native flow interactive", &waE2E.Message{InteractiveMessage: &waE2E.InteractiveMessage{
			Body: &waE2E.InteractiveMessage_Body{Text: proto.String("Your OTP")},
			InteractiveMessage: &waE2E.InteractiveMessage_NativeFlowMessage_{
				NativeFlowMessage: &waE2E.InteractiveMessage_NativeFlowMessage{
					Buttons: []*waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton{{
						Name:             proto.String("cta_copy"),
						ButtonParamsJSON: proto.String(`{"display_text":"Copy code","copy_code":"482910"}`),
					}},
				},
			}}}, TypeText, "Your OTP\n- *Copy code*: `482910`", false},
		{"unknown", &waE2E.Message{}, TypeUnsupported, "", false},
	} {
		typ, body, _, skip := content(tc.m)
		if typ != tc.typ || body != tc.body || skip != tc.wantSkip {
			t.Errorf("%s: got (%q, %q, skip=%v), want (%q, %q, skip=%v)", tc.name, typ, body, skip, tc.typ, tc.body, tc.wantSkip)
		}
	}
}

func TestVCardPhonesAndContextInfo(t *testing.T) {
	vcard := "BEGIN:VCARD\r\nVERSION:3.0\r\nitem1.TEL;waid=6281234567890:+62 812-\r\n 3456-7890\r\nTEL;TYPE=HOME:021-5551234\r\nTEL:+62 812-3456-7890\r\nEND:VCARD"
	got := VCardPhones(vcard)
	if len(got) != 2 || got[0] != "+62 812-3456-7890" || got[1] != "021-5551234" {
		t.Fatalf("VCardPhones = %v", got)
	}
	locMsg := &waE2E.Message{LocationMessage: &waE2E.LocationMessage{
		Name:        proto.String("Cafe"),
		ContextInfo: &waE2E.ContextInfo{StanzaID: proto.String("q99"), Expiration: proto.Uint32(86400)},
	}}
	if ci := contextInfo(locMsg); ci == nil || ci.GetStanzaID() != "q99" || ci.GetExpiration() != 86400 {
		t.Fatalf("contextInfo(LocationMessage) = %+v", ci)
	}
}

func TestRefetchPlanCoversEveryUnsupportedMessage(t *testing.T) {
	now := time.Unix(5000, 0)
	row := func(chat, id, typ string, ts int64) store.Message {
		return store.Message{ChatJID: chat, WireChatJID: "", ID: id, Type: typ, Timestamp: ts}
	}
	rows := []store.Message{ // by chat, newest first
		row("1@s.whatsapp.net", "u1", TypeUnsupported, 9), row("1@s.whatsapp.net", "t1", TypeText, 8),
		row("1@s.whatsapp.net", "u2", TypeUnsupported, 7), row("1@s.whatsapp.net", "t2", TypeText, 6),
		row("2@s.whatsapp.net", "t3", TypeText, 9), row("2@s.whatsapp.net", "u3", TypeUnsupported, 8),
	}
	got := refetchPlan(rows, 2, now)
	if len(got) != 3 {
		t.Fatalf("requests %+v", got)
	}
	// u1 is its chat's newest: made-up anchor at now, covering u1, t1
	if got[0].anchor.Chat.User != "1" || got[0].anchor.ID == "" || !got[0].anchor.Timestamp.Equal(now) || got[0].count != 2 {
		t.Fatalf("first %+v", got[0])
	}
	if got[1].anchor.ID != "t1" || got[1].anchor.Timestamp.Unix() != 8 { // u2, the message after it
		t.Fatalf("second %+v", got[1])
	}
	if got[2].anchor.ID != "t3" || got[2].anchor.Chat.User != "2" {
		t.Fatalf("third %+v", got[2])
	}
}

type peerClient struct {
	fakeClient
	asked []refetchRequest
}

func (p *peerClient) BuildHistorySyncRequest(info *types.MessageInfo, count int) *waE2E.Message {
	p.asked = append(p.asked, refetchRequest{anchor: *info, count: count})
	return &waE2E.Message{}
}

func (p *peerClient) SendPeerMessage(context.Context, *waE2E.Message) (whatsmeow.SendResponse, error) {
	return whatsmeow.SendResponse{}, nil
}

func TestRefetchUnsupportedRunsOncePerAccount(t *testing.T) {
	m, db := newTestManager(t)
	u := store.Message{AccountID: acctA, ChatJID: alice.String(), ID: "u", Timestamp: 1, Type: TypeUnsupported, Status: store.StatusRead}
	if err := db.InsertMessagesBatch([]store.Message{u}); err != nil {
		t.Fatal(err)
	}
	pc := &peerClient{}
	m.refetchUnsupported(ctx, acctA, pc, 0)
	m.refetchUnsupported(ctx, acctA, pc, 0)
	if len(pc.asked) != 1 || pc.asked[0].anchor.Chat.String() != alice.String() {
		t.Fatalf("asked %+v", pc.asked)
	}
}

func TestToStoreMessageExtractsLinkPreview(t *testing.T) {
	info := types.MessageInfo{
		MessageSource: types.MessageSource{Chat: alice, Sender: alice},
		ID:            "m-link-1",
		Timestamp:     time.Unix(1700000000, 0),
	}
	thumb := []byte{0xff, 0xd8, 0xff, 0xe0}

	// Full ExtendedTextMessage preview metadata (wrapped in EphemeralMessage to verify unwrap).
	wrapped := &waE2E.Message{
		EphemeralMessage: &waE2E.FutureProofMessage{
			Message: &waE2E.Message{
				ExtendedTextMessage: &waE2E.ExtendedTextMessage{
					Text:          proto.String("check https://example.com"),
					MatchedText:   proto.String("https://example.com"),
					Title:         proto.String("Example Domain"),
					Description:   proto.String("Summary text"),
					JPEGThumbnail: thumb,
				},
			},
		},
	}
	got, ok, err := toStoreMessage(acctA, info, wrapped)
	if err != nil || !ok {
		t.Fatalf("toStoreMessage(wrapped): ok=%v err=%v", ok, err)
	}
	if got.LinkURL != "https://example.com" || got.LinkTitle != "Example Domain" ||
		got.LinkDesc != "Summary text" || !bytes.Equal(got.LinkThumb, thumb) {
		t.Fatalf("got link fields = (%q, %q, %q, %x)", got.LinkURL, got.LinkTitle, got.LinkDesc, got.LinkThumb)
	}

	// Sender-controlled title/description are sanitized and clamped at extraction.
	hostile := &waE2E.Message{
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text:        proto.String("see https://x.example"),
			Title:       proto.String("Bad\xff\n\n  title" + strings.Repeat("t", 5000)),
			Description: proto.String(strings.Repeat("d ", 5000)),
		},
	}
	got, ok, err = toStoreMessage(acctA, info, hostile)
	if err != nil || !ok {
		t.Fatalf("toStoreMessage(hostile): ok=%v err=%v", ok, err)
	}
	if !strings.HasPrefix(got.LinkTitle, "Bad� title") || !utf8.ValidString(got.LinkTitle) ||
		utf8.RuneCountInString(got.LinkTitle) > linkify.MaxPreviewTitleRunes ||
		utf8.RuneCountInString(got.LinkDesc) > linkify.MaxPreviewDescRunes {
		t.Fatalf("hostile preview not sanitized: title %d runes %q..., desc %d runes",
			utf8.RuneCountInString(got.LinkTitle), got.LinkTitle[:min(len(got.LinkTitle), 20)], utf8.RuneCountInString(got.LinkDesc))
	}

	// Falls back LinkURL to linkify.FirstURL when MatchedText is empty.
	noMatched := &waE2E.Message{
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text:  proto.String("see https://fallback.dev/path for details"),
			Title: proto.String("Fallback Title"),
		},
	}
	got, ok, err = toStoreMessage(acctA, info, noMatched)
	if err != nil || !ok {
		t.Fatalf("toStoreMessage(noMatched): ok=%v err=%v", ok, err)
	}
	if got.LinkURL != "https://fallback.dev/path" || got.LinkTitle != "Fallback Title" {
		t.Fatalf("fallback LinkURL = %q, Title = %q", got.LinkURL, got.LinkTitle)
	}

	// Plain ExtendedTextMessage (e.g. reply with URL in text) without preview metadata leaves Link* empty.
	plainReply := &waE2E.Message{
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text:        proto.String("replying about https://plain.example"),
			ContextInfo: &waE2E.ContextInfo{StanzaID: proto.String("q1")},
		},
	}
	got, ok, err = toStoreMessage(acctA, info, plainReply)
	if err != nil || !ok {
		t.Fatalf("toStoreMessage(plainReply): ok=%v err=%v", ok, err)
	}
	if got.LinkURL != "" || got.LinkTitle != "" || got.LinkDesc != "" || len(got.LinkThumb) != 0 {
		t.Fatalf("expected empty Link* for non-preview ExtendedTextMessage, got %+v", got)
	}
}

func TestEditCarriesItsOwnLinkPreview(t *testing.T) {
	m, db := newTestManager(t)
	fa := &fakeClient{}
	m.add(acctA, fa)
	orig := store.Message{ID: "e1", ChatJID: alice.String(), AccountID: acctA, SenderJID: alice.String(), Timestamp: 1,
		Type: TypeText, Body: "see https://old.example", Status: store.StatusReceived,
		LinkURL: "https://old.example", LinkTitle: "Old", LinkThumb: []byte{1}}
	if err := db.InsertMessagesBatch([]store.Message{orig}); err != nil {
		t.Fatal(err)
	}
	e := incoming(alice, "p1", "")
	e.Message = &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
		Type: waE2E.ProtocolMessage_MESSAGE_EDIT.Enum(), Key: &waCommon.MessageKey{ID: proto.String("e1")},
		EditedMessage: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text: proto.String("see https://new.example"), MatchedText: proto.String("https://new.example"),
			Title: proto.String("New\n title"),
		}},
	}}
	if err := m.handleEvent(ctx, acctA, fa, e); err != nil {
		t.Fatal(err)
	}
	got, _, err := db.GetMessage(acctA, alice.String(), "e1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Body != "see https://new.example" || got.LinkURL != "https://new.example" || got.LinkTitle != "New title" || len(got.LinkThumb) != 0 {
		t.Fatalf("edited message: %+v", got)
	}
}

type pollInviteClient struct {
	fakeClient
	decrypted    *waE2E.PollVoteMessage
	decryptErr   error
	builtVote    *waE2E.Message
	invitePreview *types.GroupInfo
	joinedCode   string
	joinedInvite string
}

func (p *pollInviteClient) DecryptPollVote(context.Context, *events.Message) (*waE2E.PollVoteMessage, error) {
	return p.decrypted, p.decryptErr
}

func (p *pollInviteClient) BuildPollVote(_ context.Context, _ *types.MessageInfo, optionNames []string) (*waE2E.Message, error) {
	if p.builtVote != nil {
		return p.builtVote, nil
	}
	return &waE2E.Message{PollUpdateMessage: &waE2E.PollUpdateMessage{}}, nil
}

func (p *pollInviteClient) GetGroupInfoFromInvite(context.Context, types.JID, types.JID, string, int64) (*types.GroupInfo, error) {
	return p.invitePreview, nil
}

func (p *pollInviteClient) JoinGroupWithInvite(_ context.Context, _ types.JID, _ types.JID, code string, _ int64) error {
	p.joinedInvite = code
	return nil
}

func (p *pollInviteClient) GetGroupInfoFromLink(context.Context, string) (*types.GroupInfo, error) {
	return p.invitePreview, nil
}

func (p *pollInviteClient) JoinGroupWithLink(_ context.Context, code string) (types.JID, error) {
	p.joinedCode = code
	return types.NewJID("120363000000000555", types.GroupServer), nil
}

func TestExtractGroupInviteCodeAndPollTallies(t *testing.T) {
	if code, ok := ExtractGroupInviteCode("https://chat.whatsapp.com/AbCdEf123?mode=ac_t"); !ok || code != "AbCdEf123" {
		t.Fatalf("ExtractGroupInviteCode = (%q, %v)", code, ok)
	}
	if _, ok := ExtractGroupInviteCode("https://example.com/AbCdEf123"); ok {
		t.Fatal("non-whatsapp link matched")
	}

	pollMeta, err := proto.Marshal(&waE2E.Message{PollCreationMessage: &waE2E.PollCreationMessage{
		Name:                   proto.String("Lunch?"),
		SelectableOptionsCount: proto.Uint32(1),
		Options:                []*waE2E.PollCreationMessage_Option{{OptionName: proto.String("Pizza")}, {OptionName: proto.String("Sushi")}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	pizzaHash := encodeOptionHashes(whatsmeow.HashPollOptions([]string{"Pizza"}))
	m := store.Message{
		ID: "poll1", AccountID: acctA, Type: TypePoll, MediaMeta: pollMeta,
		PollVotes: []store.PollVote{
			{VoterJID: ownJID(acctA), OptionHashes: pizzaHash},
			{VoterJID: alice.String(), OptionHashes: pizzaHash},
		},
	}
	name, sel, tallies, ok := PollTallies(m, acctA)
	if !ok || name != "Lunch?" || sel != 1 || len(tallies) != 2 {
		t.Fatalf("PollTallies = (%q, %d, %+v, %v)", name, sel, tallies, ok)
	}
	if tallies[0].Count != 2 || !tallies[0].Voted || tallies[1].Count != 0 || tallies[1].Voted {
		t.Fatalf("unexpected tallies: %+v", tallies)
	}
}

func TestVotePollAndLiveVoteDecryptAndGroupInvite(t *testing.T) {
	m, db := newTestManager(t)
	cli := &pollInviteClient{
		invitePreview: &types.GroupInfo{
			JID:              types.NewJID("120363000000000555", types.GroupServer),
			GroupName:        types.GroupName{Name: "Builders"},
			ParticipantCount: 12,
		},
	}
	m.add(acctA, cli)

	pollMeta, _ := proto.Marshal(&waE2E.Message{PollCreationMessage: &waE2E.PollCreationMessage{
		Name:    proto.String("Tea?"),
		Options: []*waE2E.PollCreationMessage_Option{{OptionName: proto.String("Green")}, {OptionName: proto.String("Black")}},
	}})
	pollMsg := store.Message{
		ID: "p1", ChatJID: alice.String(), AccountID: acctA, SenderJID: alice.String(),
		Timestamp: 100, Type: TypePoll, Body: "Poll: Tea?", MediaMeta: pollMeta,
	}
	if err := db.InsertMessagesBatch([]store.Message{pollMsg}); err != nil {
		t.Fatal(err)
	}
	if err := m.VotePoll(ctx, pollMsg, []string{"Green"}); err != nil {
		t.Fatalf("VotePoll: %v", err)
	}

	// Live PollUpdateMessage from Alice for "Black"
	cli.decrypted = &waE2E.PollVoteMessage{SelectedOptions: whatsmeow.HashPollOptions([]string{"Black"})}
	upd := incoming(alice, "pu1", "")
	upd.Message = &waE2E.Message{PollUpdateMessage: &waE2E.PollUpdateMessage{
		PollCreationMessageKey: &waCommon.MessageKey{ID: proto.String("p1")},
		SenderTimestampMS:      proto.Int64(2000),
	}}
	if err := m.handleEvent(ctx, acctA, cli, upd); err != nil {
		t.Fatalf("handleEvent(PollUpdateMessage): %v", err)
	}
	// Failed decrypt is logged and skipped without returning an error.
	cli.decryptErr = errors.New("missing key")
	if err := m.handleEvent(ctx, acctA, cli, upd); err != nil {
		t.Fatalf("failed decrypt returned err: %v", err)
	}

	stored, _, err := db.GetMessage(acctA, alice.String(), "p1")
	if err != nil {
		t.Fatal(err)
	}
	_, _, tallies, ok := PollTallies(stored, acctA)
	if !ok || tallies[0].Count != 1 || !tallies[0].Voted || tallies[1].Count != 1 || tallies[1].Voted {
		t.Fatalf("tallies after live vote = %+v", tallies)
	}

	gp, err := m.PreviewGroupLink(ctx, acctA, "XYZ")
	if err != nil || gp.Name != "Builders" || gp.MemberCount != 12 {
		t.Fatalf("PreviewGroupLink = (%+v, %v)", gp, err)
	}
	jid, err := m.JoinGroupLink(ctx, acctA, "XYZ", "Builders")
	if err != nil || cli.joinedCode != "XYZ" || jid == "" {
		t.Fatalf("JoinGroupLink = (%q, %v, code=%q)", jid, err, cli.joinedCode)
	}
}

func TestExtractRichTextAndEventTimestamp(t *testing.T) {
	btnMsg := &waE2E.Message{ButtonsMessage: &waE2E.ButtonsMessage{
		ContentText: proto.String("Confirm slot?"),
		FooterText:  proto.String("Express"),
		Buttons: []*waE2E.ButtonsMessage_Button{
			{ButtonText: &waE2E.ButtonsMessage_Button_ButtonText{DisplayText: proto.String("Morning")}},
			{ButtonText: &waE2E.ButtonsMessage_Button_ButtonText{DisplayText: proto.String("Afternoon")}},
		},
	}}
	typ, body, media, skip := content(btnMsg)
	if typ != TypeText || skip || body == "" || media == nil {
		t.Fatalf("content(ButtonsMessage) = (%q, %q, media=%v, skip=%v)", typ, body, media != nil, skip)
	}
	rb, ok := ExtractRichText(btnMsg)
	if !ok || rb.Body != "Confirm slot?\n_Express_" || len(rb.Actions) != 2 || rb.Actions[0].Kind != ActionReply || rb.Actions[0].Label != "Morning" {
		t.Fatalf("ExtractRichText(ButtonsMessage) = %+v, ok=%v", rb, ok)
	}

	nfMsg := &waE2E.Message{InteractiveMessage: &waE2E.InteractiveMessage{
		Body: &waE2E.InteractiveMessage_Body{Text: proto.String("Use your OTP")},
		InteractiveMessage: &waE2E.InteractiveMessage_NativeFlowMessage_{
			NativeFlowMessage: &waE2E.InteractiveMessage_NativeFlowMessage{
				Buttons: []*waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton{
					{Name: proto.String("cta_copy"), ButtonParamsJSON: proto.String(`{"display_text":"Copy code","copy_code":"482910"}`)},
					{Name: proto.String("cta_url"), ButtonParamsJSON: proto.String(`{"display_text":"Track","url":"https://example.com/t"}`)},
				},
			},
		},
	}}
	rnf, ok := ExtractRichText(nfMsg)
	if !ok || rnf.Body != "Use your OTP" || len(rnf.Actions) != 2 || rnf.Actions[0].Kind != ActionCopy || rnf.Actions[0].Payload != "482910" || rnf.Actions[1].Kind != ActionURL {
		t.Fatalf("ExtractRichText(InteractiveMessage) = %+v, ok=%v", rnf, ok)
	}

	evtMsg := &waE2E.Message{EventMessage: &waE2E.EventMessage{StartTime: proto.Int64(1765900000)}}
	if got := EventStartUnix(evtMsg); got != 1765900000 {
		t.Fatalf("EventStartUnix = %d, want 1765900000", got)
	}
}
