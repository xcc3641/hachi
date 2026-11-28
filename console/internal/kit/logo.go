package kit

import (
	_ "embed"

	"github.com/egoist/mygo/ui"
)

//go:embed brand/hachi-logo.svg
var logoSVG []byte

// Logo is the hachi mark (assets/brand/svg/hachi-logo.svg): the face in
// the brand orange, no tile, for the brand spot of the sidebar and the
// pair page.
var Logo = ui.MustParseSVG(logoSVG)

// LogoMark draws the mark as a square of the given size, in its own colors.
func LogoMark(c *ui.Context, size float32) {
	ui.Image(c, Logo).Size(size, size)
}

// Wordmark is the mark and "hachi" set beside it, the brand spot.
func Wordmark(c *ui.Context, size float32) ui.Element {
	return ui.Row(c).Gap(size * 0.3).AlignItems(ui.Center).Children(func() {
		LogoMark(c, size)
		ui.Text(c, "hachi").FontSize(size * 0.62).FontWeight(700).LetterSpacing(-0.2).SingleLine()
	})
}
