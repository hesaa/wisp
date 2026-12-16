package whatsapp

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"wa-go/internal/store"
)

// ToStoreMessage converts a WhatsApp message into a store.Message; ok is false for non-chat signals.
func ToStoreMessage(accountID string, info types.MessageInfo, m *waE2E.Message) (store.Message, bool, error) {
	return toStoreMessage(accountID, info, m)
}

// PollOptionHashes returns lowercase hex SHA-256 hashes for poll option names.
func PollOptionHashes(optionNames []string) []string {
	return encodeOptionHashes(whatsmeow.HashPollOptions(optionNames))
}

// PollOptionTally is one poll option's label, vote count, and whether the local account voted for it.
type PollOptionTally struct {
	Name  string
	Hash  string
	Count int
	Voted bool
}

// PollTallies decodes a stored poll's MediaMeta and aggregates m.PollVotes per option.
func PollTallies(m store.Message, ownAccountID string) (name string, selectable int, tallies []PollOptionTally, ok bool) {
	if len(m.MediaMeta) == 0 {
		return
	}
	var msg waE2E.Message
	if err := proto.Unmarshal(m.MediaMeta, &msg); err != nil {
		return
	}
	var options []string
	name, selectable, options, ok = PollDetails(&msg)
	if !ok {
		return
	}
	tallies = make([]PollOptionTally, len(options))
	byHash := make(map[string]int, len(options))
	for i, opt := range options {
		sum := sha256.Sum256([]byte(opt))
		h := hex.EncodeToString(sum[:])
		tallies[i] = PollOptionTally{Name: opt, Hash: h}
		byHash[h] = i
	}
	own := ownJID(ownAccountID)
	for _, v := range m.PollVotes {
		isOwn := ownAccountID != "" && (v.VoterJID == own || v.VoterJID == ownAccountID)
		for _, h := range v.OptionHashes {
			if idx, exists := byHash[strings.ToLower(h)]; exists {
				tallies[idx].Count++
				if isOwn {
					tallies[idx].Voted = true
				}
			}
		}
	}
	return name, selectable, tallies, true
}

// ContactEntry is one parsed contact inside a ContactMessage or ContactsArrayMessage.
type ContactEntry struct {
	DisplayName string
	Phones      []string
	Vcard       string
}

// VCardPhones extracts distinct phone numbers from a vCard's TEL properties, preserving order.
func VCardPhones(vcard string) []string {
	if vcard == "" {
		return nil
	}
	// Unfold RFC 2425/6350 folded lines (CRLF/LF followed by a single space or tab).
	unfolded := strings.NewReplacer("\r\n ", "", "\r\n\t", "", "\n ", "", "\n\t", "").Replace(vcard)
	var out []string
	seen := map[string]bool{}
	for _, rawLine := range strings.Split(strings.ReplaceAll(unfolded, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		head, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		prop, _, _ := strings.Cut(strings.ToUpper(head), ";")
		if idx := strings.LastIndexByte(prop, '.'); idx >= 0 { // e.g. item1.TEL
			prop = prop[idx+1:]
		}
		if prop != "TEL" {
			continue
		}
		num := cleanVCardPhone(val)
		if num == "" || seen[num] {
			continue
		}
		seen[num] = true
		out = append(out, num)
	}
	return out
}

func cleanVCardPhone(val string) string {
	val = strings.TrimSpace(val)
	if strings.HasPrefix(strings.ToLower(val), "tel:") {
		val = strings.TrimSpace(val[4:])
	}
	var b strings.Builder
	digits := 0
	for i, r := range val {
		switch {
		case r == '+' && i == 0:
			b.WriteRune(r)
		case r >= '0' && r <= '9':
			b.WriteRune(r)
			digits++
		case r == ' ' || r == '-' || r == '(' || r == ')':
			b.WriteRune(r)
		}
	}
	if digits < 5 {
		return ""
	}
	return strings.TrimSpace(b.String())
}

// ContactEntries extracts contact entries from a marshaled or unwrapped contact message.
func ContactEntries(m *waE2E.Message) []ContactEntry {
	if m == nil {
		return nil
	}
	if c := m.GetContactMessage(); c != nil {
		return []ContactEntry{{
			DisplayName: strings.TrimSpace(c.GetDisplayName()),
			Phones:      VCardPhones(c.GetVcard()),
			Vcard:       c.GetVcard(),
		}}
	}
	if arr := m.GetContactsArrayMessage(); arr != nil {
		entries := make([]ContactEntry, 0, len(arr.GetContacts()))
		for _, c := range arr.GetContacts() {
			if c == nil {
				continue
			}
			entries = append(entries, ContactEntry{
				DisplayName: strings.TrimSpace(c.GetDisplayName()),
				Phones:      VCardPhones(c.GetVcard()),
				Vcard:       c.GetVcard(),
			})
		}
		return entries
	}
	return nil
}

// LocationCoords extracts structured fields from a LocationMessage or LiveLocationMessage wrapper.
func LocationCoords(m *waE2E.Message) (lat, lon float64, name, addr, url string, live bool, thumb []byte, ok bool) {
	if m == nil {
		return
	}
	if l := m.GetLocationMessage(); l != nil {
		lat, lon = l.GetDegreesLatitude(), l.GetDegreesLongitude()
		name = strings.TrimSpace(l.GetName())
		addr = strings.TrimSpace(l.GetAddress())
		url = strings.TrimSpace(l.GetURL())
		if url == "" && (lat != 0 || lon != 0) {
			url = mapsURL(lat, lon)
		}
		return lat, lon, name, addr, url, l.GetIsLive(), l.GetJPEGThumbnail(), true
	}
	if l := m.GetLiveLocationMessage(); l != nil {
		lat, lon = l.GetDegreesLatitude(), l.GetDegreesLongitude()
		name = strings.TrimSpace(l.GetCaption())
		if lat != 0 || lon != 0 {
			url = mapsURL(lat, lon)
		}
		return lat, lon, name, "", url, true, l.GetJPEGThumbnail(), true
	}
	return
}

// GroupInviteDetails extracts structured fields from a GroupInviteMessage wrapper.
func GroupInviteDetails(m *waE2E.Message) (groupJID, code, name, caption string, exp int64, thumb []byte, ok bool) {
	if m == nil || m.GetGroupInviteMessage() == nil {
		return
	}
	g := m.GetGroupInviteMessage()
	return g.GetGroupJID(), g.GetInviteCode(), strings.TrimSpace(g.GetGroupName()),
		strings.TrimSpace(g.GetCaption()), g.GetInviteExpiration(), g.GetJPEGThumbnail(), true
}

// PollDetails extracts the question, selection limit, and option names from a PollCreationMessage wrapper.
func PollDetails(m *waE2E.Message) (name string, selectable int, options []string, ok bool) {
	poll := pollOf(m)
	if poll == nil {
		return
	}
	options = make([]string, 0, len(poll.GetOptions()))
	for _, o := range poll.GetOptions() {
		if n := strings.TrimSpace(o.GetOptionName()); n != "" {
			options = append(options, n)
		}
	}
	return strings.TrimSpace(poll.GetName()), int(poll.GetSelectableOptionsCount()), options, true
}

// CallDetails extracts title, subtitle, and video/scheduled flags from a call log or scheduled call wrapper.
func CallDetails(m *waE2E.Message) (title, sub string, video, scheduled, ok bool) {
	if m == nil {
		return
	}
	if c := m.GetCallLogMesssage(); c != nil {
		video = c.GetIsVideo()
		title = "Voice call"
		if video {
			title = "Video call"
		}
		var detail []string
		if c.CallOutcome != nil {
			switch c.GetCallOutcome() {
			case waE2E.CallLogMessage_MISSED:
				detail = append(detail, "Missed")
			case waE2E.CallLogMessage_REJECTED:
				detail = append(detail, "Declined")
			case waE2E.CallLogMessage_FAILED:
				detail = append(detail, "Failed")
			case waE2E.CallLogMessage_ACCEPTED_ELSEWHERE:
				detail = append(detail, "Answered elsewhere")
			case waE2E.CallLogMessage_ONGOING:
				detail = append(detail, "Ongoing")
			case waE2E.CallLogMessage_SILENCED_BY_DND, waE2E.CallLogMessage_SILENCED_UNKNOWN_CALLER:
				detail = append(detail, "Silenced")
			case waE2E.CallLogMessage_CONNECTED:
				if c.GetDurationSecs() > 0 {
					detail = append(detail, "Answered")
				}
			}
		}
		if dur := formatDurationSecs(c.GetDurationSecs()); dur != "" {
			detail = append(detail, dur)
		}
		return title, strings.Join(detail, " · "), video, false, true
	}
	if sc := m.GetScheduledCallCreationMessage(); sc != nil {
		video = sc.GetCallType() == waE2E.ScheduledCallCreationMessage_VIDEO
		title = "Scheduled voice call"
		if video {
			title = "Scheduled video call"
		}
		if t := strings.TrimSpace(sc.GetTitle()); t != "" {
			title = t
		}
		var when string
		if ms := sc.GetScheduledTimestampMS(); ms > 0 {
			when = formatUnixTime(ms / 1000)
		}
		return title, when, video, true, true
	}
	if m.GetBcallMessage() != nil {
		return "Call", "", false, false, true
	}
	return
}

// EventDetails extracts structured fields from an EventMessage or EventInviteMessage wrapper.
func EventDetails(m *waE2E.Message) (title, when, loc, desc, joinURL string, canceled, ok bool) {
	if m == nil {
		return
	}
	if e := m.GetEventMessage(); e != nil {
		title = strings.TrimSpace(e.GetName())
		when = formatUnixTime(e.GetStartTime())
		if l := e.GetLocation(); l != nil {
			loc = cmp.Or(strings.TrimSpace(l.GetName()), strings.TrimSpace(l.GetAddress()))
		}
		return title, when, loc, strings.TrimSpace(e.GetDescription()), strings.TrimSpace(e.GetJoinLink()), e.GetIsCanceled(), true
	}
	if e := m.GetEventInviteMessage(); e != nil {
		return strings.TrimSpace(e.GetEventTitle()), formatUnixTime(e.GetStartTime()),
			strings.TrimSpace(e.GetLocationName()), strings.TrimSpace(e.GetCaption()),
			strings.TrimSpace(e.GetCallLink()), e.GetIsCanceled(), true
	}
	return
}

// ProductDetails extracts structured fields from a ProductMessage wrapper.
func ProductDetails(m *waE2E.Message) (title, price, desc, footer, rawURL string, ok bool) {
	if m == nil || m.GetProductMessage() == nil {
		return
	}
	p := m.GetProductMessage()
	snap := p.GetProduct()
	if snap.GetPriceAmount1000() != 0 {
		price = formatAmount(snap.GetPriceAmount1000(), snap.GetCurrencyCode())
	}
	return strings.TrimSpace(snap.GetTitle()), price, cmp.Or(strings.TrimSpace(snap.GetDescription()), strings.TrimSpace(p.GetBody())),
		strings.TrimSpace(p.GetFooter()), strings.TrimSpace(snap.GetURL()), true
}

// OrderDetails extracts structured fields from an OrderMessage wrapper.
func OrderDetails(m *waE2E.Message) (title, sub, note string, thumb []byte, ok bool) {
	if m == nil || m.GetOrderMessage() == nil {
		return
	}
	o := m.GetOrderMessage()
	title = strings.TrimSpace(o.GetOrderTitle())
	var parts []string
	if n := o.GetItemCount(); n > 0 {
		parts = append(parts, fmt.Sprintf("%d items", n))
	}
	if amt := formatAmount(o.GetTotalAmount1000(), o.GetTotalCurrencyCode()); amt != "" {
		parts = append(parts, amt)
	}
	return title, strings.Join(parts, " · "), strings.TrimSpace(o.GetMessage()), o.GetThumbnail(), true
}

func pollOf(m *waE2E.Message) *waE2E.PollCreationMessage {
	if m == nil {
		return nil
	}
	return cmp.Or(m.GetPollCreationMessage(), m.GetPollCreationMessageV2(), m.GetPollCreationMessageV3(),
		m.GetPollCreationMessageV5(), m.GetPollCreationMessageV6())
}

func mapsURL(lat, lon float64) string {
	return fmt.Sprintf("https://maps.google.com/?q=%.6f,%.6f", lat, lon)
}

// content classifies a message: its stored type and body and the media/structured sub-message to
// keep. skip is true for what is not chat content (protocol messages, bare sender-key distribution,
// reactions, poll votes, pins, placeholders and keep-in-chat markers).
func content(m *waE2E.Message) (typ, body string, media proto.Message, skip bool) {
	m = unwrap(m)
	if m == nil {
		return "", "", nil, true
	}
	if cm := m.GetCommentMessage(); cm != nil && cm.GetMessage() != nil {
		return content(cm.GetMessage())
	}
	switch {
	case m.GetContactMessage() != nil:
		c := m.GetContactMessage()
		return TypeContact, formatContactBody([]ContactEntry{{
			DisplayName: strings.TrimSpace(c.GetDisplayName()),
			Phones:      VCardPhones(c.GetVcard()),
		}}, ""), &waE2E.Message{ContactMessage: c}, false
	case m.GetContactsArrayMessage() != nil:
		arr := m.GetContactsArrayMessage()
		return TypeContact, formatContactBody(ContactEntries(m), arr.GetDisplayName()), &waE2E.Message{ContactsArrayMessage: arr}, false
	case m.GetGroupInviteMessage() != nil:
		g := m.GetGroupInviteMessage()
		return TypeGroupInvite, formatGroupInviteBody(g), &waE2E.Message{GroupInviteMessage: g}, false
	case m.GetLocationMessage() != nil:
		l := m.GetLocationMessage()
		return TypeLocation, formatLocationBody(l.GetName(), l.GetAddress(), l.GetComment(), l.GetURL(), l.GetDegreesLatitude(), l.GetDegreesLongitude(), l.GetIsLive()),
			&waE2E.Message{LocationMessage: l}, false
	case m.GetLiveLocationMessage() != nil:
		l := m.GetLiveLocationMessage()
		return TypeLocation, formatLocationBody(l.GetCaption(), "", "", "", l.GetDegreesLatitude(), l.GetDegreesLongitude(), true),
			&waE2E.Message{LiveLocationMessage: l}, false
	case m.GetCallLogMesssage() != nil:
		c := m.GetCallLogMesssage()
		return TypeCall, formatCallLog(c), &waE2E.Message{CallLogMesssage: c}, false
	case m.GetScheduledCallCreationMessage() != nil:
		sc := m.GetScheduledCallCreationMessage()
		return TypeCall, formatScheduledCall(sc), &waE2E.Message{ScheduledCallCreationMessage: sc}, false
	case m.GetBcallMessage() != nil:
		bc := m.GetBcallMessage()
		return TypeCall, "Call", &waE2E.Message{BcallMessage: bc}, false
	case m.GetEventMessage() != nil:
		e := m.GetEventMessage()
		return TypeEvent, formatEvent(e), &waE2E.Message{EventMessage: e}, false
	case m.GetEventInviteMessage() != nil:
		e := m.GetEventInviteMessage()
		return TypeEvent, formatEventInvite(e), &waE2E.Message{EventInviteMessage: e}, false
	case m.GetProductMessage() != nil:
		p := m.GetProductMessage()
		return TypeProduct, formatProduct(p), &waE2E.Message{ProductMessage: p}, false
	case m.GetOrderMessage() != nil:
		o := m.GetOrderMessage()
		return TypeOrder, formatOrder(o), &waE2E.Message{OrderMessage: o}, false
	}
	if poll := pollOf(m); poll != nil {
		return TypePoll, formatPollBody(poll), &waE2E.Message{PollCreationMessage: poll}, false
	}
	if t, b, ok := described(m); ok {
		return TypeText, cmp.Or(b, t), richMeta(m), false
	}
	switch {
	case m.GetPtvMessage() != nil: // round video note
		return TypeVideo, m.GetPtvMessage().GetCaption(), markVideoNote(m.GetPtvMessage()), false
	case m.GetInstantImageMessage() != nil:
		return TypeImage, m.GetInstantImageMessage().GetCaption(), m.GetInstantImageMessage(), false
	case m.GetEncReactionMessage() != nil, m.GetEncEventResponseMessage() != nil, m.GetEncCommentMessage() != nil,
		m.GetSecretEncryptedMessage() != nil, m.GetAlbumMessage() != nil, m.GetPollAddOptionMessage() != nil,
		m.GetScheduledCallEditMessage() != nil, m.GetMessageHistoryBundle() != nil, m.GetMessageHistoryNotice() != nil,
		m.GetStickerSyncRmrMessage() != nil, m.GetFastRatchetKeySenderKeyDistributionMessage() != nil,
		m.GetRootSecretDistributeMessage() != nil, m.GetGroupRootKeyShare() != nil,
		m.GetStatusLinkPreviewMetadata() != nil, m.GetCall() != nil:
		return "signal", "", nil, true // encrypted votes/reactions, album headers, key shares, placeholders: not chat content
	}
	switch {
	case m.GetConversation() != "":
		return TypeText, m.GetConversation(), nil, false
	case m.GetExtendedTextMessage() != nil:
		return TypeText, m.GetExtendedTextMessage().GetText(), nil, false
	case m.GetImageMessage() != nil:
		im := m.GetImageMessage()
		return TypeImage, im.GetCaption(), im, pairedChild(im.GetContextInfo())
	case m.GetVideoMessage() != nil:
		v := m.GetVideoMessage()
		return TypeVideo, v.GetCaption(), v, pairedChild(v.GetContextInfo())
	case m.GetAudioMessage() != nil:
		return TypeAudio, "", m.GetAudioMessage(), false
	case m.GetDocumentMessage() != nil:
		d := m.GetDocumentMessage()
		return TypeDocument, cmp.Or(d.GetCaption(), d.GetFileName()), d, false
	case m.GetStickerMessage() != nil:
		return TypeSticker, "", m.GetStickerMessage(), false
	case m.GetReactionMessage() != nil:
		return "reaction", m.GetReactionMessage().GetText(), nil, true
	case m.GetProtocolMessage() != nil:
		return "protocol", m.GetProtocolMessage().GetType().String(), nil, true
	case m.GetPollUpdateMessage() != nil:
		return "poll_update", "", nil, true
	case m.GetSenderKeyDistributionMessage() != nil:
		return "sender_key", "", nil, true
	case m.GetPinInChatMessage() != nil:
		return "pin", "", nil, true
	case m.GetKeepInChatMessage() != nil:
		return "keep_in_chat", "", nil, true
	}
	return TypeUnsupported, "", nil, false
}

// unwrap strips any FutureProofMessage or DeviceSentMessage wrappers whatsmeow leaves in place
// (quoted and edited content, mentions, spoilers, album children, bot forwards, ...).
func unwrap(m *waE2E.Message) *waE2E.Message {
	for i := 0; m != nil && i < 8; i++ { // bounded: a forged wrapper chain must not spin
		var inner *waE2E.Message
		m.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
			if fd.Kind() != protoreflect.MessageKind || fd.IsList() || fd.IsMap() {
				return true
			}
			if fp, ok := v.Message().Interface().(*waE2E.FutureProofMessage); ok {
				if msg := fp.GetMessage(); msg != nil {
					inner = msg
					return false
				}
			}
			return true
		})
		if inner == nil {
			if inner = m.GetDeviceSentMessage().GetMessage(); inner == nil {
				return m
			}
		}
		m = inner
	}
	return m
}

// contextInfo is the context info (quote, disappearing timer, mentions, forwarded...) of a
// message's content; nil when it has none.
func contextInfo(m *waE2E.Message) *waE2E.ContextInfo {
	if m == nil {
		return nil
	}
	var out *waE2E.ContextInfo
	m.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if fd.Kind() != protoreflect.MessageKind || fd.IsList() || fd.IsMap() {
			return true
		}
		sub := v.Message()
		cf := sub.Descriptor().Fields().ByName("contextInfo")
		if cf == nil || !sub.Has(cf) {
			return true
		}
		if ci, ok := sub.Get(cf).Message().Interface().(*waE2E.ContextInfo); ok {
			out = ci
			return false
		}
		return true
	})
	return out
}

func formatContactBody(entries []ContactEntry, arrayName string) string {
	if len(entries) == 0 {
		if arrayName = strings.TrimSpace(arrayName); arrayName != "" {
			return "Contacts: " + arrayName
		}
		return "Contact"
	}
	if len(entries) == 1 {
		e := entries[0]
		lines := []string{withLabel("Contact", e.DisplayName)}
		for _, p := range e.Phones {
			lines = append(lines, p)
		}
		return strings.Join(lines, "\n")
	}
	header := fmt.Sprintf("Contacts (%d)", len(entries))
	if arrayName = strings.TrimSpace(arrayName); arrayName != "" {
		header = "Contacts: " + arrayName
	}
	lines := []string{header}
	for _, e := range entries {
		item := e.DisplayName
		if len(e.Phones) > 0 {
			if item != "" {
				item += " · " + e.Phones[0]
			} else {
				item = e.Phones[0]
			}
		}
		if item != "" {
			lines = append(lines, "• "+item)
		}
	}
	return strings.Join(lines, "\n")
}

func formatGroupInviteBody(g *waE2E.GroupInviteMessage) string {
	head := withLabel("Group invite", strings.TrimSpace(g.GetGroupName()))
	if cap := strings.TrimSpace(g.GetCaption()); cap != "" {
		return head + "\n" + cap
	}
	return head
}

func formatLocationBody(name, addr, comment, rawURL string, lat, lon float64, live bool) string {
	label := "Location"
	if live {
		label = "Live location"
	}
	detail := cmp.Or(strings.TrimSpace(name), strings.TrimSpace(addr))
	lines := []string{withLabel(label, detail)}
	if a := strings.TrimSpace(addr); a != "" && a != detail {
		lines = append(lines, a)
	}
	if c := strings.TrimSpace(comment); c != "" && c != detail {
		lines = append(lines, c)
	}
	u := strings.TrimSpace(rawURL)
	if u == "" && (lat != 0 || lon != 0) {
		u = mapsURL(lat, lon)
	}
	if u != "" {
		lines = append(lines, u)
	}
	return strings.Join(lines, "\n")
}

func formatPollBody(p *waE2E.PollCreationMessage) string {
	lines := []string{withLabel("Poll", strings.TrimSpace(p.GetName()))}
	for _, o := range p.GetOptions() {
		if n := strings.TrimSpace(o.GetOptionName()); n != "" {
			lines = append(lines, "• "+n)
		}
	}
	return strings.Join(lines, "\n")
}

func withLabel(label, detail string) string {
	if detail == "" {
		return label
	}
	return label + ": " + detail
}

// described labels message kinds shown as enriched plain text.
func described(m *waE2E.Message) (label, body string, ok bool) {
	with := func(label, detail string) (string, string, bool) {
		if detail == "" {
			return label, "", true
		}
		return label, label + ": " + detail, true
	}
	switch {
	case m.GetRequestLocationMessage() != nil:
		return with("Location request", "")
	case m.GetRequestLocationUpdateMessage() != nil:
		return with("Live location update", "")
	case m.GetPollResultSnapshotMessage() != nil:
		return "Poll results", formatPollResults(m.GetPollResultSnapshotMessage()), true
	case m.GetPollResultSnapshotMessageV3() != nil:
		return "Poll results", formatPollResults(m.GetPollResultSnapshotMessageV3()), true
	case m.GetNewsletterAdminInviteMessage() != nil:
		n := m.GetNewsletterAdminInviteMessage()
		return "Channel admin invite", joinLines(mdBold(withLabel("Channel admin invite", n.GetNewsletterName())), mdQuote(mdItalic(n.GetCaption()))), true
	case m.GetNewsletterFollowerInviteMessageV2() != nil:
		n := m.GetNewsletterFollowerInviteMessageV2()
		return "Channel invite", joinLines(mdBold(withLabel("Channel invite", n.GetNewsletterName())), mdQuote(mdItalic(n.GetCaption()))), true
	case m.GetStickerPackMessage() != nil:
		sp := m.GetStickerPackMessage()
		head := mdBold(withLabel("Sticker pack", sp.GetName()))
		if pub := strings.TrimSpace(sp.GetPublisher()); pub != "" {
			head += " · " + mdItalic(pub)
		}
		return "Sticker pack", head, true
	case m.GetMusicMessage() != nil:
		mm := m.GetMusicMessage()
		em := mm.GetEmbeddedMusic()
		title := strings.TrimSpace(em.GetTitle())
		author := strings.TrimSpace(em.GetAuthor())
		head := mdBold(withLabel("Music", title))
		if author != "" && title != "" {
			head += " — " + mdItalic(author)
		} else if author != "" {
			head = mdBold("Music") + " — " + mdItalic(author)
		}
		return "Music", joinLines(head, mm.GetSongUri()), true
	case m.GetRichResponseMessage() != nil:
		return "Message", formatRichResponse(m.GetRichResponseMessage()), true
	case m.GetQuestionResponseMessage() != nil:
		return "Reply", cmp.Or(strings.TrimSpace(m.GetQuestionResponseMessage().GetText()), mdItalic("Question reply")), true
	case m.GetStatusQuotedMessage() != nil:
		return "Status reply", joinLines(mdBold("Status reply"), mdQuote(m.GetStatusQuotedMessage().GetText())), true
	case m.GetStatusQuestionAnswerMessage() != nil:
		return "Status Q&A", joinLines(mdBold("Status Q&A"), mdQuote(m.GetStatusQuestionAnswerMessage().GetText())), true
	case m.GetStatusStickerInteractionMessage() != nil:
		return with("Status reaction", "")
	case m.GetStatusNotificationMessage() != nil:
		return with("Status notification", "")
	case m.GetConditionalRevealMessage() != nil:
		return "Hidden message", mdItalic("Hidden message"), true
	case m.GetChat() != nil:
		return with("Chat", m.GetChat().GetDisplayName())
	case m.GetRequestPhoneNumberMessage() != nil:
		return with("Phone number request", "")
	case m.GetSendPaymentMessage() != nil:
		return "Payment sent", formatPaymentNote(mdBold("Payment sent"), m.GetSendPaymentMessage().GetNoteMessage()), true
	case m.GetRequestPaymentMessage() != nil:
		return "Payment request", formatRequestPayment(m.GetRequestPaymentMessage()), true
	case m.GetInvoiceMessage() != nil:
		return "Invoice", joinLines(mdBold("Invoice"), mdQuote(m.GetInvoiceMessage().GetNote())), true
	case m.GetPaymentInviteMessage() != nil:
		return with("Payment invite", "")
	case m.GetPaymentReminderMessage() != nil:
		return with("Payment reminder", "")
	case m.GetSplitPaymentMessage() != nil:
		return with("Split payment", "")
	case m.GetCancelPaymentRequestMessage() != nil:
		return with("Payment request canceled", "")
	case m.GetDeclinePaymentRequestMessage() != nil:
		return with("Payment request declined", "")
	case m.GetSplitPaymentUpdateMessage() != nil:
		return with("Split payment update", "")
	// business & interactive messages: preserve header, body, footer, buttons, URLs & list rows
	case m.GetButtonsMessage() != nil:
		return "Message", formatButtonsMessage(m.GetButtonsMessage()), true
	case m.GetTemplateMessage() != nil:
		return "Message", formatTemplateMessage(m.GetTemplateMessage()), true
	case m.GetListMessage() != nil:
		return "Message", formatListMessage(m.GetListMessage()), true
	case m.GetInteractiveMessage() != nil:
		return "Message", formatInteractiveMessage(m.GetInteractiveMessage()), true
	case m.GetHighlyStructuredMessage() != nil:
		if h := m.GetHighlyStructuredMessage().GetHydratedHsm(); h != nil {
			return "Message", formatTemplateMessage(h), true
		}
		return "Message", joinLines(m.GetHighlyStructuredMessage().GetElementName(), strings.Join(m.GetHighlyStructuredMessage().GetParams(), " ")), true
	case m.GetButtonsResponseMessage() != nil:
		return "Reply", m.GetButtonsResponseMessage().GetSelectedDisplayText(), true
	case m.GetTemplateButtonReplyMessage() != nil:
		return "Reply", m.GetTemplateButtonReplyMessage().GetSelectedDisplayText(), true
	case m.GetListResponseMessage() != nil:
		return "Reply", m.GetListResponseMessage().GetTitle(), true
	case m.GetInteractiveResponseMessage() != nil:
		return "Reply", m.GetInteractiveResponseMessage().GetBody().GetText(), true
	}
	return "", "", false
}

func joinLines(parts ...string) string {
	var out []string
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, "\n")
}

func formatUnixTime(sec int64) string {
	if sec <= 0 {
		return ""
	}
	return time.Unix(sec, 0).Local().Format("Mon, 2 Jan 2006 15:04")
}

func formatDurationSecs(sec int64) string {
	if sec <= 0 {
		return ""
	}
	d := time.Duration(sec) * time.Second
	h := d / time.Hour
	d -= h * time.Hour
	m := d / time.Minute
	d -= m * time.Minute
	s := d / time.Second
	if h > 0 {
		return fmt.Sprintf("%dh %dm %ds", h, m, s)
	}
	if m > 0 {
		return fmt.Sprintf("%dm %ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}

func formatCallLog(c *waE2E.CallLogMessage) string {
	kind := "Voice call"
	if c.GetIsVideo() {
		kind = "Video call"
	}
	var detail []string
	if c.CallOutcome != nil {
		switch c.GetCallOutcome() {
		case waE2E.CallLogMessage_MISSED:
			detail = append(detail, "Missed")
		case waE2E.CallLogMessage_REJECTED:
			detail = append(detail, "Declined")
		case waE2E.CallLogMessage_FAILED:
			detail = append(detail, "Failed")
		case waE2E.CallLogMessage_ACCEPTED_ELSEWHERE:
			detail = append(detail, "Answered elsewhere")
		case waE2E.CallLogMessage_ONGOING:
			detail = append(detail, "Ongoing")
		case waE2E.CallLogMessage_SILENCED_BY_DND, waE2E.CallLogMessage_SILENCED_UNKNOWN_CALLER:
			detail = append(detail, "Silenced")
		case waE2E.CallLogMessage_CONNECTED:
			if c.GetDurationSecs() > 0 {
				detail = append(detail, "Answered")
			}
		}
	}
	if dur := formatDurationSecs(c.GetDurationSecs()); dur != "" {
		detail = append(detail, dur)
	}
	if len(detail) == 0 {
		return kind
	}
	return kind + " · " + strings.Join(detail, " · ")
}

func formatScheduledCall(c *waE2E.ScheduledCallCreationMessage) string {
	kind := "Scheduled voice call"
	if c.GetCallType() == waE2E.ScheduledCallCreationMessage_VIDEO {
		kind = "Scheduled video call"
	}
	var when string
	if ms := c.GetScheduledTimestampMS(); ms > 0 {
		when = formatUnixTime(ms / 1000)
	}
	return joinLines(withLabel(kind, strings.TrimSpace(c.GetTitle())), when)
}

func mdWrap(s, mark string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, mark, "")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return mark + s + mark
}

func mdBold(s string) string   { return mdWrap(s, "*") }
func mdItalic(s string) string { return mdWrap(s, "_") }
func mdCode(s string) string   { return mdWrap(s, "`") }

func mdQuote(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return "> " + strings.ReplaceAll(s, "\n", "\n> ")
}

func formatPollResults(p *waE2E.PollResultSnapshotMessage) string {
	lines := []string{mdBold(withLabel("Poll results", strings.TrimSpace(p.GetName())))}
	for _, v := range p.GetPollVotes() {
		if n := strings.TrimSpace(v.GetOptionName()); n != "" {
			lines = append(lines, fmt.Sprintf("- %s — *%d*", n, v.GetOptionVoteCount()))
		}
	}
	return strings.Join(lines, "\n")
}

func formatEvent(e *waE2E.EventMessage) string {
	head := withLabel("Event", strings.TrimSpace(e.GetName()))
	if e.GetIsCanceled() {
		head = "[Canceled] " + head
	}
	var loc string
	if l := e.GetLocation(); l != nil {
		loc = cmp.Or(strings.TrimSpace(l.GetName()), strings.TrimSpace(l.GetAddress()))
	}
	return joinLines(head, formatUnixTime(e.GetStartTime()), loc, e.GetDescription(), e.GetJoinLink())
}

func formatEventInvite(e *waE2E.EventInviteMessage) string {
	head := withLabel("Event invite", strings.TrimSpace(e.GetEventTitle()))
	if e.GetIsCanceled() {
		head = "[Canceled] " + head
	}
	return joinLines(head, formatUnixTime(e.GetStartTime()), e.GetLocationName(), e.GetCaption(), e.GetCallLink())
}

func formatAmount(amount1000 int64, currency string) string {
	if amount1000 == 0 && currency == "" {
		return ""
	}
	val := fmt.Sprintf("%.2f", float64(amount1000)/1000.0)
	val = strings.TrimSuffix(strings.TrimRight(val, "0"), ".")
	if currency != "" {
		return currency + " " + val
	}
	return val
}

func formatProduct(p *waE2E.ProductMessage) string {
	snap := p.GetProduct()
	head := withLabel("Product", strings.TrimSpace(snap.GetTitle()))
	var price string
	if snap.GetPriceAmount1000() != 0 {
		price = formatAmount(snap.GetPriceAmount1000(), snap.GetCurrencyCode())
	}
	return joinLines(head, price, snap.GetDescription(), p.GetBody(), p.GetFooter(), snap.GetURL())
}

func formatOrder(o *waE2E.OrderMessage) string {
	head := withLabel("Order", strings.TrimSpace(o.GetOrderTitle()))
	var meta []string
	if n := o.GetItemCount(); n > 0 {
		meta = append(meta, fmt.Sprintf("%d items", n))
	}
	if amt := formatAmount(o.GetTotalAmount1000(), o.GetTotalCurrencyCode()); amt != "" {
		meta = append(meta, amt)
	}
	return joinLines(head, strings.Join(meta, " · "), o.GetMessage())
}

func formatPaymentNote(label string, note *waE2E.Message) string {
	if note == nil {
		return label
	}
	_, body, _, _ := content(note)
	return joinLines(label, mdQuote(body))
}

func formatRequestPayment(r *waE2E.RequestPaymentMessage) string {
	amt := formatAmount(int64(r.GetAmount1000()), r.GetCurrencyCodeIso4217())
	head := mdBold(withLabel("Payment request", amt))
	return formatPaymentNote(head, r.GetNoteMessage())
}

func formatRichResponse(r *waE2E.AIRichResponseMessage) string {
	var parts []string
	for _, sm := range r.GetSubmessages() {
		if t := strings.TrimSpace(sm.GetMessageText()); t != "" {
			parts = append(parts, t)
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, "\n")
	}
	return "AI message"
}

func formatButtonsMessage(b *waE2E.ButtonsMessage) string {
	var btns []string
	for _, btn := range b.GetButtons() {
		if t := mdCode(btn.GetButtonText().GetDisplayText()); t != "" {
			btns = append(btns, t)
		}
	}
	return joinLines(mdBold(b.GetText()), b.GetContentText(), mdItalic(b.GetFooterText()), strings.Join(btns, "  "))
}

func formatTemplateMessage(t *waE2E.TemplateMessage) string {
	if im := t.GetInteractiveMessageTemplate(); im != nil {
		return formatInteractiveMessage(im)
	}
	ht := cmp.Or(t.GetHydratedTemplate(), t.GetHydratedFourRowTemplate())
	if ht == nil {
		return "Message"
	}
	var lines []string
	if title := mdBold(ht.GetHydratedTitleText()); title != "" {
		lines = append(lines, title)
	}
	if body := strings.TrimSpace(ht.GetHydratedContentText()); body != "" {
		lines = append(lines, body)
	}
	if footer := mdQuote(mdItalic(ht.GetHydratedFooterText())); footer != "" {
		lines = append(lines, footer)
	}
	for _, btn := range ht.GetHydratedButtons() {
		switch {
		case btn.GetUrlButton() != nil:
			ub := btn.GetUrlButton()
			lbl := cmp.Or(mdBold(ub.GetDisplayText()), "Link")
			lines = append(lines, "- "+lbl+": "+strings.TrimSpace(ub.GetURL()))
		case btn.GetCallButton() != nil:
			cb := btn.GetCallButton()
			lbl := cmp.Or(mdBold(cb.GetDisplayText()), "Call")
			lines = append(lines, "- "+lbl+": "+strings.TrimSpace(cb.GetPhoneNumber()))
		case btn.GetQuickReplyButton() != nil:
			if chip := mdCode(btn.GetQuickReplyButton().GetDisplayText()); chip != "" {
				lines = append(lines, "- "+chip)
			}
		}
	}
	return cmp.Or(strings.Join(lines, "\n"), "Message")
}

func formatListMessage(l *waE2E.ListMessage) string {
	lines := []string{mdBold(l.GetTitle()), l.GetDescription()}
	for _, sec := range l.GetSections() {
		if st := mdBold(sec.GetTitle()); st != "" {
			lines = append(lines, st)
		}
		for _, row := range sec.GetRows() {
			r := mdBold(row.GetTitle())
			if d := mdItalic(row.GetDescription()); d != "" && r != "" {
				r += " — " + d
			} else if d != "" {
				r = d
			}
			if r != "" {
				lines = append(lines, "- "+r)
			}
		}
	}
	lines = append(lines, mdQuote(mdItalic(l.GetFooterText())))
	return cmp.Or(joinLines(lines...), "Message")
}

func formatInteractiveMessage(im *waE2E.InteractiveMessage) string {
	lines := []string{
		mdBold(im.GetHeader().GetTitle()),
		mdItalic(im.GetHeader().GetSubtitle()),
		im.GetBody().GetText(),
		mdQuote(mdItalic(im.GetFooter().GetText())),
	}
	if nf := im.GetNativeFlowMessage(); nf != nil {
		for _, btn := range nf.GetButtons() {
			lines = append(lines, formatNativeFlowButton(btn))
		}
	}
	return cmp.Or(joinLines(lines...), "Message")
}

func formatNativeFlowButton(btn *waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton) string {
	if btn == nil {
		return ""
	}
	var params struct {
		DisplayText string `json:"display_text"`
		URL         string `json:"url"`
		CopyCode    string `json:"copy_code"`
		PhoneNumber string `json:"phone_number"`
	}
	if raw := btn.GetButtonParamsJSON(); raw != "" {
		_ = json.Unmarshal([]byte(raw), &params)
	}
	label := cmp.Or(strings.TrimSpace(params.DisplayText), strings.TrimSpace(btn.GetName()))
	var extra string
	switch {
	case strings.TrimSpace(params.URL) != "":
		extra = strings.TrimSpace(params.URL)
	case strings.TrimSpace(params.CopyCode) != "":
		extra = mdCode(params.CopyCode)
	case strings.TrimSpace(params.PhoneNumber) != "":
		extra = strings.TrimSpace(params.PhoneNumber)
	}
	if extra != "" && label != "" {
		return "- " + mdBold(label) + ": " + extra
	}
	if extra != "" {
		return extra
	}
	if chip := mdCode(label); chip != "" {
		return "- " + chip
	}
	return ""
}

// ActionKind classifies an interactive footer button attached to a WhatsApp message.
type ActionKind int

const (
	ActionReply ActionKind = iota
	ActionURL
	ActionPhone
	ActionCopy
	ActionListMenu
	ActionInfo
)

// MessageAction is a clickable footer button extracted from a WhatsApp rich/business message.
type MessageAction struct {
	Kind    ActionKind
	Label   string
	Payload string
}

// ListSection is one section of options in a WhatsApp ListMessage.
type ListSection struct {
	Title string
	Rows  [][2]string // [title, description]
}

// RichTextDetails holds structured UI content and interactive buttons parsed from a TypeText MediaMeta proto.
type RichTextDetails struct {
	Body          string
	QuotedSender  string
	QuotedSnippet string
	CardTitle     string
	CardSub       string
	CardIcon      string // "tag", "chat", "calendar", ""
	Actions       []MessageAction
	ListTitle     string
	ListSections  []ListSection
}

// EventStartUnix returns the start timestamp (Unix seconds) of an Event, EventInvite, or ScheduledCall.
func EventStartUnix(m *waE2E.Message) int64 {
	if m == nil {
		return 0
	}
	if e := m.GetEventMessage(); e != nil {
		return e.GetStartTime()
	}
	if e := m.GetEventInviteMessage(); e != nil {
		return e.GetStartTime()
	}
	if sc := m.GetScheduledCallCreationMessage(); sc != nil {
		return sc.GetScheduledTimestampMS() / 1000
	}
	return 0
}

func richMeta(m *waE2E.Message) proto.Message {
	if m == nil {
		return nil
	}
	if m.GetButtonsMessage() != nil || m.GetTemplateMessage() != nil || m.GetHighlyStructuredMessage() != nil ||
		m.GetListMessage() != nil || m.GetInteractiveMessage() != nil || m.GetSendPaymentMessage() != nil ||
		m.GetRequestPaymentMessage() != nil || m.GetInvoiceMessage() != nil || m.GetRequestLocationMessage() != nil ||
		m.GetRequestPhoneNumberMessage() != nil || m.GetNewsletterAdminInviteMessage() != nil ||
		m.GetNewsletterFollowerInviteMessageV2() != nil || m.GetStickerPackMessage() != nil ||
		m.GetMusicMessage() != nil || m.GetConditionalRevealMessage() != nil ||
		m.GetStatusQuotedMessage() != nil || m.GetStatusQuestionAnswerMessage() != nil ||
		m.GetQuestionResponseMessage() != nil {
		return m
	}
	return nil
}

// ExtractRichText returns WhatsApp-style clean body, optional header card, and clickable buttons for
// structured messages stored as TypeText with MediaMeta.
func ExtractRichText(m *waE2E.Message) (RichTextDetails, bool) {
	if m == nil {
		return RichTextDetails{}, false
	}
	switch {
	case m.GetButtonsMessage() != nil:
		b := m.GetButtonsMessage()
		d := RichTextDetails{
			Body: cmp.Or(joinLines(mdBold(b.GetText()), b.GetContentText(), mdItalic(b.GetFooterText())), "Message"),
		}
		for _, btn := range b.GetButtons() {
			if t := strings.TrimSpace(btn.GetButtonText().GetDisplayText()); t != "" {
				d.Actions = append(d.Actions, MessageAction{Kind: ActionReply, Label: t, Payload: t})
			}
		}
		return d, true
	case m.GetTemplateMessage() != nil:
		return extractTemplateRich(m.GetTemplateMessage()), true
	case m.GetHighlyStructuredMessage() != nil:
		if h := m.GetHighlyStructuredMessage().GetHydratedHsm(); h != nil {
			return extractTemplateRich(h), true
		}
	case m.GetListMessage() != nil:
		l := m.GetListMessage()
		d := RichTextDetails{
			Body:      cmp.Or(joinLines(mdBold(l.GetTitle()), l.GetDescription(), mdItalic(l.GetFooterText())), "Options"),
			ListTitle: cmp.Or(strings.TrimSpace(l.GetTitle()), "Options"),
		}
		for _, sec := range l.GetSections() {
			ls := ListSection{Title: strings.TrimSpace(sec.GetTitle())}
			for _, row := range sec.GetRows() {
				if t := strings.TrimSpace(row.GetTitle()); t != "" {
					ls.Rows = append(ls.Rows, [2]string{t, strings.TrimSpace(row.GetDescription())})
				}
			}
			if len(ls.Rows) > 0 {
				d.ListSections = append(d.ListSections, ls)
			}
		}
		btnLabel := cmp.Or(strings.TrimSpace(l.GetButtonText()), "View options")
		d.Actions = []MessageAction{{Kind: ActionListMenu, Label: btnLabel}}
		return d, true
	case m.GetInteractiveMessage() != nil:
		return extractInteractiveRich(m.GetInteractiveMessage()), true
	case m.GetSendPaymentMessage() != nil:
		return RichTextDetails{
			CardTitle: "Payment sent",
			CardSub:   "Completed",
			CardIcon:  "tag",
			Body:      paymentNoteText(m.GetSendPaymentMessage().GetNoteMessage()),
			Actions:   []MessageAction{{Kind: ActionInfo, Label: "View details", Payload: "Payment sent"}},
		}, true
	case m.GetRequestPaymentMessage() != nil:
		rp := m.GetRequestPaymentMessage()
		amt := cmp.Or(formatAmount(int64(rp.GetAmount1000()), rp.GetCurrencyCodeIso4217()), "Payment request")
		return RichTextDetails{
			CardTitle: amt,
			CardSub:   "Payment request",
			CardIcon:  "tag",
			Body:      paymentNoteText(rp.GetNoteMessage()),
			Actions: []MessageAction{
				{Kind: ActionInfo, Label: "Pay", Payload: "Payment request: " + amt},
				{Kind: ActionInfo, Label: "Decline", Payload: "Decline payment request: " + amt},
			},
		}, true
	case m.GetInvoiceMessage() != nil:
		inv := m.GetInvoiceMessage()
		return RichTextDetails{
			CardTitle: "Invoice",
			CardSub:   "Payment invoice",
			CardIcon:  "tag",
			Body:      strings.TrimSpace(inv.GetNote()),
			Actions:   []MessageAction{{Kind: ActionInfo, Label: "View invoice", Payload: cmp.Or(strings.TrimSpace(inv.GetNote()), "Invoice")}},
		}, true
	case m.GetRequestLocationMessage() != nil:
		return RichTextDetails{
			Body:    "Location requested",
			Actions: []MessageAction{{Kind: ActionInfo, Label: "Send location", Payload: "Location request"}},
		}, true
	case m.GetRequestPhoneNumberMessage() != nil:
		return RichTextDetails{
			Body:    "Phone number requested",
			Actions: []MessageAction{{Kind: ActionInfo, Label: "Share phone number", Payload: "Phone number request"}},
		}, true
	case m.GetNewsletterAdminInviteMessage() != nil:
		n := m.GetNewsletterAdminInviteMessage()
		return RichTextDetails{
			CardTitle: cmp.Or(strings.TrimSpace(n.GetNewsletterName()), "WhatsApp Channel"),
			CardSub:   "Channel admin invite",
			CardIcon:  "chat",
			Body:      strings.TrimSpace(n.GetCaption()),
			Actions:   []MessageAction{{Kind: ActionInfo, Label: "View invite", Payload: "Channel admin invite: " + n.GetNewsletterName()}},
		}, true
	case m.GetNewsletterFollowerInviteMessageV2() != nil:
		n := m.GetNewsletterFollowerInviteMessageV2()
		return RichTextDetails{
			CardTitle: cmp.Or(strings.TrimSpace(n.GetNewsletterName()), "WhatsApp Channel"),
			CardSub:   "WhatsApp Channel",
			CardIcon:  "chat",
			Body:      strings.TrimSpace(n.GetCaption()),
			Actions:   []MessageAction{{Kind: ActionInfo, Label: "View channel", Payload: "Channel invite: " + n.GetNewsletterName()}},
		}, true
	case m.GetStickerPackMessage() != nil:
		sp := m.GetStickerPackMessage()
		return RichTextDetails{
			CardTitle: cmp.Or(strings.TrimSpace(sp.GetName()), "Sticker pack"),
			CardSub:   cmp.Or(strings.TrimSpace(sp.GetPublisher()), "WhatsApp Sticker Pack"),
			CardIcon:  "tag",
			Body:      "Shared sticker pack",
			Actions:   []MessageAction{{Kind: ActionInfo, Label: "View sticker pack", Payload: withLabel("Sticker pack", sp.GetName())}},
		}, true
	case m.GetMusicMessage() != nil:
		mm := m.GetMusicMessage()
		em := mm.GetEmbeddedMusic()
		title := cmp.Or(strings.TrimSpace(em.GetTitle()), "Music")
		author := strings.TrimSpace(em.GetAuthor())
		d := RichTextDetails{
			CardTitle: title,
			CardSub:   cmp.Or(author, "Audio track"),
			CardIcon:  "audio",
			Body:      strings.TrimSpace(mm.GetSongUri()),
		}
		if u := strings.TrimSpace(mm.GetSongUri()); u != "" {
			d.Actions = []MessageAction{{Kind: ActionURL, Label: "Open music link", Payload: u}}
		}
		return d, true
	case m.GetConditionalRevealMessage() != nil:
		return RichTextDetails{
			Body:    mdItalic("Hidden message"),
			Actions: []MessageAction{{Kind: ActionInfo, Label: "Tap to reveal", Payload: "Conditional reveal message (unsupported in desktop sync)"}},
		}, true
	case m.GetStatusQuotedMessage() != nil:
		return RichTextDetails{
			QuotedSender:  "Status",
			QuotedSnippet: "Replied to status",
			Body:          cmp.Or(strings.TrimSpace(m.GetStatusQuotedMessage().GetText()), "Status reply"),
		}, true
	case m.GetStatusQuestionAnswerMessage() != nil:
		txt := strings.TrimSpace(strings.TrimPrefix(m.GetStatusQuestionAnswerMessage().GetText(), "Answered:"))
		return RichTextDetails{
			QuotedSender:  "Status Q&A",
			QuotedSnippet: "Question prompt",
			Body:          cmp.Or(strings.TrimSpace(txt), "Status answer"),
		}, true
	case m.GetQuestionResponseMessage() != nil:
		return RichTextDetails{
			QuotedSender:  "Q&A Prompt",
			QuotedSnippet: "Question",
			Body:          cmp.Or(strings.TrimSpace(m.GetQuestionResponseMessage().GetText()), "Question reply"),
		}, true
	}
	return RichTextDetails{}, false
}

func paymentNoteText(note *waE2E.Message) string {
	if note == nil {
		return ""
	}
	_, body, _, _ := content(note)
	return strings.TrimSpace(body)
}

func extractTemplateRich(t *waE2E.TemplateMessage) RichTextDetails {
	if im := t.GetInteractiveMessageTemplate(); im != nil {
		return extractInteractiveRich(im)
	}
	ht := cmp.Or(t.GetHydratedTemplate(), t.GetHydratedFourRowTemplate())
	if ht == nil {
		return RichTextDetails{Body: "Message"}
	}
	d := RichTextDetails{
		Body: cmp.Or(joinLines(
			mdBold(ht.GetHydratedTitleText()),
			strings.TrimSpace(ht.GetHydratedContentText()),
			mdItalic(ht.GetHydratedFooterText()),
		), "Message"),
	}
	for _, btn := range ht.GetHydratedButtons() {
		switch {
		case btn.GetUrlButton() != nil:
			ub := btn.GetUrlButton()
			d.Actions = append(d.Actions, MessageAction{
				Kind:    ActionURL,
				Label:   cmp.Or(strings.TrimSpace(ub.GetDisplayText()), "Open link"),
				Payload: strings.TrimSpace(ub.GetURL()),
			})
		case btn.GetCallButton() != nil:
			cb := btn.GetCallButton()
			d.Actions = append(d.Actions, MessageAction{
				Kind:    ActionPhone,
				Label:   cmp.Or(strings.TrimSpace(cb.GetDisplayText()), "Call"),
				Payload: strings.TrimSpace(cb.GetPhoneNumber()),
			})
		case btn.GetQuickReplyButton() != nil:
			if lbl := strings.TrimSpace(btn.GetQuickReplyButton().GetDisplayText()); lbl != "" {
				d.Actions = append(d.Actions, MessageAction{Kind: ActionReply, Label: lbl, Payload: lbl})
			}
		}
	}
	return d
}

func extractInteractiveRich(im *waE2E.InteractiveMessage) RichTextDetails {
	d := RichTextDetails{
		Body: cmp.Or(joinLines(
			mdBold(im.GetHeader().GetTitle()),
			mdItalic(im.GetHeader().GetSubtitle()),
			im.GetBody().GetText(),
			mdItalic(im.GetFooter().GetText()),
		), "Message"),
	}
	if nf := im.GetNativeFlowMessage(); nf != nil {
		for _, btn := range nf.GetButtons() {
			if act, ok := extractNativeFlowAction(btn); ok {
				d.Actions = append(d.Actions, act)
			}
		}
	}
	return d
}

func extractNativeFlowAction(btn *waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton) (MessageAction, bool) {
	if btn == nil {
		return MessageAction{}, false
	}
	var params struct {
		DisplayText string `json:"display_text"`
		URL         string `json:"url"`
		CopyCode    string `json:"copy_code"`
		PhoneNumber string `json:"phone_number"`
	}
	if raw := btn.GetButtonParamsJSON(); raw != "" {
		_ = json.Unmarshal([]byte(raw), &params)
	}
	label := cmp.Or(strings.TrimSpace(params.DisplayText), strings.TrimSpace(btn.GetName()))
	switch {
	case strings.TrimSpace(params.CopyCode) != "":
		code := strings.TrimSpace(params.CopyCode)
		if label == "" {
			label = "Copy code"
		}
		return MessageAction{Kind: ActionCopy, Label: label + " (" + code + ")", Payload: code}, true
	case strings.TrimSpace(params.URL) != "":
		return MessageAction{Kind: ActionURL, Label: cmp.Or(label, "Open link"), Payload: strings.TrimSpace(params.URL)}, true
	case strings.TrimSpace(params.PhoneNumber) != "":
		return MessageAction{Kind: ActionPhone, Label: cmp.Or(label, "Call"), Payload: strings.TrimSpace(params.PhoneNumber)}, true
	case label != "":
		return MessageAction{Kind: ActionReply, Label: label, Payload: label}, true
	}
	return MessageAction{}, false
}
