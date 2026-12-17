package ui

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"github.com/lxn/walk"
	"github.com/lxn/win"
)

var (
	pRegisterClipboardFormat = user32.NewProc("RegisterClipboardFormatW")
	pGlobalSize              = kernel32Dll.NewProc("GlobalSize")
	cfPNG                    = registerClipboardFormat("PNG")
)

func registerClipboardFormat(name string) uint32 {
	p, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return 0
	}
	r, _, _ := pRegisterClipboardFormat.Call(uintptr(unsafe.Pointer(p)))
	return uint32(r)
}

// Sending files without the Attach button: Ctrl+V in the message box with files copied in Explorer,
// or a copied picture (a screenshot, "Copy image"), offers them in a preview (attachpreview.go)
// before anything is sent. The Attach button's picks go through the same preview.

// maxAttachBytes is the biggest file WhatsApp takes as a document.
const maxAttachBytes = 2 << 30

// blockedExts are programs and scripts: what runs when opened. WhatsApp's own apps refuse or warn
// about these, and a chat is how they spread.
var blockedExts = func() map[string]bool {
	m := map[string]bool{}
	for _, e := range strings.Fields("exe msi msix appx bat cmd com scr pif cpl dll sys drv ps1 psm1 vbs vbe js jse wsf wsh hta lnk url reg msc jar") {
		m["."+e] = true
	}
	return m
}()

// attachItem is a file offered for sending.
type attachItem struct {
	path, name string
	size       int64
	blocked    string // why it cannot be sent; "": it can
	caption    string // typed in the preview
	temp       bool   // a pasted picture saved by us: removed once sent or declined
}

// attachCheck says why a file cannot be sent, "" when it can.
func attachCheck(name string, size int64, dir bool) string {
	switch {
	case dir:
		return "Folders can't be sent"
	case blockedExts[strings.ToLower(filepath.Ext(name))]:
		return "Programs and scripts can't be sent"
	case size == 0:
		return "The file is empty"
	case size > maxAttachBytes:
		return "Larger than 2 GB"
	}
	return ""
}

func newAttachItem(path string, temp bool) attachItem {
	it := attachItem{path: path, name: filepath.Base(path), temp: temp}
	st, err := os.Stat(path)
	if err != nil {
		it.blocked = "The file can't be read"
		return it
	}
	it.size = st.Size()
	it.blocked = attachCheck(it.name, it.size, st.IsDir())
	return it
}

// Attachment is a file to send and the caption to send it with.
type Attachment struct{ Path, Caption string }

// sendable are the items that can be sent, in order.
func sendable(items []attachItem) []Attachment {
	var out []Attachment
	for _, it := range items {
		if it.blocked == "" {
			out = append(out, Attachment{Path: it.path, Caption: it.caption})
		}
	}
	return out
}

// clipboardItems are the files on the clipboard, or its picture saved as a PNG; none when it holds
// neither (or text as well as a picture: a copied spreadsheet cell is pasted as its text).
func clipboardItems(owner win.HWND) []attachItem {
	if !win.OpenClipboard(owner) {
		return nil
	}
	defer win.CloseClipboard()
	if win.IsClipboardFormatAvailable(win.CF_HDROP) {
		drop := win.HDROP(win.GetClipboardData(win.CF_HDROP))
		if drop == 0 {
			return nil
		}
		var items []attachItem
		for i := uint(0); i < win.DragQueryFile(drop, 0xffffffff, nil, 0); i++ {
			buf := make([]uint16, win.DragQueryFile(drop, i, nil, 0)+1)
			win.DragQueryFile(drop, i, &buf[0], uint(len(buf)))
			items = append(items, newAttachItem(syscall.UTF16ToString(buf), false))
		}
		return items
	}
	if !win.IsClipboardFormatAvailable(win.CF_UNICODETEXT) {
		var path string
		var err error
		if cfPNG != 0 && win.IsClipboardFormatAvailable(cfPNG) {
			if raw, ok := clipboardGlobalBytes(cfPNG); ok {
				path, err = savePNGBytes(raw, os.TempDir())
			}
		}
		if path == "" && win.IsClipboardFormatAvailable(win.CF_BITMAP) {
			path, err = saveBitmapPNG(win.HBITMAP(win.GetClipboardData(win.CF_BITMAP)), os.TempDir())
		}
		if path == "" {
			if err != nil {
				logErr("pasted picture", err)
			}
			return nil
		}
		it := newAttachItem(path, true)
		it.name = "Pasted picture"
		return []attachItem{it}
	}
	return nil
}

func clipboardGlobalBytes(fmtID uint32) ([]byte, bool) {
	h := win.HGLOBAL(win.GetClipboardData(fmtID))
	if h == 0 {
		return nil, false
	}
	sz, _, _ := pGlobalSize.Call(uintptr(h))
	if sz == 0 || sz > 64<<20 {
		return nil, false
	}
	ptr := win.GlobalLock(h)
	if ptr == nil {
		return nil, false
	}
	defer win.GlobalUnlock(h)
	src := unsafe.Slice((*byte)(ptr), int(sz))
	out := make([]byte, len(src))
	copy(out, src)
	return out, true
}

func savePNGBytes(raw []byte, dir string) (string, error) {
	cfg, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxFullPixels/cfg.Height {
		return "", fmt.Errorf("ui: refusing to save a %dx%d picture", cfg.Width, cfg.Height)
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	return encodePNGFile(img, dir)
}

// saveBitmapPNG writes bitmap bmp (not freed: the clipboard owns a pasted one) as a PNG in dir and
// returns its path.
func saveBitmapPNG(bmp win.HBITMAP, dir string) (string, error) {
	var bm win.BITMAP
	if bmp == 0 || win.GetObject(win.HGDIOBJ(bmp), unsafe.Sizeof(bm), unsafe.Pointer(&bm)) == 0 {
		return "", fmt.Errorf("ui: no bitmap to save")
	}
	w, h := int(bm.BmWidth), int(bm.BmHeight)
	if w <= 0 || h <= 0 || w > maxFullPixels/h {
		return "", fmt.Errorf("ui: refusing to save a %dx%d picture", w, h)
	}
	// GetDIBits requires a single contiguous VM region; large Go heap slices can span chunks.
	var bi win.BITMAPINFO // 32-bit pixels, top row first
	bi.BmiHeader = win.BITMAPINFOHEADER{BiSize: uint32(unsafe.Sizeof(bi.BmiHeader)), BiWidth: int32(w), BiHeight: -int32(h), BiPlanes: 1, BiBitCount: 32, BiCompression: win.BI_RGB}
	dc := win.GetDC(0)
	defer win.ReleaseDC(0, dc)
	var bits unsafe.Pointer
	dib := win.CreateDIBSection(dc, &bi.BmiHeader, win.DIB_RGB_COLORS, &bits, 0, 0)
	if dib == 0 || bits == nil {
		return "", fmt.Errorf("ui: allocating bitmap buffer failed")
	}
	defer win.DeleteObject(win.HGDIOBJ(dib))
	if win.GetDIBits(dc, bmp, 0, uint32(h), (*byte)(bits), &bi, win.DIB_RGB_COLORS) == 0 {
		return "", fmt.Errorf("ui: reading the bitmap failed")
	}
	pix := unsafe.Slice((*byte)(bits), w*h*4)
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(pix); i += 4 { // BGRX to opaque RGBA
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = pix[i+2], pix[i+1], pix[i], 0xff
	}
	return encodePNGFile(img, dir)
}

func encodePNGFile(img image.Image, dir string) (string, error) {
	f, err := os.CreateTemp(dir, "wisp-paste-*.png")
	if err != nil {
		return "", err
	}
	err = (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(f, img)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// pasteMedia handles a paste into the message box when the clipboard holds files or a picture, and
// reports whether it did: false leaves the paste to the box (text).
func (b *InputBar) pasteMedia() bool {
	items := clipboardItems(b.edit.Handle())
	if len(items) == 0 {
		return pasteText(b.edit)
	}
	b.offer(items)
	return true
}

// pasteText pastes the clipboard's text into te with its line breaks made "\r\n", the only ones an
// edit control breaks lines at (text copied from a browser or a terminal often has bare "\n"), and
// reports whether it did; false leaves the paste to te.
func pasteText(te *walk.TextEdit) bool {
	text, err := walk.Clipboard().Text()
	if err != nil || !strings.Contains(text, "\n") {
		return false
	}
	p, err := syscall.UTF16PtrFromString(crlf(text))
	if err != nil { // a NUL in the text: let the box paste what it can
		return false
	}
	te.SendMessage(win.EM_REPLACESEL, 1, uintptr(unsafe.Pointer(p))) // 1: the paste can be undone
	return true
}

// crlf makes every line break of s, "\n", "\r\n" or a lone "\r", a "\r\n".
func crlf(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.ReplaceAll(s, "\n", "\r\n")
}

// imageDIBBytes encodes img as a bottom-up 32-bit BI_RGB DIB (CF_DIB), compositing any
// transparent pixels onto white so apps that ignore DIB alpha do not show black.
func imageDIBBytes(img *image.RGBA) ([]byte, error) {
	if img == nil {
		return nil, fmt.Errorf("ui: no image to copy")
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 || w > maxFullPixels/h {
		return nil, fmt.Errorf("ui: refusing to copy a %dx%d picture", w, h)
	}
	hdr := win.BITMAPINFOHEADER{
		BiSize:        uint32(unsafe.Sizeof(win.BITMAPINFOHEADER{})),
		BiWidth:       int32(w),
		BiHeight:      int32(h),
		BiPlanes:      1,
		BiBitCount:    32,
		BiCompression: win.BI_RGB,
	}
	hdrSize := int(hdr.BiSize)
	out := make([]byte, hdrSize+w*h*4)
	copy(out[:hdrSize], unsafe.Slice((*byte)(unsafe.Pointer(&hdr)), hdrSize))
	for y := 0; y < h; y++ {
		srcOff := img.PixOffset(b.Min.X, b.Min.Y+y)
		dstOff := hdrSize + (h-1-y)*w*4
		for x := 0; x < w; x++ {
			r, g, bl, a := img.Pix[srcOff], img.Pix[srcOff+1], img.Pix[srcOff+2], img.Pix[srcOff+3]
			if a < 0xff {
				bg := 0xff - a
				r = byte(min(0xff, int(r)+int(bg)))
				g = byte(min(0xff, int(g)+int(bg)))
				bl = byte(min(0xff, int(bl)+int(bg)))
			}
			out[dstOff], out[dstOff+1], out[dstOff+2], out[dstOff+3] = bl, g, r, 0xff
			srcOff += 4
			dstOff += 4
		}
	}
	return out, nil
}

func imagePNGBytes(img image.Image) ([]byte, error) {
	if img == nil {
		return nil, fmt.Errorf("ui: no image to copy")
	}
	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func setClipboardGlobal(fmtID uint32, data []byte) error {
	h := win.GlobalAlloc(win.GMEM_MOVEABLE, uintptr(len(data)))
	if h == 0 {
		return fmt.Errorf("ui: allocating clipboard memory failed")
	}
	ptr := win.GlobalLock(h)
	if ptr == nil {
		win.GlobalFree(h)
		return fmt.Errorf("ui: locking clipboard memory failed")
	}
	copy(unsafe.Slice((*byte)(ptr), len(data)), data)
	win.GlobalUnlock(h)
	if win.SetClipboardData(fmtID, win.HANDLE(h)) == 0 {
		win.GlobalFree(h)
		return fmt.Errorf("ui: setting clipboard format %d failed", fmtID)
	}
	return nil
}

// copyImageDataToClipboard replaces the clipboard with the picture's DIB and PNG representations.
func copyImageDataToClipboard(owner win.HWND, dib, pngBytes []byte) error {
	if len(dib) == 0 && len(pngBytes) == 0 {
		return fmt.Errorf("ui: no image data to copy")
	}
	if !win.OpenClipboard(owner) {
		return fmt.Errorf("ui: could not open clipboard")
	}
	defer win.CloseClipboard()
	if !win.EmptyClipboard() {
		return fmt.Errorf("ui: could not empty clipboard")
	}
	if len(dib) > 0 {
		if err := setClipboardGlobal(win.CF_DIB, dib); err != nil {
			return err
		}
	}
	if cfPNG != 0 && len(pngBytes) > 0 {
		if err := setClipboardGlobal(cfPNG, pngBytes); err != nil {
			return err
		}
	}
	return nil
}

// offer shows items in the preview and, confirmed, hands the sendable ones to OnAttach.
func (b *InputBar) offer(items []attachItem) {
	reply := b.reply
	if b.editing {
		reply = nil // the files go as messages of their own, not as the edit
	}
	items, send, err := previewAttachments(b.Form(), b.pal, items, reply, b.replyAuthor, b.ClearReply)
	logErr("attachment preview", err)
	done := func() {
		for _, it := range items {
			if it.temp {
				logErr("remove pasted picture", os.Remove(it.path))
			}
		}
	}
	if files := sendable(items); send && len(files) > 0 && b.onAttach != nil {
		b.onAttach(files, done)
	} else {
		done()
	}
	focusOn(b.edit)
}

// pickFile asks for files to send (the Attach button).
func (b *InputBar) pickFile() {
	dlg := walk.FileDialog{Title: "Attach files"}
	ok, err := dlg.ShowOpenMultiple(b.Form())
	if err != nil {
		logErr("attach", err)
		return
	}
	if !ok || len(dlg.FilePaths) == 0 {
		return
	}
	items := make([]attachItem, len(dlg.FilePaths))
	for i, p := range dlg.FilePaths {
		items[i] = newAttachItem(p, false)
	}
	b.offer(items)
}
