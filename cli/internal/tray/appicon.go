package tray

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"math"
)

// AppIcon draws the Paperboat app icon (marketing/public/brand/paperboat-app-icon.svg) at size x size: a rounded
// square in the brand blue gradient with the boat in white fading to pale blue. Notifications, the macOS app
// bundle, the Windows executable and the Linux autostart entry show it.
func AppIcon(size int) *image.NRGBA {
	// The SVG's geometry on its 1024 canvas.
	const (
		canvas            = 1024.0
		square0, square1  = 100.0, 924.0
		radius            = 185.4
		boatX, boatY      = 212.0, 332.0
		boatUnit          = 60.0 // one step of the boat grid
		boatTop, boatBott = 332.0, 692.0
	)
	top := [3]float64{0x42, 0x75, 0xf8}
	mid := [3]float64{0x1d, 0x52, 0xeb}
	bottom := [3]float64{0x0f, 0x3d, 0xd8}
	scale := canvas / float64(size)
	inSquare := func(x, y float64) bool {
		if x < square0 || x >= square1 || y < square0 || y >= square1 {
			return false
		}
		cx := math.Max(square0+radius-x, math.Max(0, x-(square1-radius)))
		cy := math.Max(square0+radius-y, math.Max(0, y-(square1-radius)))
		return cx <= 0 || cy <= 0 || cx*cx+cy*cy <= radius*radius
	}
	inBoat := func(x, y float64) bool {
		u, v := (x-boatX)/boatUnit, (y-boatY)/boatUnit
		return inRects(u, v, sail) || inRects(u, v, hull)
	}
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	const ss = 4
	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			var r, g, b, a float64
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					x := (float64(px) + (float64(sx)+0.5)/ss) * scale
					y := (float64(py) + (float64(sy)+0.5)/ss) * scale
					if !inSquare(x, y) {
						continue
					}
					var c [3]float64
					if inBoat(x, y) {
						t := (y - boatTop) / (boatBott - boatTop)
						c = [3]float64{255 + (0xea-255)*t, 255 + (0xf0-255)*t, 255}
					} else {
						t := (y - square0) / (square1 - square0)
						if t < 0.55 {
							c = lerp3(top, mid, t/0.55)
						} else {
							c = lerp3(mid, bottom, (t-0.55)/0.45)
						}
					}
					r, g, b, a = r+c[0], g+c[1], b+c[2], a+1
				}
			}
			if a > 0 {
				img.SetNRGBA(px, py, color.NRGBA{uint8(r / a), uint8(g / a), uint8(b / a), uint8(math.Round(a / (ss * ss) * 255))})
			}
		}
	}
	return img
}

func lerp3(a, b [3]float64, t float64) [3]float64 {
	return [3]float64{a[0] + (b[0]-a[0])*t, a[1] + (b[1]-a[1])*t, a[2] + (b[2]-a[2])*t}
}

// AppIconPNG is AppIcon encoded as PNG.
func AppIconPNG(size int) []byte {
	var out bytes.Buffer
	_ = png.Encode(&out, AppIcon(size)) // writing to a bytes.Buffer cannot fail
	return out.Bytes()
}

// AppIconICNS is the macOS app bundle icon: PNG entries from 16 to 1024 px (icp4 ... ic10).
func AppIconICNS() []byte {
	var body bytes.Buffer
	for _, entry := range []struct {
		kind string
		size int
	}{{"icp4", 16}, {"icp5", 32}, {"icp6", 64}, {"ic07", 128}, {"ic08", 256}, {"ic09", 512}, {"ic10", 1024}} {
		data := AppIconPNG(entry.size)
		body.WriteString(entry.kind)
		_ = binary.Write(&body, binary.BigEndian, uint32(8+len(data)))
		body.Write(data)
	}
	var out bytes.Buffer
	out.WriteString("icns")
	_ = binary.Write(&out, binary.BigEndian, uint32(8+body.Len()))
	out.Write(body.Bytes())
	return out.Bytes()
}
