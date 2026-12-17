package ui

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unsafe"

	"github.com/lxn/walk"
	"github.com/lxn/win"

	"wa-go/internal/store"
	"wa-go/internal/theme"
	"wa-go/internal/ui/icons"
	"wa-go/internal/whatsapp"
)

const (
	popupRowH    = 34
	popupPadX    = 12
	popupPadY    = 4
	popupIconSz  = 16
	popupIconGap = 10
	popupMinW    = 210
	popupMaxW    = 340
	popupBarCell = 40 // an emoji of the message popup's reaction bar
	popupBarH    = 48 // the bar, its divider included
)

type popupAction int

const (
	popupOpenLink popupAction = iota
	popupCopyLink
	popupChecking
	popupChatWith
	popupCopyPhone
	popupPhoneActions // the phone popup for raw
	popupReply        // the message popup's own actions, on its message
	popupCopy
	popupSelect
	popupReact     // the emoji picker
	popupReactWith // react with the emoji in raw
	popupInfo      // a plain line (who reacted); always disabled
	popupArchive   // the chat list's archive / unarchive
	popupCut       // a text box's menu; it copies with popupCopy
	popupPaste
	popupSelectAll
	popupOpenApp // the tray icon's menu
	popupExit
	popupDeleteForMe // the message popup's deletes
	popupDeleteForAll
	popupForward // the message popup's forward (of the picked messages) and edit
	popupEdit
	popupShowInFolder // the message popup's file actions, on its downloaded file
	popupSaveAs
	popupCopyFileName
	popupJoinGroup // join a group from an invite message or chat.whatsapp.com link
	popupOpenGroup // open a group chat
	popupVotePoll  // toggle/cast vote for a poll option (raw = option name, jid = poll ID)
	popupCopyCoords
	popupViewOriginal        // inspect preserved original content of a deleted message
	popupOpenDeletedFile     // open preserved local media file of a deleted message
	popupShowDeletedInFolder // show preserved local media file in Explorer
)

type popupItem struct {
	action   popupAction
	icon     icons.Icon
	label    string
	disabled bool
	url      string
	raw      string
	jid      string
	display  string
	exp      int64
}

// linkPopupModel holds the action items and keyboard state of the link/phone popup.
// Pure Go so it is tested without a Win32 dialog.
type linkPopupModel struct {
	raw    string
	bar    []string // the message popup's quick reactions, its "+" after them; none for others
	own    string   // the user's reaction, marked in the bar
	items  []popupItem
	cur    int
	moved  bool
	closed bool
}

func newLinkPopupModel(url string) *linkPopupModel {
	if _, isGroup := whatsapp.ExtractGroupInviteCode(url); isGroup {
		return &linkPopupModel{
			raw: url,
			items: []popupItem{
				{action: popupChecking, icon: icons.IconAdd, label: "Checking group...", disabled: true, url: url},
				{action: popupOpenLink, icon: icons.IconExternal, label: "Open link", url: url},
				{action: popupCopyLink, icon: icons.IconCopy, label: "Copy link", url: url},
			},
			cur: 1,
		}
	}
	return &linkPopupModel{
		raw: url,
		items: []popupItem{
			{action: popupOpenLink, icon: icons.IconExternal, label: "Open link", url: url},
			{action: popupCopyLink, icon: icons.IconCopy, label: "Copy link", url: url},
		},
		cur: 0,
	}
}

func (m *linkPopupModel) applyLinkGroupPreview(code string, p whatsapp.GroupPreview, err error) bool {
	if m.closed {
		return false
	}
	if err != nil {
		m.items = slices.DeleteFunc(m.items, func(it popupItem) bool { return it.action == popupChecking })
		m.cur = m.firstEnabled()
		return true
	}
	label := "Join " + cmp.Or(p.Name, "group")
	if p.MemberCount > 0 {
		label = fmt.Sprintf("Join %s (%d)", cmp.Or(p.Name, "group"), p.MemberCount)
	}
	join := popupItem{
		action:  popupJoinGroup,
		icon:    icons.IconAdd,
		label:   label,
		raw:     code,
		jid:     p.JID,
		display: p.Name,
	}
	if len(m.items) > 0 && m.items[0].action == popupChecking {
		m.items[0] = join
	} else {
		m.items = slices.Insert(m.items, 0, join)
	}
	if !m.moved {
		m.cur = 0
	}
	return true
}

func newContactPopupModel(entries []whatsapp.ContactEntry) (*linkPopupModel, []string) {
	m := &linkPopupModel{}
	var phones []string
	for _, e := range entries {
		for _, p := range e.Phones {
			phones = append(phones, p)
			m.items = append(m.items,
				popupItem{action: popupChecking, icon: icons.IconChat, label: "Checking " + p + "...", disabled: true, raw: p, display: e.DisplayName},
				popupItem{action: popupCopyPhone, icon: icons.IconCopy, label: "Copy " + p, raw: p},
			)
		}
	}
	if len(m.items) == 0 {
		m.items = []popupItem{{action: popupInfo, icon: icons.IconChat, label: "No phone number in contact", disabled: true}}
	}
	m.cur = m.firstEnabled()
	return m, phones
}

func (m *linkPopupModel) applyContactPhoneCheck(raw string, registered bool, display, jid string) bool {
	if m.closed {
		return false
	}
	changed := false
	for i := 0; i < len(m.items); i++ {
		it := m.items[i]
		if it.action != popupChecking || it.raw != raw {
			continue
		}
		changed = true
		if registered && jid != "" {
			disp := cmp.Or(display, it.display, raw)
			m.items[i] = popupItem{
				action:  popupChatWith,
				icon:    icons.IconChat,
				label:   "Chat with " + disp,
				raw:     raw,
				jid:     jid,
				display: disp,
			}
		} else {
			m.items = slices.Delete(m.items, i, i+1)
			i--
		}
	}
	if changed && (!m.moved || m.cur < 0 || m.cur >= len(m.items) || m.items[m.cur].disabled) {
		m.cur = m.firstEnabled()
	}
	return changed
}

func newGroupInvitePopupModel(groupJID, inviterJID, code, name string, exp int64) *linkPopupModel {
	joinLabel := "Join " + cmp.Or(name, "group")
	return &linkPopupModel{
		raw: code,
		items: []popupItem{
			{action: popupChecking, icon: icons.IconChat, label: "Checking invite...", disabled: true},
			{action: popupJoinGroup, icon: icons.IconAdd, label: joinLabel, raw: code, jid: groupJID, url: inviterJID, display: name, exp: exp},
		},
		cur: 1,
	}
}

func (m *linkPopupModel) applyGroupInvitePreview(p whatsapp.GroupPreview, err error) bool {
	if m.closed {
		return false
	}
	if len(m.items) == 0 || m.items[0].action != popupChecking {
		return false
	}
	if err != nil {
		m.items[0] = popupItem{action: popupInfo, icon: icons.IconClose, label: "Invite expired or unavailable", disabled: true}
		for i := range m.items {
			if m.items[i].action == popupJoinGroup {
				m.items[i].disabled = true
			}
		}
		m.cur = m.firstEnabled()
		return true
	}
	info := cmp.Or(p.Name, "Group")
	if p.MemberCount > 0 {
		info = fmt.Sprintf("%s · %d members", info, p.MemberCount)
	}
	m.items[0] = popupItem{action: popupInfo, icon: icons.IconChat, label: info, disabled: true}
	for i := range m.items {
		if m.items[i].action == popupJoinGroup {
			if p.Name != "" {
				m.items[i].label = "Join " + p.Name
				m.items[i].display = p.Name
			}
			if p.JID != "" {
				m.items[i].jid = p.JID
			}
		}
	}
	return true
}

func newLocationPopupModel(lat, lon float64, url string) *linkPopupModel {
	var items []popupItem
	if url != "" {
		items = append(items,
			popupItem{action: popupOpenLink, icon: icons.IconExternal, label: "Open in Maps", url: url},
			popupItem{action: popupCopyLink, icon: icons.IconCopy, label: "Copy Maps link", url: url},
		)
	}
	if lat != 0 || lon != 0 {
		coords := fmt.Sprintf("%.6f, %.6f", lat, lon)
		items = append(items, popupItem{
			action: popupCopyCoords,
			icon:   icons.IconCopy,
			label:  fmt.Sprintf("Copy coordinates (%.5f, %.5f)", lat, lon),
			raw:    coords,
		})
	}
	if len(items) == 0 {
		items = append(items, popupItem{action: popupInfo, icon: icons.IconExternal, label: "No location coordinates", disabled: true})
	}
	m := &linkPopupModel{items: items}
	m.cur = m.firstEnabled()
	return m
}

func newPollPopupModel(pollID, question string, selectable int, tallies []whatsapp.PollOptionTally) *linkPopupModel {
	mode := "Select one or more"
	if selectable == 1 {
		mode = "Select one"
	}
	items := []popupItem{{
		action:   popupInfo,
		icon:     icons.IconSelectAll,
		label:    cmp.Or(question, "Poll") + " · " + mode,
		disabled: true,
	}}
	for _, t := range tallies {
		var ic icons.Icon
		if t.Voted {
			ic = icons.IconCheck
		}
		label := t.Name
		if t.Count > 0 {
			label = fmt.Sprintf("%s (%d)", t.Name, t.Count)
		}
		items = append(items, popupItem{
			action: popupVotePoll,
			icon:   ic,
			label:  label,
			raw:    t.Name,
			jid:    pollID,
		})
	}
	_ = selectable
	m := &linkPopupModel{items: items}
	m.cur = m.firstEnabled()
	return m
}

func newEventPopupModel(joinURL, summary string) *linkPopupModel {
	var items []popupItem
	if joinURL != "" {
		items = append(items,
			popupItem{action: popupOpenLink, icon: icons.IconExternal, label: "Open call link", url: joinURL},
			popupItem{action: popupCopyLink, icon: icons.IconCopy, label: "Copy call link", url: joinURL},
		)
	}
	if summary != "" {
		items = append(items, popupItem{action: popupCopyCoords, icon: icons.IconCopy, label: "Copy event details", raw: summary})
	}
	if len(items) == 0 {
		items = append(items, popupItem{action: popupInfo, icon: icons.IconCalendar, label: "No event links", disabled: true})
	}
	m := &linkPopupModel{items: items}
	m.cur = m.firstEnabled()
	return m
}

func newProductPopupModel(rawURL, summary string) *linkPopupModel {
	var items []popupItem
	if rawURL != "" {
		items = append(items,
			popupItem{action: popupOpenLink, icon: icons.IconExternal, label: "Open product link", url: rawURL},
			popupItem{action: popupCopyLink, icon: icons.IconCopy, label: "Copy product link", url: rawURL},
		)
	}
	if summary != "" {
		items = append(items, popupItem{action: popupCopyCoords, icon: icons.IconCopy, label: "Copy product details", raw: summary})
	}
	m := &linkPopupModel{items: items}
	m.cur = m.firstEnabled()
	return m
}

func newOrderPopupModel(summary string) *linkPopupModel {
	items := []popupItem{{action: popupCopyCoords, icon: icons.IconCopy, label: "Copy order details", raw: cmp.Or(summary, "Order")}}
	m := &linkPopupModel{items: items}
	m.cur = 0
	return m
}

func isSecuritySystemNotice(body string) bool {
	return strings.Contains(body, "Click to learn more.")
}

func newSecurityInfoPopupModel(body string) *linkPopupModel {
	var items []popupItem
	low := strings.ToLower(body)
	switch {
	case strings.Contains(low, "end-to-end encrypted") || strings.Contains(low, "verified"):
		items = []popupItem{
			{action: popupInfo, icon: icons.IconChat, label: "End-to-end encrypted chat", disabled: true},
			{action: popupInfo, label: "Messages stay between participants", disabled: true},
			{action: popupInfo, label: "Verify code on phone: Encryption", disabled: true},
		}
	default:
		items = []popupItem{
			{action: popupInfo, icon: icons.IconChat, label: "Security code updated on WhatsApp", disabled: true},
			{action: popupInfo, label: "Reinstall, new phone, or linked device", disabled: true},
			{action: popupInfo, label: "Verify in Contact Info > Encryption", disabled: true},
		}
	}
	items = append(items, popupItem{action: popupCopyCoords, icon: icons.IconCopy, label: "Copy notice", raw: body})
	m := &linkPopupModel{items: items}
	m.cur = m.firstEnabled()
	return m
}

func newListMenuPopupModel(rich whatsapp.RichTextDetails) *linkPopupModel {
	items := []popupItem{{
		action:   popupInfo,
		icon:     icons.IconSelectAll,
		label:    cmp.Or(rich.ListTitle, "Options"),
		disabled: true,
	}}
	for _, sec := range rich.ListSections {
		if sec.Title != "" {
			items = append(items, popupItem{action: popupInfo, label: sec.Title, disabled: true})
		}
		for _, row := range sec.Rows {
			lbl := row[0]
			if row[1] != "" {
				lbl += " — " + row[1]
			}
			items = append(items, popupItem{
				action: popupCopyCoords,
				icon:   icons.IconCheck,
				label:  lbl,
				raw:    row[0],
			})
		}
	}
	m := &linkPopupModel{items: items}
	m.cur = m.firstEnabled()
	return m
}

func newQuickReplyPopupModel(label, choice string) *linkPopupModel {
	items := []popupItem{
		{action: popupInfo, icon: icons.IconReply, label: "Quick reply: " + label, disabled: true},
		{action: popupCopyCoords, icon: icons.IconCopy, label: "Copy \"" + choice + "\"", raw: choice},
	}
	m := &linkPopupModel{items: items}
	m.cur = m.firstEnabled()
	return m
}

func newRichInfoPopupModel(title, sub, payload string) *linkPopupModel {
	var items []popupItem
	if title != "" {
		items = append(items, popupItem{action: popupInfo, icon: icons.IconChat, label: title, disabled: true})
	}
	if sub != "" {
		items = append(items, popupItem{action: popupInfo, label: sub, disabled: true})
	}
	items = append(items, popupItem{action: popupCopyCoords, icon: icons.IconCopy, label: "Copy details", raw: cmp.Or(payload, title, "Details")})
	m := &linkPopupModel{items: items}
	m.cur = m.firstEnabled()
	return m
}

func hasDeletedOriginal(m store.Message) bool {
	return m.Type == "revoked" && (m.DeletedOriginalType != "" || m.DeletedOriginalBody != "" || m.DeletedOriginalPath != "")
}

func deletedOriginalHeader(typ string) string {
	switch typ {
	case "", "text":
		return "Original deleted message"
	case "group_invite":
		return "Original deleted group invite"
	default:
		return "Original deleted " + typ
	}
}

func wrapMenuLines(s string, maxRunes, maxLines int) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	var out []string
	for _, para := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		para = strings.TrimSpace(para)
		if para == "" {
			continue
		}
		for len([]rune(para)) > maxRunes {
			r := []rune(para)
			cut := maxRunes
			for i := maxRunes; i > maxRunes/2; i-- {
				if r[i-1] == ' ' {
					cut = i - 1
					break
				}
			}
			out = append(out, strings.TrimSpace(string(r[:cut])))
			para = strings.TrimSpace(string(r[cut:]))
			if len(out) >= maxLines {
				return out
			}
		}
		if para != "" {
			out = append(out, para)
			if len(out) >= maxLines {
				return out
			}
		}
	}
	return out
}

func newDeletedOriginalPopupModel(m store.Message, fileExists bool) *linkPopupModel {
	items := []popupItem{{
		action:   popupInfo,
		icon:     icons.IconChat,
		label:    deletedOriginalHeader(m.DeletedOriginalType),
		disabled: true,
	}}
	for _, line := range wrapMenuLines(m.DeletedOriginalBody, 42, 6) {
		items = append(items, popupItem{action: popupInfo, label: line, disabled: true})
	}
	copyRaw := strings.TrimSpace(m.DeletedOriginalBody)
	if copyRaw == "" && m.DeletedOriginalType != "" {
		copyRaw = "[" + m.DeletedOriginalType + "]"
	}
	if copyRaw != "" {
		items = append(items, popupItem{action: popupCopyCoords, icon: icons.IconCopy, label: "Copy original", raw: copyRaw})
	}
	if fileExists && m.DeletedOriginalPath != "" {
		items = append(items,
			popupItem{action: popupOpenDeletedFile, icon: icons.IconExternal, label: "Open saved file", raw: m.DeletedOriginalPath},
			popupItem{action: popupShowDeletedInFolder, icon: icons.IconFolder, label: "Show in folder", raw: m.DeletedOriginalPath},
		)
	}
	pm := &linkPopupModel{items: items}
	pm.cur = pm.firstEnabled()
	return pm
}

func newPhonePopupModel(raw string) *linkPopupModel {
	return &linkPopupModel{
		raw: raw,
		items: []popupItem{
			{action: popupChecking, icon: icons.IconChat, label: "Checking WhatsApp...", disabled: true, raw: raw},
			{action: popupCopyPhone, icon: icons.IconCopy, label: "Copy phone number", raw: raw},
		},
		cur: 1,
	}
}

// applyPhoneCheck updates the phone popup when WhatsApp registration lookup finishes.
// Returns false when the popup was already closed (no-op).
func (m *linkPopupModel) applyPhoneCheck(registered bool, display, jid string) bool {
	if m.closed {
		return false
	}
	if registered && jid != "" {
		disp := cmp.Or(display, m.raw)
		chatItem := popupItem{
			action:  popupChatWith,
			icon:    icons.IconChat,
			label:   "Chat with " + disp,
			raw:     m.raw,
			jid:     jid,
			display: disp,
		}
		if len(m.items) > 0 && (m.items[0].action == popupChecking || m.items[0].action == popupChatWith) {
			m.items[0] = chatItem
		} else {
			m.items = slices.Insert(m.items, 0, chatItem)
		}
		if !m.moved || m.cur < 0 || m.cur >= len(m.items) || m.items[m.cur].disabled {
			m.cur = 0
		}
		return true
	}
	m.items = slices.DeleteFunc(m.items, func(it popupItem) bool { return it.action == popupChecking })
	m.cur = m.firstEnabled()
	return true
}

// barItem is what the bar's cell i picks: an emoji, or the picker for the "+" after them.
func (m *linkPopupModel) barItem(i int) (popupItem, bool) {
	switch {
	case i >= 0 && i < len(m.bar):
		return popupItem{action: popupReactWith, raw: m.bar[i]}, true
	case i == len(m.bar) && len(m.bar) > 0:
		return popupItem{action: popupReact}, true
	}
	return popupItem{}, false
}

func (m *linkPopupModel) firstEnabled() int {
	for i, it := range m.items {
		if !it.disabled {
			return i
		}
	}
	return -1
}

// move moves the keyboard selection among enabled items by delta (-1 or +1).
func (m *linkPopupModel) move(delta int) {
	if len(m.items) == 0 || delta == 0 {
		return
	}
	step := 1
	if delta < 0 {
		step = -1
	}
	for i := m.cur + step; i >= 0 && i < len(m.items); i += step {
		if !m.items[i].disabled {
			m.cur = i
			m.moved = true
			return
		}
	}
}

func (m *linkPopupModel) moveEnd(last bool) {
	if !last {
		for i := 0; i < len(m.items); i++ {
			if !m.items[i].disabled {
				m.cur = i
				m.moved = true
				return
			}
		}
		return
	}
	for i := len(m.items) - 1; i >= 0; i-- {
		if !m.items[i].disabled {
			m.cur = i
			m.moved = true
			return
		}
	}
}

func (m *linkPopupModel) activate() (popupItem, bool) {
	if m.cur < 0 || m.cur >= len(m.items) || m.items[m.cur].disabled {
		return popupItem{}, false
	}
	return m.items[m.cur], true
}

func (m *linkPopupModel) close() { m.closed = true }

// linkPopup is the borderless themed dialog showing link or phone actions.
type linkPopup struct {
	dlg    *walk.Dialog
	k      *kit
	list   *walk.CustomWidget
	model  *linkPopupModel
	hover  int
	hoverB int // hovered cell of the reaction bar, -1 for none
	esc    bool
	picked *popupItem
}

// barH is the height of the reaction bar in 1/96 inch, 0 without one.
func (lp *linkPopup) barH() int {
	if len(lp.model.bar) == 0 {
		return 0
	}
	return popupBarH
}

// barAt is the bar cell at (x, y), -1 for none.
func (lp *linkPopup) barAt(x, y int) int {
	s := scaler(lp.list.DPI())
	if y < 0 || y >= s(lp.barH()) || x < s(popupPadX) {
		return -1
	}
	if i := (x - s(popupPadX)) / s(popupBarCell); i <= len(lp.model.bar) {
		return i
	}
	return -1
}

func newLinkPopup(owner walk.Form, p theme.Palette, anchor walk.Point, m *linkPopupModel) (*linkPopup, error) {
	dlg, err := walk.NewDialogWithFixedSize(owner)
	if err != nil {
		return nil, err
	}
	hwnd := dlg.Handle()
	style := uint32(win.GetWindowLong(hwnd, win.GWL_STYLE))
	if win.SetWindowLong(hwnd, win.GWL_STYLE, int32(style&^(win.WS_CAPTION|win.WS_SYSMENU)|win.WS_POPUP)) == 0 ||
		!win.SetWindowPos(hwnd, 0, 0, 0, 0, 0, win.SWP_NOMOVE|win.SWP_NOSIZE|win.SWP_NOZORDER|win.SWP_FRAMECHANGED) {
		dlg.Dispose()
		return nil, errors.New("ui: making the link popup borderless failed")
	}

	lp := &linkPopup{
		dlg:   dlg,
		k:     &kit{pal: p},
		model:  m,
		hover:  -1,
		hoverB: -1,
	}

	cancel, err := walk.NewPushButton(dlg)
	if err == nil {
		cancel.SetVisible(false)
		cancel.Clicked().Attach(func() {
			lp.esc = true
			lp.model.close()
			dlg.Cancel()
		})
		err = errors.Join(
			dlg.SetCancelButton(cancel),
			setBg(dlg, p.TextSecondary),
			setBox(dlg, walk.NewVBoxLayout(), walk.Margins{HNear: 1, VNear: 1, HFar: 1, VFar: 1}),
		)
	}
	if err != nil {
		dlg.Dispose()
		return nil, err
	}

	w, h := lp.logicalSize()
	if err := dlg.SetMinMaxSize(walk.Size{Width: w, Height: h}, walk.Size{Width: w, Height: h}); err != nil {
		dlg.Dispose()
		return nil, err
	}

	cw, err := lp.k.control(dlg, walk.Size{}, walk.AccRoleMenuPopup, "Actions", lp.paint, lp.key, lp.hit)
	if err != nil {
		dlg.Dispose()
		return nil, err
	}
	lp.list = cw
	if err := fillRest(dlg, cw); err != nil {
		dlg.Dispose()
		return nil, err
	}
	cw.MouseMove().Attach(func(x, y int, _ walk.MouseButton) {
		h, hb := lp.rowAt(y), lp.barAt(x, y)
		if h >= 0 && lp.model.items[h].disabled {
			h = -1
		}
		if h != lp.hover || hb != lp.hoverB {
			lp.hover, lp.hoverB = h, hb
			logErr("link popup repaint", cw.Invalidate())
		}
	})

	dlg.Starting().Attach(func() {
		lp.reposition(owner.Handle(), anchor)
		focusOn(cw)
		win.EnableWindow(owner.Handle(), true)
	})
	dlg.Deactivating().Attach(func() {
		owner.Synchronize(func() {
			if !dlg.IsDisposed() && win.GetActiveWindow() == owner.Handle() {
				lp.model.close()
				dlg.Cancel()
			}
		})
	})
	dlg.Closing().Attach(func(_ *bool, _ walk.CloseReason) {
		lp.model.close()
	})
	dlg.SendMessage(win.WM_CHANGEUISTATE, win.UIS_INITIALIZE, 0)
	return lp, nil
}

func (lp *linkPopup) logicalSize() (int, int) {
	ms := &gdiMeasurer{dpi: 96, cdpi: 96}
	maxText := 0
	for _, it := range lp.model.items {
		tw, _ := ms.measure(it.label, bodyPt, 0, 1<<20)
		maxText = max(maxText, tw)
	}
	_ = ms.close()
	w := max(popupMinW, min(popupMaxW, 2*popupPadX+popupIconSz+popupIconGap+maxText+8))
	if len(lp.model.bar) > 0 {
		w = max(w, (len(lp.model.bar)+1)*popupBarCell+2*popupPadX+2)
	}
	h := max(1, len(lp.model.items))*popupRowH + 2*popupPadY + 2 + lp.barH()
	return w, h
}

func (lp *linkPopup) reposition(owner win.HWND, anchor walk.Point) {
	var mi win.MONITORINFO
	mi.CbSize = uint32(unsafe.Sizeof(mi))
	hMon := win.MonitorFromWindow(owner, win.MONITOR_DEFAULTTONEAREST)
	if !win.GetMonitorInfo(hMon, &mi) {
		return
	}
	wa := mi.RcWork
	work := walk.Rectangle{X: int(wa.Left), Y: int(wa.Top), Width: int(wa.Right - wa.Left), Height: int(wa.Bottom - wa.Top)}
	sz := lp.dlg.SizePixels()
	logErr("link popup position", lp.dlg.SetBoundsPixels(placePopupAtPoint(anchor, sz, work)))
}

// placePopupAtPoint positions a popup of size at screen pixel point pt, flipping left/up to stay inside work.
func placePopupAtPoint(pt walk.Point, size walk.Size, work walk.Rectangle) walk.Rectangle {
	r := walk.Rectangle{X: pt.X, Y: pt.Y, Width: size.Width, Height: size.Height}
	if r.X+r.Width > work.X+work.Width {
		r.X = pt.X - r.Width
	}
	if r.Y+r.Height > work.Y+work.Height {
		r.Y = pt.Y - r.Height
	}
	r.X = max(work.X, min(r.X, work.X+work.Width-r.Width))
	r.Y = max(work.Y, min(r.Y, work.Y+work.Height-r.Height))
	return r
}

func (lp *linkPopup) refresh() {
	if lp == nil || lp.model == nil || lp.model.closed || lp.dlg == nil || lp.dlg.IsDisposed() {
		return
	}
	w, h := lp.logicalSize()
	_ = lp.dlg.SetMinMaxSize(walk.Size{Width: w, Height: h}, walk.Size{Width: w, Height: h})
	b := lp.dlg.BoundsPixels()
	var mi win.MONITORINFO
	mi.CbSize = uint32(unsafe.Sizeof(mi))
	if win.GetMonitorInfo(win.MonitorFromWindow(lp.dlg.Handle(), win.MONITOR_DEFAULTTONEAREST), &mi) {
		wa := mi.RcWork
		work := walk.Rectangle{X: int(wa.Left), Y: int(wa.Top), Width: int(wa.Right - wa.Left), Height: int(wa.Bottom - wa.Top)}
		sz := walk.Size{Width: lp.dlg.IntFrom96DPI(w), Height: lp.dlg.IntFrom96DPI(h)}
		_ = lp.dlg.SetBoundsPixels(placePopupAtPoint(walk.Point{X: b.X, Y: b.Y}, sz, work))
	}
	if lp.list != nil && !lp.list.IsDisposed() {
		logErr("link popup repaint", lp.list.Invalidate())
		if lp.model.cur >= 0 && lp.model.cur < len(lp.model.items) {
			announce(lp.list, "Actions", lp.model.items[lp.model.cur].label)
		}
	}
}

func (lp *linkPopup) updatePhoneCheck(registered bool, display, jid string) {
	if lp == nil || lp.model == nil || lp.model.closed || lp.dlg == nil || lp.dlg.IsDisposed() {
		return
	}
	if !lp.model.applyPhoneCheck(registered, display, jid) {
		return
	}
	lp.refresh()
}

func (lp *linkPopup) updateContactPhoneCheck(raw string, registered bool, display, jid string) {
	if lp == nil || lp.model == nil || lp.model.closed || lp.dlg == nil || lp.dlg.IsDisposed() {
		return
	}
	if !lp.model.applyContactPhoneCheck(raw, registered, display, jid) {
		return
	}
	lp.refresh()
}

func (lp *linkPopup) updateGroupInvitePreview(p whatsapp.GroupPreview, err error) {
	if lp == nil || lp.model == nil || lp.model.closed || lp.dlg == nil || lp.dlg.IsDisposed() {
		return
	}
	if !lp.model.applyGroupInvitePreview(p, err) {
		return
	}
	lp.refresh()
}

func (lp *linkPopup) updateLinkGroupPreview(code string, p whatsapp.GroupPreview, err error) {
	if lp == nil || lp.model == nil || lp.model.closed || lp.dlg == nil || lp.dlg.IsDisposed() {
		return
	}
	if !lp.model.applyLinkGroupPreview(code, p, err) {
		return
	}
	lp.refresh()
}

func (lp *linkPopup) rowAt(y int) int {
	s := scaler(lp.list.DPI())
	y -= s(lp.barH() + popupPadY)
	if y < 0 {
		return -1
	}
	i := y / s(popupRowH)
	if i >= len(lp.model.items) {
		return -1
	}
	return i
}

func (lp *linkPopup) key(k walk.Key) bool {
	switch k {
	case walk.KeyUp:
		lp.hover = -1
		lp.model.move(-1)
	case walk.KeyDown:
		lp.hover = -1
		lp.model.move(1)
	case walk.KeyHome:
		lp.hover = -1
		lp.model.moveEnd(false)
	case walk.KeyEnd:
		lp.hover = -1
		lp.model.moveEnd(true)
	case walk.KeyReturn, walk.KeySpace:
		if it, ok := lp.model.activate(); ok {
			lp.picked = &it
			lp.model.close()
			lp.dlg.Accept()
		}
		return true
	default:
		return false
	}
	logErr("link popup repaint", lp.list.Invalidate())
	if lp.model.cur >= 0 && lp.model.cur < len(lp.model.items) {
		announce(lp.list, "Actions", lp.model.items[lp.model.cur].label)
	}
	return true
}

func (lp *linkPopup) hit(x, y int) func() {
	if it, ok := lp.model.barItem(lp.barAt(x, y)); ok {
		return func() {
			lp.picked = &it
			lp.model.close()
			lp.dlg.Accept()
		}
	}
	i := lp.rowAt(y)
	if i < 0 || lp.model.items[i].disabled {
		return nil
	}
	return func() {
		lp.model.cur = i
		it := lp.model.items[i]
		lp.picked = &it
		lp.model.close()
		lp.dlg.Accept()
	}
}

// rowHighlighted reports whether popup row i should paint as highlighted: mouse hover takes
// precedence over the keyboard cursor so hovering another row never leaves two rows highlighted.
func rowHighlighted(i int, it popupItem, hover, cur int) bool {
	if it.disabled {
		return false
	}
	if hover >= 0 {
		return i == hover
	}
	return i == cur
}

func (lp *linkPopup) paint(c *walk.Canvas, _ walk.Rectangle) error {
	p := lp.k.pal
	b, dpi := lp.list.ClientBoundsPixels(), lp.list.DPI()
	s := scaler(dpi)
	bg, err := brushFor(p.Sidebar)
	if err != nil {
		return err
	}
	if err := c.FillRectanglePixels(bg, b); err != nil {
		return err
	}
	var errs []error
	for i := range len(lp.model.bar) + 1 {
		if len(lp.model.bar) == 0 {
			break
		}
		cell := walk.Rectangle{X: s(popupPadX) + i*s(popupBarCell), Y: s(4), Width: s(popupBarCell), Height: s(popupBarCell)}
		if i == lp.hoverB || i < len(lp.model.bar) && lp.model.bar[i] == lp.model.own {
			errs = append(errs, icons.Fill(c, square(cell.X+cell.Width/2, cell.Y+cell.Height/2, s(popupBarCell-4)), theme.Color(p.Header)))
		}
		if i < len(lp.model.bar) {
			errs = append(errs, drawText(c, dpi, lp.model.bar[i], 16, 0, theme.Color(p.Text), cell, centerText))
		} else {
			errs = append(errs, icons.Draw(c, icons.IconAdd, square(cell.X+cell.Width/2, cell.Y+cell.Height/2, s(20)), theme.Color(p.TextSecondary)))
		}
	}
	if lp.barH() > 0 {
		div, err := brushFor(p.Header)
		if err == nil {
			err = c.FillRectanglePixels(div, walk.Rectangle{X: 0, Y: s(popupBarH) - 1, Width: b.Width, Height: max(1, s(1))})
		}
		errs = append(errs, err)
	}
	for i, it := range lp.model.items {
		row := walk.Rectangle{X: s(4), Y: s(lp.barH()+popupPadY) + i*s(popupRowH), Width: b.Width - s(8), Height: s(popupRowH)}
		if rowHighlighted(i, it, lp.hover, lp.model.cur) {
			errs = append(errs, icons.FillRounded(c, row, s(6), theme.Color(p.Header)))
		}
		fg := theme.Color(p.Text)
		if it.disabled {
			fg = theme.Color(p.TextSecondary)
		}
		ic := walk.Rectangle{X: row.X + s(popupPadX-4), Y: row.Y + (row.Height-s(popupIconSz))/2, Width: s(popupIconSz), Height: s(popupIconSz)}
		tx := ic.X + ic.Width + s(popupIconGap)
		tr := walk.Rectangle{X: tx, Y: row.Y, Width: max(1, row.X+row.Width-s(popupPadX-4)-tx), Height: row.Height}
		if it.icon != 0 {
			errs = append(errs, icons.Draw(c, it.icon, ic, fg))
		}
		errs = append(errs, drawText(c, dpi, it.label, bodyPt, 0, fg, tr, leftText))
	}
	return errors.Join(errs...)
}

// runMenu shows a popup of model at screen point pt, owned by owner, until it closes and returns the
// item picked; started, when not nil, gets the popup before it shows. Esc gives the focus back.
func runMenu(owner walk.Form, p theme.Palette, model *linkPopupModel, pt walk.Point, started func(*linkPopup)) (popupItem, bool) {
	lp, err := newLinkPopup(owner, p, pt, model)
	if err != nil {
		logErr("popup", err)
		return popupItem{}, false
	}
	if started != nil {
		started(lp)
	}
	opener := win.GetFocus()
	res := lp.dlg.Run()
	picked, esc := lp.picked, lp.esc
	lp.model.close()
	lp.dlg.Dispose()
	if esc && opener != 0 {
		win.SetFocus(opener)
	}
	if res != walk.DlgCmdOK || picked == nil {
		return popupItem{}, false
	}
	return *picked, true
}

var trayMenuOpen bool // UI thread only

// TrayMenu shows the tray icon's menu (Open, Exit) at the pointer and runs what was picked.
func TrayMenu(owner walk.Form, p theme.Palette, onOpen, onExit func()) {
	if trayMenuOpen {
		return // a right click on the icon while it shows: it closes on its own
	}
	trayMenuOpen = true
	defer func() { trayMenuOpen = false }()
	var pt win.POINT
	win.GetCursorPos(&pt)
	m := &linkPopupModel{items: []popupItem{
		{action: popupOpenApp, icon: icons.IconChat, label: "Open"},
		{action: popupExit, icon: icons.IconClose, label: "Exit"},
	}}
	it, ok := runMenu(owner, p, m, walk.Point{X: int(pt.X), Y: int(pt.Y)}, func(lp *linkPopup) {
		// over the taskbar, maybe with the window hidden: it comes to the front itself (a tray click
		// allows that) and closes on any click away, not only one on the window
		lp.dlg.Starting().Attach(func() { win.SetForegroundWindow(lp.dlg.Handle()) })
		lp.dlg.Deactivating().Attach(func() { owner.Synchronize(lp.dismiss) })
	})
	switch {
	case !ok:
	case it.action == popupOpenApp:
		onOpen()
	case it.action == popupExit:
		onExit()
	}
}

func (lp *linkPopup) dismiss() {
	if lp == nil {
		return
	}
	lp.model.close()
	if !lp.dlg.IsDisposed() {
		lp.dlg.Cancel()
	}
}
