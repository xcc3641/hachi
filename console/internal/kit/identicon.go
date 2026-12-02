package kit

import (
	"crypto/sha256"
	"encoding/binary"
	"math"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/style"
)

// IdenticonGrid is the width and height of a user's symmetric mosaic.
const IdenticonGrid = 5

// Identicon is a deterministic 5×5 horizontally symmetric mosaic derived
// from a user id.
type Identicon struct {
	ColorIndex int
	Color      ui.Color
	Cells      [IdenticonGrid][IdenticonGrid]bool
}

// UserIdenticon deterministically derives a color and a 5×5 horizontally
// symmetric cell grid from id using SHA-256.
func UserIdenticon(id string) Identicon {
	sum := sha256.Sum256([]byte(id))
	palette := style.IdenticonColors
	colorIdx := int(binary.BigEndian.Uint32(sum[0:4]) % uint32(len(palette)))

	// Try up to 8 independent 15-bit masks from sum[4:20] so the mosaic
	// stays balanced (neither near-empty nor a solid block).
	var bits uint16
	chosen := false
	for attempt := range 8 {
		off := 4 + attempt*2
		cand := binary.BigEndian.Uint16(sum[off:off+2]) & 0x7FFF
		n := popcount15(cand)
		if n >= 4 && n <= 11 {
			bits = cand
			chosen = true
			break
		}
	}
	if !chosen {
		// Deterministic fallback: center column plus symmetric corners.
		bits = 0x2A54
	}

	var cells [IdenticonGrid][IdenticonGrid]bool
	for row := range IdenticonGrid {
		for col := range 3 {
			bit := uint(row*3 + col)
			on := (bits>>bit)&1 == 1
			cells[row][col] = on
			cells[row][IdenticonGrid-1-col] = on
		}
	}

	return Identicon{
		ColorIndex: colorIdx,
		Color:      palette[colorIdx],
		Cells:      cells,
	}
}

func popcount15(x uint16) int {
	n := 0
	for x != 0 {
		x &= x - 1
		n++
	}
	return n
}

// UserAvatar renders a crisp, deterministic 5×5 mosaic identicon for id
// in a size×size rounded square backed by the active theme's surface.
func UserAvatar(c *ui.Context, id string, size float32) ui.Element {
	ic := UserIdenticon(id)
	t := c.Theme()
	radius := max(float32(3), size*0.22)
	return ui.Box(c).Size(size, size).Radius(radius).Background(t.Surface).Border(1, style.Hairline(t)).Shrink(0).
		Draw(func(p *ui.Painter, r ui.Rect) {
			cell := float32(math.Floor(float64(min(r.W, r.H)-3) / IdenticonGrid))
			if cell < 2 {
				cell = max(float32(1), (min(r.W, r.H)-2)/IdenticonGrid)
			}
			inner := cell * IdenticonGrid
			ox := r.X + (r.W-inner)/2
			oy := r.Y + (r.H-inner)/2
			for row := range IdenticonGrid {
				for col := range IdenticonGrid {
					if ic.Cells[row][col] {
						p.Fill(ui.Rect{
							X: ox + float32(col)*cell,
							Y: oy + float32(row)*cell,
							W: cell,
							H: cell,
						}, ic.Color, 0)
					}
				}
			}
		})
}
