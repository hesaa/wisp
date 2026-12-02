package ui

import (
	"errors"
	"syscall"
	"unsafe"

	"github.com/lxn/walk"
	"github.com/lxn/win"

	"wa-go/internal/theme"
	"wa-go/internal/ui/icons"
)

// editMenuHook replaces a text box's Windows edit menu with the themed popup.
type editMenuHook struct {
	prev uintptr // the window procedure installed before
	w    walk.Window
	pal  func() theme.Palette // read at open, so a theme change since is followed
}

var (
	editMenus   = map[win.HWND]*editMenuHook{} // UI thread only
	editMenuPtr = syscall.NewCallback(editMenuProc)
)

// themedEditMenu gives text box w (a LineEdit or TextEdit) the themed Cut / Copy / Paste / Select all
// popup on right click or the menu key, in place of the Windows edit menu.
func themedEditMenu(w walk.Window, pal func() theme.Palette) error {
	h := w.Handle()
	editMenus[h] = &editMenuHook{prev: win.GetWindowLongPtr(h, win.GWLP_WNDPROC), w: w, pal: pal}
	if win.SetWindowLongPtr(h, win.GWLP_WNDPROC, editMenuPtr) == 0 {
		delete(editMenus, h)
		return errors.New("ui: subclassing a text box failed")
	}
	return nil
}

func editMenuProc(hwnd win.HWND, msg uint32, wParam, lParam uintptr) uintptr {
	h := editMenus[hwnd]
	switch msg {
	case win.WM_CONTEXTMENU:
		h.open(win.GET_X_LPARAM(lParam), win.GET_Y_LPARAM(lParam))
		return 0
	case win.WM_NCDESTROY:
		delete(editMenus, hwnd)
	}
	return win.CallWindowProc(h.prev, hwnd, msg, wParam, lParam)
}

// open shows the menu at screen point (x, y), at the caret from the keyboard (x and y are -1), and
// sends the box what was picked: through its own window procedure, so the message box's paste
// (pictures, files) still runs.
func (h *editMenuHook) open(x, y int32) {
	hwnd := h.w.Handle()
	owner := h.w.Form()
	if owner == nil {
		return
	}
	focusOn(h.w) // as Windows' own menu does
	if x == -1 && y == -1 {
		var pt win.POINT
		win.GetCaretPos(&pt)
		pt.Y += int32(h.w.AsWindowBase().IntFrom96DPI(20))
		win.ClientToScreen(hwnd, &pt)
		x, y = pt.X, pt.Y
	}
	var from, to uint32
	win.SendMessage(hwnd, win.EM_GETSEL, uintptr(unsafe.Pointer(&from)), uintptr(unsafe.Pointer(&to)))
	style := win.GetWindowLong(hwnd, win.GWL_STYLE)
	// a PIN field's text is never cut or copied, as Windows' own menu has it
	m := editMenuModel(from != to && style&win.ES_PASSWORD == 0, style&win.ES_READONLY == 0, win.SendMessage(hwnd, win.WM_GETTEXTLENGTH, 0, 0) > 0)
	if len(m.items) == 0 {
		return
	}
	it, ok := runMenu(owner, h.pal(), m, walk.Point{X: int(x), Y: int(y)}, nil)
	if !ok {
		return
	}
	switch it.action {
	case popupCut:
		win.SendMessage(hwnd, win.WM_CUT, 0, 0)
	case popupCopy:
		win.SendMessage(hwnd, win.WM_COPY, 0, 0)
	case popupPaste:
		win.SendMessage(hwnd, win.WM_PASTE, 0, 0)
	case popupSelectAll:
		win.SendMessage(hwnd, win.EM_SETSEL, 0, ^uintptr(0))
	}
}

// editMenuModel is a text box's menu: only what applies now, so an empty box offers just Paste.
// Paste is always there in an editable box: the message box also pastes pictures and files.
func editMenuModel(selected, editable, hasText bool) *linkPopupModel {
	var items []popupItem
	if selected && editable {
		items = append(items, popupItem{action: popupCut, icon: icons.IconCut, label: "Cut"})
	}
	if selected {
		items = append(items, popupItem{action: popupCopy, icon: icons.IconCopy, label: "Copy"})
	}
	if editable {
		items = append(items, popupItem{action: popupPaste, icon: icons.IconPaste, label: "Paste"})
	}
	if hasText {
		items = append(items, popupItem{action: popupSelectAll, icon: icons.IconSelectAll, label: "Select all"})
	}
	return &linkPopupModel{items: items}
}
