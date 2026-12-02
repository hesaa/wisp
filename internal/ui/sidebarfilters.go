package ui

import (
	"errors"
	"strconv"

	"github.com/lxn/walk"
	"github.com/lxn/win"

	"wa-go/internal/store"
	"wa-go/internal/theme"
	"wa-go/internal/ui/icons"
)

// chipLabels are the chips under the search box with their badges: unread chats, groups with unread
// messages (no number when there are none).
func chipLabels(unread, unreadGroups int) [3]string {
	withCount := func(s string, n int) string {
		if n > 0 {
			s += "  " + strconv.Itoa(n)
		}
		return s
	}
	return [3]string{"All", withCount("Unread", unread), withCount("Groups", unreadGroups)}
}

// chipRects lays the chips out left to right in a bar of height h; widths are estimated (measuring text
// on walk's buffered canvas leaks a metafile).
func chipRects(labels [3]string, h int, s func(int) int) [3]walk.Rectangle {
	var out [3]walk.Rectangle
	x, ch := s(12), s(30)
	for i, l := range labels {
		w := len(l)*s(7) + s(26)
		out[i] = walk.Rectangle{X: x, Y: (h - ch) / 2, Width: w, Height: ch}
		x += w + s(8)
	}
	return out
}

// newChips is the All / Unread / Groups filter bar. It is a tab stop: Left/Right pick a chip.
func (s *Sidebar) newChips() (*walk.CustomWidget, error) {
	var cw *walk.CustomWidget
	rects := func() ([3]string, [3]walk.Rectangle) {
		unread, groups, _, _ := s.model.Counts()
		labels := chipLabels(unread, groups)
		return labels, chipRects(labels, cw.ClientBoundsPixels().Height, scaler(cw.DPI()))
	}
	pick := func(ch Chip) {
		s.model.SetChip(ch)
		labels, _ := rects()
		announce(cw, "Filter chats", labels[ch])
	}
	cw, err := newCanvas(s.Composite, func(c *walk.Canvas, _ walk.Rectangle) error {
		dpi, b, p := cw.DPI(), cw.ClientBoundsPixels(), s.pal
		bg, err := brushFor(p.Sidebar)
		if err != nil {
			return err
		}
		if err := c.FillRectanglePixels(bg, b); err != nil {
			return err
		}
		labels, rs := rects()
		for i, r := range rs {
			fill, text := theme.Color(p.Header), theme.Color(p.TextSecondary)
			if Chip(i) == s.model.Chip() {
				fill, text = theme.Color(p.OutgoingBubble), theme.Color(p.Text)
				if focusCues(cw) {
					w := max(1, cw.IntFrom96DPI(2))
					ring := walk.Rectangle{X: r.X - 2*w, Y: r.Y - 2*w, Width: r.Width + 4*w, Height: r.Height + 4*w}
					if err := errors.Join(icons.Fill(c, ring, theme.Color(p.Text)),
						icons.Fill(c, walk.Rectangle{X: r.X - w, Y: r.Y - w, Width: r.Width + 2*w, Height: r.Height + 2*w}, theme.Color(p.Sidebar))); err != nil {
						return err
					}
				}
			}
			if err := errors.Join(icons.Fill(c, r, fill), drawText(c, dpi, labels[i], 10, 0, text, r, centerText)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := errors.Join(cw.SetMinMaxSize(walk.Size{Height: 44}, walk.Size{Height: 44}),
		focusable(cw, walk.AccRolePageTabList, "Filter chats", func(k walk.Key) bool {
			switch k {
			case walk.KeyLeft:
				pick(max(ChipAll, s.model.Chip()-1))
			case walk.KeyRight:
				pick(min(ChipGroups, s.model.Chip()+1))
			default:
				return false
			}
			return true
		})); err != nil {
		return nil, err
	}
	cw.MouseDown().Attach(func(x, y int, b walk.MouseButton) {
		if b != walk.LeftButton {
			return
		}
		_, rs := rects()
		for i, r := range rs {
			if x >= r.X && x < r.X+r.Width {
				pick(Chip(i))
				break
			}
		}
		focusOn(cw)
	})
	return cw, nil
}

// newArchivedRow is the "Archived" row above the chats, opening the archived chats; its number is the
// archived chats with unread messages. It is a tab stop (Enter or Space).
func (s *Sidebar) newArchivedRow() (*walk.CustomWidget, error) {
	var cw *walk.CustomWidget
	cw, err := newCanvas(s.Composite, func(c *walk.Canvas, _ walk.Rectangle) error {
		dpi, b, p := cw.DPI(), cw.ClientBoundsPixels(), s.pal
		sc := scaler(dpi)
		bg, err := brushFor(p.Sidebar)
		if err != nil {
			return err
		}
		if err := c.FillRectanglePixels(bg, b); err != nil {
			return err
		}
		_, _, _, unread := s.model.Counts()
		count := ""
		if unread > 0 {
			count = strconv.Itoa(unread)
		}
		right := b.Width - sc(14)
		err = errors.Join(
			icons.Draw(c, icons.IconArchive, square(sc(36), b.Height/2, sc(22)), theme.Color(p.Accent)),
			drawText(c, dpi, "Archived", 12, 0, theme.Color(p.Text), walk.Rectangle{X: sc(73), Width: right - sc(73) - sc(40), Height: b.Height}, leftText),
			drawText(c, dpi, count, 9, walk.FontBold, theme.Color(p.Accent), walk.Rectangle{X: right - sc(40), Width: sc(40), Height: b.Height}, rightText))
		if err == nil && focusCues(cw) {
			err = focusRect(c, b, max(1, cw.IntFrom96DPI(2)), p.Text)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	open := func() { s.model.ShowArchived(true) }
	if err := errors.Join(cw.SetMinMaxSize(walk.Size{Height: 48}, walk.Size{Height: 48}),
		focusable(cw, walk.AccRolePushbutton, "Archived chats", func(k walk.Key) bool {
			if k == walk.KeyReturn || k == walk.KeySpace {
				open()
				return true
			}
			return false
		})); err != nil {
		return nil, err
	}
	cw.MouseDown().Attach(func(_, _ int, b walk.MouseButton) {
		if b == walk.LeftButton {
			open()
		}
	})
	return cw, nil
}

// archiveMenu gives the chat list a themed popup (right click, or the menu key on the focused row)
// that archives or unarchives the row.
func (s *Sidebar) archiveMenu() error {
	l := s.list
	takeContextMenu(l.CustomWidget, func(x, y int32) (int32, int32, bool) {
		h := l.Handle()
		var i int
		if x == -1 && y == -1 { // from the keyboard: the focused row
			if i = l.focusIndex(); i < 0 {
				return 0, 0, false
			}
			pt := win.POINT{X: int32(l.IntFrom96DPI(60)), Y: int32(i*l.rowH() - l.off + l.rowH()/2)}
			win.ClientToScreen(h, &pt)
			x, y = pt.X, pt.Y
		} else {
			pt := win.POINT{X: x, Y: y}
			win.ScreenToClient(h, &pt)
			if i = l.span().at(int(pt.Y)); i < 0 {
				return 0, 0, false
			}
		}
		target := l.rows[i]
		text := "Archive chat"
		if target.Archived {
			text = "Unarchive chat"
		}
		owner := l.Form()
		if owner == nil {
			return 0, 0, false
		}
		m := &linkPopupModel{items: []popupItem{{action: popupArchive, icon: icons.IconArchive, label: text}}}
		if _, ok := runMenu(owner, s.pal, m, walk.Point{X: int(x), Y: int(y)}, nil); ok && s.onArchive != nil {
			s.onArchive(target, !target.Archived)
		}
		return 0, 0, false // the native menu never opens
	})
	return nil
}

// OnArchive sets what archiving (archive true) or unarchiving a chat from its menu does.
func (s *Sidebar) OnArchive(fn func(c store.Chat, archive bool)) { s.onArchive = fn }

// showFilters shows the chips in the main list, and the Archived row when there are archived chats
// and the list is unfiltered, then repaints both and the header.
func (s *Sidebar) showFilters() {
	_, _, archived, _ := s.model.Counts()
	main := !s.model.Archived()
	s.chips.SetVisible(main)
	s.archivedRow.SetVisible(main && archived > 0 && s.model.Chip() == ChipAll && s.model.query == "")
	name := "New chat"
	if !main {
		name = "Back to chats"
	}
	logErr("sidebar filters", errors.Join(s.header.Accessibility().SetName(name),
		s.chips.Invalidate(), s.archivedRow.Invalidate(), s.header.Invalidate()))
}
