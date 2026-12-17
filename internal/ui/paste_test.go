package ui

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"slices"
	"testing"
	"unsafe"

	"github.com/lxn/win"
)

func TestAttachCheckBlocksWhatCannotBeSent(t *testing.T) {
	for _, name := range []string{"photo.jpg", "Report.PDF", "clip.mp4", "notes.txt", "archive.zip", "README", "sheet.xlsx"} {
		if why := attachCheck(name, 1234, false); why != "" {
			t.Errorf("%s is blocked: %s", name, why)
		}
	}
	for _, name := range []string{"setup.exe", "SETUP.EXE", "run.bat", "x.ps1", "a.msi", "s.lnk", "lib.dll", "m.vbs", "x.cmd", "s.scr", "app.jar"} {
		if attachCheck(name, 1234, false) == "" {
			t.Errorf("%s is not blocked", name)
		}
	}
	if attachCheck("Photos", 0, true) == "" {
		t.Error("a folder is not blocked")
	}
	if attachCheck("empty.txt", 0, false) == "" {
		t.Error("an empty file is not blocked")
	}
	if attachCheck("huge.zip", maxAttachBytes+1, false) == "" {
		t.Error("a file over the size limit is not blocked")
	}
	if attachCheck("big.zip", maxAttachBytes, false) != "" {
		t.Error("a file at the size limit is blocked")
	}
}

func TestSendableKeepsOrderAndCaptionsAndLeavesBlockedOut(t *testing.T) {
	items := []attachItem{{path: "a.jpg", caption: "hi"}, {path: "b.exe", blocked: "x"}, {path: "c.pdf"}}
	if got := sendable(items); !slices.Equal(got, []Attachment{{"a.jpg", "hi"}, {"c.pdf", ""}}) {
		t.Fatalf("sendable = %v", got)
	}
}

func TestPastedBitmapIsSavedAsAPNG(t *testing.T) {
	const w, h = 8, 4
	hdc := win.CreateCompatibleDC(0)
	defer win.DeleteDC(hdc)
	var bi win.BITMAPINFO
	bi.BmiHeader = win.BITMAPINFOHEADER{BiSize: uint32(unsafe.Sizeof(bi.BmiHeader)), BiWidth: w, BiHeight: -h, BiPlanes: 1, BiBitCount: 32, BiCompression: win.BI_RGB}
	var bits unsafe.Pointer
	bmp := win.CreateDIBSection(hdc, &bi.BmiHeader, win.DIB_RGB_COLORS, &bits, 0, 0)
	if bmp == 0 {
		t.Fatal("CreateDIBSection failed")
	}
	defer win.DeleteObject(win.HGDIOBJ(bmp))
	px := unsafe.Slice((*byte)(bits), w*h*4)
	for i := 0; i < len(px); i += 4 {
		px[i], px[i+1], px[i+2] = 10, 20, 250 // BGR: red
	}
	px[0], px[1], px[2] = 250, 20, 10 // the top left pixel: blue

	path, err := saveBitmapPNG(bmp, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != w || b.Dy() != h {
		t.Fatalf("saved %v, want %dx%d", b, w, h)
	}
	r, g, b, a := img.At(0, 0).RGBA()
	if r>>8 != 10 || g>>8 != 20 || b>>8 != 250 || a>>8 != 255 {
		t.Fatalf("top left = %d,%d,%d,%d, want opaque blue (not upside down, not channel-swapped)", r>>8, g>>8, b>>8, a>>8)
	}
	if r, _, b, _ := img.At(5, 3).RGBA(); r>>8 != 250 || b>>8 != 10 {
		t.Fatalf("other pixel = r %d b %d, want red", r>>8, b>>8)
	}
}

func TestLargePastedBitmapIsSavedAsAPNG(t *testing.T) {
	// Large bitmaps (> a few MB) span multiple Windows VM regions on Go's heap; GetDIBits
	// fails on non-contiguous Go slices, so saveBitmapPNG must read them through a single
	// OS-allocated buffer.
	const w, h = 1920, 1080
	dc := win.GetDC(0)
	bmp := win.CreateCompatibleBitmap(dc, w, h)
	win.ReleaseDC(0, dc)
	if bmp == 0 {
		t.Fatal("CreateCompatibleBitmap failed")
	}
	defer win.DeleteObject(win.HGDIOBJ(bmp))

	path, err := saveBitmapPNG(bmp, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cfg, err := png.DecodeConfig(f)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Width != w || cfg.Height != h {
		t.Fatalf("saved %dx%d, want %dx%d", cfg.Width, cfg.Height, w, h)
	}
}

func TestSavePNGBytes(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	src.SetNRGBA(0, 0, color.NRGBA{R: 255, G: 0, B: 0, A: 128})
	src.SetNRGBA(1, 1, color.NRGBA{R: 0, G: 255, B: 0, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, src); err != nil {
		t.Fatal(err)
	}
	// GlobalSize can exceed the PNG stream length; trailing NULs must be ignored.
	raw := append(buf.Bytes(), 0, 0, 0, 0)

	path, err := savePNGBytes(raw, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	got, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, a := got.At(0, 0).RGBA(); a>>8 != 128 {
		t.Fatalf("alpha = %d, want 128", a>>8)
	}
	if _, err := savePNGBytes([]byte("not a png"), t.TempDir()); err == nil {
		t.Fatal("expected error for invalid PNG bytes")
	}
}

func TestCRLF(t *testing.T) {
	for in, want := range map[string]string{
		"a\nb":        "a\r\nb",
		"a\r\nb\n\nc": "a\r\nb\r\n\r\nc",
		"a\rb":        "a\r\nb",
		"none":        "none",
	} {
		if got := crlf(in); got != want {
			t.Errorf("crlf(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestImageDIBBytesAndRoundTripThroughGDI(t *testing.T) {
	src := image.NewNRGBA(image.Rect(2, 3, 6, 5)) // 4x2 with non-zero origin
	src.SetNRGBA(2, 3, color.NRGBA{R: 10, G: 20, B: 250, A: 255})
	src.SetNRGBA(3, 3, color.NRGBA{R: 0, G: 0, B: 0, A: 0})
	src.SetNRGBA(4, 3, color.NRGBA{R: 255, G: 0, B: 0, A: 128})
	src.SetNRGBA(5, 4, color.NRGBA{R: 250, G: 20, B: 10, A: 255})
	rgba := image.NewRGBA(src.Bounds())
	draw.Draw(rgba, rgba.Bounds(), src, src.Bounds().Min, draw.Src)

	dib, err := imageDIBBytes(rgba)
	if err != nil {
		t.Fatalf("imageDIBBytes: %v", err)
	}
	hdrSize := int(unsafe.Sizeof(win.BITMAPINFOHEADER{}))
	if len(dib) != hdrSize+4*2*4 {
		t.Fatalf("dib len = %d, want %d", len(dib), hdrSize+4*2*4)
	}
	if w := int32(binary.LittleEndian.Uint32(dib[4:8])); w != 4 {
		t.Fatalf("BiWidth = %d, want 4", w)
	}
	if h := int32(binary.LittleEndian.Uint32(dib[8:12])); h != 2 {
		t.Fatalf("BiHeight = %d, want 2 (bottom-up)", h)
	}

	// Bottom-up DIB -> GDI HBITMAP -> saveBitmapPNG round-trip.
	hdc := win.CreateCompatibleDC(0)
	defer win.DeleteDC(hdc)
	var bi win.BITMAPINFO
	bi.BmiHeader = *(*win.BITMAPINFOHEADER)(unsafe.Pointer(&dib[0]))
	var bits unsafe.Pointer
	bmp := win.CreateDIBSection(hdc, &bi.BmiHeader, win.DIB_RGB_COLORS, &bits, 0, 0)
	if bmp == 0 {
		t.Fatal("CreateDIBSection failed")
	}
	defer win.DeleteObject(win.HGDIOBJ(bmp))
	copy(unsafe.Slice((*byte)(bits), 4*2*4), dib[hdrSize:])

	path, err := saveBitmapPNG(bmp, t.TempDir())
	if err != nil {
		t.Fatalf("saveBitmapPNG: %v", err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	got, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	check := func(x, y int, wr, wg, wb uint32) {
		t.Helper()
		r, g, b, a := got.At(x, y).RGBA()
		if r>>8 != wr || g>>8 != wg || b>>8 != wb || a>>8 != 255 {
			t.Errorf("pixel(%d,%d) = (%d,%d,%d,%d), want (%d,%d,%d,255)", x, y, r>>8, g>>8, b>>8, a>>8, wr, wg, wb)
		}
	}
	check(0, 0, 10, 20, 250)  // opaque blue top-left
	check(1, 0, 255, 255, 255) // transparent -> white
	check(2, 0, 255, 127, 127) // 50% red over white
	check(3, 1, 250, 20, 10)   // opaque red bottom-right

	if _, err := imageDIBBytes(nil); err == nil {
		t.Error("expected error for nil image")
	}
	if _, err := imageDIBBytes(image.NewRGBA(image.Rect(0, 0, 0, 2))); err == nil {
		t.Error("expected error for empty image")
	}
}

func TestImagePNGBytes(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	src.SetNRGBA(0, 0, color.NRGBA{R: 255, G: 0, B: 0, A: 128})
	raw, err := imagePNGBytes(src)
	if err != nil {
		t.Fatalf("imagePNGBytes: %v", err)
	}
	got, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("png.Decode: %v", err)
	}
	if _, _, _, a := got.At(0, 0).RGBA(); a>>8 != 128 {
		t.Fatalf("alpha = %d, want 128", a>>8)
	}
	if _, err := imagePNGBytes(nil); err == nil {
		t.Error("expected error for nil image")
	}
}
