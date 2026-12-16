// Package icons draws monochrome Segoe Fluent-style line icons with
// anti-aliased GDI+ strokes. Icons are stroke data on a 24x24 grid.
//
// To add an icon: add a constant, then add an entry to definitions built
// from poly / ellipse / arc ops (coordinates in 0..24 grid units).
package icons

import (
	"errors"
	"fmt"
	"image"
	"math"
	"runtime"
	"unsafe"

	"github.com/lxn/walk"
)

type Icon int

const (
	IconChat Icon = iota + 1
	IconStatus
	IconSettings
	IconSearch
	IconAttach
	IconEmoji
	IconSend
	IconDoubleCheck
	IconAdd
	IconNewChat
	IconCheck // single tick: sent
	IconDocument
	IconDownload
	IconVideo
	IconAudio
	IconGIF // "GIF" in a frame: the GIF search button
	IconPlay
	IconPause
	IconChevronLeft
	IconChevronRight
	IconClose
	IconBack   // left arrow: leave a view
	IconVolume // speaker with sound waves: sound on
	IconMute   // speaker with a cross: sound off
	IconCopy
	IconExternal
	IconChevronDown
	IconReply   // curved arrow back: reply to a message
	IconArchive // box with a down arrow: archived chats
	IconCut       // scissors
	IconPaste     // clipboard
	IconSelectAll // box with a tick
	IconTrash     // bin with a lid: delete a message
	IconForward   // curved arrow on: forward a message
	IconEdit      // pencil: edit a message
	IconFolder    // a file folder: show a file in Explorer
	IconPhone     // phone handset: voice call
	IconCalendar  // calendar: event or scheduled call
	IconTag       // price tag: product or order
)

const (
	grid        = 24
	strokeUnits = 1.5
)

type opKind int

const (
	opPoly    opKind = iota // v: x0,y0,x1,y1,...
	opEllipse               // v: x,y,w,h (bounding box)
	opArc                   // v: x,y,w,h,startDeg,sweepDeg (clockwise from +x)
)

type op struct {
	kind opKind
	v    []float32
}

func poly(v ...float32) op    { return op{opPoly, v} }
func ellipse(v ...float32) op { return op{opEllipse, v} }
func arc(v ...float32) op     { return op{opArc, v} }

// gear returns a closed 8-tooth gear outline centred on the grid.
func gear() op {
	var v []float32
	const teeth, ro, ri = 8, 9.5, 7.5
	for i := 0; i < teeth; i++ {
		a := float64(i) * 2 * math.Pi / teeth
		for _, p := range [][2]float64{{-0.34, ri}, {-0.2, ro}, {0.2, ro}, {0.34, ri}} {
			t := a + p[0]*math.Pi*2/teeth
			v = append(v, float32(12+p[1]*math.Cos(t)), float32(12+p[1]*math.Sin(t)))
		}
	}
	return poly(append(v, v[0], v[1])...)
}

var definitions = map[Icon][]op{
	IconChat: {poly(7, 3.5, 17, 3.5, 20.5, 7, 20.5, 13, 17, 16.5, 12, 16.5, 7.5, 20.5, 7.5, 16.5, 7, 16.5, 3.5, 13, 3.5, 7, 7, 3.5)},
	IconStatus: {
		arc(3, 3, 18, 18, -80, 100),
		arc(3, 3, 18, 18, 40, 100),
		arc(3, 3, 18, 18, 160, 100),
	},
	IconSettings: {gear(), ellipse(9, 9, 6, 6)},
	IconSearch:   {ellipse(3.5, 3.5, 12, 12), poly(14, 14, 20.5, 20.5)},
	IconAttach: {
		arc(8, 12.5, 8, 8, 0, 180),
		poly(8, 16.5, 8, 7),
		arc(8, 3.5, 7, 7, 180, 180),
		poly(15, 7, 15, 15.5),
		arc(9, 12.5, 6, 6, 0, 180),
		poly(9, 15.5, 9, 8.5),
	},
	IconEmoji: {
		ellipse(3, 3, 18, 18),
		poly(9, 9.5, 9, 10),
		poly(15, 9.5, 15, 10),
		arc(7, 7, 10, 10, 35, 110),
	},
	IconSend: {
		poly(21, 3, 3, 10.5, 9.5, 13.5, 21, 3),
		poly(9.5, 13.5, 10, 20, 13.5, 15.5),
	},
	IconDoubleCheck: {
		poly(2, 12.5, 6.5, 17, 15, 7),
		poly(10.5, 15.5, 12, 17, 21.5, 7),
	},
	IconAdd: {poly(12, 5, 12, 19), poly(5, 12, 19, 12)},
	IconNewChat: {
		poly(7, 3.5, 17, 3.5, 20.5, 7, 20.5, 13, 17, 16.5, 12, 16.5, 7.5, 20.5, 7.5, 16.5, 7, 16.5, 3.5, 13, 3.5, 7, 7, 3.5),
		poly(12, 6.5, 12, 13.5),
		poly(8.5, 10, 15.5, 10),
	},
	IconCheck: {poly(5, 12.5, 9.5, 17, 19, 7)},
	IconDocument: {
		poly(14, 3, 6, 3, 6, 21, 18, 21, 18, 7, 14, 3, 14, 7, 18, 7),
		poly(9, 12.5, 15, 12.5),
		poly(9, 16.5, 15, 16.5),
	},
	IconDownload: {poly(12, 4, 12, 15.5), poly(7.5, 11, 12, 15.5, 16.5, 11), poly(5, 20, 19, 20)},
	IconVideo: {
		poly(3, 6.5, 15, 6.5, 15, 17.5, 3, 17.5, 3, 6.5),
		poly(15, 10.5, 21, 7, 21, 17, 15, 13.5),
	},
	IconAudio: {
		ellipse(4, 14.5, 7, 6),
		poly(11, 17.5, 11, 3.5, 18.5, 6.5, 18.5, 10, 11, 7),
	},
	IconGIF: {
		poly(2.5, 5, 21.5, 5, 21.5, 19, 2.5, 19, 2.5, 5),
		poly(9.5, 9.5, 8.5, 8.5, 6.5, 8.5, 5.5, 9.5, 5.5, 14.5, 6.5, 15.5, 8.5, 15.5, 9.5, 14.5, 9.5, 12.5, 7.75, 12.5), // G
		poly(12.25, 8.5, 12.25, 15.5),                                                                                   // I
		poly(18.75, 8.5, 15, 8.5, 15, 15.5), poly(15, 12, 17.75, 12),                                                    // F
	},
	IconPlay:         {poly(8, 5, 19, 12, 8, 19, 8, 5)},
	IconPause:        {poly(8.5, 5, 8.5, 19), poly(15.5, 5, 15.5, 19)},
	IconChevronLeft:  {poly(15, 5, 8, 12, 15, 19)},
	IconChevronRight: {poly(9, 5, 16, 12, 9, 19)},
	IconClose:        {poly(6, 6, 18, 18), poly(18, 6, 6, 18)},
	IconBack:         {poly(20, 12, 4, 12), poly(10, 6, 4, 12, 10, 18)},
	IconVolume:       {speaker(), arc(7.5, 7.5, 9, 9, -45, 90), arc(4, 4, 16, 16, -45, 90)},
	IconMute:         {speaker(), poly(15, 9.5, 20, 14.5), poly(20, 9.5, 15, 14.5)},
	IconCopy: {
		poly(9, 9, 20, 9, 20, 20, 9, 20, 9, 9),
		poly(15, 9, 15, 4, 4, 4, 4, 15, 9, 15),
	},
	IconExternal: {
		poly(11, 5, 5, 5, 5, 19, 19, 19, 19, 13),
		poly(11, 13, 19, 5),
		poly(14, 5, 19, 5, 19, 10),
	},
	IconChevronDown: {poly(5, 9, 12, 16, 19, 9)},
	IconReply:       {poly(9, 5, 4, 10, 9, 15), poly(4, 10, 13, 10, 17, 11, 19.5, 13.5, 20.5, 17, 20.5, 19)},
	IconArchive: {
		poly(3.5, 4, 20.5, 4, 20.5, 8, 3.5, 8, 3.5, 4),
		poly(5, 8, 5, 20, 19, 20, 19, 8),
		poly(12, 10.5, 12, 16.5), poly(9.5, 14, 12, 16.5, 14.5, 14),
	},
	IconCut:       {ellipse(4, 14, 6, 6), ellipse(14, 14, 6, 6), poly(9, 14.5, 17, 4), poly(15, 14.5, 7, 4)},
	IconPaste:     {poly(8, 5, 5, 5, 5, 21, 19, 21, 19, 5, 16, 5), poly(8, 3, 16, 3, 16, 7, 8, 7, 8, 3)},
	IconSelectAll: {poly(4, 4, 20, 4, 20, 20, 4, 20, 4, 4), poly(8, 12, 11, 15, 16, 9)},
	IconForward:   {poly(15, 5, 20, 10, 15, 15), poly(20, 10, 11, 10, 7, 11, 4.5, 13.5, 3.5, 17, 3.5, 19)},
	IconFolder:    {poly(3.5, 5.5, 9.5, 5.5, 11.5, 8, 20.5, 8, 20.5, 19, 3.5, 19, 3.5, 5.5)},
	IconEdit:      {poly(4, 20, 4.5, 16, 15.5, 5, 19, 8.5, 8, 19.5, 4, 20), poly(13, 7.5, 16.5, 11)},
	IconTrash: {poly(4, 6.5, 20, 6.5), poly(9.5, 6.5, 9.5, 4, 14.5, 4, 14.5, 6.5), poly(6, 6.5, 7, 20, 17, 20, 18, 6.5), poly(10, 10, 10, 16.5), poly(14, 10, 14, 16.5)},
	IconPhone: {poly(5.5, 4, 9, 4, 10.5, 8, 8.5, 10, 10.5, 13.5, 14, 15.5, 16, 13.5, 20, 15, 20, 18.5, 18, 20, 13.5, 19.5, 9.5, 16.5, 6.5, 13.5, 4.5, 9.5, 4, 5.5, 5.5, 4)},
	IconCalendar: {
		poly(4, 5.5, 20, 5.5, 20, 20, 4, 20, 4, 5.5),
		poly(4, 9.5, 20, 9.5),
		poly(8.5, 3.5, 8.5, 7),
		poly(15.5, 3.5, 15.5, 7),
	},
	IconTag: {poly(3.5, 11.5, 11.5, 3.5, 20.5, 3.5, 20.5, 12.5, 12.5, 20.5, 3.5, 11.5), ellipse(15, 6.5, 2.5, 2.5)},
}

func speaker() op { return poly(3, 9.5, 7, 9.5, 12, 5, 12, 19, 7, 14.5, 3, 14.5, 3, 9.5) }

func argb(c walk.Color) uint32 {
	return 0xFF000000 | uint32(c.R())<<16 | uint32(c.G())<<8 | uint32(c.B())
}

// render strokes the icon onto GDI+ graphics g, fitted and centred in b.
func render(g uintptr, id Icon, b walk.Rectangle, c walk.Color) error {
	ops, ok := definitions[id]
	if !ok {
		return fmt.Errorf("icons: unknown icon %d", id)
	}
	return renderOps(g, ops, b, c)
}

// renderOps strokes ops, on the 24-unit grid, onto GDI+ graphics g, fitted and centred in b.
func renderOps(g uintptr, ops []op, b walk.Rectangle, c walk.Color) error {
	if err := call(pSetSmoothingMode, g, smoothingAntiAlias); err != nil {
		return err
	}
	size := b.Width
	if b.Height < size {
		size = b.Height
	}
	s := float32(size) / grid
	ox := float32(b.X) + (float32(b.Width)-float32(size))/2
	oy := float32(b.Y) + (float32(b.Height)-float32(size))/2
	pen, err := newPen(argb(c), strokeUnits*s)
	if err != nil {
		return err
	}
	defer call(pDeletePen, pen)

	for _, o := range ops {
		var err error
		switch o.kind {
		case opPoly:
			pts := make([]gpPoint, len(o.v)/2)
			for i := range pts {
				pts[i] = gpPoint{ox + o.v[2*i]*s, oy + o.v[2*i+1]*s}
			}
			err = call(pDrawLines, g, pen, uintptr(unsafe.Pointer(&pts[0])), uintptr(len(pts)))
		case opEllipse:
			err = call(pDrawEllipse, g, pen, f32(ox+o.v[0]*s), f32(oy+o.v[1]*s), f32(o.v[2]*s), f32(o.v[3]*s))
		case opArc:
			err = call(pDrawArc, g, pen, f32(ox+o.v[0]*s), f32(oy+o.v[1]*s), f32(o.v[2]*s), f32(o.v[3]*s), f32(o.v[4]), f32(o.v[5]))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Draw strokes the icon in colour c onto canvas, fitted into bounds (pixels).
func Draw(c *walk.Canvas, id Icon, bounds walk.Rectangle, color walk.Color) error {
	if _, ok := definitions[id]; !ok {
		return fmt.Errorf("icons: unknown icon %d", id)
	}
	if bounds.Width <= 0 || bounds.Height <= 0 {
		return fmt.Errorf("icons: empty bounds")
	}
	if err := startup(); err != nil {
		return err
	}
	var g uintptr
	if err := call(pCreateFromHDC, uintptr(c.HDC()), uintptr(unsafe.Pointer(&g))); err != nil {
		return err
	}
	defer call(pDeleteGraphics, g)
	return render(g, id, bounds, color)
}

// Spinner strokes a busy spinner in colour c onto canvas, fitted into bounds (pixels): a faint ring
// and a quarter arc on it starting at start degrees, which the caller turns a little each frame.
func Spinner(c *walk.Canvas, bounds walk.Rectangle, color walk.Color, start float32) error {
	return ring(c, bounds, color, start, 100)
}

// Progress strokes a progress ring in colour c onto canvas, fitted into bounds (pixels): a faint
// ring, and on it an arc clockwise from 12 o'clock over frac (0-1) of the way round.
func Progress(c *walk.Canvas, bounds walk.Rectangle, color walk.Color, frac float32) error {
	return ring(c, bounds, color, -90, 360*max(0, min(frac, 1)))
}

// ring strokes a faint ring and, sweep degrees from start on it, an arc in color.
func ring(c *walk.Canvas, bounds walk.Rectangle, color walk.Color, start, sweep float32) error {
	if bounds.Width <= 0 || bounds.Height <= 0 {
		return fmt.Errorf("icons: empty bounds")
	}
	if err := startup(); err != nil {
		return err
	}
	var g uintptr
	if err := call(pCreateFromHDC, uintptr(c.HDC()), uintptr(unsafe.Pointer(&g))); err != nil {
		return err
	}
	defer call(pDeleteGraphics, g)
	faint := walk.RGB(byte(int(color.R())/3), byte(int(color.G())/3), byte(int(color.B())/3))
	if color.R() < 128 { // a dark ring on a light page: the track fades towards white
		faint = walk.RGB(byte(170+int(color.R())/3), byte(170+int(color.G())/3), byte(170+int(color.B())/3))
	}
	err := renderOps(g, []op{ellipse(4, 4, 16, 16)}, bounds, faint)
	if sweep > 0 {
		err = errors.Join(err, renderOps(g, []op{arc(4, 4, 16, 16, start, sweep)}, bounds, color))
	}
	return err
}

// Fill paints an anti-aliased capsule in color filling bounds (pixels): a circle when bounds is
// square, a pill along the longer side otherwise. For avatars, status dots, badges and scroll thumbs.
func Fill(c *walk.Canvas, bounds walk.Rectangle, color walk.Color) error {
	return FillARGB(c, bounds, argb(color))
}

// FillARGB paints an anti-aliased capsule in 32-bit ARGB color filling bounds (pixels).
func FillARGB(c *walk.Canvas, bounds walk.Rectangle, color uint32) error {
	return withBrushARGB(c, bounds, color, func(g, brush uintptr) error {
		b := bounds
		d := min(b.Width, b.Height)
		rect := walk.Rectangle{X: b.X + d/2, Y: b.Y, Width: b.Width - d, Height: b.Height}
		if b.Height > b.Width {
			rect = walk.Rectangle{X: b.X, Y: b.Y + d/2, Width: b.Width, Height: b.Height - d}
		}
		if err := call(pFillEllipseI, g, brush, uintptr(b.X), uintptr(b.Y), uintptr(d), uintptr(d)); err != nil {
			return err
		}
		if err := call(pFillEllipseI, g, brush, uintptr(b.X+b.Width-d), uintptr(b.Y+b.Height-d), uintptr(d), uintptr(d)); err != nil {
			return err
		}
		return fillRect(g, brush, rect)
	})
}

// FillRounded paints an anti-aliased rectangle in color filling bounds (pixels), its corners
// rounded with radius r. For message bubbles and cards.
func FillRounded(c *walk.Canvas, bounds walk.Rectangle, r int, color walk.Color) error {
	return FillRoundedARGB(c, bounds, r, argb(color))
}

// FillRoundedARGB paints an anti-aliased rectangle in 32-bit ARGB color filling bounds (pixels),
// its corners rounded with radius r.
func FillRoundedARGB(c *walk.Canvas, bounds walk.Rectangle, r int, color uint32) error {
	return withBrushARGB(c, bounds, color, func(g, brush uintptr) error {
		b := bounds
		r := max(1, min(r, b.Width/2, b.Height/2))
		d := 2 * r
		for _, p := range [][2]int{{b.X, b.Y}, {b.X + b.Width - d, b.Y}, {b.X, b.Y + b.Height - d}, {b.X + b.Width - d, b.Y + b.Height - d}} {
			if err := call(pFillEllipseI, g, brush, uintptr(p[0]), uintptr(p[1]), uintptr(d), uintptr(d)); err != nil {
				return err
			}
		}
		if err := fillRect(g, brush, walk.Rectangle{X: b.X + r, Y: b.Y, Width: b.Width - d, Height: b.Height}); err != nil {
			return err
		}
		return fillRect(g, brush, walk.Rectangle{X: b.X, Y: b.Y + r, Width: b.Width, Height: b.Height - d})
	})
}

// fillRect fills r unless it is empty.
func fillRect(g, brush uintptr, r walk.Rectangle) error {
	if r.Width <= 0 || r.Height <= 0 {
		return nil
	}
	return call(pFillRectangleI, g, brush, uintptr(r.X), uintptr(r.Y), uintptr(r.Width), uintptr(r.Height))
}

// withBrush runs fill with anti-aliased GDI+ graphics on c and a solid brush in color.
func withBrush(c *walk.Canvas, bounds walk.Rectangle, color walk.Color, fill func(g, brush uintptr) error) error {
	return withBrushARGB(c, bounds, argb(color), fill)
}

// withBrushARGB runs fill with anti-aliased GDI+ graphics on c and a solid brush in 32-bit ARGB color.
func withBrushARGB(c *walk.Canvas, bounds walk.Rectangle, argb uint32, fill func(g, brush uintptr) error) error {
	if bounds.Width <= 0 || bounds.Height <= 0 {
		return fmt.Errorf("icons: empty bounds")
	}
	if err := startup(); err != nil {
		return err
	}
	var g, brush uintptr
	if err := call(pCreateFromHDC, uintptr(c.HDC()), uintptr(unsafe.Pointer(&g))); err != nil {
		return err
	}
	defer call(pDeleteGraphics, g)
	if err := call(pSetSmoothingMode, g, smoothingAntiAlias); err != nil {
		return err
	}
	// integer bounds are pixel edges, not pixel centres, so straight edges stay crisp
	if err := call(pSetPixelOffsetMode, g, pixelOffsetHalf); err != nil {
		return err
	}
	if err := call(pCreateSolidFill, uintptr(argb), uintptr(unsafe.Pointer(&brush))); err != nil {
		return err
	}
	defer call(pDeleteBrush, brush)
	return fill(g, brush)
}

// Bitmap returns a sizePx x sizePx bitmap of the icon on a transparent background.
func Bitmap(id Icon, sizePx int, color walk.Color) (*walk.Bitmap, error) {
	if _, ok := definitions[id]; !ok {
		return nil, fmt.Errorf("icons: unknown icon %d", id)
	}
	if sizePx <= 0 {
		return nil, fmt.Errorf("icons: invalid size %d", sizePx)
	}
	if err := startup(); err != nil {
		return nil, err
	}
	// GDI+ draws straight-alpha BGRA into our own buffer; walk's HBITMAP
	// conversion wants premultiplied, which we do afterwards.
	buf := make([]byte, sizePx*sizePx*4)
	var bmp uintptr
	if err := call(pCreateBitmapScan0, uintptr(sizePx), uintptr(sizePx), uintptr(sizePx*4), pixelFormat32ARGB, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&bmp))); err != nil {
		return nil, err
	}
	defer call(pDisposeImage, bmp)
	var g uintptr
	if err := call(pGetImageGraphics, bmp, uintptr(unsafe.Pointer(&g))); err != nil {
		return nil, err
	}
	err := render(g, id, walk.Rectangle{Width: sizePx, Height: sizePx}, color)
	if derr := call(pDeleteGraphics, g); err == nil {
		err = derr
	}
	if err != nil {
		return nil, err
	}
	runtime.KeepAlive(buf)

	img := image.NewRGBA(image.Rect(0, 0, sizePx, sizePx))
	for i := 0; i < len(buf); i += 4 {
		a := uint32(buf[i+3])
		img.Pix[i] = byte(uint32(buf[i+2]) * a / 255)
		img.Pix[i+1] = byte(uint32(buf[i+1]) * a / 255)
		img.Pix[i+2] = byte(uint32(buf[i]) * a / 255)
		img.Pix[i+3] = byte(a)
	}
	return walk.NewBitmapFromImageForDPI(img, 96)
}
