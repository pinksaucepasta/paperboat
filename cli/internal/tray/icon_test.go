package tray

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/png"
	"math"
	"strings"
	"testing"
)

var white = color.NRGBA{255, 255, 255, 255}

func alphaAt(img *image.NRGBA, x, y int) uint8 { return img.NRGBAAt(x, y).A }

// maxAlpha is the strongest alpha in the rect.
func maxAlpha(img *image.NRGBA, r image.Rectangle) uint8 {
	var most uint8
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			most = max(most, alphaAt(img, x, y))
		}
	}
	return most
}

func TestTrayIconsAtEveryTraySize(t *testing.T) {
	for _, size := range []int{16, 20, 24, 32} {
		connected := Render(IconConnected, size, white)
		if connected.Bounds() != image.Rect(0, 0, size, size) {
			t.Fatalf("%d px: bounds %v", size, connected.Bounds())
		}
		// Snapped edges: the plain boat has only fully drawn or empty pixels, so it stays sharp.
		for i := 3; i < len(connected.Pix); i += 4 {
			if a := connected.Pix[i]; a != 0 && a != 255 {
				t.Fatalf("%d px: a blurred pixel (alpha %d) in the plain boat", size, a)
			}
		}
		// Mirror symmetric about the boat's own centre (a 15 px boat at 16 px cannot sit on the canvas centre).
		left, right := size, -1
		for y := 0; y < size; y++ {
			for x := 0; x < size; x++ {
				if alphaAt(connected, x, y) != 0 {
					left, right = min(left, x), max(right, x)
				}
			}
		}
		for y := 0; y < size; y++ {
			for x := left; x <= right; x++ {
				if alphaAt(connected, x, y) != alphaAt(connected, left+right-x, y) {
					t.Fatalf("%d px: not symmetric at (%d,%d)", size, x, y)
				}
			}
		}
		// Off dims the whole boat; connecting dims only the sail (the top rows).
		full := connected.Bounds()
		if got := maxAlpha(Render(IconOff, size, white), full); got > uint8(math.Ceil(dim*255)) {
			t.Errorf("%d px: off has alpha %d, want dimmed", size, got)
		}
		connecting := Render(IconConnecting, size, white)
		if maxAlpha(connecting, image.Rect(0, 0, size, size/2-1)) == 255 || maxAlpha(connecting, image.Rect(0, size/2+1, size, size)) != 255 {
			t.Errorf("%d px: connecting should dim the sail and keep the hull", size)
		}
		// Badges change only the top-right corner and cut a glyph out of their disc.
		for _, state := range []Icon{IconAttention, IconUpdate, IconInbox, IconExit, IconExitBlocked} {
			badged := Render(state, size, white)
			for y := 0; y < size; y++ {
				for x := 0; x < size; x++ {
					boat := connected
					if state == IconExitBlocked { // the one badge on a dimmed boat
						boat = Render(IconOff, size, white)
					}
					if (x < size/2 || y > size/2) && alphaAt(badged, x, y) != alphaAt(boat, x, y) {
						t.Fatalf("%d px %s: changed (%d,%d), outside the badge corner", size, state, x, y)
					}
				}
			}
			b := newBadge(state, size)
			if state >= IconExit { // the arrow's stem and the cross meet in the disc's centre
				if a := alphaAt(badged, int(b.cx), int(b.cy)); a != 0 {
					t.Errorf("%d px %s: no glyph cut out at the disc centre (alpha %d)", size, state, a)
				}
			} else if state != IconInbox && alphaAt(badged, int(b.cx), int(b.cy)-1) != 0 && alphaAt(badged, int(b.cx)-1, int(b.cy)-1) != 0 {
				t.Errorf("%d px %s: no glyph cut out at the disc centre", size, state)
			}
		}
	}
}

func TestMenuBarTemplate(t *testing.T) {
	for state := IconConnected; state <= IconExitBlocked; state++ {
		img := RenderMenuBar(state)
		if img.Bounds() != image.Rect(0, 0, MenuBarWidth, MenuBarHeight) {
			t.Fatalf("%s: bounds %v", state, img.Bounds())
		}
		// A template image: black ink, meaning in alpha only (macOS tints it for the menu bar's appearance).
		for i := 0; i < len(img.Pix); i += 4 {
			if img.Pix[i+3] != 0 && (img.Pix[i] != 0 || img.Pix[i+1] != 0 || img.Pix[i+2] != 0) {
				t.Fatalf("%s: a coloured pixel in a template image", state)
			}
		}
		if maxAlpha(img, img.Bounds()) == 0 {
			t.Fatalf("%s: empty", state)
		}
	}
	// The plain boat sits in the middle of the image: the status item centres the whole image.
	for _, state := range []Icon{IconConnected, IconOff, IconConnecting} {
		img := RenderMenuBar(state)
		left, right := MenuBarWidth, -1
		for y := 0; y < MenuBarHeight; y++ {
			for x := 0; x < MenuBarWidth; x++ {
				if alphaAt(img, x, y) != 0 {
					left, right = min(left, x), max(right, x)
				}
			}
		}
		if margin := MenuBarWidth - 1 - right; left != margin {
			t.Errorf("%s: %d px empty on the left and %d on the right, want the boat centred", state, left, margin)
		}
	}
	// The exit node icons: a glyph in the disc's centre, and a dimmed boat only while browsing is blocked.
	for state, boat := range map[Icon]uint8{IconExit: 255, IconExitBlocked: uint8(math.Ceil(dim * 255))} {
		img := RenderMenuBar(state)
		if a, hull := alphaAt(img, 38, 11), alphaAt(img, 10, 28); a > 64 || hull > boat || hull < boat-1 {
			t.Errorf("%s: disc centre alpha %d, hull alpha %d (want %d)", state, a, hull, boat)
		}
	}
	// The update arrow and attention mark are stroked out of the disc: its centre column is clear above the middle.
	for _, state := range []Icon{IconUpdate, IconAttention} {
		if a := alphaAt(RenderMenuBar(state), 38, 8); a > 64 {
			t.Errorf("%s: glyph missing at the disc (alpha %d)", state, a)
		}
	}
}

// The boat of a Linux icon is as visible as drawn after the panel multiplies by alpha a second time.
func TestPanelPNGSurvivesASecondAlpha(t *testing.T) {
	want, got := Render(IconOff, 24, white), PanelPNG(IconOff, 24, white)
	img, err := png.Decode(bytes.NewReader(got))
	if err != nil {
		t.Fatal(err)
	}
	r, _, _, a := img.At(12, 14).RGBA()
	if shown, drawn := float64(r)/0xffff*float64(a)/0xffff, float64(alphaAt(want, 12, 14))/255; math.Abs(shown-drawn) > 0.01 || drawn == 0 {
		t.Fatalf("shown %.2f, drawn %.2f", shown, drawn)
	}
}

func TestICOFrames(t *testing.T) {
	sizes := []int{16, 20, 24, 32}
	ico := ICO(IconUpdate, white, sizes...)
	var head [3]uint16
	if err := binary.Read(bytes.NewReader(ico), binary.LittleEndian, &head); err != nil || head != [3]uint16{0, 1, uint16(len(sizes))} {
		t.Fatalf("header %v %v", head, err)
	}
	for i, size := range sizes {
		entry := ico[6+16*i:]
		length, offset := binary.LittleEndian.Uint32(entry[8:]), binary.LittleEndian.Uint32(entry[12:])
		if int(entry[0]) != size || int(offset+length) > len(ico) {
			t.Fatalf("entry %d: width %d, frame %d+%d of %d", i, entry[0], offset, length, len(ico))
		}
		frame, err := png.Decode(bytes.NewReader(ico[offset : offset+length]))
		if err != nil || frame.Bounds().Dx() != size {
			t.Fatalf("entry %d: %v %v", i, frame, err)
		}
	}
}

func TestAppIcon(t *testing.T) {
	img := AppIcon(256)
	if alphaAt(img, 0, 0) != 0 || alphaAt(img, 128, 128) != 255 {
		t.Fatalf("want a transparent corner and an opaque centre, got %d and %d", alphaAt(img, 0, 0), alphaAt(img, 128, 128))
	}
	icns := AppIconICNS()
	if string(icns[:4]) != "icns" || int(binary.BigEndian.Uint32(icns[4:])) != len(icns) {
		t.Fatalf("bad icns header")
	}
	var kinds []string
	for at := 8; at < len(icns); {
		kind, length := string(icns[at:at+4]), int(binary.BigEndian.Uint32(icns[at+4:]))
		if _, err := png.Decode(bytes.NewReader(icns[at+8 : at+length])); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		kinds = append(kinds, kind)
		at += length
	}
	if got := strings.Join(kinds, " "); got != "icp4 icp5 icp6 ic07 ic08 ic09 ic10" {
		t.Fatalf("entries %s", got)
	}
}

func TestProtocolLines(t *testing.T) {
	var got []Request
	err := Lines(strings.NewReader("{\"action\":\"connect\"}\n{\"action\":\"quit\"}\n"), func(r Request) error {
		got = append(got, r)
		return nil
	})
	if err != nil || len(got) != 2 || got[1].Action != "quit" {
		t.Fatalf("got %v %v", got, err)
	}
	if err := Lines(strings.NewReader("{not json\n"), func(Request) error { return nil }); err == nil {
		t.Fatal("a broken line was accepted")
	}
	long := "{\"action\":\"" + strings.Repeat("x", maxLine) + "\"}\n"
	if err := Lines(strings.NewReader(long), func(Request) error { return nil }); !errors.Is(err, ErrLineTooLong) {
		t.Fatalf("an over-long line: %v", err)
	}
	stop := errors.New("stop")
	if err := Lines(strings.NewReader("{}\n{}\n"), func(Request) error { return stop }); !errors.Is(err, stop) {
		t.Fatalf("next's error was lost: %v", err)
	}
}
