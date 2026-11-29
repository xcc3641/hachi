package gallery

// Headless smoke checks of the gallery (no window): every tab builds in
// both themes without a panic, and the pointer picks the bucket under
// it. HACHI_WIDGET_SHOTS=<dir> also writes every sample, light and dark,
// at 2x, for a human to look at.

import (
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/kit"
	"github.com/xcc3641/hachi/console/internal/widgets"
)

func TestTabsBuild(t *testing.T) {
	for _, dark := range []bool{false, true} {
		g := NewState()
		tt := ui.NewTesterWith(func(c *ui.Context) { g.view(c, nil) }, 1100, 800, ui.TesterOptions{Dark: dark})
		for i := range Tabs {
			g.tab = i
			tt.Frame()
			tt.Frame()
		}
	}
}

func TestHoverPicksBucket(t *testing.T) {
	s := NewState()
	d := lineData[0]
	tt := ui.NewTester(func(c *ui.Context) { shotFrame(c, Samples[0], s) }, 960, 380)
	tt.Frame()
	r, ok := tt.Find(plot(d.Title))
	if !ok {
		t.Fatal("no plot area")
	}
	n := d.X.Len()
	for _, i := range []int{0, 7, n - 1} {
		tt.Move(r.X+min(widgets.PointX(i, n)*r.W, r.W-1), r.Y+r.H/2) // the right edge is outside
		if got := s.Lines[0].Hover; got != i {
			t.Errorf("pointer at bucket %d: Hover %d", i, got)
		}
		if !tt.HasText(d.X.Title(i)) {
			t.Errorf("bucket %d: no tooltip %q", i, d.X.Title(i))
		}
	}
	// The legend switches a series off, and on again.
	name := d.Series[1].Name
	if err := tt.Click(name); err != nil {
		t.Fatal(err)
	}
	if !s.Lines[0].Hidden[name] {
		t.Errorf("%s not hidden after a click", name)
	}
	if err := tt.Click(name); err != nil {
		t.Fatal(err)
	}
	if s.Lines[0].Hidden[name] {
		t.Errorf("%s still hidden after a second click", name)
	}
}

// shotFrame is a sample on the page's background, in a card.
func shotFrame(c *ui.Context, s Sample, st *State) {
	t := c.Theme()
	ui.Column(c).Grow(1).Padding(16).Background(t.Background).Children(func() {
		kit.Card(c, func() { s.Build(c, st) })
	})
}

func TestShots(t *testing.T) {
	dir := os.Getenv("HACHI_WIDGET_SHOTS")
	if dir == "" {
		t.Skip("HACHI_WIDGET_SHOTS not set")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, s := range Samples {
		for _, dark := range []bool{false, true} {
			st := NewState()
			w := s.Width
			if w == 0 {
				w = 960
			}
			tt := ui.NewTesterWith(func(c *ui.Context) { shotFrame(c, s, st) }, w, s.Height, ui.TesterOptions{Dark: dark})
			tt.Frame()
			tt.Frame()
			tt.Advance(500 * time.Millisecond)
			if s.HoverLabel != "" {
				r, ok := tt.Find(s.HoverLabel)
				if !ok {
					t.Fatalf("%s: no %q", s.ID, s.HoverLabel)
				}
				tt.Move(r.X+r.W*s.HoverX, r.Y+r.H*s.HoverY)
				tt.Frame()
				tt.Advance(250 * time.Millisecond)
			}
			tt.SetScale(2)
			name := s.ID + "-light.png"
			if dark {
				name = s.ID + "-dark.png"
			}
			f, err := os.Create(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			if err := png.Encode(f, tt.Image()); err != nil {
				t.Fatal(err)
			}
			f.Close()
		}
	}
}
