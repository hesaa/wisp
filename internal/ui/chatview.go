package ui

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/jpeg" // embedded previews and cached thumbnails
	_ "image/png"  // sticker previews
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/lxn/walk"
	"github.com/lxn/win"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // sticker files, in the media view
	"golang.org/x/sys/windows"
	"google.golang.org/protobuf/proto"

	"wa-go/internal/linkify"
	"wa-go/internal/media"
	"wa-go/internal/store"
	"wa-go/internal/theme"
	"wa-go/internal/ui/icons"
	"wa-go/internal/whatsapp"
)

const (
	chatHeaderH    = 60  // 1/96 inch
	loadAheadPx    = 120 // ask for older messages this close to the top (1/96 inch)
	thumbCacheSize = 24  // decoded thumbnails kept
	// maxPreviewPixels bounds what is decoded for painting: embedded previews and cached thumbnails
	// are at most a few hundred pixels square; anything bigger is refused, not decoded.
	maxPreviewPixels = 1 << 20
	// msgFormat is how gdiMeasurer.measure wraps text; message text is broken by wrapText instead.
	msgFormat = walk.TextWordbreak | walk.TextNoPrefix
	// autoScrollTick is how often a selection dragged past the top or bottom edge scrolls the view.
	autoScrollTick = 30 * time.Millisecond
	// spinTick and spinDeg turn a download's spinner about once a second.
	spinTick = 40 * time.Millisecond
	spinDeg  = 15
)

var (
	getDoubleClickTime = windows.NewLazySystemDLL("user32.dll").NewProc("GetDoubleClickTime")
	getCapture         = windows.NewLazySystemDLL("user32.dll").NewProc("GetCapture")
	thumbSlot          = make(chan struct{}, 1) // one full-size image decoded at a time
)

// ChatView is the chat pane: a header with the chat's avatar, name and number over a custom-painted,
// scrolling canvas of message bubbles. Feed it with SetChat, PrependPage, Upsert and SetMediaPath;
// it asks for older pages and media through its callbacks. The canvas is a tab stop:
// Up/Down/PgUp/PgDn/Home/End move the focused message, Enter or Space download or open its media.
// Dragging over message text selects it (a double-click selects a word, a triple-click the
// message's text); Ctrl+C copies it, Esc or a click elsewhere clears it. UI-thread only.
type ChatView struct {
	*walk.Composite
	header *walk.CustomWidget
	canvas *walk.CustomWidget
	scroll vscroll
	pal    theme.Palette
	cache  *media.Cache

	chatModel
	dir         *Directory
	name        string // the chat's own name, "" when it has none
	lay         chatLayout
	stale       bool              // msgs changed since the last layout
	view        int               // canvas height the scroll offset was last fitted to
	cdpi        int               // DPI of the paint canvas; text is measured with its fonts
	focus       string            // keyboard-focused message ID
	requested   map[string]bool   // images whose download was requested on sight
	downloading map[string]int    // media whose download runs: its percent, -1 (a spinner) until known
	spin        float32           // the spinners' angle, in degrees
	spinStop    chan struct{}     // ends the spinner tick; nil while none runs
	autoFetch   bool              // request images as they come into view (media.autodownload_images)
	thumbFiles  map[string]string // Cache.Thumbnail of a downloaded image; "" when it has none
	thumbBusy   map[string]bool
	bitmaps     *lru[thumbBitmap]
	gen         int // bumped per chat: thumbnails finished for an older chat are dropped
	lastClickID string
	lastClickAt time.Time
	clicks      int                   // presses in a row on lastClickID, each within the double-click time
	selA, selB  textMark              // anchor and caret of the text selection; selA.id is "" for none
	dragging    bool                  // the left button went down on text and is held: moves extend the selection
	drag        walk.Point            // where the pointer is while dragging
	ticking     bool                  // an auto-scroll tick is pending
	pickAnchor  string                // where a range of picks starts (Shift+click, Shift+Up/Down); "" for none
	picked      map[string]bool       // messages picked for copying (Ctrl+click, Shift+click, Shift+Up/Down)
	notice      string                // shown in the header for a while instead of the number
	noticeGen   int                   // bumped per notice: only the latest one's timer clears it
	glow        string                // message briefly highlighted after a jump to it
	glowGen     int                   // bumped per glow: only the latest one's timer clears it
	jumping     string                // quoted message a jump is paging back to; "" for none
	jumpPages   int                   // older pages asked for on its behalf
	anims       map[string]*animation // stickers and GIFs playing now, by message ID (anim.go)
	still       map[string]bool       // media that turned out not to animate, or failed to

	linkPreviews  bool              // show preview cards and request previews for visible links
	linkRequested map[string]bool   // message IDs whose preview was requested on sight
	linkThumbBusy map[string]bool   // link thumbnails currently decoding off UI thread
	linkBitmaps   *lru[thumbBitmap] // decoded link preview thumbnails
	pressSpan     spanPress         // active press on an inline span or preview card
	activePopup   *linkPopup        // open link/phone action popup, nil when closed
	// message under the pointer: its bubble shows the chevron that opens its popup.
	// shortcut: stays set when the pointer leaves the canvas; track WM_MOUSELEAVE if that bothers.
	hover string

	onLoadPrevious    func()
	onNeedMedia       func(store.Message)
	onOpenMedia       func(store.Message)
	onOpenInfo        func()
	onReply           func(store.Message)
	onReact           func(m store.Message, emoji string)
	onDelete          func(m store.Message, everyone bool)
	revocable         func(store.Message) bool // whether a message can still be deleted for everyone
	onEdit            func(store.Message)
	editable          func(store.Message) bool // whether a message can still be edited
	onForward         func([]store.Message)
	forwardable       func(store.Message) bool
	pickEmoji         func() (string, bool)
	hasMessage        func(id string) bool
	onNeedLinkPreview func(store.Message)
	onOpenLink        func(url string)
	onShowInFolder    func(path string)
	onCancelMedia     func(store.Message)
	onCheckPhone         func(raw string, done func(registered bool, display, jid string))
	onOpenPhoneChat      func(jid, display string)
	onPreviewGroupInvite func(groupJID, inviterJID, code string, exp int64, done func(whatsapp.GroupPreview, error))
	onJoinGroupInvite    func(groupJID, inviterJID, code string, exp int64, name string)
	onPreviewGroupLink   func(code string, done func(whatsapp.GroupPreview, error))
	onJoinGroupLink      func(code, name string)
	onVotePoll           func(m store.Message, optionNames []string)
}

func (v *ChatView) OnOpenInfo(fn func()) {
	v.onOpenInfo = fn
}

// chatModel is the open chat's messages and paging state, kept apart from the window so its rules
// are tested on their own. Answers and events carry their chat: those for another chat are ignored.
type chatModel struct {
	account, chat      string
	msgs               []store.Message // oldest first
	loading, exhausted bool            // an older page was asked for; there is none
}

// open shows a chat from its newest page (newest first); a short page is all of its history.
func (m *chatModel) open(accountID, chatJID string, firstPage []store.Message) {
	m.account, m.chat = accountID, chatJID
	m.msgs = slices.Clone(firstPage)
	slices.Reverse(m.msgs)
	m.loading, m.exhausted = false, len(firstPage) < store.PageSize
}

func (m *chatModel) is(accountID, chatJID string) bool {
	return accountID == m.account && chatJID == m.chat
}

func (m *chatModel) index(id string) int {
	return slices.IndexFunc(m.msgs, func(x store.Message) bool { return x.ID == id })
}

// prepend answers a request for the page before the loaded messages with page (newest first) and
// returns how many messages it added above them. A short page ends the history. Messages already
// loaded are skipped: pages shift as new messages arrive.
func (m *chatModel) prepend(accountID, chatJID string, page []store.Message) int {
	if !m.is(accountID, chatJID) {
		return 0 // a late answer for a chat no longer open
	}
	m.loading = false
	if len(page) < store.PageSize {
		m.exhausted = true
	}
	var older []store.Message
	for i := len(page) - 1; i >= 0; i-- {
		if m.index(page[i].ID) < 0 {
			older = append(older, page[i])
		}
	}
	m.msgs = append(older, m.msgs...)
	return len(older)
}

// jumpMaxPages bounds the older pages a jump to a quoted message loads: they all stay in memory.
const jumpMaxPages = 20

// jumpStep says how a jump to message id goes on after pages older pages were loaded for it: i is
// its index once loaded (-1 before), more whether to load another.
func (m *chatModel) jumpStep(id string, pages int) (i int, more bool) {
	if i = m.index(id); i >= 0 {
		return i, false
	}
	return -1, !m.exhausted && pages < jumpMaxPages
}

// centerOn is the scroll offset that centres something h high at top in a view.
func centerOn(top, h, view int) int { return top + h/2 - view/2 }

// noMore answers a request for an older page of a chat that has none.
func (m *chatModel) noMore(accountID, chatJID string) {
	if m.is(accountID, chatJID) {
		m.loading, m.exhausted = false, true
	}
}

// upsert replaces a loaded message or adds a new one by time, and reports whether the chat changed.
// A replacement without a media path keeps the known one (events don't carry downloads). An unknown
// message older than the loaded ones, while older pages remain, is left to arrive with its page:
// placed now it would sit above a gap and break the order once the page comes.
func (m *chatModel) upsert(msg store.Message) bool {
	if !m.is(msg.AccountID, msg.ChatJID) {
		return false
	}
	if i := m.index(msg.ID); i >= 0 {
		if msg.MediaPath == "" {
			msg.MediaPath = m.msgs[i].MediaPath
		}
		if msg.LinkTitle == "" && msg.LinkDesc == "" && len(msg.LinkThumb) == 0 && msg.Body == m.msgs[i].Body {
			msg.LinkURL = cmp.Or(msg.LinkURL, m.msgs[i].LinkURL)
			msg.LinkCanonical = cmp.Or(msg.LinkCanonical, m.msgs[i].LinkCanonical)
			msg.LinkTitle = m.msgs[i].LinkTitle
			msg.LinkDesc = m.msgs[i].LinkDesc
			msg.LinkThumb = m.msgs[i].LinkThumb
		}
		m.msgs[i] = msg
		return true
	}
	if !m.exhausted && len(m.msgs) > 0 && msg.Timestamp < m.msgs[0].Timestamp {
		return false
	}
	at := len(m.msgs)
	for at > 0 && m.msgs[at-1].Timestamp > msg.Timestamp {
		at--
	}
	m.msgs = slices.Insert(m.msgs, at, msg)
	return true
}

// textMark is an end of the text selection: an offset into the text of the message with this ID,
// so it stays put as messages are added around it.
type textMark struct {
	id  string
	off int
}

// thumbBitmap is a thumbnail decoded and scaled for its box.
type thumbBitmap struct {
	bmp  *walk.Bitmap // nil: the source could not be decoded
	src  string       // thumbnail file, "" for the embedded preview
	w, h int
}

// NewChatView creates the chat pane in parent. cache makes thumbnails of downloaded images;
// senderName gives a group member's display name ("" when unknown; the number is shown then).
func NewChatView(parent walk.Container, p theme.Palette, cache *media.Cache, senderName func(jid string) string) (*ChatView, error) {
	comp, err := walk.NewComposite(parent)
	if err != nil {
		return nil, err
	}
	v := &ChatView{Composite: comp, pal: p, cache: cache, cdpi: canvasDPI(), autoFetch: true, linkPreviews: true,
		lay:   chatLayout{linkPreviews: true},
		anims: map[string]*animation{}, still: map[string]bool{},
		picked: map[string]bool{}, requested: map[string]bool{}, downloading: map[string]int{}, thumbFiles: map[string]string{}, thumbBusy: map[string]bool{},
		linkRequested: map[string]bool{}, linkThumbBusy: map[string]bool{},
		bitmaps: newLRU(thumbCacheSize, func(t thumbBitmap) {
			if t.bmp != nil {
				t.bmp.Dispose()
			}
		}),
		linkBitmaps: newLRU(thumbCacheSize, func(t thumbBitmap) {
			if t.bmp != nil {
				t.bmp.Dispose()
			}
		}),
	}
	v.lay.senderName = senderName
	if err := v.build(); err != nil {
		comp.Dispose()
		return nil, err
	}
	return v, nil
}

func (v *ChatView) build() error {
	var err error
	if err = setBox(v.Composite, walk.NewVBoxLayout(), walk.Margins{}); err != nil {
		return err
	}
	if v.header, err = newCanvas(v.Composite, v.paintHeader); err != nil {
		return err
	}
	if v.canvas, err = newCanvas(v.Composite, v.paint); err != nil {
		return err
	}
	cw := v.canvas
	if err := errors.Join(v.header.SetMinMaxSize(walk.Size{Height: chatHeaderH}, walk.Size{Height: chatHeaderH}),
		fillRest(v.Composite, cw), focusable(v.header, walk.AccRolePushbutton, "Chat details", v.headerKey), focusable(cw, walk.AccRoleList, "Messages", v.key)); err != nil {
		return err
	}
	v.header.MouseDown().Attach(func(x, y int, button walk.MouseButton) {
		if button == walk.LeftButton && v.onOpenInfo != nil && v.chat != "" {
			v.onOpenInfo()
		}
	})
	cw.MouseDown().Attach(v.mouseDown)
	cw.MouseMove().Attach(v.mouseMove)
	cw.MouseUp().Attach(v.mouseUp)
	takeEscape(cw, func() bool { _, _, ok := v.selection(); return ok || len(v.picked) > 0 })
	takeContextMenu(cw, v.menuAt)
	v.scroll.attach(cw, func() int { return v.lay.total }, func() int { return cw.IntFrom96DPI(100) })
	v.scroll.moved = v.settle
	cw.SizeChanged().Attach(func() {
		logErr("chat layout", v.relayout(false))
		v.settle()
	})
	cw.FocusedChanged().Attach(func() {
		if cw.Focused() && v.focusIndex() < 0 {
			if i := v.lastFull(); i >= 0 {
				v.setFocus(i) // no scrolling: a click may be resolving its message against this offset
			}
		}
	})
	cw.Disposing().Attach(v.DismissPopup)
	cw.Disposing().Attach(v.bitmaps.clear)
	cw.Disposing().Attach(v.linkBitmaps.clear)
	cw.Disposing().Attach(v.stopAnims)
	return v.SetPalette(v.pal)
}

// OnLoadPrevious sets the handler called when the view nears the top of the loaded messages. It
// loads the next older page of the chat open at that moment and answers with PrependPage or
// NoMoreHistory naming that chat; it fires once until answered for the open chat.
func (v *ChatView) OnLoadPrevious(fn func()) { v.onLoadPrevious = fn }

// OnNeedMedia sets the handler that downloads a message's media and then calls SetMediaPath. It
// fires once when an image comes into view and again on each click of undownloaded media, so it
// may come for a download already under way.
func (v *ChatView) OnNeedMedia(fn func(store.Message)) { v.onNeedMedia = fn }

// OnOpenMedia sets the handler that opens media, downloaded or not (Enter; a click on a photo,
// sticker or video's picture; a double-click elsewhere and on documents and audio): it shows it in
// the media view, or opens its file, or asks for the download first.
func (v *ChatView) OnOpenMedia(fn func(store.Message)) { v.onOpenMedia = fn }

// OnReply sets the handler of a reply started on a message: Ctrl+R on the focused one, Reply in
// the context menu, or a double-click on a text bubble beside its text.
func (v *ChatView) OnReply(fn func(store.Message)) { v.onReply = fn }

// OnReact sets what reacting to a message does; emoji "" takes the user's reaction back.
func (v *ChatView) OnReact(fn func(m store.Message, emoji string)) { v.onReact = fn }

// OnDelete sets fn to run when the user deletes message m from its popup, for everyone or only for
// themself; revocable says which messages offer "Delete for everyone".
func (v *ChatView) OnDelete(revocable func(store.Message) bool, fn func(m store.Message, everyone bool)) {
	v.revocable, v.onDelete = revocable, fn
}

// OnEdit sets fn to run when the user edits message m from its popup; editable says which
// messages offer "Edit".
func (v *ChatView) OnEdit(editable func(store.Message) bool, fn func(m store.Message)) {
	v.editable, v.onEdit = editable, fn
}

// OnForward sets fn to run when the user forwards messages from a popup: the picked ones that
// forwardable allows, oldest first, else the one the popup is for.
func (v *ChatView) OnForward(forwardable func(store.Message) bool, fn func(msgs []store.Message)) {
	v.forwardable, v.onForward = forwardable, fn
}

// SetEmojiPicker sets the picker the React menu's "More…" opens; ok is false when nothing was picked.
func (v *ChatView) SetEmojiPicker(fn func() (emoji string, ok bool)) { v.pickEmoji = fn }

// OnHasMessage sets the lookup of whether the open chat has message id stored, loaded or not: a click
// on a reply's quote pages back to an unloaded original only when it has.
func (v *ChatView) OnHasMessage(fn func(id string) bool) { v.hasMessage = fn }

// OnNeedLinkPreview sets the handler called when a visible message with a URL has no preview yet.
func (v *ChatView) OnNeedLinkPreview(fn func(m store.Message)) { v.onNeedLinkPreview = fn }

// OnOpenLink sets the handler called when the user chooses Open link from a link popup or menu.
func (v *ChatView) OnOpenLink(fn func(url string)) { v.onOpenLink = fn }

// OnCancelMedia sets what stops a running download; set, a click on downloading media calls it.
func (v *ChatView) OnCancelMedia(fn func(store.Message)) { v.onCancelMedia = fn }

// OnShowInFolder sets what shows a downloaded file in Explorer; set, the message popup offers the
// file actions.
func (v *ChatView) OnShowInFolder(fn func(path string)) { v.onShowInFolder = fn }

// OnCheckPhone sets the handler called on the UI thread when a phone popup checks whether raw is on
// WhatsApp. Callers should invoke done on the UI thread; done also safely marshals onto the UI
// thread via Synchronize if invoked from a background goroutine.
func (v *ChatView) OnCheckPhone(fn func(raw string, done func(registered bool, display, jid string))) {
	v.onCheckPhone = fn
}

// OnOpenPhoneChat sets the handler called when the user chooses Chat with <number>.
func (v *ChatView) OnOpenPhoneChat(fn func(jid, display string)) { v.onOpenPhoneChat = fn }

func (v *ChatView) OnPreviewGroupInvite(fn func(groupJID, inviterJID, code string, exp int64, done func(whatsapp.GroupPreview, error))) {
	v.onPreviewGroupInvite = fn
}

func (v *ChatView) OnJoinGroupInvite(fn func(groupJID, inviterJID, code string, exp int64, name string)) {
	v.onJoinGroupInvite = fn
}

func (v *ChatView) OnPreviewGroupLink(fn func(code string, done func(whatsapp.GroupPreview, error))) {
	v.onPreviewGroupLink = fn
}

func (v *ChatView) OnJoinGroupLink(fn func(code, name string)) { v.onJoinGroupLink = fn }

func (v *ChatView) OnVotePoll(fn func(m store.Message, optionNames []string)) { v.onVotePoll = fn }

// SetLinkPreviews turns link preview cards and on-sight preview requests on or off.
func (v *ChatView) SetLinkPreviews(enabled bool) {
	if v.linkPreviews == enabled && v.lay.linkPreviews == enabled {
		return
	}
	v.linkPreviews = enabled
	v.lay.linkPreviews = enabled
	v.lay.cache = nil
	v.stale = true
	if v.canvas != nil {
		logErr("chat layout", v.relayout(false))
		logErr("chat repaint", v.canvas.Invalidate())
		if enabled {
			v.settle()
		}
	}
}

// RetryLinkPreviews asks again for the previews of messages in view that still have none: the app
// declines requests while the window is hidden or locked, and settle asks only once per message.
func (v *ChatView) RetryLinkPreviews() {
	clear(v.linkRequested)
	v.settle()
}

// ApplyLinkPreview updates message msgID with fetched link preview metadata and repaints.
func (v *ChatView) ApplyLinkPreview(msgID string, url, canonical, title, desc string, thumb []byte) {
	i := v.index(msgID)
	if i < 0 || (title == "" && desc == "" && len(thumb) == 0) {
		return
	}
	m := &v.msgs[i]
	if url != "" && !linkInBody(m.Body, url) {
		return // the message was edited while its preview was fetched
	}
	if m.LinkURL == cmp.Or(url, m.LinkURL) && m.LinkCanonical == cmp.Or(canonical, m.LinkCanonical) &&
		m.LinkTitle == title && m.LinkDesc == desc && bytes.Equal(m.LinkThumb, thumb) {
		return
	}
	if url != "" {
		m.LinkURL = url
	}
	if canonical != "" {
		m.LinkCanonical = canonical
	}
	m.LinkTitle = title
	m.LinkDesc = desc
	m.LinkThumb = slices.Clone(thumb)
	v.linkBitmaps.del(msgID)
	delete(v.linkThumbBusy, msgID)
	v.lay.forget(msgID)
	v.stale = true
	if v.canvas != nil {
		logErr("chat layout", v.relayout(false))
		logErr("chat repaint", v.canvas.Invalidate())
	}
}

// DismissPopup closes any open link/phone action popup.
func (v *ChatView) DismissPopup() {
	if v.activePopup != nil {
		v.activePopup.dismiss()
		v.activePopup = nil
	}
}

func (v *ChatView) triggerReply(m store.Message) {
	if v.onReply != nil && m.Type != "revoked" && m.Type != "unsupported" {
		v.onReply(m)
	}
}

// replyFocused starts a reply to the focused message.
func (v *ChatView) replyFocused() {
	if i := v.focusIndex(); i >= 0 {
		v.triggerReply(v.msgs[i])
	}
}

// jumpToMessage shows message id (the original of a reply) centred and briefly highlighted, loading
// older pages up to it when it is stored but not loaded.
func (v *ChatView) jumpToMessage(id string) {
	if v.index(id) < 0 && (v.hasMessage == nil || !v.hasMessage(id)) {
		v.flash("Original message isn't available")
		return
	}
	v.jumping, v.jumpPages = id, 0
	v.chase()
}

// chase goes on with a jump: it shows the message once loaded, else asks for the next older page
// (PrependPage and NoMoreHistory come back here).
func (v *ChatView) chase() {
	if v.jumping == "" {
		return
	}
	i, more := v.jumpStep(v.jumping, v.jumpPages)
	switch {
	case i >= 0:
		v.jumping = ""
		logErr("chat layout", v.relayout(false))
		if len(v.lay.tops) != len(v.msgs) {
			return
		}
		id := v.msgs[i].ID
		v.setFocus(i)
		v.scroll.scrollTo(centerOn(v.lay.tops[i], v.lay.cache[id].box.Height, v.view))
		v.glow = id
		v.glowGen++
		gen := v.glowGen
		time.AfterFunc(400*time.Millisecond, func() {
			v.canvas.Synchronize(func() {
				if gen == v.glowGen && !v.canvas.IsDisposed() {
					v.glow = ""
					logErr("chat repaint", v.canvas.Invalidate())
				}
			})
		})
	case !more || v.onLoadPrevious == nil:
		v.jumping = ""
		if v.exhausted {
			v.flash("Original message isn't available")
		} else {
			v.flash("Original message is too far back")
		}
	case !v.loading:
		v.loading = true
		v.jumpPages++
		v.onLoadPrevious()
	}
}

// Messages are the loaded messages, oldest first; the caller must not change them.
func (v *ChatView) Messages() []store.Message { return v.msgs }

// Focus gives the messages the keyboard.
func (v *ChatView) Focus() { focusOn(v.canvas) }

// ClearBitmaps disposes decoded thumbnail and link-preview bitmaps and stops running animations
// to release GDI/RAM when hidden or locked; visible items re-decode from disk on the next paint.
func (v *ChatView) ClearBitmaps() {
	if v == nil {
		return
	}
	v.stopAnims()
	v.bitmaps.clear()
	v.linkBitmaps.clear()
}

// SetChat shows a chat from its newest page (store.GetChatMessages page 0, newest first), scrolled
// to the end. name is the chat's own name ("" for none).
func (v *ChatView) SetChat(accountID, chatJID, name string, isGroup bool, firstPage []store.Message) {
	v.DismissPopup()
	v.open(accountID, chatJID, firstPage)
	v.name = name
	v.lay.reset()
	v.lay.group = isGroup
	v.bitmaps.clear()
	v.linkBitmaps.clear()
	v.stopAnims()
	clear(v.requested)
	clear(v.downloading)
	clear(v.thumbFiles)
	clear(v.thumbBusy)
	clear(v.linkRequested)
	clear(v.linkThumbBusy)
	v.gen++
	v.focus, v.view, v.scroll.off, v.stale = "", 0, 0, true
	v.selA, v.selB, v.dragging = textMark{}, textMark{}, false
	v.pressSpan = spanPress{}
	clear(v.picked)
	v.pickAnchor = ""
	v.jumping, v.glow = "", ""
	logErr("chat layout", v.relayout(false))
	logErr("chat repaint", errors.Join(v.header.Invalidate(), v.canvas.Invalidate()))
	v.settle()
}

// PrependPage answers OnLoadPrevious for accountID's chat chatJID with the next older page (newest
// first, as store.GetChatMessages returns it), added above the loaded messages with the messages on
// screen kept where they are. A short page ends the history. An answer for a chat that is no longer
// open, empty or not, is ignored.
func (v *ChatView) PrependPage(accountID, chatJID string, page []store.Message) {
	logErr("chat layout", v.relayout(false)) // the total to anchor against
	if v.prepend(accountID, chatJID, page) > 0 {
		v.stale = true
		logErr("chat layout", v.relayout(true))
		logErr("chat repaint", v.canvas.Invalidate())
	}
	v.settle()
	v.chase()
}

// NoMoreHistory answers OnLoadPrevious for accountID's chat chatJID when there is nothing older; an
// answer for a chat that is no longer open is ignored.
func (v *ChatView) NoMoreHistory(accountID, chatJID string) {
	v.noMore(accountID, chatJID)
	v.chase()
}

// Upsert adds a new message of the open chat or replaces a changed one (status, edit, deletion); an
// empty MediaPath keeps the downloaded one. The view follows new messages only when it was showing
// the end. Other chats' messages are ignored, and so are unknown ones older than the loaded messages
// while older pages remain: they come with their page.
func (v *ChatView) Upsert(msg store.Message) {
	old, oldBody := "", msg.Body
	var oldThumb []byte
	if i := v.index(msg.ID); i >= 0 {
		old, oldBody = v.msgs[i].MediaPath, v.msgs[i].Body
		oldThumb = v.msgs[i].LinkThumb
	}
	if !v.upsert(msg) {
		return
	}
	if msg.MediaPath != "" && msg.MediaPath != old {
		delete(v.thumbFiles, msg.ID) // made from the old download
	}
	if msg.Body != oldBody {
		delete(v.linkRequested, msg.ID) // an edit may bring a new link to preview
	}
	if i := v.index(msg.ID); i >= 0 && (msg.Body != oldBody || !bytes.Equal(oldThumb, v.msgs[i].LinkThumb)) {
		v.linkBitmaps.del(msg.ID)
		delete(v.linkThumbBusy, msg.ID)
	}
	v.lay.forget(msg.ID)
	v.stale = true
	logErr("chat layout", v.relayout(false))
	logErr("chat repaint", v.canvas.Invalidate())
	v.settle()
}

// Rename shows a new name for accountID's chat chatJID (a group was named) when it is open.
func (v *ChatView) Rename(accountID, chatJID, name string) {
	if v.is(accountID, chatJID) && name != v.name {
		v.name = name
		logErr("chat header repaint", v.header.Invalidate())
	}
}

// SetMediaPath records that message id's media was downloaded to path.
func (v *ChatView) SetMediaPath(id, path string) {
	i := v.index(id)
	if i < 0 {
		return
	}
	v.msgs[i].MediaPath = path
	delete(v.downloading, id)
	delete(v.thumbFiles, id)
	v.stopAnim(id)
	delete(v.still, id)
	v.lay.forget(id)
	v.stale = true
	logErr("chat layout", v.relayout(false))
	logErr("chat repaint", v.canvas.Invalidate())
	v.settle()
}

// SetDownloading shows (on) or takes away the spinner on message id's media while its download runs;
// SetMediaPath takes it away too.
func (v *ChatView) SetDownloading(id string, on bool) {
	if !on {
		delete(v.downloading, id)
		logErr("chat repaint", v.canvas.Invalidate())
		return
	}
	if _, ok := v.downloading[id]; !ok {
		v.downloading[id] = -1
	}
	if v.spinStop == nil {
		v.spinStop = every(spinTick, func() { v.canvas.Synchronize(v.spinStep) })
	}
}

// SetDownloadProgress shows how far (0-100) message id's running download has come.
func (v *ChatView) SetDownloadProgress(id string, pct int) {
	if _, ok := v.downloading[id]; ok {
		v.downloading[id] = pct
		v.repaintDownloads()
	}
}

// spinStep turns the spinners of downloads whose progress is not known yet; with none left, the
// tick stops.
func (v *ChatView) spinStep() {
	if !slices.Contains(slices.Collect(maps.Values(v.downloading)), -1) {
		if v.spinStop != nil {
			close(v.spinStop)
			v.spinStop = nil
		}
		return
	}
	v.spin = float32(math.Mod(float64(v.spin+spinDeg), 360))
	v.repaintDownloads()
}

// repaintDownloads repaints the media in view whose download runs.
func (v *ChatView) repaintDownloads() {
	if len(v.lay.tops) != len(v.msgs) {
		return
	}
	first, last := v.visible()
	for i := first; i < last; i++ {
		b := v.lay.cache[v.msgs[i].ID]
		n := min(max(b.album, 1), len(v.msgs)-i) // an album shows its photos' downloads
		if _, ok := downloadOf(v.msgs[i:i+n], v.downloading); ok {
			v.repaintBox(i, b.thumb)
			v.repaintBox(i, b.card)
		}
	}
}

// downloadOf is how far the running downloads of msgs have come together: their mean percent, -1 while
// none has started; ok is false when none of msgs is downloading.
func downloadOf(msgs []store.Message, downloading map[string]int) (pct int, ok bool) {
	sum, n := 0, 0
	for _, m := range msgs {
		if p, in := downloading[m.ID]; in {
			sum, n = sum+max(p, 0), n+1
			ok = ok || p >= 0
		}
	}
	switch {
	case n == 0:
		return 0, false
	case !ok:
		return -1, true
	}
	return sum / n, true
}

// downloadRing draws in r a download's spinner (pct -1) or progress ring, with the X that cancels it
// inside.
func (v *ChatView) downloadRing(c *walk.Canvas, r walk.Rectangle, color walk.Color, pct int) error {
	var ring error
	if pct < 0 {
		ring = icons.Spinner(c, r, color, v.spin)
	} else {
		ring = icons.Progress(c, r, color, float32(pct)/100)
	}
	return errors.Join(ring, icons.Draw(c, icons.IconClose, square(r.X+r.Width/2, r.Y+r.Height/2, r.Width*3/5), color))
}

// Remove drops message id of accountID's chat chatJID (deleted for me) when that chat is open.
func (v *ChatView) Remove(accountID, chatJID, id string) {
	i := v.index(id)
	if !v.is(accountID, chatJID) || i < 0 {
		return
	}
	if from, to, ok := v.selection(); ok && i >= from.msg && i <= to.msg {
		v.setSel(textMark{}, textMark{})
	}
	v.msgs = slices.Delete(v.msgs, i, i+1)
	delete(v.picked, id)
	if v.focus == id {
		v.focus = ""
	}
	v.stopAnim(id)
	delete(v.thumbFiles, id)
	delete(v.still, id)
	v.linkBitmaps.del(id)
	v.lay.forget(id)
	v.stale = true
	logErr("chat layout", v.relayout(false))
	logErr("chat repaint", v.canvas.Invalidate())
	v.settle()
}

// SetAutoDownload turns requesting images as they come into view on or off (on at first); a click
// on undownloaded media requests it either way.
func (v *ChatView) SetAutoDownload(on bool) {
	v.autoFetch = on
	if on {
		v.settle() // the images already in view
	}
}

// fetchOnSight reports whether an undownloaded image that came into view is requested now: only
// with auto-download on, and once per chat (recorded in requested).
func fetchOnSight(id string, auto bool, requested map[string]bool) bool {
	if !auto || requested[id] {
		return false
	}
	requested[id] = true
	return true
}

// SetPalette recolours the pane.
func (v *ChatView) SetPalette(p theme.Palette) error {
	v.pal = p
	if v.activePopup != nil {
		logErr("popup palette", v.activePopup.k.setPalette(p))
	}
	return errors.Join(setBg(v.Composite, p.ChatBg), v.header.Invalidate(), v.canvas.Invalidate())
}

func (v *ChatView) focusIndex() int {
	if v.focus == "" {
		return -1
	}
	return v.index(v.focus)
}

// SetDirectory sets the directory index for name resolution and repaints the view.
func (v *ChatView) SetDirectory(d *Directory) {
	v.dir = d
	v.lay.dir = d
	v.lay.cache = nil
	logErr("chat repaint", v.canvas.Invalidate())
	logErr("chat header repaint", v.header.Invalidate())
}

// Invalidate repaints the chat view: header and message canvas.
func (v *ChatView) Invalidate() error {
	if v == nil {
		return nil
	}
	var errs []error
	if v.header != nil {
		errs = append(errs, v.header.Invalidate())
	}
	if v.canvas != nil {
		errs = append(errs, v.canvas.Invalidate())
	}
	return errors.Join(errs...)
}

func (v *ChatView) Directory() *Directory {
	return v.dir
}

// title is the chat's name by the name rule.
func (v *ChatView) title() string { return v.dir.Name(v.chat, v.name) }

// relayout brings the layout up to date with the messages and the canvas size. The view stays on
// the end when it showed the end; prepended (older messages added) keeps the messages on screen.
func (v *ChatView) relayout(prepended bool) error {
	b, dpi := v.canvas.ClientBoundsPixels(), v.canvas.DPI()
	if b.Width <= 0 || b.Height <= 0 ||
		!v.stale && v.lay.cache != nil && b.Width == v.lay.width && dpi == v.lay.dpi && b.Height == v.view {
		return nil
	}
	oldTotal, oldView := v.lay.total, v.view
	ms := &gdiMeasurer{dpi: dpi, cdpi: v.cdpi}
	v.lay.update(v.msgs, b.Width, dpi, ms)
	if err := ms.close(); err != nil {
		v.lay.cache = nil // measure again next time
		return err
	}
	off := followBottom(v.scroll.off, oldTotal, oldView, v.lay.total, b.Height)
	if prepended {
		off = anchorAfterPrepend(v.scroll.off, oldTotal, v.lay.total, b.Height)
	}
	v.stale, v.view = false, b.Height
	v.scroll.off = v.scroll.clamp(off)
	return nil
}

// pad is the space above the messages when they don't fill the view: they sit at its bottom.
func (v *ChatView) pad() int { return max(0, v.view-v.lay.total) }

// screenY is message i's top in canvas pixels.
func (v *ChatView) screenY(i int) int { return v.pad() + v.lay.tops[i] - v.scroll.off }

// visible is the range [first, last) of messages at least partly on screen.
func (v *ChatView) visible() (first, last int) {
	tops := v.lay.tops
	if len(tops) != len(v.msgs) { // not laid out yet
		return 0, 0
	}
	top := v.scroll.off - v.pad()
	first = sort.Search(len(tops), func(i int) bool { return tops[i]+v.lay.cache[v.msgs[i].ID].box.Height > top })
	last = sort.Search(len(tops), func(i int) bool { return tops[i] >= top+v.view })
	return first, last
}

// lastFull is the newest message wholly on screen (else the newest partly on screen; -1 for none):
// where focus rests when the canvas gains it with nothing focused, so gaining focus never scrolls.
func (v *ChatView) lastFull() int {
	first, last := v.visible()
	for i := last - 1; i >= first; i-- {
		if y := v.screenY(i); y >= 0 && y+v.lay.cache[v.msgs[i].ID].box.Height <= v.view {
			return i
		}
	}
	return last - 1
}

// hit is the message whose bubble is at canvas point (x, y), -1 for none.
func (v *ChatView) hit(x, y int) int {
	first, last := v.visible()
	for i := first; i < last; i++ {
		b := v.lay.cache[v.msgs[i].ID]
		if top := v.screenY(i); y >= top && y < top+b.box.Height && x >= b.box.X && x < b.box.X+b.box.Width || in(b.reacts, x, y-top) {
			return i
		}
	}
	return -1
}

// settle acts on what the view now shows: asks for the previous page near the top, for the media of
// images in sight, and makes thumbnails of downloaded images in sight. Never called while painting:
// the handlers may change the messages.
func (v *ChatView) settle() {
	if v.chat == "" || len(v.lay.tops) != len(v.msgs) {
		return
	}
	if v.onLoadPrevious != nil && shouldLoadPrevious(v.scroll.off, v.canvas.IntFrom96DPI(loadAheadPx), v.loading, v.exhausted) {
		v.loading = true
		v.onLoadPrevious() // may answer right away
	}
	first, last := v.visible()
	for _, m := range slices.Clone(v.msgs[first:last]) {
		fetch, thumb := onSight(m)
		if fetch && v.onNeedMedia != nil && fetchOnSight(m.ID, v.autoFetch, v.requested) {
			v.onNeedMedia(m)
		}
		if _, done := v.thumbFiles[m.ID]; thumb && !done && !v.thumbBusy[m.ID] {
			v.makeThumb(m.ID, m.MediaPath)
		}
		if v.onNeedLinkPreview != nil && needLinkPreviewOnSight(m, v.linkPreviews, v.linkRequested) {
			v.linkRequested[m.ID] = true
			v.onNeedLinkPreview(m)
		}
	}
}

// needLinkPreviewOnSight reports whether visible message m should trigger a lazy preview request.
func needLinkPreviewOnSight(m store.Message, enabled bool, requested map[string]bool) bool {
	if !enabled || requested[m.ID] {
		return false
	}
	if m.Type != "" && m.Type != "text" {
		return false
	}
	if m.LinkTitle != "" || m.LinkDesc != "" || len(m.LinkThumb) > 0 {
		return false
	}
	return linkify.FirstURL(m.Body) != ""
}

// onSight is what a message coming into view asks for: its download when it is a photo or a sticker
// not fetched yet (small files; video waits for a click), or the thumbnail of its downloaded
// picture, sticker or video.
func onSight(m store.Message) (fetch, thumb bool) {
	switch m.Type {
	case "image", "sticker":
		return m.MediaPath == "", m.MediaPath != ""
	case "video":
		return false, m.MediaPath != ""
	}
	return false, false
}

// flatten paints img over bg in place: a sticker's transparent parts take the bubble's colour.
func flatten(img *image.RGBA, bg walk.Color) {
	out := image.NewRGBA(img.Bounds())
	draw.Draw(out, out.Bounds(), image.NewUniform(color.RGBA{R: bg.R(), G: bg.G(), B: bg.B(), A: 0xff}), image.Point{}, draw.Src)
	draw.Draw(out, out.Bounds(), img, img.Bounds().Min, draw.Over)
	copy(img.Pix, out.Pix)
}

// circleCrop paints bg over img outside the largest centred circle, with a one-pixel soft edge.
func circleCrop(img *image.RGBA, bg walk.Color) {
	b := img.Bounds()
	cx, cy := float64(b.Min.X+b.Max.X)/2, float64(b.Min.Y+b.Max.Y)/2
	r := float64(min(b.Dx(), b.Dy())) / 2
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			d := math.Hypot(float64(x)+0.5-cx, float64(y)+0.5-cy)
			out := min(max(d-r+0.5, 0), 1) // 0 inside, 1 outside, blended across the edge
			if out == 0 {
				continue
			}
			p := img.PixOffset(x, y)
			for i, c := range [3]uint8{bg.R(), bg.G(), bg.B()} {
				img.Pix[p+i] = uint8(float64(img.Pix[p+i])*(1-out) + float64(c)*out + 0.5)
			}
			img.Pix[p+3] = 0xff
		}
	}
}

// makeThumb has the cache make a downloaded image's thumbnail off the UI thread (it decodes the
// full image) and repaints with it.
func (v *ChatView) makeThumb(id, path string) {
	if v.cache == nil {
		v.thumbFiles[id] = ""
		return
	}
	v.thumbBusy[id] = true
	gen := v.gen
	go func() {
		thumbSlot <- struct{}{}
		thumb, err := v.cache.Thumbnail(path)
		<-thumbSlot
		v.canvas.Synchronize(func() {
			if gen != v.gen || v.canvas.IsDisposed() {
				return
			}
			delete(v.thumbBusy, id)
			if err != nil && !errors.Is(err, media.ErrNoThumbnail) {
				logErr("thumbnail of message "+id, err)
			}
			v.thumbFiles[id] = thumb // "" on failure: the embedded preview stays
			logErr("chat repaint", v.canvas.Invalidate())
		})
	}()
}

// thumbFor is message m's thumbnail scaled to w x h: the cached thumbnail of its download, else its
// embedded preview; nil when there is neither. Only visible bubbles ask, and the decoded bitmaps are
// kept in a small LRU.
func (v *ChatView) thumbFor(m *store.Message, preview bool, w, h int) *walk.Bitmap {
	src := v.thumbFiles[m.ID]
	if t, ok := v.bitmaps.get(m.ID); ok && t.src == src && t.w == w && t.h == h {
		return t.bmp
	}
	if src == "" && !preview {
		return nil
	}
	img, err := v.decodeThumb(m, src, w, h)
	var bmp *walk.Bitmap
	if err == nil && m.Type == "sticker" {
		flatten(img, theme.Color(bubbleColor(v.pal, m.FromMe)))
	}
	if info, _ := parseMedia(m); err == nil && info.note {
		circleCrop(img, theme.Color(bubbleColor(v.pal, m.FromMe)))
	}
	if err == nil {
		bmp, err = walk.NewBitmapFromImageForDPI(img, v.canvas.DPI())
	}
	logErr("thumbnail of message "+m.ID, err)
	v.bitmaps.put(m.ID, thumbBitmap{bmp: bmp, src: src, w: w, h: h})
	return bmp
}

func (v *ChatView) decodeThumb(m *store.Message, src string, w, h int) (*image.RGBA, error) {
	if src != "" {
		f, err := os.Open(src)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		return coverImage(f, w, h)
	}
	info, err := parseMedia(m)
	if err != nil {
		return nil, err
	}
	return coverImage(bytes.NewReader(info.preview), w, h)
}

// linkThumbFor returns message m's decoded link preview thumbnail scaled to w x h, or schedules
// decoding off the UI thread and repaints once ready.
func (v *ChatView) linkThumbFor(m *store.Message, w, h int) *walk.Bitmap {
	if len(m.LinkThumb) == 0 || w <= 0 || h <= 0 {
		return nil
	}
	if t, ok := v.linkBitmaps.get(m.ID); ok && t.w == w && t.h == h {
		return t.bmp
	}
	if v.linkThumbBusy[m.ID] {
		return nil
	}
	id := m.ID // m points into v.msgs, which an upsert may shift before the decode ends
	v.linkThumbBusy[id] = true
	gen := v.gen
	raw := slices.Clone(m.LinkThumb)
	go func() {
		thumbSlot <- struct{}{}
		img, err := coverImage(bytes.NewReader(raw), w, h)
		<-thumbSlot
		v.canvas.Synchronize(func() {
			if gen != v.gen || v.canvas.IsDisposed() {
				return
			}
			if i := v.index(id); i < 0 || !bytes.Equal(v.msgs[i].LinkThumb, raw) {
				return // the preview changed while decoding; the new one is decoded on its own
			}
			delete(v.linkThumbBusy, id)
			var bmp *walk.Bitmap
			if err == nil {
				bmp, err = walk.NewBitmapFromImageForDPI(img, v.canvas.DPI())
			}
			logErr("link thumbnail of message "+id, err)
			v.linkBitmaps.put(id, thumbBitmap{bmp: bmp, w: w, h: h})
			logErr("chat repaint", v.canvas.Invalidate())
		})
	}()
	return nil
}

// decodeCapped decodes a JPEG or PNG after reading its size: one of more than limit pixels is
// refused undecoded, so a hostile file cannot make the decoder allocate gigabytes.
func decodeCapped(r io.ReadSeeker, limit int) (image.Image, error) {
	cfg, _, err := image.DecodeConfig(r)
	if err != nil {
		return nil, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > limit/cfg.Height {
		return nil, fmt.Errorf("ui: refusing to decode a %dx%d image: %w", cfg.Width, cfg.Height, media.ErrImageTooLarge)
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	src, _, err := image.Decode(r)
	return src, err
}

// decodeFull decodes a cached photo or sticker at full size, as decodeCapped does for thumbnails;
// one of more than maxFullPixels is refused with media.ErrImageTooLarge.
func decodeFull(path string) (*image.RGBA, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	src, err := decodeCapped(f, maxFullPixels)
	if err != nil && strings.EqualFold(filepath.Ext(path), ".webp") {
		if first, ferr := firstWebPFrame(path); ferr == nil {
			return first, nil // an animated sticker, or a still one x/image/webp refuses
		}
	}
	if err != nil {
		return nil, err
	}
	if rgba, ok := src.(*image.RGBA); ok {
		return rgba, nil
	}
	dst := image.NewRGBA(src.Bounds())
	draw.Draw(dst, dst.Bounds(), src, src.Bounds().Min, draw.Src)
	return dst, nil
}

// coverImage decodes a small JPEG or PNG and scales it to cover w x h, centre-cropped, so only a
// box-sized image outlives the call.
func coverImage(r io.ReadSeeker, w, h int) (*image.RGBA, error) {
	src, err := decodeCapped(r, maxPreviewPixels)
	if err != nil {
		return nil, err
	}
	sb := src.Bounds()
	if sw, sh := sb.Dx(), sb.Dy(); sw*h > sh*w {
		cw := max(1, sh*w/h)
		sb.Min.X += (sw - cw) / 2
		sb.Max.X = sb.Min.X + cw
	} else {
		ch := max(1, sw*h/w)
		sb.Min.Y += (sh - ch) / 2
		sb.Max.Y = sb.Min.Y + ch
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.ApproxBiLinear.Scale(dst, dst.Bounds(), src, sb, draw.Src, nil)
	return dst, nil
}

func (v *ChatView) setFocus(i int) {
	v.focus = v.msgs[i].ID
	logErr("chat repaint", v.canvas.Invalidate())
	announce(v.canvas, "Messages with "+v.title(), v.describe(i))
}

// focusOn moves the focus to message i and scrolls it into view.
func (v *ChatView) focusOn(i int) {
	v.setFocus(i)
	v.scroll.scrollTo(scrollIntoView(v.scroll.off, v.lay.tops[i], v.lay.cache[v.msgs[i].ID].box.Height, v.view))
}

// describe is message i for screen readers: sender, content, time and delivery state.
func (v *ChatView) describe(i int) string {
	m, b := &v.msgs[i], v.lay.cache[v.msgs[i].ID]
	who := v.senderOf(*m)
	text, spans, muted := bubbleText(m, b.info, v.dir)
	if !muted {
		text, _, _, _, _ = formatBubbleText(text, spans) // read the words, not *bold*'s stars
	}
	switch b.kind {
	case kindImage:
		what := "Photo"
		if m.Type == "sticker" {
			what = "Sticker"
		}
		if b.album > 0 {
			what = plural(b.album, "photo", "photos")
		}
		text = strings.TrimSpace(what + " " + text)
	case kindCard:
		title, sub := cardLabels(m, b.info)
		text = strings.Join(slices.DeleteFunc([]string{title, sub, text}, func(s string) bool { return s == "" }), ", ")
	}
	if b.quotedSender != "" {
		text = "in reply to " + b.quotedSender + ", " + b.quotedSnippet + ": " + text
	}
	item := who + ": " + text + ", " + clock(m.Timestamp)
	if m.FromMe && m.Status != "" {
		item += ", " + m.Status
	}
	if b.reactText != "" {
		item += ", reactions " + b.reactText
	}
	return item
}

// senderOf names who sent m: "You", the member in a group, else the chat's other party.
func (v *ChatView) senderOf(m store.Message) string {
	switch {
	case m.FromMe:
		return "You"
	case v.lay.group:
		return v.lay.sender(m.SenderJID)
	}
	return v.title()
}

func (v *ChatView) key(k walk.Key) bool {
	v.jumping = "" // any key or click calls a jump still paging back off
	mods := walk.ModifiersDown()
	switch {
	case k == walk.KeyC && mods == walk.ModControl:
		return v.copySelection() || v.copyPicked()
	case k == walk.KeyR && mods == walk.ModControl:
		v.replyFocused()
		return true
	case k == walk.KeyEscape: // only while there is a selection or picks (takeEscape)
		v.setSel(textMark{}, textMark{})
		v.setPicks(nil)
		v.pickAnchor = ""
		return true
	}
	i := v.focusIndex()
	if mods == walk.ModShift && (k == walk.KeyUp || k == walk.KeyDown) && i >= 0 {
		next := max(0, min(len(v.msgs)-1, i+1))
		if k == walk.KeyUp {
			next = max(0, i-1)
		}
		v.pickRange(i, next)
		v.focusOn(next)
		return true
	}
	if k == walk.KeyReturn || k == walk.KeySpace {
		if i >= 0 {
			v.activate(v.msgs[i], true)
		}
		return true
	}
	first, last := v.visible()
	next, ok := navigate(i, len(v.lay.tops), max(1, last-first-1), k, false)
	for d := cmp.Compare(next, i); ok && d != 0 && next >= 0 && next < len(v.msgs) && v.lay.cache[v.msgs[next].ID].hidden; {
		if next += d; next < 0 || next >= len(v.msgs) { // an album last: stay
			next = i
		}
	}
	if ok && next >= 0 {
		v.focusOn(next)
	}
	return ok
}

func dragThresholdX() int { return max(4, int(win.GetSystemMetrics(win.SM_CXDRAG))) }
func dragThresholdY() int { return max(4, int(win.GetSystemMetrics(win.SM_CYDRAG))) }

func (v *ChatView) mouseDown(x, y int, b walk.MouseButton) {
	if b != walk.LeftButton || v.scroll.press(x, y) {
		return
	}
	v.jumping = ""
	v.pressSpan = spanPress{}
	// resolve the message against the view the user saw, then take focus, then act on it
	i, prev := v.hit(x, y), v.focusIndex()
	if i >= 0 {
		v.setFocus(i)
	}
	focusOn(v.canvas)
	mods := walk.ModifiersDown()
	if i >= 0 && mods == 0 {
		b, top := v.lay.cache[v.msgs[i].ID], v.screenY(i)
		r := b.chevron(scaler(v.canvas.DPI()))
		if !in(r, x, y-top) {
			r = b.reacts
		}
		if in(r, x, y-top) { // after this press: the popup runs its own loop
			pt := win.POINT{X: int32(r.X), Y: int32(top + r.Y + r.Height)}
			win.ClientToScreen(v.canvas.Handle(), &pt)
			v.canvas.Synchronize(func() { v.openMessagePopup(i, walk.Point{X: int(pt.X), Y: int(pt.Y)}) })
			return
		}
	}
	switch {
	case i >= 0 && mods == walk.ModControl:
		v.setSel(textMark{}, textMark{})
		v.togglePick(v.msgs[i].ID)
		v.pickAnchor = v.msgs[i].ID
		return
	case i >= 0 && mods == walk.ModShift:
		v.pickRange(max(prev, 0), i)
		return
	}
	v.setPicks(nil)
	v.pickAnchor = ""
	if i < 0 {
		v.setSel(textMark{}, textMark{})
		return
	}
	m, now := v.msgs[i], time.Now()
	ms, _, _ := getDoubleClickTime.Call()
	n := 1
	if m.ID == v.lastClickID && now.Sub(v.lastClickAt) <= time.Duration(ms)*time.Millisecond {
		n = v.clicks + 1
	}
	v.lastClickID, v.lastClickAt, v.clicks = m.ID, now, n
	bub := v.lay.cache[m.ID]
	if bub.kind == kindSystem && isSecuritySystemNotice(m.Body) && n == 1 && mods == 0 {
		v.setSel(textMark{}, textMark{})
		v.openSecurityPopup(m)
		return
	}
	if m.Type == "revoked" && hasDeletedOriginal(m) && n == 1 && mods == 0 {
		v.setSel(textMark{}, textMark{})
		pt := win.POINT{X: int32(x), Y: int32(y)}
		win.ClientToScreen(v.canvas.Handle(), &pt)
		v.openDeletedOriginalPopup(m, walk.Point{X: int(pt.X), Y: int(pt.Y)})
		return
	}
	if n == 1 && mods == 0 {
		ry := y - v.screenY(i)
		for _, act := range bub.actions {
			if in(act.rect, x, ry) {
				v.setSel(textMark{}, textMark{})
				v.runBubbleAction(m, bub.info, act, walk.Point{X: x, Y: y})
				return
			}
		}
		for _, pr := range bub.pollRows {
			if in(pr.rect, x, ry) {
				v.setSel(textMark{}, textMark{})
				v.openActionCardPopup(m)
				return
			}
		}
	}
	if in(bub.quotedBox, x, y-v.screenY(i)) {
		v.setSel(textMark{}, textMark{})
		if m.QuotedID != "" {
			v.jumpToMessage(m.QuotedID)
		}
		return
	}
	if n == 1 && mods == 0 && in(bub.linkCard, x, y-v.screenY(i)) && bub.linkTargetURL != "" {
		v.setSel(textMark{}, textMark{})
		v.pressSpan.beginCard(m.ID, bub, x, y-v.screenY(i))
		return
	}
	// a press on text selects, so a double-click on a caption picks a word and leaves the media be
	if t := v.lay.cache[m.ID].text; len(v.selText(i)) > 0 && x >= t.X && x < t.X+t.Width && y >= v.screenY(i)+t.Y && y < v.screenY(i)+t.Y+t.Height {
		v.pressText(x, y, n)
		return
	}
	v.setSel(textMark{}, textMark{})
	if n == 2 {
		v.lastClickID = ""        // a third click starts over
		if bub.kind == kindText { // on its text the double-click picks a word, on media it opens
			v.triggerReply(m)
			return
		}
	}
	if v.cancelClick(i, x, y-v.screenY(i), n, mods) {
		return
	}
	if bub.album > 0 {
		album := slices.Clone(v.msgs[i : i+bub.album])
		k, all, ok := albumHit(bub, x, y-v.screenY(i), v.canvas.DPI(), albumMissing(album))
		switch {
		case all:
			for _, am := range album {
				if needsDownload(am) && v.onNeedMedia != nil {
					v.onNeedMedia(am)
				}
			}
			return
		case ok:
			m = album[k]
		}
	}
	v.activate(m, clickOpens(m.Type, v.lay.cache[m.ID], x, y-v.screenY(i), n, mods, v.dragging))
}

// cancelClick cancels the downloads under a single plain press at (x, y) (y from the bubble's top) on
// message i: on the picture or card of downloading media, or on an album's download pill while any
// of its photos downloads. It reports whether it did.
func (v *ChatView) cancelClick(i, x, y, n int, mods walk.Modifiers) bool {
	b := v.lay.cache[v.msgs[i].ID]
	if v.onCancelMedia == nil || n != 1 || mods != 0 || v.dragging {
		return false
	}
	group := v.msgs[i : i+1]
	if b.album > 0 {
		group = v.msgs[i:min(i+b.album, len(v.msgs))]
		if _, all, _ := albumHit(b, x, y, v.canvas.DPI(), albumMissing(group)); !all {
			return false
		}
	} else if !in(b.thumb, x, y) && !in(b.card, x, y) {
		return false
	}
	if _, ok := downloadOf(group, v.downloading); !ok {
		return false
	}
	for _, m := range slices.Clone(group) {
		if _, dl := v.downloading[m.ID]; dl {
			v.onCancelMedia(m)
		}
	}
	return true
}

// clickOpens reports whether the nth press in a row at (x, y) (y from the bubble's top) opens a
// message, as Enter does. On the picture or card of a photo, sticker or video the first plain press
// does (not one ending a drag), and the second of a double-click must not open it again; elsewhere,
// and for documents and audio, the double-click does. Picks and text keep their own gestures.
func isActionCard(typ string) bool {
	return typ == "contact" || typ == "group_invite" || typ == "location" || typ == "poll" ||
		typ == "call" || typ == "event" || typ == "product" || typ == "order"
}

func isClickableCard(typ string) bool {
	return isActionCard(typ) && typ != "call"
}

func clickOpens(typ string, b bubble, x, y, n int, mods walk.Modifiers, dragged bool) bool {
	if (typ == "image" || typ == "sticker" || typ == "video" || isClickableCard(typ)) && (in(b.thumb, x, y) || in(b.card, x, y)) {
		return n == 1 && mods == 0 && !dragged
	}
	return n == 2
}

// pressText starts a selection for the nth press in a row on text at (x, y): the first sets the
// anchor of a drag, the second selects the word under the pointer, the third the message's text.
func (v *ChatView) pressText(x, y, n int) {
	p := v.posAt(x, y, n == 2)
	id, units := v.msgs[p.msg].ID, v.selText(p.msg)
	a, b := p.off, p.off
	switch n {
	case 1:
		v.dragging, v.drag = true, walk.Point{X: x, Y: y}
		ms := &gdiMeasurer{dpi: v.canvas.DPI(), cdpi: v.cdpi}
		v.pressSpan.beginSpan(id, v.lay.cache[id], v.lay.lineH, ms, x, y-v.screenY(p.msg))
		logErr("chat hit test", ms.close())
	case 2:
		a, b = wordAt(units, p.off)
	default:
		a, b = 0, len(units)
		v.lastClickID = "" // the next press starts over
	}
	v.setSel(textMark{id, a}, textMark{id, b})
}

func (v *ChatView) mouseMove(x, y int, b walk.MouseButton) {
	hover := ""
	if i := v.hit(x, y); i >= 0 {
		hover = v.msgs[i].ID
	}
	if hover != v.hover {
		v.hover = hover
		logErr("chat repaint", v.canvas.Invalidate())
	}
	if b&walk.LeftButton == 0 { // released where the canvas didn't hear it
		v.dragging = false
		v.pressSpan = spanPress{}
		return
	}
	if v.pressSpan.active {
		i := v.index(v.pressSpan.msgID)
		if i < 0 {
			v.pressSpan = spanPress{}
		} else if !v.pressSpan.moved(x, y-v.screenY(i), dragThresholdX(), dragThresholdY()) {
			return // keep link/phone click candidate clean until pointer crosses drag threshold
		}
	}
	if !v.dragging {
		return
	}
	v.drag = walk.Point{X: x, Y: y}
	v.extend()
	if y < 0 || y >= v.view {
		v.armScroll()
	}
}

func (v *ChatView) mouseUp(x, y int, b walk.MouseButton) {
	if b != walk.LeftButton {
		return
	}
	v.dragging = false
	if !v.pressSpan.active {
		return
	}
	msgID := v.pressSpan.msgID
	i := v.hit(x, y)
	if i < 0 || v.msgs[i].ID != msgID {
		v.pressSpan = spanPress{}
		return
	}
	_, _, hasSel := v.selection()
	ms := &gdiMeasurer{dpi: v.canvas.DPI(), cdpi: v.cdpi}
	target, ok := v.pressSpan.finish(v.lay.cache[msgID], v.lay.lineH, ms, x, y-v.screenY(i), dragThresholdX(), dragThresholdY(), hasSel)
	logErr("chat hit test", ms.close())
	if !ok {
		return
	}
	pt := win.POINT{X: int32(x), Y: int32(y)}
	win.ClientToScreen(v.canvas.Handle(), &pt)
	v.showSpanPopup(target, walk.Point{X: int(pt.X), Y: int(pt.Y)})
}

func dispatchUI(sameThread bool, sync func(func()), fn func()) {
	if sameThread || sync == nil {
		fn()
		return
	}
	sync(fn)
}

func runOnUI(w *walk.CustomWidget, fn func()) {
	if w == nil {
		fn()
		return
	}
	if w.IsDisposed() {
		return
	}
	h := w.Handle()
	dispatchUI(h != 0 && win.GetWindowThreadProcessId(h, nil) == windows.GetCurrentThreadId(), w.Synchronize, fn)
}

func (v *ChatView) showSpanPopup(target spanTarget, screenPt walk.Point) {
	var model *linkPopupModel
	if target.kind == linkify.SpanURL {
		model = newLinkPopupModel(target.raw)
	} else {
		model = newPhonePopupModel(target.raw)
	}
	it, ok := v.runPopup(model, screenPt, func(lp *linkPopup) {
		if target.kind == linkify.SpanURL {
			if code, ok := whatsapp.ExtractGroupInviteCode(target.raw); ok && v.onPreviewGroupLink != nil {
				v.onPreviewGroupLink(code, func(p whatsapp.GroupPreview, err error) {
					runOnUI(v.canvas, func() {
						lp.updateLinkGroupPreview(code, p, err)
					})
				})
			}
			return
		}
		if v.onCheckPhone != nil {
			v.onCheckPhone(target.raw, func(registered bool, display, jid string) {
				runOnUI(v.canvas, func() {
					lp.updatePhoneCheck(registered, display, jid)
				})
			})
		} else {
			lp.updatePhoneCheck(false, "", "")
		}
	})
	if ok {
		v.spanAction(it)
	}
}

// runPopup shows a popup of model at screen point pt until it closes and returns the item picked;
// started, when not nil, gets the popup before it shows.
func (v *ChatView) runPopup(model *linkPopupModel, pt walk.Point, started func(*linkPopup)) (popupItem, bool) {
	v.DismissPopup()
	owner := v.canvas.Form()
	if owner == nil {
		return popupItem{}, false
	}
	var cur *linkPopup
	it, ok := runMenu(owner, v.pal, model, pt, func(lp *linkPopup) {
		v.activePopup, cur = lp, lp
		if started != nil {
			started(lp)
		}
	})
	if v.activePopup == cur {
		v.activePopup = nil
	}
	return it, ok
}

// spanAction does what a link or phone popup item says.
func (v *ChatView) spanAction(it popupItem) {
	switch it.action {
	case popupOpenLink:
		if v.onOpenLink != nil {
			v.onOpenLink(it.url)
		}
	case popupCopyLink:
		v.toClipboard(it.url)
	case popupChatWith:
		if v.onOpenPhoneChat != nil {
			v.onOpenPhoneChat(it.jid, it.display)
		}
	case popupCopyPhone, popupCopyCoords:
		v.toClipboard(it.raw)
	case popupJoinGroup:
		if v.onJoinGroupLink != nil && it.raw != "" {
			v.onJoinGroupLink(it.raw, it.display)
		}
	}
}

// extend moves the selection's caret to the text under the dragging pointer.
func (v *ChatView) extend() { v.setSel(v.selA, v.mark(v.posAt(v.drag.X, v.drag.Y, false))) }

// armScroll schedules an auto-scroll tick unless one is pending: the timer lives only while a drag
// is past an edge.
func (v *ChatView) armScroll() {
	if !v.ticking {
		v.ticking = true
		time.AfterFunc(autoScrollTick, func() { v.canvas.Synchronize(v.autoScroll) })
	}
}

// autoScroll scrolls towards a pointer dragged past the top or bottom edge, faster the further out
// it is, extends the selection and goes on until the pointer is back or the button is released.
func (v *ChatView) autoScroll() {
	v.ticking = false
	if v.canvas.IsDisposed() || !v.dragging {
		return
	}
	if h, _, _ := getCapture.Call(); win.HWND(h) != v.canvas.Handle() { // the drag ended unheard (capture taken)
		v.dragging = false
		return
	}
	if d := min(v.drag.Y, 0) + max(v.drag.Y-v.view+1, 0); d != 0 {
		v.scroll.scrollTo(v.scroll.off + d)
		v.extend()
		v.armScroll()
	}
}

// posAt is the text position at canvas point (x, y), or the nearest one: in the last message whose
// top is at or above y (the first above all), the start of its text above the text or when it has
// none to select, the end below it, else the boundary nearest to x on the line at y, or with under
// the character under x.
func (v *ChatView) posAt(x, y int, under bool) textPos {
	i := max(0, sort.Search(len(v.lay.tops), func(i int) bool { return v.screenY(i) > y })-1)
	m := &v.msgs[i]
	b := v.lay.cache[m.ID]
	top := v.screenY(i) + b.text.Y
	switch {
	case len(selectableUnits(m, b)) == 0 || y < top:
		return textPos{i, 0}
	case y >= top+len(b.lines)*v.lay.lineH:
		return textPos{i, len(b.units)}
	}
	li := (y - top) / v.lay.lineH
	ln := b.lines[li]
	ms := &gdiMeasurer{dpi: v.canvas.DPI(), cdpi: v.cdpi}
	adv := lineAdv(ms, b.units[ln.start:ln.end], lineStyles(b, ln), 0) // notices, in italics, are not selectable
	logErr("chat hit test", ms.close())
	x -= b.text.X + lineIndent(b.indents, li)
	if under { // the unit whose right edge is past x; past the line's end, its last
		return textPos{i, ln.start + min(sort.Search(len(adv), func(j int) bool { return adv[j] > x }), max(0, len(adv)-1))}
	}
	return textPos{i, ln.start + hitOffset(adv, x)}
}

func (v *ChatView) mark(p textPos) textMark { return textMark{v.msgs[p.msg].ID, p.off} }

// selText is the selectable text of message i (selectableUnits).
func (v *ChatView) selText(i int) []uint16 {
	return selectableUnits(&v.msgs[i], v.lay.cache[v.msgs[i].ID])
}

// setSel sets the selection's anchor and caret, repainting on a change.
func (v *ChatView) setSel(a, b textMark) {
	if a != v.selA || b != v.selB {
		v.selA, v.selB = a, b
		logErr("chat repaint", v.canvas.Invalidate())
	}
}

// selection is the selected text's ends in text order; ok is false when nothing is selected (both
// ends are then at message -1 or at one place).
func (v *ChatView) selection() (from, to textPos, ok bool) {
	from, to = orderPos(textPos{v.index(v.selA.id), v.selA.off}, textPos{v.index(v.selB.id), v.selB.off})
	return from, to, from.msg >= 0 && from != to
}

// selectionText is the selected text as Ctrl+C copies it, "" when there is none.
func (v *ChatView) selectionText() string {
	from, to, ok := v.selection()
	if !ok {
		return ""
	}
	texts := make([][]uint16, to.msg+1)
	for i := from.msg; i <= to.msg; i++ {
		texts[i] = v.selText(i)
	}
	return selectedText(texts, from, to)
}

// rangeBetween is msgs[a..b] in chat order, whichever of a and b comes first.
func rangeBetween(msgs []store.Message, a, b int) []store.Message {
	return msgs[max(0, min(a, b)) : min(len(msgs)-1, max(a, b))+1]
}

// pickRange picks the messages from the pick anchor (set to message from when there is none) to
// message to, so a run of Shift+arrows grows the range and reversing shrinks it.
func (v *ChatView) pickRange(from, to int) {
	if v.index(v.pickAnchor) < 0 {
		v.pickAnchor = v.msgs[from].ID
	}
	v.setPicks(rangeBetween(v.msgs, v.index(v.pickAnchor), to))
}

// setPicks makes msgs the picked messages (none for nil) and repaints on a change. Picking drops
// the text selection, which Ctrl+C would otherwise copy first.
func (v *ChatView) setPicks(msgs []store.Message) {
	if len(msgs) > 0 {
		v.setSel(textMark{}, textMark{})
	}
	if len(msgs) == len(v.picked) && !slices.ContainsFunc(msgs, func(m store.Message) bool { return !v.picked[m.ID] }) {
		return
	}
	clear(v.picked)
	for _, m := range msgs {
		v.picked[m.ID] = true
	}
	logErr("chat repaint", errors.Join(v.header.Invalidate(), v.canvas.Invalidate()))
}

// togglePick picks message id, or unpicks it when it is picked.
func (v *ChatView) togglePick(id string) {
	var msgs []store.Message
	for _, m := range v.msgs {
		if v.picked[m.ID] != (m.ID == id) { // the picked ones, with id flipped
			msgs = append(msgs, m)
		}
	}
	v.setPicks(msgs)
}

// copyPicked copies the picked messages, else the focused one, and reports whether there was any text
// to copy. Ctrl+C tries it after the selected text.
func (v *ChatView) copyPicked() bool {
	var msgs []store.Message
	for _, m := range v.msgs {
		if v.picked[m.ID] {
			msgs = append(msgs, m)
		}
	}
	if i := v.focusIndex(); len(msgs) == 0 && i >= 0 {
		msgs = v.msgs[i : i+1]
	}
	text := copyMessages(msgs, v.senderOf, time.Local, v.dir)
	return text != "" && v.toClipboard(text)
}

// forwardTargets is what forwarding from m's popup sends: the picked messages that can be
// forwarded, oldest first, when m is picked, else m alone if it can be; none without OnForward.
func (v *ChatView) forwardTargets(m store.Message) []store.Message {
	if v.onForward == nil {
		return nil
	}
	if !v.picked[m.ID] {
		if v.forwardable(m) {
			return []store.Message{m}
		}
		return nil
	}
	var msgs []store.Message
	for _, p := range v.msgs {
		if v.picked[p.ID] && v.forwardable(p) {
			msgs = append(msgs, p)
		}
	}
	return msgs
}

// quickReactions are the message popup's one-click emoji, as WhatsApp offers them.
var quickReactions = []string{"👍", "❤️", "😂", "😮", "😢", "🙏"}

// msgActs says which of a message's own actions its popup offers.
type msgActs struct {
	revocable bool // "Delete for everyone"
	editable  bool // "Edit"
	forward   int  // how many messages "Forward" sends; 0 hides it
	file      bool // its file is downloaded: "Show in folder", "Save as…" (and "Copy file name")
}

// messagePopupModel is the popup of message m, laid out as b: the reaction bar, the message's own
// actions (those of acts among them), those of the links and phone numbers in its text, the
// deletes, then who reacted (sender names one).
func messagePopupModel(m store.Message, b bubble, sender func(jid string) string, acts msgActs) *linkPopupModel {
	pm := &linkPopupModel{items: []popupItem{{action: popupReply, icon: icons.IconReply, label: "Reply"}}}
	switch {
	case acts.forward == 1:
		pm.items = append(pm.items, popupItem{action: popupForward, icon: icons.IconForward, label: "Forward"})
	case acts.forward > 1:
		pm.items = append(pm.items, popupItem{action: popupForward, icon: icons.IconForward, label: fmt.Sprintf("Forward %d messages", acts.forward)})
	}
	if acts.editable {
		pm.items = append(pm.items, popupItem{action: popupEdit, icon: icons.IconEdit, label: "Edit"})
	}
	pm.items = append(pm.items,
		popupItem{action: popupCopy, icon: icons.IconCopy, label: "Copy"},
		popupItem{action: popupSelect, icon: icons.IconCheck, label: "Select"})
	if acts.file {
		pm.items = append(pm.items, popupItem{action: popupShowInFolder, icon: icons.IconFolder, label: "Show in folder"},
			popupItem{action: popupSaveAs, icon: icons.IconDownload, label: "Save as…"})
		if b.info.name != "" {
			pm.items = append(pm.items, popupItem{action: popupCopyFileName, icon: icons.IconCopy, label: "Copy file name", raw: b.info.name})
		}
	}
	if b.kind != kindSystem && m.Type != "revoked" {
		pm.bar, pm.own = quickReactions, ownReaction(&m)
		pm.items = append(pm.items, popupItem{action: popupReact, icon: icons.IconEmoji, label: "React"})
	}
	if hasDeletedOriginal(m) {
		pm.items = append(pm.items, popupItem{action: popupViewOriginal, icon: icons.IconExternal, label: "View original"})
	}
	urls, phones := messageLinkPhoneSpans(b)
	for _, u := range urls {
		open, cp := "Open link", "Copy link"
		if len(urls) > 1 {
			short := shortMenuLabel(u, 36)
			open, cp = "Open "+short, "Copy "+short
		}
		pm.items = append(pm.items, popupItem{action: popupOpenLink, icon: icons.IconExternal, label: open, url: u},
			popupItem{action: popupCopyLink, icon: icons.IconCopy, label: cp, url: u})
	}
	for _, ph := range phones {
		pm.items = append(pm.items, popupItem{action: popupPhoneActions, icon: icons.IconChat, label: "Phone actions: " + ph, raw: ph},
			popupItem{action: popupCopyPhone, icon: icons.IconCopy, label: "Copy " + ph, raw: ph})
	}
	for _, code := range extractCodeTokens(m.Body) {
		pm.items = append(pm.items, popupItem{action: popupCopyCoords, icon: icons.IconCopy, label: "Copy " + code, raw: code})
	}
	if b.kind != kindSystem {
		pm.items = append(pm.items, popupItem{action: popupDeleteForMe, icon: icons.IconTrash, label: "Delete for me"})
	}
	if acts.revocable {
		pm.items = append(pm.items, popupItem{action: popupDeleteForAll, icon: icons.IconTrash, label: "Delete for everyone"})
	}
	// shortcut: lists the first reactorsMax only; a dialog of its own would show a big group's all
	const reactorsMax = 12
	for k, r := range m.Reactions {
		label := r.Emoji + "  You"
		if user, _, _ := strings.Cut(r.SenderJID, "@"); user != m.AccountID {
			label = r.Emoji + "  " + sender(r.SenderJID)
		}
		if k == reactorsMax {
			label = fmt.Sprintf("and %d more", len(m.Reactions)-k)
		}
		pm.items = append(pm.items, popupItem{action: popupInfo, label: label, disabled: true})
		if k == reactorsMax {
			break
		}
	}
	return pm
}

// messageLinkPhoneSpans returns unique detected URLs and phone numbers on bubble b (capped for menus).
func messageLinkPhoneSpans(b bubble) (urls, phones []string) {
	const maxItems = 5
	addUnique := func(dst []string, val string) []string {
		if val == "" || len(dst) >= maxItems || slices.Contains(dst, val) {
			return dst
		}
		return append(dst, val)
	}
	for _, sp := range b.linkSpans {
		urls = addUnique(urls, string(utf16.Decode(b.units[sp[0]:sp[1]])))
	}
	urls = addUnique(urls, b.linkTargetURL)
	for _, sp := range b.phoneSpans {
		phones = addUnique(phones, string(utf16.Decode(b.units[sp[0]:sp[1]])))
	}
	return urls, phones
}

// extractCodeTokens returns up to maxItems short unique backtick code spans (e.g. OTPs) from body.
func extractCodeTokens(body string) []string {
	const maxItems = 5
	var out []string
	for len(out) < maxItems {
		lo := strings.IndexByte(body, '`')
		if lo < 0 {
			break
		}
		rest := body[lo+1:]
		hi := strings.IndexByte(rest, '`')
		if hi < 0 {
			break
		}
		tok := strings.TrimSpace(rest[:hi])
		body = rest[hi+1:]
		if tok == "" || strings.ContainsAny(tok, "\r\n") || len([]rune(tok)) > 32 || slices.Contains(out, tok) {
			continue
		}
		out = append(out, tok)
	}
	return out
}

func shortMenuLabel(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:max(1, maxRunes-1)]) + "…"
}

// openMessagePopup focuses message i, drops picks and a selection that don't include it, and shows
// its popup at screen point pt.
func (v *ChatView) openMessagePopup(i int, pt walk.Point) {
	if i < 0 || i >= len(v.msgs) {
		return // the messages changed before a deferred open ran
	}
	v.setFocus(i)
	focusOn(v.canvas)
	if from, to, ok := v.selection(); !ok || i < from.msg || i > to.msg {
		v.setSel(textMark{}, textMark{})
	}
	m := v.msgs[i]
	if !v.picked[m.ID] {
		v.setPicks(nil)
	}
	fwd := v.forwardTargets(m)
	acts := msgActs{
		revocable: v.revocable != nil && v.revocable(m),
		editable:  v.onEdit != nil && v.editable(m) && len(v.picked) <= 1,
		forward:   len(fwd),
		file:      v.onShowInFolder != nil && !isActionCard(m.Type) && !needsDownload(m),
	}
	it, ok := v.runPopup(messagePopupModel(m, v.lay.cache[m.ID], v.lay.sender, acts), pt, nil)
	if !ok {
		return
	}
	react := func(emoji string) {
		if emoji == ownReaction(&m) {
			emoji = "" // the same one again takes it back
		}
		if v.onReact != nil {
			v.onReact(m, emoji)
		}
	}
	switch it.action {
	case popupReply:
		v.triggerReply(m)
	case popupCopy:
		_ = v.copySelection() || v.copyPicked()
	case popupSelect:
		if !v.picked[m.ID] {
			v.togglePick(m.ID)
			v.pickAnchor = m.ID
		}
	case popupReact:
		if v.pickEmoji != nil {
			if e, ok := v.pickEmoji(); ok {
				react(e)
			}
		}
	case popupReactWith:
		react(it.raw)
	case popupForward:
		v.setPicks(nil)
		v.onForward(fwd)
	case popupEdit:
		v.onEdit(m)
	case popupShowInFolder:
		v.onShowInFolder(m.MediaPath)
	case popupSaveAs:
		name := cmp.Or(v.lay.cache[m.ID].info.name, "Wisp "+time.Unix(m.Timestamp, 0).Format("2006-01-02 15.04.05")+filepath.Ext(m.MediaPath))
		saveCopyAs(v.Form(), v.pal, m.MediaPath, name, func() bool { return false })
	case popupCopyFileName:
		v.toClipboard(it.raw)
	case popupDeleteForMe, popupDeleteForAll:
		if v.onDelete != nil {
			v.onDelete(m, it.action == popupDeleteForAll)
		}
	case popupPhoneActions:
		v.showSpanPopup(spanTarget{kind: linkify.SpanPhone, raw: it.raw}, pt)
	case popupViewOriginal:
		v.openDeletedOriginalPopup(m, pt)
	default:
		v.spanAction(it)
	}
}

// menuAt opens the message popup for a context-menu request at screen point (x, y): at the pointer
// over a message, at the focused message from the keyboard (x and y are -1). The native menu never
// opens.
func (v *ChatView) menuAt(x, y int32) (int32, int32, bool) {
	h := v.canvas.Handle()
	pt := win.POINT{X: x, Y: y}
	i := v.focusIndex()
	if x == -1 && y == -1 {
		if i < 0 {
			return 0, 0, false
		}
		b := v.lay.cache[v.msgs[i].ID].box
		pt = win.POINT{X: int32(b.X + b.Width/2), Y: int32(max(0, min(v.view-1, v.screenY(i)+b.Height/2)))}
		win.ClientToScreen(h, &pt)
	} else {
		win.ScreenToClient(h, &pt)
		if i = v.hit(int(pt.X), int(pt.Y)); i < 0 {
			return 0, 0, false
		}
		pt = win.POINT{X: x, Y: y}
	}
	v.openMessagePopup(i, walk.Point{X: int(pt.X), Y: int(pt.Y)})
	return 0, 0, false
}

// copySelection puts the selected text on the clipboard and reports whether there was any to copy.
// Ctrl+C tries it first.
func (v *ChatView) copySelection() bool {
	text := v.selectionText()
	return text != "" && v.toClipboard(text)
}

// toClipboard replaces the clipboard's content with text, flashing a notice when that fails. It
// returns true: the key was handled either way.
func (v *ChatView) toClipboard(text string) bool {
	cb := walk.Clipboard()
	err := cb.Clear() // SetText alone leaves the last copy's other formats (HTML, ANSI text) behind
	if err == nil {
		err = cb.SetText(text)
	}
	if err != nil {
		logErr("copy", err) // the error only, never the text
		v.flash("Couldn't copy")
	}
	return true
}

// flash shows s in the header for two seconds.
func (v *ChatView) flash(s string) {
	v.notice = s
	v.noticeGen++
	gen := v.noticeGen
	logErr("chat header repaint", v.header.Invalidate())
	time.AfterFunc(2*time.Second, func() {
		v.header.Synchronize(func() {
			if gen == v.noticeGen && !v.header.IsDisposed() {
				v.notice = ""
				logErr("chat header repaint", v.header.Invalidate())
			}
		})
	})
}

// activate acts on a media message: opens it when open (OnOpenMedia decides about the download),
// else asks for its download when it has none.
func (v *ChatView) activate(m store.Message, open bool) {
	b := v.lay.cache[m.ID]
	switch {
	case b.kind == kindSystem:
		if open && isSecuritySystemNotice(m.Body) {
			v.openSecurityPopup(m)
		}
	case b.kind == kindText:
		if open && m.Type == "revoked" && hasDeletedOriginal(m) {
			v.openDeletedOriginalPopup(m, v.actionCardAnchor(m.ID))
		}
	case isClickableCard(m.Type):
		if open {
			v.openActionCardPopup(m)
		}
	case b.info.rich != nil:
		if open && len(b.actions) > 0 {
			act := b.actions[0]
			v.runBubbleAction(m, b.info, act, walk.Point{X: act.rect.X, Y: v.screenY(v.index(m.ID)) + act.rect.Y + act.rect.Height})
		}
	case isActionCard(m.Type):
	case open && v.onOpenMedia != nil:
		v.onOpenMedia(m)
	case needsDownload(m) && v.onNeedMedia != nil:
		v.onNeedMedia(m)
	}
}

// needsDownload reports whether m's media must be downloaded before it can be shown or opened: it
// never was, or its file is gone (Clear Cache, or deleted by hand).
func needsDownload(m store.Message) bool {
	return !isActionCard(m.Type) && (m.MediaPath == "" || media.Missing(m.MediaPath))
}

func (v *ChatView) actionCardAnchor(id string) walk.Point {
	i := v.index(id)
	if i < 0 {
		return walk.Point{}
	}
	b := v.lay.cache[id]
	x, yOff := b.card.X, b.card.Y+b.card.Height
	if b.card.Width == 0 {
		x, yOff = b.box.X, b.box.Height
	}
	pt := win.POINT{X: int32(x), Y: int32(v.screenY(i) + yOff)}
	win.ClientToScreen(v.canvas.Handle(), &pt)
	return walk.Point{X: int(pt.X), Y: int(pt.Y)}
}

func (v *ChatView) openDeletedOriginalPopup(m store.Message, pt walk.Point) {
	if !hasDeletedOriginal(m) {
		return
	}
	fileExists := m.DeletedOriginalPath != "" && !media.Missing(m.DeletedOriginalPath)
	it, picked := v.runPopup(newDeletedOriginalPopupModel(m, fileExists), pt, nil)
	if !picked {
		return
	}
	switch it.action {
	case popupOpenDeletedFile:
		if v.onOpenMedia != nil {
			orig := m
			orig.Type = cmp.Or(m.DeletedOriginalType, orig.Type)
			orig.Body = m.DeletedOriginalBody
			orig.MediaPath = m.DeletedOriginalPath
			v.onOpenMedia(orig)
		}
	case popupShowDeletedInFolder:
		if v.onShowInFolder != nil && m.DeletedOriginalPath != "" {
			v.onShowInFolder(m.DeletedOriginalPath)
		}
	default:
		v.spanAction(it)
		if it.action == popupCopyCoords && it.raw != "" {
			v.flash("Copied")
		}
	}
}

func (v *ChatView) openSecurityPopup(m store.Message) {
	if !isSecuritySystemNotice(m.Body) {
		return
	}
	pt := v.actionCardAnchor(m.ID)
	if it, picked := v.runPopup(newSecurityInfoPopupModel(m.Body), pt, nil); picked {
		v.spanAction(it)
	}
}

func (v *ChatView) runBubbleAction(m store.Message, info mediaInfo, act bubbleAction, clientPt walk.Point) {
	pt := win.POINT{X: int32(clientPt.X), Y: int32(clientPt.Y)}
	win.ClientToScreen(v.canvas.Handle(), &pt)
	screenPt := walk.Point{X: int(pt.X), Y: int(pt.Y)}
	switch act.kind {
	case actionCardMenu:
		v.openActionCardPopup(m)
	case actionCopyText:
		if act.payload != "" && v.toClipboard(act.payload) {
			v.flash("Copied " + act.payload)
		}
	case actionOpenURL:
		v.showSpanPopup(spanTarget{kind: linkify.SpanURL, raw: act.payload}, screenPt)
	case actionPhoneCall:
		v.showSpanPopup(spanTarget{kind: linkify.SpanPhone, raw: act.payload}, screenPt)
	case actionListMenu:
		if info.rich == nil {
			return
		}
		if it, picked := v.runPopup(newListMenuPopupModel(*info.rich), screenPt, nil); picked {
			v.spanAction(it)
			if it.raw != "" {
				v.flash("Copied " + it.raw)
			}
		}
	case actionReplyChoice:
		if it, picked := v.runPopup(newQuickReplyPopupModel(act.label, act.payload), screenPt, nil); picked {
			v.spanAction(it)
			if it.raw != "" {
				v.flash("Copied " + it.raw)
			}
		}
	case actionInfoCard:
		title := cmp.Or(info.name, act.label)
		sub := cmp.Or(info.sub, act.payload)
		if it, picked := v.runPopup(newRichInfoPopupModel(title, sub, cmp.Or(act.payload, m.Body)), screenPt, nil); picked {
			v.spanAction(it)
			if it.raw != "" {
				v.flash("Copied")
			}
		}
	}
}

func (v *ChatView) openActionCardPopup(m store.Message) {
	if len(m.MediaMeta) == 0 {
		return
	}
	var pb waE2E.Message
	if proto.Unmarshal(m.MediaMeta, &pb) != nil {
		return
	}
	pt := v.actionCardAnchor(m.ID)
	switch m.Type {
	case "contact":
		model, phones := newContactPopupModel(whatsapp.ContactEntries(&pb))
		it, ok := v.runPopup(model, pt, func(lp *linkPopup) {
			for _, phone := range phones {
				p := phone
				if v.onCheckPhone != nil {
					v.onCheckPhone(p, func(registered bool, display, jid string) {
						runOnUI(v.canvas, func() {
							lp.updateContactPhoneCheck(p, registered, display, jid)
						})
					})
				} else {
					lp.updateContactPhoneCheck(p, false, "", "")
				}
			}
		})
		if ok {
			v.spanAction(it)
		}
	case "group_invite":
		gJID, code, name, _, exp, _, ok := whatsapp.GroupInviteDetails(&pb)
		if !ok {
			return
		}
		inviter := cmp.Or(m.WireSenderJID, m.SenderJID)
		model := newGroupInvitePopupModel(gJID, inviter, code, name, exp)
		it, picked := v.runPopup(model, pt, func(lp *linkPopup) {
			if v.onPreviewGroupInvite != nil {
				v.onPreviewGroupInvite(gJID, inviter, code, exp, func(gp whatsapp.GroupPreview, err error) {
					runOnUI(v.canvas, func() {
						lp.updateGroupInvitePreview(gp, err)
					})
				})
			}
		})
		if picked && it.action == popupJoinGroup && v.onJoinGroupInvite != nil {
			v.onJoinGroupInvite(it.jid, it.url, it.raw, it.exp, it.display)
		}
	case "location":
		lat, lon, _, _, u, _, _, ok := whatsapp.LocationCoords(&pb)
		if !ok {
			return
		}
		if it, picked := v.runPopup(newLocationPopupModel(lat, lon, u), pt, nil); picked {
			v.spanAction(it)
		}
	case "poll":
		question, selectable, tallies, ok := whatsapp.PollTallies(m, m.AccountID)
		if !ok {
			return
		}
		it, picked := v.runPopup(newPollPopupModel(m.ID, question, selectable, tallies), pt, nil)
		if picked && it.action == popupVotePoll && v.onVotePoll != nil {
			v.onVotePoll(m, togglePollSelection(tallies, selectable, it.raw))
		}
	case "event":
		_, _, _, _, joinURL, _, ok := whatsapp.EventDetails(&pb)
		if !ok {
			return
		}
		if it, picked := v.runPopup(newEventPopupModel(joinURL, m.Body), pt, nil); picked {
			v.spanAction(it)
		}
	case "product":
		_, _, _, _, rawURL, ok := whatsapp.ProductDetails(&pb)
		if !ok {
			return
		}
		if it, picked := v.runPopup(newProductPopupModel(rawURL, m.Body), pt, nil); picked {
			v.spanAction(it)
		}
	case "order":
		if it, picked := v.runPopup(newOrderPopupModel(m.Body), pt, nil); picked {
			v.spanAction(it)
		}
	}
}

func togglePollSelection(tallies []whatsapp.PollOptionTally, selectable int, picked string) []string {
	if selectable == 1 {
		for _, t := range tallies {
			if t.Name == picked && t.Voted {
				return nil
			}
		}
		return []string{picked}
	}
	var out []string
	found := false
	for _, t := range tallies {
		if t.Name == picked {
			found = true
			if !t.Voted {
				out = append(out, t.Name)
			}
		} else if t.Voted {
			out = append(out, t.Name)
		}
	}
	if !found {
		out = append(out, picked)
	}
	if selectable > 0 && len(out) > selectable {
		out = out[len(out)-selectable:]
	}
	return out
}

func (v *ChatView) headerKey(k walk.Key) bool {
	if k == walk.KeyReturn || k == walk.KeySpace {
		if v.onOpenInfo != nil && v.chat != "" {
			v.onOpenInfo()
			return true
		}
	}
	return false
}

func (v *ChatView) paintHeader(c *walk.Canvas, _ walk.Rectangle) error {
	dpi, b, p := v.header.DPI(), v.header.ClientBoundsPixels(), v.pal
	s := scaler(dpi)
	bg, err := brushFor(p.Header)
	if err != nil {
		return err
	}
	if err := c.FillRectanglePixels(bg, b); err != nil || v.chat == "" {
		return err
	}
	var errs []error
	if focusCues(v.header) {
		errs = append(errs, focusRect(c, b, s(2), p.Accent))
	}
	av := walk.Rectangle{X: s(16), Y: (b.Height - s(40)) / 2, Width: s(40), Height: s(40)}
	x := av.X + av.Width + s(14)
	name := walk.Rectangle{X: x, Width: b.Width - x - s(16), Height: b.Height}
	var sub string
	user, server, _ := strings.Cut(v.chat, "@")
	title := v.title()
	if server == "s.whatsapp.net" && title != "+"+user {
		sub = "+" + user
	}
	if v.notice != "" {
		sub = v.notice
	}
	if n := len(v.picked); n > 0 && v.notice == "" {
		sub = fmt.Sprintf("%d selected", n)
	}
	if sub != "" {
		name.Y, name.Height = b.Height/2-s(22), s(24)
	}
	errs = append(errs,
		drawAvatar(c, dpi, av, v.name, v.chat, 13),
		drawText(c, dpi, v.title(), 12, 0, theme.Color(p.Text), name, leftText),
		drawText(c, dpi, sub, 9, 0, theme.Color(p.TextSecondary), walk.Rectangle{X: x, Y: b.Height / 2, Width: name.Width, Height: s(20)}, leftText),
	)
	return errors.Join(errs...)
}

func (v *ChatView) paint(c *walk.Canvas, ub walk.Rectangle) error {
	if cd := c.DPI(); cd != v.cdpi { // measured with other fonts than this canvas draws with
		v.cdpi, v.lay.cache = cd, nil
	}
	err := v.relayout(false)
	p, s := v.pal, scaler(v.canvas.DPI())
	bg, berr := brushFor(p.ChatBg)
	if err = errors.Join(err, berr); err != nil {
		return err
	}
	if err := c.FillRectanglePixels(bg, ub); err != nil {
		return err
	}
	focused := focusCues(v.canvas)
	from, to, _ := v.selection()
	first, last := v.visible()
	for i := first; i < last; i++ {
		m, b, dy := &v.msgs[i], v.lay.cache[v.msgs[i].ID], v.screenY(i)
		if b.hidden || dy+b.height()+s(3) <= ub.Y || dy-s(3) >= ub.Y+ub.Height {
			continue
		}
		if v.picked[m.ID] || m.ID == v.glow {
			if err := v.paintPick(c, b, dy); err != nil {
				return err
			}
		}
		var sel textLine
		sel.start, sel.end = selSpan(from, to, i, selectableUnits(m, b))
		if err := v.paintBubble(c, m, b, dy, sel, v.msgs[i:i+b.album]); err != nil {
			return err
		}
		if r := b.chevron(s); m.ID == v.hover && r.Width > 0 {
			r.Y += dy
			if err := errors.Join(icons.FillRounded(c, r, s(4), theme.Color(bubbleColor(p, b.out))),
				icons.Draw(c, icons.IconChevronDown, r, theme.Color(p.TextSecondary))); err != nil {
				return err
			}
		}
		if focused && m.ID == v.focus {
			r := b.box
			r = walk.Rectangle{X: r.X - s(3), Y: dy - s(3), Width: r.Width + s(6), Height: b.height() + s(6)}
			if err := focusRect(c, r, s(2), p.Text); err != nil {
				return err
			}
		}
	}
	if t := v.scroll.thumb(); t.Height > 0 {
		return icons.Fill(c, t, theme.Color(p.TextSecondary))
	}
	return nil
}

// paintPick tints the row of picked message bubble b, its top at canvas y dy, with the selection
// colour and a 3 px accent bar at the left edge.
func (v *ChatView) paintPick(c *walk.Canvas, b bubble, dy int) error {
	s, w := scaler(v.canvas.DPI()), v.canvas.ClientBoundsPixels().Width
	tint, err := brushFor(v.pal.Selection)
	if err != nil {
		return err
	}
	bar, err := brushFor(v.pal.Accent)
	if err != nil {
		return err
	}
	row := walk.Rectangle{Y: dy - s(2), Width: w, Height: b.height() + s(4)}
	return errors.Join(c.FillRectanglePixels(tint, row), c.FillRectanglePixels(bar, walk.Rectangle{Width: s(3), Y: row.Y, Height: row.Height}))
}

var cardIcons = map[string]icons.Icon{
	"document": icons.IconDocument, "video": icons.IconVideo, "audio": icons.IconAudio, "sticker": icons.IconEmoji,
	"contact": icons.IconChat, "group_invite": icons.IconAdd, "location": icons.IconExternal, "poll": icons.IconSelectAll,
	"call": icons.IconPhone, "event": icons.IconCalendar, "product": icons.IconTag, "order": icons.IconTag,
}

func linkSpanColor(p theme.Palette) walk.Color {
	if isDark(p) {
		return theme.Color(p.TickRead)
	}
	return walk.RGB(0x02, 0x7e, 0xb5)
}

func phoneSpanColor(p theme.Palette) walk.Color {
	if isDark(p) {
		return theme.Color(p.Accent)
	}
	return walk.RGB(0x00, 0x80, 0x69)
}

const linkTextFormat = walk.TextLeft | walk.TextTop | walk.TextWordbreak | walk.TextEndEllipsis | walk.TextNoPrefix

// paintBubble paints message m's bubble b with its top at canvas y dy, the units sel of its text
// highlighted as selected; album holds an album's photos, m first.
func (v *ChatView) paintBubble(c *walk.Canvas, m *store.Message, b bubble, dy int, sel textLine, album []store.Message) error {
	dpi, p := v.canvas.DPI(), v.pal
	s := scaler(dpi)
	at := func(r walk.Rectangle) walk.Rectangle { r.Y += dy; return r }
	secondary := theme.Color(p.TextSecondary)
	if b.kind == kindSystem {
		if err := icons.FillRounded(c, at(b.box), s(bubbleRadius), theme.Color(p.Header)); err != nil {
			return err
		}
		if isSecuritySystemNotice(m.Body) {
			accent := theme.Color(p.Accent)
			tint := 0x1c000000 | uint32(accent.R())<<16 | uint32(accent.G())<<8 | uint32(accent.B())
			if err := icons.FillRoundedARGB(c, at(b.box), s(bubbleRadius), tint); err != nil {
				return err
			}
		}
		return drawText(c, dpi, m.Body, 9, 0, secondary, at(b.box), centerText)
	}
	if err := icons.FillRounded(c, at(b.box), s(bubbleRadius), theme.Color(bubbleColor(p, b.out))); err != nil {
		return err
	}
	var errs []error
	if b.avatar {
		avRect := walk.Rectangle{X: b.box.X - s(36), Y: dy, Width: s(28), Height: s(28)}
		errs = append(errs, drawAvatar(c, dpi, avRect, v.lay.sender(m.SenderJID), m.SenderJID, 9))
	}
	if b.named {
		errs = append(errs, drawText(c, dpi, v.lay.sender(m.SenderJID), namePt, walk.FontBold, avatarColor(m.SenderJID), at(b.name), leftText))
	}
	if b.fwd.Width > 0 {
		errs = append(errs, drawText(c, dpi, forwardedLabel, namePt, walk.FontItalic, theme.Color(p.TextSecondary), at(b.fwd), leftText))
	}
	if b.quotedBox.Width > 0 {
		q, accent := at(b.quotedBox), theme.Color(p.Accent)
		line := walk.Rectangle{X: q.X + s(quotePadL), Y: q.Y + s(3), Width: q.Width - s(quotePadL+quotePadR), Height: s(16)}
		bar, err := brushFor(p.Accent)
		errs = append(errs, err,
			icons.FillRoundedARGB(c, q, s(4), 0x26000000|uint32(accent.R())<<16|uint32(accent.G())<<8|uint32(accent.B())))
		if err == nil {
			errs = append(errs, c.FillRectanglePixels(bar, walk.Rectangle{X: q.X, Y: q.Y, Width: s(3), Height: q.Height}))
		}
		errs = append(errs, drawText(c, dpi, b.quotedSender, namePt, walk.FontBold, accent, line, leftText))
		line.Y += s(16)
		errs = append(errs, drawText(c, dpi, b.quotedSnippet, namePt, 0, secondary, line, leftText))
	}
	if len(album) > 0 {
		errs = append(errs, v.paintAlbum(c, at(b.thumb), b, album))
	} else if b.thumb.Width > 0 {
		r := at(b.thumb)
		playing := false
		if a := v.animFor(m, b.gifBadge, r); a != nil && a.pix != nil { // a sticker or GIF in motion
			errs = append(errs, blitFrame(c.HDC(), r, a.pix, a.w, a.h))
			playing = true
		} else if bmp := v.thumbFor(m, b.preview, r.Width, r.Height); bmp != nil {
			errs = append(errs, c.DrawImageStretchedPixels(bmp, r))
		} else {
			radius := s(4)
			if b.info.note {
				radius = r.Width / 2
			}
			errs = append(errs, icons.FillRounded(c, r, radius, theme.Color(p.ChatBg)))
			if _, dl := v.downloading[m.ID]; !b.play && m.MediaPath == "" && !dl {
				errs = append(errs, icons.Draw(c, icons.IconDownload, square(r.X+r.Width/2, r.Y+r.Height/2, s(36)), secondary))
			}
		}
		if pct, dl := v.downloading[m.ID]; dl {
			disc, white := square(r.X+r.Width/2, r.Y+r.Height/2, s(48)), walk.RGB(255, 255, 255)
			errs = append(errs, icons.FillARGB(c, disc, 0x99000000), v.downloadRing(c, inset(disc, s(4)), white, pct))
			if badge := (walk.Rectangle{X: disc.X - s(4), Y: disc.Y + disc.Height + s(6), Width: disc.Width + s(8), Height: s(18)}); pct >= 0 && badge.Y+badge.Height <= r.Y+r.Height {
				errs = append(errs, icons.FillRoundedARGB(c, badge, badge.Height/2, 0x99000000),
					drawText(c, dpi, strconv.Itoa(pct)+"%", 9, walk.FontBold, white, badge, centerText))
			}
		} else if b.play && !playing {
			disc := square(r.X+r.Width/2, r.Y+r.Height/2, s(40))
			errs = append(errs,
				icons.FillARGB(c, disc, 0x99000000),
				icons.Draw(c, icons.IconPlay, disc, walk.RGB(255, 255, 255)),
			)
		}
		if b.gifBadge {
			badge := walk.Rectangle{X: r.X + s(8), Y: r.Y + s(8), Width: s(28), Height: s(18)}
			errs = append(errs,
				icons.FillRoundedARGB(c, badge, s(4), 0x99000000),
				drawText(c, dpi, "GIF", 9, walk.FontBold, walk.RGB(255, 255, 255), badge, centerText),
			)
		}
	}
	if len(b.pollRows) > 0 {
		accent := theme.Color(p.Accent)
		errs = append(errs,
			drawText(c, dpi, b.pollTitle, bodyPt, walk.FontBold, theme.Color(p.Text), at(b.pollTitleRect), leftText),
			drawText(c, dpi, b.pollSub, metaPt, 0, secondary, at(b.pollSubRect), leftText))
		for _, pr := range b.pollRows {
			chk := at(pr.check)
			if pr.voted {
				if pr.single {
					errs = append(errs, icons.FillARGB(c, chk, 0xff000000|uint32(accent.R())<<16|uint32(accent.G())<<8|uint32(accent.B())))
				} else {
					errs = append(errs, icons.FillRounded(c, chk, s(4), accent))
				}
				errs = append(errs, icons.Draw(c, icons.IconCheck, inset(chk, s(2)), walk.RGB(255, 255, 255)))
			} else {
				rad := s(4)
				if pr.single {
					rad = chk.Width / 2
				}
				errs = append(errs,
					icons.FillRounded(c, chk, rad, secondary),
					icons.FillRounded(c, inset(chk, s(1)), max(1, rad-s(1)), theme.Color(bubbleColor(p, b.out))))
			}
			bar := at(pr.bar)
			cntW := 0
			if pr.count != "" {
				cntW = s(28)
				cntRect := walk.Rectangle{X: bar.X + bar.Width - cntW, Y: chk.Y, Width: cntW, Height: s(18)}
				errs = append(errs, drawText(c, dpi, pr.count, metaPt, walk.FontBold, secondary, cntRect, rightText))
			}
			lblRect := walk.Rectangle{X: bar.X, Y: chk.Y, Width: max(1, bar.Width-cntW-s(4)), Height: s(18)}
			errs = append(errs,
				drawText(c, dpi, pr.name, namePt, 0, theme.Color(p.Text), lblRect, leftText),
				icons.FillRounded(c, bar, bar.Height/2, theme.Color(p.ChatBg)))
			if pr.fillW > 0 {
				fill := walk.Rectangle{X: bar.X, Y: bar.Y, Width: pr.fillW, Height: bar.Height}
				errs = append(errs, icons.FillRounded(c, fill, fill.Height/2, accent))
			}
		}
	}
	if b.card.Width > 0 {
		card := at(b.card)
		isRichCard := m.Type == "text" && b.info.rich != nil && b.info.rich.CardTitle != ""
		icon, title, sub, dl := cardParts(card, dpi)
		if (!isActionCard(m.Type) && !isRichCard && m.MediaPath != "") || ((isActionCard(m.Type) || isRichCard) && !isClickableCard(m.Type)) { // no right-side button: labels take its room
			title.Width = card.X + card.Width - s(12) - title.X
			sub.Width = title.Width
		}
		name, size := cardLabels(m, b.info)
		pct, loading := v.downloading[m.ID]
		if loading && pct >= 0 {
			size = strings.TrimSuffix(fmt.Sprintf("%d%% · %s", pct, size), " · ")
		}
		cardIcon := cardIcons[m.Type]
		if m.Type == "call" && b.info.video {
			cardIcon = icons.IconVideo
		}
		if isRichCard {
			switch b.info.rich.CardIcon {
			case "tag":
				cardIcon = icons.IconTag
			case "chat":
				cardIcon = icons.IconChat
			case "audio":
				cardIcon = icons.IconAudio
			default:
				cardIcon = icons.IconDocument
			}
		}
		errs = append(errs, icons.FillRounded(c, card, s(6), theme.Color(p.ChatBg)))
		switch {
		case isActionCard(m.Type) && b.preview:
			if bmp := v.thumbFor(m, true, icon.Width, icon.Height); bmp != nil {
				errs = append(errs, c.DrawImageStretchedPixels(bmp, icon))
			} else {
				errs = append(errs, icons.Draw(c, cardIcon, icon, secondary))
			}
		case m.Type == "contact" && !strings.HasSuffix(name, " contacts"):
			errs = append(errs, drawAvatar(c, dpi, icon, name, m.ID, 10))
		case m.Type == "call" && b.info.callMissed:
			errs = append(errs,
				icons.FillARGB(c, icon, 0x28dc3545),
				icons.Draw(c, cardIcon, inset(icon, s(7)), walk.RGB(220, 53, 69)))
		case (m.Type == "event" || m.Type == "call") && b.info.eventTS > 0:
			t := time.Unix(b.info.eventTS, 0).Local()
			accent := theme.Color(p.Accent)
			headH := icon.Height * 38 / 100
			errs = append(errs,
				icons.FillRounded(c, icon, s(6), theme.Color(bubbleColor(p, b.out))),
				icons.FillRounded(c, walk.Rectangle{X: icon.X, Y: icon.Y, Width: icon.Width, Height: headH}, s(4), accent),
				drawText(c, dpi, strings.ToUpper(t.Format("Jan")), 7, walk.FontBold, walk.RGB(255, 255, 255), walk.Rectangle{X: icon.X, Y: icon.Y, Width: icon.Width, Height: headH}, centerText),
				drawText(c, dpi, t.Format("2"), 11, walk.FontBold, theme.Color(p.Text), walk.Rectangle{X: icon.X, Y: icon.Y + headH, Width: icon.Width, Height: icon.Height - headH}, centerText))
		default:
			errs = append(errs, icons.Draw(c, cardIcon, icon, secondary))
		}
		errs = append(errs,
			drawText(c, dpi, name, bodyPt, walk.FontBold, theme.Color(p.Text), title, leftText),
			drawText(c, dpi, size, metaPt, 0, secondary, sub, leftText))
		switch {
		case isClickableCard(m.Type):
			errs = append(errs, icons.Draw(c, icons.IconChevronRight, dl, secondary))
		case isActionCard(m.Type), isRichCard:
		case loading:
			errs = append(errs, v.downloadRing(c, dl, secondary, pct))
		case m.MediaPath == "":
			errs = append(errs, icons.Draw(c, icons.IconDownload, dl, secondary))
		}
	}
	if b.linkCard.Width > 0 {
		card := at(b.linkCard)
		cardTint := uint32(0x16000000)
		if isDark(p) {
			cardTint = 0x33000000
		}
		errs = append(errs, icons.FillRoundedARGB(c, card, s(6), cardTint))
		if b.linkThumb.Width > 0 {
			tr := at(b.linkThumb)
			if bmp := v.linkThumbFor(m, tr.Width, tr.Height); bmp != nil {
				errs = append(errs, c.DrawImageStretchedPixels(bmp, tr))
			} else {
				errs = append(errs, icons.FillRoundedARGB(c, tr, s(4), cardTint))
			}
		}
		if b.linkTitle.Width > 0 {
			errs = append(errs, drawText(c, dpi, b.linkTitleText, namePt, walk.FontBold, theme.Color(p.Text), at(b.linkTitle), linkTextFormat))
		}
		if b.linkDesc.Width > 0 {
			errs = append(errs, drawText(c, dpi, b.linkDescText, metaPt, 0, secondary, at(b.linkDesc), linkTextFormat))
		}
		if b.linkDomain.Width > 0 {
			errs = append(errs, drawText(c, dpi, b.linkDomainText, metaPt, 0, secondary, at(b.linkDomain), leftText))
		}
	}
	if b.text.Width > 0 {
		_, _, muted := bubbleText(m, b.info, v.dir)
		color, style := theme.Color(p.Text), walk.FontStyle(0)
		if muted {
			color, style = secondary, walk.FontItalic
		}
		r := at(b.text)
		r.Height = v.lay.lineH
		ms := &gdiMeasurer{dpi: dpi, cdpi: v.cdpi} // measures only lines with a selection or mentions
		left, s := r.X, scaler(dpi)
		for li, ln := range b.lines {
			lineUnits := b.units[ln.start:ln.end]
			r.X = left + lineIndent(b.indents, li)
			if ln.start < len(b.styles) && b.styles[ln.start]&fontQuote != 0 {
				errs = append(errs, fillBack(c, walk.Rectangle{X: left + s(1), Y: r.Y + s(2), Width: max(2, s(2)), Height: max(1, r.Height-s(4))}, secondary))
			}
			var adv []int
			getAdv := func() []int {
				if adv == nil {
					adv = lineAdv(ms, lineUnits, lineStyles(b, ln), style)
				}
				return adv
			}
			if styles := lineStyles(b, ln); slices.ContainsFunc(styles, func(st walk.FontStyle) bool { return st&fontCode != 0 }) {
				x := getAdv()
				for lo := 0; lo < len(styles); lo++ { // inline code's shaded boxes, under any selection
					if styles[lo]&fontCode == 0 {
						continue
					}
					hi := lo + 1
					for hi < len(styles) && styles[hi]&fontCode != 0 {
						hi++
					}
					box := walk.Rectangle{X: r.X + widthOf(x, 0, lo) - s(2), Y: r.Y + s(1), Width: widthOf(x, lo, hi) + s(4), Height: r.Height - s(2)}
					errs = append(errs, icons.FillRounded(c, box, s(3), theme.Color(p.ChatBg)))
					lo = hi
				}
			}
			if lo, hi := max(sel.start, ln.start)-ln.start, min(sel.end, ln.end)-ln.start; lo < hi {
				x := getAdv()
				hl, err := brushFor(p.Selection)
				if err == nil {
					err = c.FillRectanglePixels(hl, walk.Rectangle{X: r.X + widthOf(x, 0, lo), Y: r.Y, Width: widthOf(x, lo, hi), Height: r.Height})
				}
				errs = append(errs, err)
			}
			if len(b.mentions) == 0 && len(b.linkSpans) == 0 && len(b.phoneSpans) == 0 && b.styles == nil {
				errs = append(errs, drawText(c, dpi, string(utf16.Decode(lineUnits)), bodyPt, style, color, r, walk.TextSingleLine|walk.TextNoPrefix))
			} else { // runs of one colour (mentions, links, phones) and one style
				styles, x := lineStyles(b, ln), getAdv()
				linkCol, phoneCol := linkSpanColor(p), phoneSpanColor(p)
				look := func(u int) (walk.Color, walk.FontStyle) {
					col, st := color, style
					if styles != nil {
						st |= styles[u]
					}
					pos := ln.start + u
					for _, sp := range b.mentions {
						if pos >= sp[0] && pos < sp[1] {
							col = theme.Color(p.Accent)
						}
					}
					for _, sp := range b.linkSpans {
						if pos >= sp[0] && pos < sp[1] {
							col = linkCol
							st |= walk.FontUnderline
						}
					}
					for _, sp := range b.phoneSpans {
						if pos >= sp[0] && pos < sp[1] {
							col = phoneCol
							st |= walk.FontUnderline
						}
					}
					return col, st
				}
				for lo := 0; lo < len(lineUnits); {
					col, st := look(lo)
					hi := lo + 1
					for hi < len(lineUnits) {
						if c2, s2 := look(hi); c2 != col || s2 != st {
							break
						}
						hi++
					}
					seg := walk.Rectangle{X: r.X + widthOf(x, 0, lo), Y: r.Y, Width: widthOf(x, lo, hi), Height: r.Height}
					errs = append(errs, drawText(c, dpi, string(utf16.Decode(lineUnits[lo:hi])), bodyPt, st, col, seg, walk.TextSingleLine|walk.TextNoPrefix))
					lo = hi
				}
			}
			r.Y += r.Height
		}
		errs = append(errs, ms.close())
	}
	errs = append(errs, drawText(c, dpi, metaText(*m), metaPt, 0, secondary, at(b.time), rightText))
	if icon, color, ok := tickFor(p, m.Status); ok && b.ticks.Width > 0 {
		errs = append(errs, icons.Draw(c, icon, at(b.ticks), theme.Color(color)))
	}
	if len(b.actions) > 0 {
		accent := theme.Color(p.Accent)
		msAct := &gdiMeasurer{dpi: dpi, cdpi: v.cdpi}
		divBrush, divErr := brushFor(p.ChatBg)
		errs = append(errs, divErr)
		for _, act := range b.actions {
			r := at(act.rect)
			if divErr == nil {
				errs = append(errs, c.FillRectanglePixels(divBrush, walk.Rectangle{X: r.X + s(4), Y: r.Y, Width: max(1, r.Width-s(8)), Height: 1}))
				if r.X > b.box.X {
					errs = append(errs, c.FillRectanglePixels(divBrush, walk.Rectangle{X: r.X, Y: r.Y + s(4), Width: 1, Height: max(1, r.Height-s(8))}))
				}
			}
			icSz := s(14)
			tw, _ := msAct.measure(act.label, namePt, walk.FontBold, max(1, r.Width-icSz-s(16)))
			totalW := icSz + s(6) + tw
			sx := r.X + max(s(8), (r.Width-totalW)/2)
			icRect := walk.Rectangle{X: sx, Y: r.Y + (r.Height-icSz)/2, Width: icSz, Height: icSz}
			txtRect := walk.Rectangle{X: sx + icSz + s(6), Y: r.Y, Width: max(1, r.X+r.Width-s(8)-(sx+icSz+s(6))), Height: r.Height}
			errs = append(errs,
				icons.Draw(c, act.icon, icRect, accent),
				drawText(c, dpi, act.label, namePt, walk.FontBold, accent, txtRect, leftText))
		}
		errs = append(errs, msAct.close())
	}
	if b.reacts.Width > 0 { // a pill in the chat's colour ring, as if cut out of the bubble's edge
		r := at(b.reacts)
		ring := walk.Rectangle{X: r.X - s(2), Y: r.Y - s(2), Width: r.Width + s(4), Height: r.Height + s(4)}
		errs = append(errs,
			icons.FillRounded(c, ring, ring.Height/2, theme.Color(p.ChatBg)),
			icons.FillRounded(c, r, r.Height/2, theme.Color(bubbleColor(p, false))),
			drawText(c, dpi, b.reactText, namePt, 0, theme.Color(p.Text), r, centerText))
	}
	return errors.Join(errs...)
}

// gdiMeasurer measures text with the fonts drawText draws it with (pt scaled from the widget's DPI to
// the paint canvas's), on a memory canvas made on first use; close releases it. The first failure
// sticks and is returned by close.
type gdiMeasurer struct {
	dpi, cdpi int
	bmp       *walk.Bitmap
	c         *walk.Canvas
	err       error
}

// ready makes the canvas on first use and reports whether measuring can go on.
func (g *gdiMeasurer) ready() bool {
	if g.err == nil && g.c == nil {
		if g.bmp, g.err = walk.NewBitmapForDPI(walk.Size{Width: 1, Height: 1}, g.cdpi); g.err == nil {
			g.c, g.err = walk.NewCanvasFromImage(g.bmp)
		}
	}
	return g.err == nil
}

func (g *gdiMeasurer) measure(text string, pt int, style walk.FontStyle, maxW int) (int, int) {
	if text == "" || !g.ready() {
		return 0, 0
	}
	r, _, err := g.c.MeasureTextPixels(text, textFont(pt, style, g.dpi, g.cdpi), walk.Rectangle{Width: maxW, Height: 1 << 20}, msgFormat|walk.TextCalcRect)
	if err != nil {
		g.err = err
		return 0, 0
	}
	return r.Width, r.Height
}

// advances is the cumulative width of units after each unit (GetTextExtentExPointW), all zero on
// failure.
func (g *gdiMeasurer) advances(units []uint16, pt int, style walk.FontStyle) []int {
	x := make([]int, len(units))
	if len(units) == 0 || !g.ready() {
		return x
	}
	f := hfont(textFont(pt, style, g.dpi, g.cdpi), g.cdpi)
	if f == 0 {
		g.err = errors.New("ui: CreateFontIndirect failed")
		return x
	}
	defer win.DeleteObject(win.HGDIOBJ(f))
	hdc := g.c.HDC()
	defer win.SelectObject(hdc, win.SelectObject(hdc, win.HGDIOBJ(f)))
	dx := make([]int32, min(len(units), advChunk))
	var size win.SIZE
	for i := 0; i < len(units); {
		n := min(len(units)-i, advChunk)
		if i+n < len(units) && units[i+n-1] >= 0xd800 && units[i+n-1] < 0xdc00 {
			n-- // a surrogate pair stays in one call
		}
		if !win.GetTextExtentExPoint(hdc, &units[i], int32(n), 0, nil, &dx[0], &size) {
			g.err = errors.New("ui: GetTextExtentExPoint failed")
			return x
		}
		base := 0
		if i > 0 {
			base = x[i-1]
		}
		for j, d := range dx[:n] {
			x[i+j] = base + int(d)
		}
		i += n
	}
	return x
}

// advChunk is the most units advances measures in one call: GDI fails on text with emoji longer
// than about 43,000 units.
const advChunk = 1 << 14

// hfont makes the GDI font walk draws f with on a canvas at dpi, as walk's Font.createForDPI does
// (walk keeps its handles private); the caller deletes it.
func hfont(f *walk.Font, dpi int) win.HFONT {
	lf := win.LOGFONT{LfHeight: -win.MulDiv(int32(f.PointSize()), int32(dpi), 72), LfWeight: win.FW_NORMAL,
		LfCharSet: win.DEFAULT_CHARSET, LfOutPrecision: win.OUT_TT_PRECIS, LfClipPrecision: win.CLIP_DEFAULT_PRECIS,
		LfQuality: win.CLEARTYPE_QUALITY, LfPitchAndFamily: win.VARIABLE_PITCH | win.FF_SWISS}
	if f.Bold() {
		lf.LfWeight = win.FW_BOLD
	}
	if f.Italic() {
		lf.LfItalic = 1
	}
	copy(lf.LfFaceName[:len(lf.LfFaceName)-1], utf16.Encode([]rune(f.Family())))
	return win.CreateFontIndirect(&lf)
}

func (g *gdiMeasurer) close() error {
	if g.c != nil {
		g.c.Dispose()
	}
	if g.bmp != nil {
		g.bmp.Dispose()
	}
	return g.err
}

// canvasDPI is the DPI walk's buffered paint canvas reports: a memory DC's (the system DPI). paint
// corrects it should the canvas report another.
func canvasDPI() int {
	hdc := win.CreateCompatibleDC(0)
	if hdc == 0 {
		return 96
	}
	defer win.DeleteDC(hdc)
	return int(win.GetDeviceCaps(hdc, win.LOGPIXELSX))
}
