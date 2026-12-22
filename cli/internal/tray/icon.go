package tray

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"math"
)

// Icon is the tray icon's state, one per menu state class.
type Icon int

const (
	IconConnected   Icon = iota // solid boat
	IconOff                     // whole boat dimmed: turned off, signed out or no service
	IconConnecting              // solid hull, dimmed sail: the daemon is starting or reconnecting
	IconAttention               // "!" badge: sign in again, an error, a rolled-back update
	IconUpdate                  // "↑" badge: an update is available or installing
	IconInbox                   // dot badge: files wait in the Inbox
	IconExit                    // "→" badge: web browsing goes through an exit node
	IconExitBlocked             // "×" badge on a dimmed boat: the exit node carries nothing, web browsing is blocked
)

func (i Icon) String() string {
	return [...]string{"connected", "off", "connecting", "attention", "update", "inbox", "exit", "exit-blocked"}[i]
}

func (i Icon) badged() bool { return i >= IconAttention }

// dim is the alpha of a dimmed part (Tailscale's grey dots; a macOS template keeps alpha).
const dim = 0.35

// The boat is marketing/public/brand/paperboat-mark-ink.svg: steps of 60 units, a 10 x 6 step grid. Each rect is
// x0, y0, x1, y1 in steps; the sail's x edges sit on half steps.
var (
	sail = [][4]float64{{4.5, 0, 5.5, 1}, {3.5, 1, 6.5, 2}, {2.5, 2, 7.5, 3}}
	hull = [][4]float64{{0, 3, 2, 4}, {8, 3, 10, 4}, {1, 4, 9, 5}, {2, 5, 8, 6}}
)

// Render draws the tray icon (Windows, Linux) on a size x size canvas in one colour; alpha carries dimming and
// anti-aliasing. The boat spans the canvas width less a margin; its edges are snapped to whole pixels (left and top
// down, right and bottom up) so it stays sharp at tray sizes, symmetric about the centre.
func Render(state Icon, size int, ink color.NRGBA) *image.NRGBA {
	step := math.Floor(float64(size-1)/10*2) / 2 // px per step, on half pixels
	if step < 1 {
		step = 1
	}
	ox := math.Floor((float64(size) - 10*step) / 2)
	oy := math.Floor((float64(size) - 6*step) / 2)
	return draw(state, size, size, step, ox, oy, newBadge(state, size), ink)
}

// MenuBarWidth and MenuBarHeight are the macOS menu bar image in pixels, drawn for a 2x display: 24 x 18 pt, the
// height of Tailscale's menu bar icon.
const (
	MenuBarWidth  = 48
	MenuBarHeight = 36
)

// RenderMenuBar draws the macOS menu bar template image: the boat at 4 px per step (20 x 12 pt) and Tailscale's badge
// proportions (an 11 pt disc with a 1 pt stroked glyph, measured from its 2x menu bar), anti-aliased for Retina.
func RenderMenuBar(state Icon) *image.NRGBA {
	b := badgeShape{cx: 38, cy: 11, r: 10, ring: 12, stroke: 1.1}
	switch state {
	case IconUpdate: // a stem and an open chevron
		b.segments = [][4]float64{{0, -0.52, 0, 0.55}, {0, -0.52, -0.36, -0.16}, {0, -0.52, 0.36, -0.16}}
	case IconAttention: // a bar and a dot
		b.segments = [][4]float64{{0, -0.5, 0, 0.12}, {0, 0.45, 0, 0.45}}
	case IconExit: // the update arrow, pointing out
		b.segments = [][4]float64{{-0.55, 0, 0.52, 0}, {0.52, 0, 0.16, -0.36}, {0.52, 0, 0.16, 0.36}}
	case IconExitBlocked:
		b.segments = [][4]float64{{-0.38, -0.38, 0.38, 0.38}, {-0.38, 0.38, 0.38, -0.38}}
	case IconInbox:
		b = badgeShape{cx: 41, cy: 8, r: 6, ring: 8}
	}
	// The boat is 40 px of the 48 px image; the other 8 are the badge's. Without a badge the boat sits in the middle,
	// otherwise the boat and badge together fill the image and are centred as one.
	ox := float64(MenuBarWidth-40) / 2
	if state.badged() {
		ox = 0
	}
	return draw(state, MenuBarWidth, MenuBarHeight, 4, ox, 6, b, color.NRGBA{A: 255})
}

func draw(state Icon, w, h int, step, ox, oy float64, b badgeShape, ink color.NRGBA) *image.NRGBA {
	snap := func(r [4]float64) [4]float64 {
		return [4]float64{ox + math.Floor(r[0]*step), oy + math.Round(r[1]*step), ox + math.Ceil(r[2]*step), oy + math.Round(r[3]*step)}
	}
	var sailPx, hullPx [][4]float64
	for _, r := range sail {
		sailPx = append(sailPx, snap(r))
	}
	for _, r := range hull {
		hullPx = append(hullPx, snap(r))
	}
	sailAlpha, hullAlpha := 1.0, 1.0
	switch state {
	case IconOff, IconExitBlocked:
		sailAlpha, hullAlpha = dim, dim
	case IconConnecting:
		sailAlpha = dim
	}
	badge := state.badged()

	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	const ss = 8 // supersamples per axis
	for py := 0; py < h; py++ {
		for px := 0; px < w; px++ {
			var sum float64
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					x, y := float64(px)+(float64(sx)+0.5)/ss, float64(py)+(float64(sy)+0.5)/ss
					sum += coverage(x, y, sailPx, hullPx, sailAlpha, hullAlpha, badge, b)
				}
			}
			if a := sum / (ss * ss); a > 0 {
				img.SetNRGBA(px, py, color.NRGBA{ink.R, ink.G, ink.B, uint8(math.Round(a * float64(ink.A)))})
			}
		}
	}
	return img
}

func inRects(x, y float64, rects [][4]float64) bool {
	for _, r := range rects {
		if x >= r[0] && x < r[2] && y >= r[1] && y < r[3] {
			return true
		}
	}
	return false
}

// badgeShape is the badge disk and its glyph's cut-out rects, in pixels.
type badgeShape struct {
	cx, cy, r, ring float64
	cut             [][4]float64 // pixel-aligned cut-outs (tray sizes)
	segments        [][4]float64 // stroked cut-outs in badge units, -1..1 (menu bar)
	stroke          float64      // half the stroke width of segments, in pixels
}

// nearSegment reports whether (x, y) lies within half of segment ab.
func nearSegment(x, y float64, ab [4]float64, half float64) bool {
	vx, vy := ab[2]-ab[0], ab[3]-ab[1]
	t := 0.0
	if l := vx*vx + vy*vy; l > 0 {
		t = math.Max(0, math.Min(1, ((x-ab[0])*vx+(y-ab[1])*vy)/l))
	}
	return math.Hypot(x-ab[0]-t*vx, y-ab[1]-t*vy) <= half
}

func oddRound(v float64) int {
	n := int(math.Round(v))
	if n%2 == 0 {
		n++
	}
	return n
}

func newBadge(state Icon, size int) badgeShape {
	s := float64(size)
	// Small badges: odd diameter, a 1 px glyph on the centre column. From 11 px: even diameter, a 2 px glyph
	// (the weight of macOS's own badges at 16 pt on a Retina menu bar).
	d, w := oddRound(s*0.38), 1.0
	if d >= 11 {
		d, w = 2*int(math.Round(s*0.19)), 2
	}
	if state == IconInbox {
		d = oddRound(s * 0.26)
	}
	b := badgeShape{cx: s - float64(d)/2, cy: float64(d) / 2, r: float64(d) / 2, ring: float64(d)/2 + math.Max(1, math.Round(s/24))}
	if state == IconInbox {
		b.cx -= math.Round(s / 32)
		b.cy += math.Round(s / 32)
	}
	left := b.cx - w/2
	fd := float64(d)
	top := b.cy - b.r
	switch state {
	case IconAttention: // a bar and a dot
		barTop, barBottom := top+math.Round(fd*0.2), top+math.Round(fd*0.6)
		dotTop := barBottom + math.Max(1, math.Round(fd*0.1))
		b.cut = [][4]float64{{left, barTop, left + w, barBottom}, {left, dotTop, left + w, dotTop + w}}
	case IconUpdate: // an arrowhead of rows widening by one pixel a side, over a stem
		y := top + math.Round(fd*0.18)
		for half := w / 2; half <= w/2+math.Ceil(fd*0.17); half++ {
			b.cut = append(b.cut, [4]float64{b.cx - half, y, b.cx + half, y + 1})
			y++
		}
		b.cut = append(b.cut, [4]float64{left, y, left + w, top + math.Round(fd*0.82)})
	case IconExit: // the update arrow turned a quarter to the right about the disc's centre
		b.cut = newBadge(IconUpdate, size).cut
		for i, r := range b.cut {
			b.cut[i] = [4]float64{b.cx + b.cy - r[3], b.cy + r[0] - b.cx, b.cx + b.cy - r[1], b.cy + r[2] - b.cx}
		}
	case IconExitBlocked: // two diagonals of w x w squares
		for k := -math.Floor(fd * 0.24); k <= math.Floor(fd*0.24); k++ {
			b.cut = append(b.cut, [4]float64{left + k, b.cy - w/2 + k, left + k + w, b.cy + w/2 + k},
				[4]float64{left + k, b.cy - w/2 - k, left + k + w, b.cy + w/2 - k})
		}
	}
	return b
}

// coverage is the alpha at one sample point.
func coverage(x, y float64, sailPx, hullPx [][4]float64, sailAlpha, hullAlpha float64, badge bool, b badgeShape) float64 {
	if badge {
		d := math.Hypot(x-b.cx, y-b.cy)
		if d < b.r {
			if inRects(x, y, b.cut) {
				return 0
			}
			for _, segment := range b.segments {
				if nearSegment((x-b.cx)/b.r, (y-b.cy)/b.r, segment, b.stroke/b.r) {
					return 0
				}
			}
			return 1
		}
		if d < b.ring {
			return 0
		}
	}
	switch {
	case inRects(x, y, sailPx):
		return sailAlpha
	case inRects(x, y, hullPx):
		return hullAlpha
	}
	return 0
}

// PNG encodes Render's image.
func PNG(state Icon, size int, ink color.NRGBA) []byte { return encodePNG(Render(state, size, ink)) }

// PanelPNG is PNG for a Linux panel. fyne.io/systray sends the pixmap with the colour already multiplied by alpha
// (argbForImage) and panels multiply it again, which hid a dimmed white boat on a dark panel: the root makes the two
// give the drawn alpha. Black has no colour to multiply.
func PanelPNG(state Icon, size int, ink color.NRGBA) []byte {
	img := Render(state, size, ink)
	if ink.R > 127 {
		for i := 3; i < len(img.Pix); i += 4 {
			img.Pix[i] = uint8(math.Round(math.Sqrt(float64(img.Pix[i]) * 255)))
		}
	}
	return encodePNG(img)
}

func encodePNG(img image.Image) []byte {
	var out bytes.Buffer
	_ = png.Encode(&out, img) // writing to a bytes.Buffer cannot fail
	return out.Bytes()
}

// ICO packs PNG frames of the given sizes into one .ico (PNG frames: Windows Vista and later); Windows picks the
// frame for the tray's DPI.
func ICO(state Icon, ink color.NRGBA, sizes ...int) []byte {
	var head, body bytes.Buffer
	_ = binary.Write(&head, binary.LittleEndian, [3]uint16{0, 1, uint16(len(sizes))})
	offset := 6 + 16*len(sizes)
	for _, size := range sizes {
		frame := PNG(state, size, ink)
		dim := uint8(size)
		if size >= 256 {
			dim = 0
		}
		_ = binary.Write(&head, binary.LittleEndian, struct {
			W, H, Colors, Reserved uint8
			Planes, Bits           uint16
			Size, Offset           uint32
		}{dim, dim, 0, 0, 1, 32, uint32(len(frame)), uint32(offset)})
		offset += len(frame)
		body.Write(frame)
	}
	head.Write(body.Bytes())
	return head.Bytes()
}
