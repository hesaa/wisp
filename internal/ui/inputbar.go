package ui

import (
	"bytes"
	"cmp"
	"errors"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"

	"github.com/lxn/walk"
	"github.com/lxn/win"

	"wa-go/internal/linkify"
	"wa-go/internal/store"
	"wa-go/internal/theme"
	"wa-go/internal/ui/icons"
)

// Sizes in 1/96 inch.
const (
	barButton     = 40 // the bar's round buttons
	barPadY       = 8  // above and below the box and buttons
	fieldPadY     = 10 // between the box's background and its text
	inputMaxLines = 5  // the box grows to this many lines, then scrolls
	replyBannerH  = 42 // the "Replying to" banner over the box, with its gap
	replyCloseW   = 28 // the banner's × at its right
	linkBannerH   = 58 // the link preview banner over the box, with its gap
	linkThumbSize = 44 // square thumbnail inside the link preview banner
	mentionRowH   = 32 // a row of the mention list over the box
	mentionRows   = 5  // rows the list shows at most; it scrolls with the highlight
)

// typingIdle is how long after the last edit typing counts as paused.
const typingIdle = 5 * time.Second

// linkDebounce is how long after the first URL changes before requesting a link preview.
const linkDebounce = 400 * time.Millisecond

// ComposerLinkPreview holds metadata shown in the composer's link preview banner and sent
// alongside the outgoing message.
type ComposerLinkPreview struct {
	URL       string
	Canonical string
	Title     string
	Desc      string
	Thumb     []byte
}

// InputBar is the composer under the chat: Emoji, GIF and Attach buttons, a multi-line message box
// that grows to five lines and then scrolls, and the Send button, disabled while the box is blank.
// Enter sends and Shift+Enter breaks the line. Every button is a tab stop activated by Enter or
// Space; the Emoji and GIF popups close on Esc (focus returns to their button), a pick, or a click
// elsewhere in the window. A pending reply shows in a banner over the box (SetReply); in a group,
// typing @ lists the members to mention over it: Up and Down move, Enter or Tab pick, Esc closes.
// UI-thread only.
type InputBar struct {
	*walk.Composite
	composer
	pal                         theme.Palette
	emoji, gif, attach, sendBtn *walk.CustomWidget
	field                       *walk.Composite // the box's background
	edit                        *walk.TextEdit
	marginPx                    int  // the box's right margin, for its scroll thumb (boxscroll.go)
	dragging                    bool // the box's thumb is being dragged, from dragY with dragFirst the top line
	dragY, dragFirst            int
	wheelRem                    int                // wheel delta (x3) not yet a whole line: touchpads send less than a notch
	banner, linkBanner, list    *walk.CustomWidget // inside field over the box: pending reply, link preview, mention list
	linkThumbBmp                *walk.Bitmap
	linkThumbW, linkThumbH      int
	linkThumbRaw                []byte
	linkThumbGen                int
	linkThumbBusy               bool
	height                      int  // the bar's height, 1/96 inch
	listH                       int  // the mention list's height, 1/96 inch; 0: hidden
	canSend                     bool // the box holds more than whitespace
	gifs                        *giphy
	gifKey                      func() string
	popup                       *walk.Dialog                                       // the open popup, nil for none
	after                       func(d time.Duration, f func()) (stop func() bool) // one-shot timer; f runs on the UI thread
	onSendGIF                   func(mp4URL string)
	onAttach                    func(files []Attachment, done func())
	onDraft                     func(text string)
	suppressDraft               bool
	notice                      *walk.CustomWidget
	noticeText                  string
}

// NewInputBar creates the bar in parent. gifKey returns the user's GIPHY API key ("" when none is
// set); GIF search calls it, on the UI thread, each time it searches.
func NewInputBar(parent walk.Container, p theme.Palette, gifKey func() string) (*InputBar, error) {
	comp, err := walk.NewComposite(parent)
	if err != nil {
		return nil, err
	}
	b := &InputBar{Composite: comp, pal: p, gifs: newGiphy(), gifKey: gifKey}
	b.after = func(d time.Duration, f func()) func() bool {
		return time.AfterFunc(d, func() { b.Synchronize(f) }).Stop
	}
	b.typing.after = b.after
	b.link.after = b.after
	b.link.onChange = b.syncLinkBanner
	if err := b.build(); err != nil {
		comp.Dispose()
		return nil, err
	}
	return b, nil
}

func (b *InputBar) build() error {
	l := walk.NewHBoxLayout()
	if err := errors.Join(setBox(b.Composite, l, walk.Margins{HNear: 8, VNear: barPadY, HFar: 12, VFar: barPadY}),
		l.SetSpacing(4), l.SetAlignment(walk.AlignHNearVFar)); err != nil { // buttons stay at the bottom as the box grows
		return err
	}
	var err error
	if b.emoji, err = b.newButton("Emoji", icons.IconEmoji, b.pickEmoji); err != nil {
		return err
	}
	if b.gif, err = b.newButton("GIF", icons.IconGIF, b.pickGIF); err != nil {
		return err
	}
	if b.attach, err = b.newButton("Attach", icons.IconAttach, b.pickFile); err != nil {
		return err
	}
	if b.field, err = walk.NewComposite(b.Composite); err != nil {
		return err
	}
	if err := setBox(b.field, walk.NewVBoxLayout(), walk.Margins{HNear: 12, VNear: fieldPadY, HFar: 12, VFar: fieldPadY}); err != nil {
		return err
	}
	if b.list, err = newCanvas(b.field, b.paintMentions); err != nil {
		return err
	}
	if b.banner, err = newCanvas(b.field, b.paintBanner); err != nil {
		return err
	}
	if b.linkBanner, err = newCanvas(b.field, b.paintLinkBanner); err != nil {
		return err
	}
	b.list.SetVisible(false)
	b.banner.SetVisible(false)
	b.linkBanner.SetVisible(false)
	if err := errors.Join(
		b.banner.SetMinMaxSize(walk.Size{Height: replyBannerH}, walk.Size{Height: replyBannerH}),
		b.linkBanner.SetMinMaxSize(walk.Size{Height: linkBannerH}, walk.Size{Height: linkBannerH}),
	); err != nil {
		return err
	}
	b.linkBanner.Disposing().Attach(b.disposeLinkThumb)
	b.list.MouseDown().Attach(func(_, y int, btn walk.MouseButton) {
		if i := b.mentionTop() + y/b.list.IntFrom96DPI(mentionRowH); btn == walk.LeftButton && i < len(b.picker.items) {
			b.picker.sel = i
			b.completeMention()
		}
	})
	b.banner.MouseDown().Attach(func(x, _ int, btn walk.MouseButton) {
		if btn == walk.LeftButton && x >= b.banner.ClientBoundsPixels().Width-b.banner.IntFrom96DPI(replyCloseW) {
			b.ClearReply()
		}
		focusOn(b.edit)
	})
	b.linkBanner.MouseDown().Attach(func(x, _ int, btn walk.MouseButton) {
		if btn == walk.LeftButton && linkBannerCloseHit(x, b.linkBanner.ClientBoundsPixels().Width, b.linkBanner.DPI()) {
			b.DismissLinkPreview()
		}
		focusOn(b.edit)
	})
	// ES_AUTOVSCROLL: past the fifth line the box scrolls instead of refusing text
	if b.edit, err = walk.NewTextEditWithStyle(b.field, win.ES_AUTOVSCROLL); err != nil {
		return err
	}
	if b.sendBtn, err = b.newButton("Send", icons.IconSend, b.sendNow); err != nil {
		return err
	}
	b.box = b.edit
	b.edit.SetFont(font(bodyPt, 0))
	if b.notice, err = newCanvas(b.Composite, b.paintNotice); err != nil {
		return err
	}
	b.notice.SetVisible(false)
	if err := errors.Join(noBorder(b.edit), fillRest(b.Composite, b.field), fillRest(b.Composite, b.notice), fillRest(b.field, b.edit), enterSendsIn(b.edit, b.sendNow, b.boxKey, b.overPaint, b.pasteMedia),
		themedEditMenu(b.edit, func() theme.Palette { return b.pal }), b.edit.Accessibility().SetName("Type a message")); err != nil {
		return err
	}
	enterHooks[b.edit.Handle()].mouse = b.boxMouse
	b.sendBtn.SetEnabled(false)
	b.edit.TextChanged().Attach(b.edited)
	b.edit.SizeChanged().Attach(b.fit) // rewrapped, or a new DPI
	b.fit()
	return b.SetPalette(b.pal)
}

// OnSend sets the handler of a sent message: the box's text, trimmed, never blank.
func (b *InputBar) OnSend(fn func(text string)) { b.onSend = fn }

// OnTyping sets the handler of typing state changes: true on the first edit after a pause, false
// typingIdle after the last edit, on send, and when the box is emptied or Reset.
func (b *InputBar) OnTyping(fn func(composing bool)) { b.typing.fire = fn }

// OnSendGIF sets the handler of a GIF picked in the search popup: an https GIPHY MP4 URL.
func (b *InputBar) OnSendGIF(fn func(mp4URL string)) { b.onSendGIF = fn }

// OnAttach sets the handler of files to send, in order: picked with the Attach button or pasted
// into the box, and confirmed in the preview. It calls done once they are sent or given up on.
func (b *InputBar) OnAttach(fn func(files []Attachment, done func())) { b.onAttach = fn }

// OnDraft sets the handler for draft text changes when the user edits text in the box.
func (b *InputBar) OnDraft(fn func(text string)) { b.onDraft = fn }

// SetLinkPreviewsEnabled turns composer link preview requests and banner display on or off.
func (b *InputBar) SetLinkPreviewsEnabled(enabled bool) {
	var text string
	if b.box != nil && b.noticeText == "" {
		text = b.box.Text()
	}
	b.link.setEnabled(enabled, text)
}

// OnNeedLinkPreview sets the handler called after debounce when a new first URL appears in the box.
func (b *InputBar) OnNeedLinkPreview(fn func(url string)) { b.link.onNeed = fn }

// SetLinkPreview supplies fetched metadata for url; stale or dismissed URLs are ignored.
func (b *InputBar) SetLinkPreview(url string, p *ComposerLinkPreview) { b.link.setPreview(url, p) }

// ActiveLinkPreview returns the currently active (non-dismissed) link preview, or nil for none.
func (b *InputBar) ActiveLinkPreview() *ComposerLinkPreview { return b.link.activePreview() }

// DismissLinkPreview hides the active link preview banner and suppresses re-fetching the same URL
// until the first URL changes or the composer resets.
func (b *InputBar) DismissLinkPreview() { b.link.dismiss() }

// Reset empties the box for another chat and drops its pending reply, link preview, and mention list.
// Call it before switching: it may fire OnTyping(false) for the chat being left.
func (b *InputBar) Reset() {
	b.suppressDraft = true
	defer func() { b.suppressDraft = false }()
	b.composer.reset()
	b.banner.SetVisible(false)
	b.showMentions()
	b.syncLinkBanner()
	b.fit()
}

// SetReadOnlyNotice shows a full-width read-only notice banner in place of the normal composer controls
// (e.g. when the user is no longer a participating member of the group). Passing "" restores the normal composer.
func (b *InputBar) SetReadOnlyNotice(notice string) {
	if b == nil || b.Composite == nil {
		return
	}
	b.noticeText = notice
	isReadOnly := notice != ""
	if b.notice != nil {
		b.notice.SetVisible(isReadOnly)
		if isReadOnly {
			logErr("notice repaint", b.notice.Invalidate())
		}
	}
	b.emoji.SetVisible(!isReadOnly)
	b.gif.SetVisible(!isReadOnly)
	b.attach.SetVisible(!isReadOnly)
	b.field.SetVisible(!isReadOnly)
	b.sendBtn.SetVisible(!isReadOnly)
	if isReadOnly {
		b.banner.SetVisible(false)
		b.linkBanner.SetVisible(false)
		b.link.reset()
		b.list.SetVisible(false)
		if b.edit != nil {
			b.suppressDraft = true
			logErr("read only clear text", b.edit.SetText(""))
			b.suppressDraft = false
			logErr("read only set readonly", b.edit.SetReadOnly(true))
			b.edit.SetEnabled(false)
		}
	} else {
		if b.edit != nil {
			logErr("restore readonly", b.edit.SetReadOnly(false))
			b.edit.SetEnabled(true)
		}
	}
	b.fit()
}

// ReadOnlyNotice returns the currently active read-only notice, if any.
func (b *InputBar) ReadOnlyNotice() string {
	return b.noticeText
}

func (b *InputBar) paintNotice(c *walk.Canvas, ub walk.Rectangle) error {
	p := b.pal
	bg, err := brushFor(p.Header)
	if err != nil {
		return err
	}
	r := b.notice.ClientBoundsPixels()
	if err := c.FillRectanglePixels(bg, ub); err != nil {
		return err
	}
	if b.noticeText == "" {
		return nil
	}
	return drawText(c, b.notice.DPI(), b.noticeText, 10, 0, theme.Color(p.TextSecondary), r, centerText)
}

// DismissMentions closes the mention list, if open.
func (b *InputBar) DismissMentions() {
	b.picker.close()
	b.showMentions()
}

// SetReply makes the next message a reply to m, shown in a banner over the box ("Replying to
// author") until it is sent or cancelled (the banner's ×, or Esc in a blank box).
func (b *InputBar) SetReply(m store.Message, author string) {
	b.composer.setReply(m, author)
	b.banner.SetVisible(true)
	logErr("reply banner repaint", b.banner.Invalidate())
	b.fit()
}

// SetEdit puts the text of the user's own message m in the box to be changed, under an "Edit
// message" banner: the next send is its new text (TakeEdit); the banner's ×, or Esc, cancels.
func (b *InputBar) SetEdit(m store.Message) {
	b.composer.setReply(m, "")
	b.editing = true
	b.SetDraft(crlf(m.Body)) // the box breaks lines only at CR LF; a body sent from a phone has bare LF
	b.banner.SetVisible(true)
	logErr("edit banner repaint", b.banner.Invalidate())
	b.fit()
}

// TakeEdit is the message being edited, no longer pending; ok is false when none is.
func (b *InputBar) TakeEdit() (m store.Message, ok bool) {
	if !b.editing || b.reply == nil {
		return m, false
	}
	m = *b.reply
	b.composer.clearReply()
	b.banner.SetVisible(false)
	b.fit()
	return m, true
}

// ClearReply drops the pending reply, if any, or cancels the edit, emptying the box.
func (b *InputBar) ClearReply() {
	if b.reply == nil {
		return
	}
	if b.editing {
		b.SetDraft("")
	}
	b.composer.clearReply()
	b.banner.SetVisible(false)
	b.fit()
}

// ReplyTarget is the message the next one replies to; ok is false for none.
func (b *InputBar) ReplyTarget() (store.Message, bool) { return b.composer.replyTarget() }

// SetGroupParticipants gives the members typing @ offers to mention: the open group's, none for
// any other chat. They are kept in memory; typing never looks anything up.
func (b *InputBar) SetGroupParticipants(members []GroupMember) {
	members = slices.Clone(members)
	slices.SortStableFunc(members, func(x, y GroupMember) int {
		return cmp.Compare(strings.ToLower(x.Name), strings.ToLower(y.Name))
	})
	if slices.Equal(members, b.picker.members) {
		return // an open list keeps its highlight
	}
	b.picker.members = members
	b.refreshMentions()
}

// WireMentions turns the @Name mentions of a sent text into WhatsApp's @<number> form and returns
// it with the JIDs mentioned.
func (b *InputBar) WireMentions(text string) (string, []string) {
	defer func() { b.picker.picked = nil }() // the draft they were picked for is sent
	return wireMentions(text, b.picker.members, b.picker.picked)
}

// caretSplit is the box's text before and after the caret.
func (b *InputBar) caretSplit() (before, after string) {
	u := utf16.Encode([]rune(b.edit.Text()))
	start, _ := b.edit.TextSelection()
	start = max(0, min(start, len(u)))
	return string(utf16.Decode(u[:start])), string(utf16.Decode(u[start:]))
}

// refreshMentions opens, updates or closes the mention list for the text before the caret.
func (b *InputBar) refreshMentions() {
	before, _ := b.caretSplit()
	b.picker.refresh(before)
	b.showMentions()
}

// showMentions sizes the list for its rows (none: hidden) and repaints it.
func (b *InputBar) showMentions() {
	h := min(len(b.picker.items), mentionRows) * mentionRowH
	if h != b.listH { // not on every keystroke
		b.listH = h
		b.list.SetVisible(h > 0)
		logErr("mention list", b.list.SetMinMaxSize(walk.Size{Height: h}, walk.Size{Height: h}))
		b.fit()
	}
	logErr("mention list repaint", b.list.Invalidate())
}

// completeMention puts the highlighted mention in the box and the caret after it.
func (b *InputBar) completeMention() {
	text, caret := b.picker.complete(b.caretSplit())
	logErr("mention", b.edit.SetText(text))
	b.edit.SetTextSelection(caret, caret)
	b.showMentions()
	focusOn(b.edit)
}

// boxKey is a key pressed in the box: the open mention list takes Up, Down, Enter, Tab and Esc, and
// Esc in a blank box cancels a pending reply. With act false it only reports whether it would be
// taken. Shift+Enter always breaks the line.
func (b *InputBar) boxKey(k walk.Key, act bool) bool {
	if len(b.picker.items) == 0 {
		if k != walk.KeyEscape {
			return false
		}
		if b.ActiveLinkPreview() != nil {
			if act {
				b.DismissLinkPreview()
			}
			return true
		}
		if b.reply == nil {
			return false
		}
		if _, typed := outgoingText(b.edit.Text()); typed && !b.editing {
			return false
		}
		if act {
			b.ClearReply()
		}
		return true
	}
	switch {
	case k == walk.KeyUp || k == walk.KeyDown:
		if act {
			b.picker.move(int(k) - int(walk.KeyUp) - 1) // Up -1, Down +1
			logErr("mention list repaint", b.list.Invalidate())
		}
	case k == walk.KeyTab || k == walk.KeyReturn && !walk.ShiftDown():
		if act {
			b.completeMention()
		}
	case k == walk.KeyEscape:
		if act {
			b.picker.close()
			b.showMentions()
		}
	default:
		return false
	}
	return true
}

// mentionTop is the first row the list shows: it scrolls just enough to keep the highlight in.
func (b *InputBar) mentionTop() int { return max(0, b.picker.sel-mentionRows+1) }

func (b *InputBar) paintMentions(c *walk.Canvas, _ walk.Rectangle) error {
	p, r, dpi := b.pal, b.list.ClientBoundsPixels(), b.list.DPI()
	s := scaler(dpi)
	bg, err := brushFor(p.Sidebar)
	if err != nil {
		return err
	}
	hl, err := brushFor(p.Selection)
	if err != nil {
		return err
	}
	errs := []error{c.FillRectanglePixels(bg, r)}
	top := b.mentionTop()
	for i := top; i < len(b.picker.items) && i < top+mentionRows; i++ {
		m, row := b.picker.items[i], walk.Rectangle{Y: (i - top) * s(mentionRowH), Width: r.Width, Height: s(mentionRowH)}
		if i == b.picker.sel {
			errs = append(errs, c.FillRectanglePixels(hl, row))
		}
		av := walk.Rectangle{X: s(4), Y: row.Y + (row.Height-s(24))/2, Width: s(24), Height: s(24)}
		title, sub := "@"+m.Name, "Notify all participants"
		if m.JID == "" {
			errs = append(errs, icons.Fill(c, av, theme.Color(p.Accent)), drawText(c, dpi, "@", 10, walk.FontBold, walk.RGB(255, 255, 255), av, centerText))
		} else {
			errs = append(errs, drawAvatar(c, dpi, av, m.Name, m.JID, 8))
			var parts []string
			if m.Push != "" && m.Push != m.Name {
				parts = append(parts, "~"+m.Push)
			}
			if m.Phone != "" && m.Phone != m.Name {
				parts = append(parts, "+"+m.Phone)
			}
			title, sub = m.Name, strings.Join(parts, " · ")
		}
		x := av.X + av.Width + s(8)
		half := (r.Width - x - s(4)) / 2
		errs = append(errs,
			drawText(c, dpi, title, bodyPt, 0, theme.Color(p.Text), walk.Rectangle{X: x, Y: row.Y, Width: half, Height: row.Height}, leftText),
			drawText(c, dpi, sub, namePt, 0, theme.Color(p.TextSecondary), walk.Rectangle{X: x + half, Y: row.Y, Width: half, Height: row.Height}, leftText))
	}
	return errors.Join(errs...)
}

func (b *InputBar) paintBanner(c *walk.Canvas, _ walk.Rectangle) error {
	p, r, dpi := b.pal, b.banner.ClientBoundsPixels(), b.banner.DPI()
	bg, err := brushFor(p.Sidebar)
	if err != nil {
		return err
	}
	if err := c.FillRectanglePixels(bg, r); err != nil || b.reply == nil {
		return err
	}
	heading := "Replying to " + b.replyAuthor
	if b.editing {
		heading = "Edit message"
	}
	return paintReplyQuote(c, p, dpi, r.Width, *b.reply, heading)
}

// paintReplyQuote draws the accent bar, the heading ("Replying to author") over m and the cross that
// drops the reply at the right, w pixels wide from the top left; the reply banner and the
// attachment preview share it.
func paintReplyQuote(c *walk.Canvas, p theme.Palette, dpi, w int, m store.Message, heading string) error {
	s := scaler(dpi)
	bar, err := brushFor(p.Accent)
	if err != nil {
		return err
	}
	body, _, _ := formatText(m.Body, nil) // without *bold*'s stars and the like
	snippet := cmp.Or(strings.Join(strings.Fields(body), " "), quotedKinds[m.Type], "Message")
	line := walk.Rectangle{X: s(quotePadL), Width: w - s(quotePadL) - s(replyCloseW), Height: s(18)}
	second := line
	second.Y = s(18)
	return errors.Join(
		c.FillRectanglePixels(bar, walk.Rectangle{Width: s(3), Height: s(replyBannerH - 6)}),
		drawText(c, dpi, heading, namePt, walk.FontBold, theme.Color(p.Accent), line, leftText),
		drawText(c, dpi, snippet, namePt, 0, theme.Color(p.TextSecondary), second, leftText),
		drawText(c, dpi, "×", 13, 0, theme.Color(p.TextSecondary), walk.Rectangle{X: w - s(replyCloseW), Width: s(replyCloseW), Height: s(replyBannerH - 6)}, centerText))
}

func (b *InputBar) paintLinkBanner(c *walk.Canvas, _ walk.Rectangle) error {
	p, r, dpi := b.pal, b.linkBanner.ClientBoundsPixels(), b.linkBanner.DPI()
	s := scaler(dpi)
	bg, err := brushFor(p.Sidebar)
	if err != nil {
		return err
	}
	ap := b.link.active
	if err := c.FillRectanglePixels(bg, r); err != nil || ap == nil {
		return err
	}
	card := walk.Rectangle{Width: r.Width, Height: s(linkBannerH - 6)}
	errs := []error{icons.FillRounded(c, card, s(6), theme.Color(p.Header))}

	textX := s(10)
	if len(ap.Thumb) > 0 {
		ts := s(linkThumbSize)
		tr := walk.Rectangle{X: s(6), Y: (card.Height - ts) / 2, Width: ts, Height: ts}
		if bmp := b.linkThumbFor(ap.Thumb, tr.Width, tr.Height); bmp != nil {
			errs = append(errs, c.DrawImageStretchedPixels(bmp, tr))
		} else {
			placeholder := uint32(0x16000000)
			if isDark(p) {
				placeholder = 0x26ffffff
			}
			errs = append(errs, icons.FillRoundedARGB(c, tr, s(4), placeholder))
		}
		textX = tr.X + tr.Width + s(10)
	}

	closeRect := walk.Rectangle{X: r.Width - s(replyCloseW), Width: s(replyCloseW), Height: card.Height}
	closeIcon := square(closeRect.X+closeRect.Width/2, closeRect.Y+closeRect.Height/2, s(14))
	errs = append(errs, icons.Draw(c, icons.IconClose, closeIcon, theme.Color(p.TextSecondary)))

	textW := max(0, closeRect.X-textX-s(4))
	type linkLine struct {
		text  string
		pt    int
		style walk.FontStyle
		color walk.Color
	}
	var lines []linkLine
	if title := singleLineSpace(ap.Title); title != "" {
		lines = append(lines, linkLine{title, namePt, walk.FontBold, theme.Color(p.Text)})
	}
	if desc := singleLineSpace(ap.Desc); desc != "" {
		lines = append(lines, linkLine{desc, metaPt, 0, theme.Color(p.TextSecondary)})
	}
	if domain := linkify.DisplayDomain(cmp.Or(ap.Canonical, ap.URL)); domain != "" {
		lines = append(lines, linkLine{domain, metaPt, 0, theme.Color(p.TextSecondary)})
	}
	if len(lines) > 0 && textW > 0 {
		lineH := s(16)
		y := max(s(2), (card.Height-len(lines)*lineH)/2)
		for _, ln := range lines {
			errs = append(errs, drawText(c, dpi, ln.text, ln.pt, ln.style, ln.color,
				walk.Rectangle{X: textX, Y: y, Width: textW, Height: lineH}, leftText))
			y += lineH
		}
	}
	return errors.Join(errs...)
}

func (b *InputBar) syncLinkBanner() {
	ap := b.link.active
	if ap == nil || !bytes.Equal(ap.Thumb, b.linkThumbRaw) {
		b.disposeLinkThumb()
	}
	if b.linkBanner == nil {
		return
	}
	vis := ap != nil && b.noticeText == ""
	b.linkBanner.SetVisible(vis)
	if vis {
		logErr("link banner repaint", b.linkBanner.Invalidate())
	}
	b.fit()
}

func (b *InputBar) disposeLinkThumb() {
	b.linkThumbGen++
	b.linkThumbBusy = false
	b.linkThumbRaw = nil
	b.linkThumbW, b.linkThumbH = 0, 0
	if b.linkThumbBmp != nil {
		b.linkThumbBmp.Dispose()
		b.linkThumbBmp = nil
	}
}

func (b *InputBar) linkThumbFor(raw []byte, w, h int) *walk.Bitmap {
	if len(raw) == 0 || w <= 0 || h <= 0 || b.linkBanner == nil {
		return nil
	}
	if b.linkThumbW == w && b.linkThumbH == h && bytes.Equal(raw, b.linkThumbRaw) {
		return b.linkThumbBmp
	}
	if b.linkThumbBusy {
		return nil
	}
	b.linkThumbBusy = true
	gen := b.linkThumbGen
	rawCopy := slices.Clone(raw)
	go func() {
		img, err := coverImage(bytes.NewReader(rawCopy), w, h)
		b.Synchronize(func() {
			if gen != b.linkThumbGen || b.linkBanner == nil || b.linkBanner.IsDisposed() {
				return
			}
			b.linkThumbBusy = false
			var bmp *walk.Bitmap
			if err == nil {
				bmp, err = walk.NewBitmapFromImageForDPI(img, b.linkBanner.DPI())
			}
			logErr("composer link thumb", err)
			if b.linkThumbBmp != nil {
				b.linkThumbBmp.Dispose()
			}
			b.linkThumbBmp = bmp
			b.linkThumbRaw = rawCopy
			b.linkThumbW, b.linkThumbH = w, h
			if bmp != nil {
				logErr("link banner repaint", b.linkBanner.Invalidate())
			}
		})
	}()
	return nil
}

func linkBannerCloseHit(x, width, dpi int) bool {
	return x >= width-walk.IntFrom96DPI(replyCloseW, dpi)
}

func composerBannerOverHeight(replyVisible, linkVisible bool, mentionCount int) int {
	over := min(mentionCount, mentionRows) * mentionRowH
	if replyVisible {
		over += replyBannerH
	}
	if linkVisible {
		over += linkBannerH
	}
	return over
}

// Restore puts back text that failed to send, unless the box holds a new draft; no typing signal
// fires.
func (b *InputBar) Restore(text string) { b.composer.restore(text) }

// Text returns the text currently in the message box.
func (b *InputBar) Text() string {
	if b == nil || b.edit == nil || b.noticeText != "" {
		return ""
	}
	return b.edit.Text()
}

// SetDraft fills the box with draft text without firing typing events, and places
// the cursor at the end of the text.
func (b *InputBar) SetDraft(text string) {
	if b == nil || b.edit == nil || b.noticeText != "" {
		return
	}
	b.suppressDraft = true
	defer func() { b.suppressDraft = false }()
	b.composer.setDraft(text)
	u := len(utf16.Encode([]rune(text)))
	b.edit.SetTextSelection(u, u)
	b.fit()
}

// Focus puts the keyboard focus in the message box.
func (b *InputBar) Focus() {
	if b == nil || b.edit == nil || b.noticeText != "" {
		return
	}
	focusOn(b.edit)
}

// SetEnabled enables or disables the whole bar.
func (b *InputBar) SetEnabled(enabled bool) {
	b.Composite.SetEnabled(enabled)
	logErr("send repaint", b.sendBtn.Invalidate())
}

// SetPalette recolours the bar.
func (b *InputBar) SetPalette(p theme.Palette) error {
	b.pal = p
	b.edit.SetTextColor(theme.Color(p.Text))
	errs := []error{
		setBg(b.Composite, p.Header), setBg(b.field, p.Sidebar), setBg(b.edit, p.Sidebar),
		b.banner.Invalidate(), b.linkBanner.Invalidate(), b.list.Invalidate(), b.emoji.Invalidate(), b.gif.Invalidate(), b.attach.Invalidate(), b.sendBtn.Invalidate(),
	}
	if b.notice != nil {
		errs = append(errs, b.notice.Invalidate())
	}
	return errors.Join(errs...)
}

// newButton adds a round button painted with icon; a click, Enter or Space runs act.
func (b *InputBar) newButton(name string, icon icons.Icon, act func()) (*walk.CustomWidget, error) {
	var cw *walk.CustomWidget
	cw, err := newCanvas(b.Composite, func(c *walk.Canvas, _ walk.Rectangle) error { return b.paintButton(c, cw, icon) })
	if err != nil {
		return nil, err
	}
	if err := errors.Join(cw.SetMinMaxSize(walk.Size{Width: barButton, Height: barButton}, walk.Size{Width: barButton, Height: barButton}),
		cw.SetToolTipText(name), focusable(cw, walk.AccRolePushbutton, name, func(k walk.Key) bool {
			if k == walk.KeyReturn || k == walk.KeySpace {
				act()
				return true
			}
			return false
		})); err != nil {
		return nil, err
	}
	cw.MouseDown().Attach(func(_, _ int, btn walk.MouseButton) {
		if btn == walk.LeftButton { // the whole widget is the button: nothing to resolve first
			focusOn(cw)
			act()
		}
	})
	return cw, nil
}

func (b *InputBar) paintButton(c *walk.Canvas, cw *walk.CustomWidget, icon icons.Icon) error {
	p, r := b.pal, cw.ClientBoundsPixels()
	s := scaler(cw.DPI())
	bg, err := brushFor(p.Header)
	if err != nil {
		return err
	}
	if err := c.FillRectanglePixels(bg, r); err != nil {
		return err
	}
	cx, cy := r.Width/2, r.Height/2
	if focusCues(cw) {
		if err := focusRing(c, cx, cy, s(barButton), s(2), theme.Color(p.Text), theme.Color(p.Header)); err != nil {
			return err
		}
	}
	if icon != icons.IconSend {
		return icons.Draw(c, icon, square(cx, cy, s(24)), theme.Color(p.TextSecondary))
	}
	fill, fg := theme.Color(p.Sidebar), theme.Color(p.TextSecondary) // disabled: nothing to send
	if cw.Enabled() {
		fill, fg = theme.Color(p.Accent), walk.RGB(255, 255, 255)
	}
	return errors.Join(icons.Fill(c, square(cx, cy, s(34)), fill), icons.Draw(c, icon, square(cx-s(1), cy+s(1), s(20)), fg))
}

func (b *InputBar) edited() {
	if b.noticeText != "" {
		return
	}
	b.composer.edited()
	b.refreshMentions()
	if _, ok := outgoingText(b.edit.Text()); ok != b.canSend {
		b.canSend = ok
		b.sendBtn.SetEnabled(ok)
		logErr("send repaint", b.sendBtn.Invalidate())
	}
	b.fit()
	if !b.suppressDraft && !b.editing && b.onDraft != nil { // an edit's text is no draft
		b.onDraft(b.Text())
	}
}

// sendNow sends the box's text (Enter or the Send button) and leaves the focus in the box.
func (b *InputBar) sendNow() {
	if b.noticeText != "" {
		return
	}
	b.send()
	focusOn(b.edit)
}

// overPaint paints over what the box just drew: colour emoji, and its scroll thumb.
func (b *InputBar) overPaint() {
	b.overEmoji()
	b.paintBar()
}

// fit sizes the bar for the box's display lines, one to inputMaxLines. While every line fits, the
// box shows them from the first: the edit control scrolled when its text outgrew its old height.
func (b *InputBar) fit() {
	if b.noticeText != "" {
		h := barButton + 2*barPadY
		if h != b.height {
			b.height = h
			logErr("input bar height", b.SetMinMaxSize(walk.Size{Height: h}, walk.Size{Height: h}))
		}
		return
	}
	if b.edit == nil {
		return
	}
	b.setBoxMargin()
	n := int(b.edit.SendMessage(win.EM_GETLINECOUNT, 0, 0))
	lh := 18
	if px := lineHeight(b.edit.Handle()); px > 0 {
		lh = walk.IntTo96DPI(px, b.edit.DPI()) + 1 // rounded up: a clipped last line would scroll
	}
	over := composerBannerOverHeight(b.reply != nil, b.link.active != nil, len(b.picker.items)) // what sits over the box
	if h := max(barButton, max(1, min(n, inputMaxLines))*lh+2*fieldPadY+over) + 2*barPadY; h != b.height {
		b.height = h
		logErr("input bar height", b.SetMinMaxSize(walk.Size{Height: h}, walk.Size{Height: h}))
	}
	if first := int(b.edit.SendMessage(win.EM_GETFIRSTVISIBLELINE, 0, 0)); n <= inputMaxLines && first > 0 {
		b.edit.SendMessage(win.EM_LINESCROLL, 0, uintptr(-first))
	}
}

// lineHeight is the height in pixels of a line of h's font, 0 when it can't be read.
func lineHeight(h win.HWND) int {
	dc := win.GetDC(h)
	if dc == 0 {
		return 0
	}
	defer win.ReleaseDC(h, dc)
	if f := win.HGDIOBJ(win.SendMessage(h, win.WM_GETFONT, 0, 0)); f != 0 {
		defer win.SelectObject(dc, win.SelectObject(dc, f))
	}
	var tm win.TEXTMETRIC
	if !win.GetTextMetrics(dc, &tm) {
		return 0
	}
	return int(tm.TmHeight)
}

// apiKey is the user's GIPHY API key, "" when none is set.
func (b *InputBar) apiKey() string {
	if b.gifKey == nil {
		return ""
	}
	return strings.TrimSpace(b.gifKey())
}

// enterSends reports whether key k sends the message: Enter does, Shift+Enter breaks the line.
func enterSends(k walk.Key, shift bool) bool { return k == walk.KeyReturn && !shift }

// outgoingText is the box's text as sent: trimmed; ok is false when nothing is left.
func outgoingText(s string) (text string, ok bool) {
	s = strings.TrimSpace(s)
	return s, s != ""
}

// textBox is the message box as the composer sees it; *walk.TextEdit is one.
type textBox interface {
	Text() string
	SetText(string) error
}

// composer holds the bar's send and typing rules, apart from its window.
type composer struct {
	box         textBox
	typing      typingSignal
	link        composerLinkState
	onSend      func(text string)
	sending     bool
	reply       *store.Message // the message the next one replies to; nil for none
	replyAuthor string         // its sender's display name
	editing     bool           // reply is the user's own message being edited, not answered
	picker      mentionPicker
}

// reset empties the box and drops the pending reply, link preview, and the group's members, for another chat.
func (c *composer) reset() {
	c.typing.stop()
	logErr("clear input", c.box.SetText(""))
	c.clearReply()
	c.link.reset()
	c.picker = mentionPicker{}
}

func (c *composer) setReply(m store.Message, author string) {
	c.reply, c.replyAuthor, c.editing = &m, author, false
}

func (c *composer) clearReply() { c.reply, c.replyAuthor, c.editing = nil, "", false }

func (c *composer) replyTarget() (store.Message, bool) {
	if c.reply == nil || c.editing {
		return store.Message{}, false
	}
	return *c.reply, true
}

// send sends the box's text, trimmed, and empties the box; blank text stays. It keeps the active
// link preview readable while onSend runs, then resets it. It reports whether anything was sent.
func (c *composer) send() bool {
	text, ok := outgoingText(c.box.Text())
	if !ok {
		return false
	}
	c.sending = true
	defer func() {
		c.sending = false
		c.link.reset()
	}()
	logErr("clear input", c.box.SetText(""))
	c.typing.stop()
	if c.onSend != nil {
		c.onSend(text)
	}
	return true
}

// restore puts text back in the box when it is blank (a new draft wins), without a typing signal,
// and reports whether it did.
func (c *composer) restore(text string) bool {
	if _, typed := outgoingText(c.box.Text()); typed {
		return false
	}
	fire := c.typing.fire
	c.typing.fire = nil // the box reports the change as an edit
	logErr("restore input", c.box.SetText(text))
	c.typing.stop()
	c.typing.fire = fire
	return true
}

// setDraft puts draft text into the box without a typing signal.
func (c *composer) setDraft(text string) {
	fire := c.typing.fire
	c.typing.fire = nil
	defer func() {
		c.typing.stop()
		c.typing.fire = fire
	}()
	logErr("set draft", c.box.SetText(text))
}

// edited follows a change of the box's text: typing goes on, or stops once the box is blank.
func (c *composer) edited() {
	text := c.box.Text()
	if _, ok := outgoingText(text); ok {
		c.typing.edited()
	} else {
		c.typing.stop()
	}
	if !c.sending {
		c.link.edited(text)
	}
}

// composerLinkState tracks debounced link preview fetching, user dismissal, and stale-result filtering.
type composerLinkState struct {
	after        func(d time.Duration, f func()) (stop func() bool)
	onNeed       func(url string)
	onChange     func()
	disabled     bool
	previewURL   string
	requestedURL string
	dismissedURL string
	active       *ComposerLinkPreview
	cancel       func() bool
	gen          int
}

func (l *composerLinkState) notify() {
	if l.onChange != nil {
		l.onChange()
	}
}

func (l *composerLinkState) clearTimer() {
	l.gen++
	if l.cancel != nil {
		l.cancel()
		l.cancel = nil
	}
}

func (l *composerLinkState) clearActive() {
	if l.active == nil {
		return
	}
	l.active = nil
	l.notify()
}

func (l *composerLinkState) schedule(url string) {
	l.clearTimer()
	if l.after == nil {
		return
	}
	gen := l.gen
	l.cancel = l.after(linkDebounce, func() {
		if gen != l.gen || l.disabled || l.previewURL != url || url == l.dismissedURL {
			return
		}
		l.cancel = nil
		l.requestedURL = url
		if l.onNeed != nil {
			l.onNeed(url)
		}
	})
}

func (l *composerLinkState) edited(text string) {
	url := linkify.FirstURL(text)
	if url == "" {
		l.previewURL = ""
		l.requestedURL = ""
		l.dismissedURL = "" // the draft no longer has the link: dismissal ends (spec §8)
		l.clearTimer()
		l.clearActive()
		return
	}
	if url != l.dismissedURL {
		l.dismissedURL = ""
	}
	if l.disabled || url == l.dismissedURL {
		l.previewURL = url
		l.clearTimer()
		l.clearActive()
		return
	}
	if url == l.previewURL && (l.cancel != nil || l.requestedURL == url || (l.active != nil && l.active.URL == url)) {
		return
	}
	l.previewURL = url
	l.requestedURL = ""
	l.clearActive()
	l.schedule(url)
}

func (l *composerLinkState) setEnabled(enabled bool, currentText string) {
	if l.disabled == !enabled {
		return
	}
	l.disabled = !enabled
	if l.disabled {
		l.clearTimer()
		l.requestedURL = ""
		l.clearActive()
		return
	}
	if currentText != "" {
		l.edited(currentText)
	}
}

func (l *composerLinkState) setPreview(url string, p *ComposerLinkPreview) {
	if l.disabled || url == "" || url != l.previewURL || url == l.dismissedURL {
		return
	}
	if p == nil || (p.Title == "" && p.Desc == "" && len(p.Thumb) == 0) {
		l.clearActive()
		return
	}
	cp := *p
	cp.URL = cmp.Or(cp.URL, url)
	cp.Thumb = slices.Clone(p.Thumb)
	l.requestedURL = url
	l.clearTimer()
	l.active = &cp
	l.notify()
}

func (l *composerLinkState) activePreview() *ComposerLinkPreview {
	if l.disabled || l.active == nil {
		return nil
	}
	cp := *l.active
	cp.Thumb = slices.Clone(l.active.Thumb)
	return &cp
}

func (l *composerLinkState) dismiss() {
	if l.previewURL != "" {
		l.dismissedURL = l.previewURL
	}
	l.clearTimer()
	l.clearActive()
}

func (l *composerLinkState) reset() {
	l.clearTimer()
	l.previewURL = ""
	l.requestedURL = ""
	l.dismissedURL = ""
	l.clearActive()
}

// typingSignal turns edits into typing signals: composing on the first edit after a pause, paused
// once typingIdle passes without one, or on stop. Its one-shot timer runs only while composing.
type typingSignal struct {
	after  func(d time.Duration, f func()) (stop func() bool) // f runs on the UI thread
	fire   func(composing bool)                               // may be nil
	cancel func() bool                                        // stops the idle timer; nil when paused
	gen    int                                                // per timer: an expiry already queued when it was stopped is ignored
}

func (t *typingSignal) edited() {
	if t.cancel != nil {
		t.cancel()
	} else if t.fire != nil {
		t.fire(true)
	}
	t.gen++
	gen := t.gen
	t.cancel = t.after(typingIdle, func() {
		if gen == t.gen {
			t.stop()
		}
	})
}

func (t *typingSignal) stop() {
	if t.cancel == nil {
		return
	}
	t.cancel()
	t.cancel = nil
	t.gen++
	if t.fire != nil {
		t.fire(false)
	}
}

// enterHook routes Enter in a message box to send, after key had its pick of the keys.
type enterHook struct {
	prev  uintptr // the window procedure walk installed
	send  func()
	key   func(k walk.Key, act bool) bool               // takes a key before the box does; act false: only asks
	over  func()                                        // paints over what the box just drew (colour emoji); may be nil
	paste func() bool                                   // takes a paste before the box does (files, a picture); may be nil
	mouse func(msg uint32, wParam, lParam uintptr) bool // takes mouse messages before the box does; may be nil
}

var (
	enterHooks   = map[win.HWND]*enterHook{} // UI thread only
	enterHookPtr = syscall.NewCallback(enterHookProc)
)

func enterHookProc(hwnd win.HWND, msg uint32, wParam, lParam uintptr) uintptr {
	h := enterHooks[hwnd]
	switch msg {
	case win.WM_MOUSEWHEEL, win.WM_LBUTTONDOWN, win.WM_MOUSEMOVE, win.WM_LBUTTONUP, win.WM_CAPTURECHANGED:
		if h.mouse != nil && h.mouse(msg, wParam, lParam) {
			if h.over != nil {
				h.over()
			}
			return 0
		}
	case win.WM_GETDLGCODE:
		// walk's message loop runs IsDialogMessage, which spends Tab on moving the focus and Esc on
		// Cancel unless the box asks for them: it does only while key has a use for them
		if (wParam == win.VK_TAB || wParam == win.VK_ESCAPE) && h.key(walk.Key(wParam), false) {
			return win.CallWindowProc(h.prev, hwnd, msg, wParam, lParam) | win.DLGC_WANTMESSAGE
		}
	case win.WM_PASTE:
		if h.paste != nil && h.paste() {
			return 0
		}
	case win.WM_KEYDOWN:
		if h.key(walk.Key(wParam), true) {
			return 0
		}
		if enterSends(walk.Key(wParam), walk.ShiftDown()) {
			h.send()
			return 0
		}
	case win.WM_CHAR: // the line break Enter (or Ctrl+Enter) types: only Shift+Enter keeps it
		if (wParam == '\r' || wParam == '\n') && enterSends(walk.KeyReturn, walk.ShiftDown()) {
			return 0
		}
		if wParam == '\t' || wParam == 0x1b { // a Tab or Esc key took: it types nothing
			return 0
		}
	case win.WM_NCDESTROY:
		delete(enterHooks, hwnd)
		return win.CallWindowProc(h.prev, hwnd, msg, wParam, lParam)
	}
	r := win.CallWindowProc(h.prev, hwnd, msg, wParam, lParam)
	if h.over != nil {
		// an edit control redraws text on these, in WM_PAINT or straight away: paint over it again
		switch msg {
		case win.WM_PAINT, win.WM_KEYDOWN, win.WM_CHAR, win.WM_LBUTTONDOWN, win.WM_LBUTTONUP, win.WM_LBUTTONDBLCLK,
			win.WM_MOUSEWHEEL, win.WM_VSCROLL, win.WM_TIMER, win.WM_SETTEXT, win.WM_PASTE, win.WM_CUT, win.WM_UNDO,
			win.WM_SETFOCUS, win.WM_KILLFOCUS, win.EM_REPLACESEL, win.EM_SETSEL, win.EM_LINESCROLL:
			h.over()
		case win.WM_MOUSEMOVE:
			if wParam&win.MK_LBUTTON != 0 { // a drag changes the selection
				h.over()
			}
		}
	}
	return r
}

// enterSendsIn makes Enter in te call send instead of breaking the line; Shift+Enter still does.
// key sees every key first and reports whether it took it (enterHook.key); over runs after the box
// redrew its text (enterHook.over); paste gets a paste first (enterHook.paste).
func enterSendsIn(te *walk.TextEdit, send func(), key func(k walk.Key, act bool) bool, over func(), paste func() bool) error {
	h := te.Handle()
	enterHooks[h] = &enterHook{prev: win.GetWindowLongPtr(h, win.GWLP_WNDPROC), send: send, key: key, over: over, paste: paste}
	if win.SetWindowLongPtr(h, win.GWLP_WNDPROC, enterHookPtr) == 0 {
		delete(enterHooks, h)
		return errors.New("ui: subclassing the message box failed")
	}
	return nil
}
