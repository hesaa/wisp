// Command wisp-seed populates a Wisp database with sample messages covering all mapped message
// types and interactive cards (contacts, group invites, locations, polls, calls, events,
// templates, interactive native-flow OTPs, products, orders, payments, etc.) for manual testing.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"time"

	"go.mau.fi/whatsmeow/proto/waAICommonDeprecated"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"

	"wa-go/internal/store"
	"wa-go/internal/whatsapp"
)

const (
	defaultSeedChat = "000000000000@s.whatsapp.net"
	defaultSeedName = "Wisp Seed Showcase"
)

func defaultDBPath() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "Wisp", "wisp.db"), nil
}

func main() {
	defDB, _ := defaultDBPath()
	dbPath := flag.String("db", defDB, "path to wisp.db")
	account := flag.String("account", "", "account ID (defaults to first account found in wisp.db)")
	chatJID := flag.String("chat", defaultSeedChat, "target chat JID")
	chatName := flag.String("name", defaultSeedName, "display name for the seeded chat")
	clean := flag.Bool("clean", false, "remove the seeded chat instead of inserting messages")
	unread := flag.Bool("unread", false, "mark seeded incoming messages as unread")
	labels := flag.Bool("labels", true, "insert a system label pill above each seeded message")
	flag.Parse()

	if err := run(*dbPath, *account, *chatJID, *chatName, *clean, *unread, *labels, time.Now()); err != nil {
		fmt.Fprintf(os.Stderr, "wisp-seed: %v\n", err)
		os.Exit(1)
	}
}

func run(dbPath, accountID, chatJID, chatName string, clean, unread, labels bool, now time.Time) error {
	if dbPath == "" {
		return errors.New("no database path provided")
	}
	db, err := store.Open(dbPath)
	if err != nil {
		return err
	}
	defer db.Close()

	if accountID == "" {
		accounts, err := db.AccountIDs()
		if err != nil {
			return err
		}
		if len(accounts) == 0 {
			return errors.New("no accounts found in wisp.db; link an account in Wisp first or pass -account <phone>")
		}
		accountID = accounts[0]
	}
	if clean {
		if err := db.DeleteChat(accountID, chatJID); err != nil {
			return err
		}
		fmt.Printf("Removed seeded chat %s (%s) from %s\n", chatJID, accountID, dbPath)
		return nil
	}

	n, err := seed(db, accountID, chatJID, chatName, unread, labels, now)
	if err != nil {
		return err
	}
	fmt.Printf("Seeded %d messages into %q (%s) for account %s in %s\n", n, chatName, chatJID, accountID, dbPath)
	return nil
}

func seed(db *store.DB, accountID, chatJID, chatName string, unread, labels bool, now time.Time) (int, error) {
	chat, err := types.ParseJID(chatJID)
	if err != nil {
		return 0, fmt.Errorf("invalid chat JID %q: %w", chatJID, err)
	}
	sender := chat
	if chat.Server == types.GroupServer {
		sender = types.NewJID("6281111111111", types.DefaultUserServer)
	}

	samples, votes := buildSamples(accountID, chat, sender, now)
	msgs := make([]store.Message, 0, (len(samples)+4)*2)
	var newestTS int64
	appendLabel := func(id, label string, ts int64) {
		if !labels || label == "" {
			return
		}
		msgs = append(msgs, store.Message{
			ID:        id + "-info",
			ChatJID:   chat.String(),
			AccountID: accountID,
			Timestamp: ts - 1,
			Type:      "system",
			Body:      label,
			Status:    store.StatusRead,
		})
	}
	for _, s := range samples {
		m, ok, err := whatsapp.ToStoreMessage(accountID, s.info, s.msg)
		if err != nil {
			return 0, fmt.Errorf("convert %s: %w", s.info.ID, err)
		}
		if !ok {
			continue
		}
		if !unread && !m.FromMe && m.Type != whatsapp.TypeUnsupported {
			m.Status = store.StatusRead
		}
		appendLabel(s.info.ID, s.label, m.Timestamp)
		if m.Timestamp > newestTS {
			newestTS = m.Timestamp
		}
		msgs = append(msgs, m)
	}
	baseSecTS := now.Add(-60 * time.Minute).Add(time.Duration(len(samples)) * time.Minute)
	for i, sec := range []struct{ id, label, body string }{
		{"seed-security-changed", "IdentityChange · Security code changed notice", "Your security code with Budi Santoso changed. Click to learn more."},
		{"seed-device-changed", "StubType · Linked device / key change notice", "Budi Santoso changed their device or security code. Click to learn more."},
		{"seed-e2e-encrypted", "StubType · End-to-end encryption banner", "Messages and calls are end-to-end encrypted. Click to learn more."},
		{"seed-identity-trust", "StubType · Key verification status notice", "You verified Budi Santoso's security code. Click to learn more."},
	} {
		ts := baseSecTS.Add(time.Duration(i+1) * time.Minute).Unix()
		appendLabel(sec.id, sec.label, ts)
		if ts > newestTS {
			newestTS = ts
		}
		msgs = append(msgs, store.Message{
			ID:        sec.id,
			ChatJID:   chat.String(),
			AccountID: accountID,
			Timestamp: ts,
			Type:      "system",
			Body:      sec.body,
			Status:    store.StatusRead,
		})
	}
	if err := db.InsertMessagesBatch(msgs); err != nil {
		return 0, err
	}
	if err := db.UpsertChat(accountID, chat.String(), chatName, newestTS); err != nil {
		return 0, err
	}
	if _, err := db.SetPollVotes(accountID, votes); err != nil {
		return 0, err
	}
	return len(msgs), nil
}

type sample struct {
	label string
	info  types.MessageInfo
	msg   *waE2E.Message
}

func sampleThumb(c color.RGBA) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 96, 96))
	for y := 0; y < 96; y++ {
		for x := 0; x < 96; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	_ = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 75})
	return buf.Bytes()
}

func buildSamples(accountID string, chat, sender types.JID, now time.Time) ([]sample, []store.PollVote) {
	baseTS := now.Add(-60 * time.Minute)
	n := 0
	nextInfo := func(id string, fromMe bool) types.MessageInfo {
		n++
		s := sender
		if fromMe {
			s = types.NewJID(accountID, types.DefaultUserServer)
		}
		return types.MessageInfo{
			MessageSource: types.MessageSource{
				Chat:     chat,
				Sender:   s,
				IsFromMe: fromMe,
				IsGroup:  chat.Server == types.GroupServer,
			},
			ID:        "seed-" + id,
			Timestamp: baseTS.Add(time.Duration(n) * time.Minute),
		}
	}

	mapThumb := sampleThumb(color.RGBA{R: 72, G: 148, B: 112, A: 255})
	groupThumb := sampleThumb(color.RGBA{R: 60, G: 110, B: 180, A: 255})
	ownVoter := types.NewJID(accountID, types.DefaultUserServer).String()
	otherVoter := sender.ToNonAD().String()

	samples := []sample{
		{"ContactMessage · Single contact (click card)", nextInfo("contact-single", false), &waE2E.Message{ContactMessage: &waE2E.ContactMessage{
			DisplayName: proto.String("Budi Santoso"),
			Vcard:       proto.String("BEGIN:VCARD\nVERSION:3.0\nFN:Budi Santoso\nTEL;TYPE=CELL:+62 812-3456-7890\nTEL;TYPE=WORK:+62 21-555-0199\nEND:VCARD"),
		}}},
		{"ContactsArrayMessage · Multiple contacts (click card)", nextInfo("contact-array", false), &waE2E.Message{ContactsArrayMessage: &waE2E.ContactsArrayMessage{
			DisplayName: proto.String("Project Team"),
			Contacts: []*waE2E.ContactMessage{
				{DisplayName: proto.String("Siti"), Vcard: proto.String("BEGIN:VCARD\nTEL:+62 811-2233-4455\nEND:VCARD")},
				{DisplayName: proto.String("Andi"), Vcard: proto.String("BEGIN:VCARD\nTEL:+62 813-9988-7766\nEND:VCARD")},
			},
		}}},
		{"GroupInviteMessage · Group invite card (click card)", nextInfo("group-invite", false), &waE2E.Message{GroupInviteMessage: &waE2E.GroupInviteMessage{
			GroupJID:         proto.String("120363000000000999@g.us"),
			InviteCode:       proto.String("SeedInviteCode123"),
			InviteExpiration: proto.Int64(now.Add(7 * 24 * time.Hour).Unix()),
			GroupName:        proto.String("Wisp Beta Testers"),
			Caption:          proto.String("Join for nightly test builds"),
			JPEGThumbnail:    groupThumb,
		}}},
		{"Text · chat.whatsapp.com invite link (click link)", nextInfo("group-link", false), &waE2E.Message{Conversation: proto.String("Or join via link: https://chat.whatsapp.com/SeedLinkCode987")}},
		{"LocationMessage · Place pin + comment (click card)", nextInfo("location", false), &waE2E.Message{LocationMessage: &waE2E.LocationMessage{
			Name:             proto.String("Monas (National Monument)"),
			Address:          proto.String("Gambir, Central Jakarta"),
			Comment:          proto.String("Meet by the west gate"),
			DegreesLatitude:  proto.Float64(-6.175392),
			DegreesLongitude: proto.Float64(106.827153),
			JPEGThumbnail:    mapThumb,
		}}},
		{"LiveLocationMessage · Live GPS pin (click card)", nextInfo("live-location", false), &waE2E.Message{LiveLocationMessage: &waE2E.LiveLocationMessage{
			Caption:          proto.String("On my way there"),
			DegreesLatitude:  proto.Float64(-6.195000),
			DegreesLongitude: proto.Float64(106.823000),
		}}},
		{"ExtendedTextMessage · Reply quoting a LocationMessage", nextInfo("location-reply", true), &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text: proto.String("See you at the west gate!"),
			ContextInfo: &waE2E.ContextInfo{
				StanzaID:      proto.String("seed-location"),
				Participant:   proto.String(sender.String()),
				QuotedMessage: &waE2E.Message{LocationMessage: &waE2E.LocationMessage{Name: proto.String("Monas (National Monument)")}},
			},
		}}},
		{"PollCreationMessageV3 · Single-choice poll (click card)", nextInfo("poll-single", false), &waE2E.Message{PollCreationMessageV3: &waE2E.PollCreationMessage{
			Name:                   proto.String("Team lunch spot?"),
			SelectableOptionsCount: proto.Uint32(1),
			Options: []*waE2E.PollCreationMessage_Option{
				{OptionName: proto.String("Ramen")},
				{OptionName: proto.String("Nasi Padang")},
				{OptionName: proto.String("Pizza")},
			},
		}}},
		{"PollCreationMessage · Multi-choice poll (outgoing)", nextInfo("poll-multi", true), &waE2E.Message{PollCreationMessage: &waE2E.PollCreationMessage{
			Name:                   proto.String("Which days work for sync?"),
			SelectableOptionsCount: proto.Uint32(0),
			Options: []*waE2E.PollCreationMessage_Option{
				{OptionName: proto.String("Tuesday")},
				{OptionName: proto.String("Thursday")},
				{OptionName: proto.String("Friday")},
			},
		}}},
		{"PollResultSnapshotMessageV3 · Closed poll results", nextInfo("poll-snapshot", false), &waE2E.Message{PollResultSnapshotMessageV3: &waE2E.PollResultSnapshotMessage{
			Name: proto.String("Retrospective format"),
			PollVotes: []*waE2E.PollResultSnapshotMessage_PollVote{
				{OptionName: proto.String("Async doc"), OptionVoteCount: proto.Int64(5)},
				{OptionName: proto.String("Live call"), OptionVoteCount: proto.Int64(2)},
			},
		}}},
		{"EventMessage · Calendar event with join link", nextInfo("event", false), &waE2E.Message{EventMessage: &waE2E.EventMessage{
			Name:        proto.String("Release Review"),
			Description: proto.String("Go through v1.2 checklist"),
			StartTime:   proto.Int64(now.Add(24 * time.Hour).Unix()),
			Location:    &waE2E.LocationMessage{Name: proto.String("Room 4B")},
			JoinLink:    proto.String("https://call.whatsapp.com/video/SeedEvent123"),
		}}},
		{"EventInviteMessage · Event invite with call link", nextInfo("event-invite", false), &waE2E.Message{EventInviteMessage: &waE2E.EventInviteMessage{
			EventTitle:   proto.String("Weekend Coffee"),
			StartTime:    proto.Int64(now.Add(48 * time.Hour).Unix()),
			LocationName: proto.String("Kopi Kenangan"),
			Caption:      proto.String("Bring your laptop"),
			CallLink:     proto.String("https://call.whatsapp.com/voice/SeedCoffee"),
		}}},
		{"CallLogMessage · Missed voice call", nextInfo("call-missed", false), &waE2E.Message{CallLogMesssage: &waE2E.CallLogMessage{
			CallOutcome: waE2E.CallLogMessage_MISSED.Enum(),
		}}},
		{"CallLogMessage · Answered video call with duration", nextInfo("call-video", false), &waE2E.Message{CallLogMesssage: &waE2E.CallLogMessage{
			IsVideo:      proto.Bool(true),
			CallOutcome:  waE2E.CallLogMessage_CONNECTED.Enum(),
			DurationSecs: proto.Int64(185),
		}}},
		{"BCallMessage · Generic call entry", nextInfo("call-bcall", false), &waE2E.Message{BcallMessage: &waE2E.BCallMessage{}}},
		{"ScheduledCallCreationMessage · Scheduled call", nextInfo("call-scheduled", false), &waE2E.Message{ScheduledCallCreationMessage: &waE2E.ScheduledCallCreationMessage{
			Title:                proto.String("Sprint Kickoff"),
			CallType:             waE2E.ScheduledCallCreationMessage_VIDEO.Enum(),
			ScheduledTimestampMS: proto.Int64(now.Add(3 * time.Hour).UnixMilli()),
		}}},
		{"ButtonsMessage · Legacy quick-reply buttons", nextInfo("buttons", false), &waE2E.Message{ButtonsMessage: &waE2E.ButtonsMessage{
			ContentText: proto.String("Confirm your delivery window for tomorrow?"),
			FooterText:  proto.String("Wisp Express"),
			Buttons: []*waE2E.ButtonsMessage_Button{
				{ButtonText: &waE2E.ButtonsMessage_Button_ButtonText{DisplayText: proto.String("Morning")}},
				{ButtonText: &waE2E.ButtonsMessage_Button_ButtonText{DisplayText: proto.String("Afternoon")}},
			},
		}}},
		{"ButtonsResponseMessage · Reply to ButtonsMessage", nextInfo("buttons-reply", true), &waE2E.Message{ButtonsResponseMessage: &waE2E.ButtonsResponseMessage{
			Response: &waE2E.ButtonsResponseMessage_SelectedDisplayText{SelectedDisplayText: "Morning"},
		}}},
		{"TemplateMessage · Hydrated template (URL & Call)", nextInfo("template-otp", false), &waE2E.Message{TemplateMessage: &waE2E.TemplateMessage{
			HydratedTemplate: &waE2E.TemplateMessage_HydratedFourRowTemplate{
				Title:               &waE2E.TemplateMessage_HydratedFourRowTemplate_HydratedTitleText{HydratedTitleText: "Security Alert"},
				HydratedContentText: proto.String("Use verification code 839201 within 5 minutes."),
				HydratedFooterText:  proto.String("Never share this code"),
				HydratedButtons: []*waE2E.HydratedTemplateButton{
					{HydratedButton: &waE2E.HydratedTemplateButton_UrlButton{UrlButton: &waE2E.HydratedTemplateButton_HydratedURLButton{
						DisplayText: proto.String("Manage Account"),
						URL:         proto.String("https://example.com/security"),
					}}},
					{HydratedButton: &waE2E.HydratedTemplateButton_CallButton{CallButton: &waE2E.HydratedTemplateButton_HydratedCallButton{
						DisplayText: proto.String("Call Support"),
						PhoneNumber: proto.String("+628111000222"),
					}}},
				},
			},
		}}},
		{"HighlyStructuredMessage · Hydrated HSM template", nextInfo("hsm-hydrated", false), &waE2E.Message{HighlyStructuredMessage: &waE2E.HighlyStructuredMessage{
			HydratedHsm: &waE2E.TemplateMessage{
				HydratedTemplate: &waE2E.TemplateMessage_HydratedFourRowTemplate{
					HydratedContentText: proto.String("Your appointment is confirmed for 09:30 tomorrow."),
					HydratedFooterText:  proto.String("Clinic Desk"),
				},
			},
		}}},
		{"ListMessage · Business list menu sections", nextInfo("list-menu", false), &waE2E.Message{ListMessage: &waE2E.ListMessage{
			Title:       proto.String("Support Options"),
			Description: proto.String("Choose a topic:"),
			FooterText:  proto.String("Available 24/7"),
			Sections: []*waE2E.ListMessage_Section{{
				Title: proto.String("Billing"),
				Rows: []*waE2E.ListMessage_Row{
					{Title: proto.String("Download Invoice"), Description: proto.String("PDF receipt")},
					{Title: proto.String("Update Card"), Description: proto.String("Payment method")},
				},
			}},
		}}},
		{"ListResponseMessage · Reply to ListMessage", nextInfo("list-reply", true), &waE2E.Message{ListResponseMessage: &waE2E.ListResponseMessage{
			Title: proto.String("Download Invoice"),
		}}},
		{"InteractiveMessage · NativeFlow OTP & URL buttons", nextInfo("native-flow-otp", false), &waE2E.Message{InteractiveMessage: &waE2E.InteractiveMessage{
			Header: &waE2E.InteractiveMessage_Header{Title: proto.String("One-Time Passcode")},
			Body:   &waE2E.InteractiveMessage_Body{Text: proto.String("Your login verification code is ready.")},
			Footer: &waE2E.InteractiveMessage_Footer{Text: proto.String("Valid for 10 minutes")},
			InteractiveMessage: &waE2E.InteractiveMessage_NativeFlowMessage_{
				NativeFlowMessage: &waE2E.InteractiveMessage_NativeFlowMessage{
					Buttons: []*waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton{
						{Name: proto.String("cta_copy"), ButtonParamsJSON: proto.String(`{"display_text":"Copy code","copy_code":"482910"}`)},
						{Name: proto.String("cta_url"), ButtonParamsJSON: proto.String(`{"display_text":"Track Order","url":"https://example.com/track/123"}`)},
					},
				},
			},
		}}},
		{"ProductMessage · Catalog product item", nextInfo("product", false), &waE2E.Message{ProductMessage: &waE2E.ProductMessage{
			Product: &waE2E.ProductMessage_ProductSnapshot{
				Title:           proto.String("Mechanical Keyboard"),
				Description:     proto.String("Tactile switches, hot-swappable"),
				CurrencyCode:    proto.String("USD"),
				PriceAmount1000: proto.Int64(129000),
				URL:             proto.String("https://example.com/keyboard"),
			},
			Footer: proto.String("In stock"),
		}}},
		{"OrderMessage · Business checkout summary", nextInfo("order", false), &waE2E.Message{OrderMessage: &waE2E.OrderMessage{
			OrderTitle:        proto.String("#WSP-402"),
			ItemCount:         proto.Int32(3),
			TotalAmount1000:   proto.Int64(455000000),
			TotalCurrencyCode: proto.String("IDR"),
			Message:           proto.String("Packed and ready to ship"),
			Thumbnail:         sampleThumb(color.RGBA{R: 185, G: 115, B: 65, A: 255}),
		}}},
		{"NewsletterAdminInviteMessage · Channel admin invite", nextInfo("channel-admin", false), &waE2E.Message{NewsletterAdminInviteMessage: &waE2E.NewsletterAdminInviteMessage{
			NewsletterName: proto.String("Wisp Releases"),
			Caption:        proto.String("Invited to manage channel posts"),
		}}},
		{"NewsletterFollowerInviteMessageV2 · Channel invite", nextInfo("channel-follower", false), &waE2E.Message{NewsletterFollowerInviteMessageV2: &waE2E.NewsletterFollowerInviteMessage{
			NewsletterName: proto.String("Go Weekly"),
			Caption:        proto.String("Follow for curated Go articles"),
		}}},
		{"StickerPackMessage · Shared sticker pack", nextInfo("sticker-pack", false), &waE2E.Message{StickerPackMessage: &waE2E.StickerPackMessage{
			Name:      proto.String("Gopher Moods"),
			Publisher: proto.String("Wisp Studio"),
		}}},
		{"MusicMessage · Song share with link", nextInfo("music", false), &waE2E.Message{MusicMessage: &waE2E.MusicMessage{
			EmbeddedMusic: &waE2E.EmbeddedMusic{
				Title:  proto.String("Midnight City"),
				Author: proto.String("M83"),
			},
			SongUri: proto.String("https://example.com/music/midnight"),
		}}},
		{"AIRichResponseMessage · Meta AI response", nextInfo("ai-rich", false), &waE2E.Message{RichResponseMessage: &waE2E.AIRichResponseMessage{
			Submessages: []*waAICommonDeprecated.AIRichResponseSubMessage{
				{MessageText: proto.String("Here is a quick summary of the release notes:")},
				{MessageText: proto.String("• Interactive cards\n• Rich text enrichment")},
			},
		}}},
		{"QuestionResponseMessage · Q&A reply", nextInfo("question-reply", false), &waE2E.Message{QuestionResponseMessage: &waE2E.QuestionResponseMessage{
			Text: proto.String("Sounds great, count me in!"),
		}}},
		{"StatusQuotedMessage · Status reply", nextInfo("status-reply", false), &waE2E.Message{StatusQuotedMessage: &waE2E.StatusQuotedMessage{
			Text: proto.String("Where was this photo taken?"),
		}}},
		{"StatusQuestionAnswerMessage · Status Q&A answer", nextInfo("status-qa", false), &waE2E.Message{StatusQuestionAnswerMessage: &waE2E.StatusQuestionAnswerMessage{
			Text: proto.String("Answered: Next Friday at 5 PM"),
		}}},
		{"SendPaymentMessage · Outgoing payment with note", nextInfo("payment-sent", true), &waE2E.Message{SendPaymentMessage: &waE2E.SendPaymentMessage{
			NoteMessage: &waE2E.Message{Conversation: proto.String("Thanks for lunch!")},
		}}},
		{"RequestPaymentMessage · Payment request + amount", nextInfo("payment-req", false), &waE2E.Message{RequestPaymentMessage: &waE2E.RequestPaymentMessage{
			CurrencyCodeIso4217: proto.String("USD"),
			Amount1000:          proto.Uint64(25000),
			NoteMessage:         &waE2E.Message{Conversation: proto.String("Split dinner bill")},
		}}},
		{"InvoiceMessage · Payment invoice with note", nextInfo("payment-inv", false), &waE2E.Message{InvoiceMessage: &waE2E.InvoiceMessage{
			Note: proto.String("Invoice #2026-12 for consulting"),
		}}},
		{"RequestLocationMessage · Location request", nextInfo("req-location", false), &waE2E.Message{RequestLocationMessage: &waE2E.RequestLocationMessage{}}},
		{"RequestPhoneNumberMessage · Phone request", nextInfo("req-phone", false), &waE2E.Message{RequestPhoneNumberMessage: &waE2E.RequestPhoneNumberMessage{}}},
		{"Chat · Referenced chat item", nextInfo("chat-ref", false), &waE2E.Message{Chat: &waE2E.Chat{DisplayName: proto.String("Archived Backup")}}},
		{"BotForwardedMessage · Auto-unwrapped wrapper", nextInfo("bot-wrapped", false), &waE2E.Message{BotForwardedMessage: &waE2E.FutureProofMessage{
			Message: &waE2E.Message{Conversation: proto.String("Unwrapped FutureProofMessage (BotForwardedMessage)")},
		}}},
		{"CommentMessage · Unwrapped comment message", nextInfo("comment-wrapped", false), &waE2E.Message{CommentMessage: &waE2E.CommentMessage{
			Message:          &waE2E.Message{Conversation: proto.String("Comment on channel update")},
			TargetMessageKey: &waCommon.MessageKey{ID: proto.String("seed-channel-follower")},
		}}},
		{"ConditionalRevealMessage · Hidden reveal notice", nextInfo("conditional-reveal", false), &waE2E.Message{ConditionalRevealMessage: &waE2E.ConditionalRevealMessage{}}},
		{"PlaceholderMessage · True unsupported fallback", nextInfo("placeholder", false), &waE2E.Message{PlaceholderMessage: &waE2E.PlaceholderMessage{}}},
	}

	votes := []store.PollVote{
		{
			ChatJID:      chat.String(),
			PollID:       "seed-poll-single",
			VoterJID:     ownVoter,
			OptionHashes: whatsapp.PollOptionHashes([]string{"Ramen"}),
			TS:           now.UnixMilli(),
		},
		{
			ChatJID:      chat.String(),
			PollID:       "seed-poll-single",
			VoterJID:     otherVoter,
			OptionHashes: whatsapp.PollOptionHashes([]string{"Ramen"}),
			TS:           now.UnixMilli() + 1,
		},
		{
			ChatJID:      chat.String(),
			PollID:       "seed-poll-multi",
			VoterJID:     otherVoter,
			OptionHashes: whatsapp.PollOptionHashes([]string{"Tuesday", "Thursday"}),
			TS:           now.UnixMilli() + 2,
		},
	}
	return samples, votes
}
