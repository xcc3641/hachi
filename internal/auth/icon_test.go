package auth

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"testing"
)

func pngOf(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func solid(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, c.A
	}
	return img
}

func TestNormalizeIconBitmapIsFittedInto128(t *testing.T) {
	orange := color.RGBA{0xE8, 0x69, 0x2E, 0xFF}
	ic, err := NormalizeIcon(pngOf(t, solid(1024, 512, orange)))
	if err != nil {
		t.Fatal(err)
	}
	if ic.Type != "image/png" || len(ic.SHA) != 12 {
		t.Fatalf("type %q sha %q", ic.Type, ic.SHA)
	}
	img, err := png.Decode(bytes.NewReader(ic.Data))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != IconSize || b.Dy() != IconSize {
		t.Fatalf("size %v", b)
	}
	// 1024×512 → 128×64, centered: rows 32..95 are the logo, the rest clear.
	if _, _, _, a := img.At(64, 10).RGBA(); a != 0 {
		t.Fatalf("padding not transparent: alpha %d", a)
	}
	r, g, b, a := img.At(64, 64).RGBA()
	if r>>8 != 0xE8 || g>>8 != 0x69 || b>>8 != 0x2E || a>>8 != 0xFF {
		t.Fatalf("center %x %x %x %x", r>>8, g>>8, b>>8, a>>8)
	}
	// Same bytes, same version.
	again, _ := NormalizeIcon(pngOf(t, solid(1024, 512, orange)))
	if again.SHA != ic.SHA {
		t.Fatalf("sha not stable: %s vs %s", again.SHA, ic.SHA)
	}
}

func TestNormalizeIconSmallIsNotScaledUp(t *testing.T) {
	var b bytes.Buffer
	if err := jpeg.Encode(&b, solid(32, 32, color.RGBA{10, 20, 30, 255}), nil); err != nil {
		t.Fatal(err)
	}
	ic, err := NormalizeIcon(b.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	img, _ := png.Decode(bytes.NewReader(ic.Data))
	if img.Bounds().Dx() != 32 || img.Bounds().Dy() != 32 {
		t.Fatalf("size %v", img.Bounds())
	}
}

func TestNormalizeIconSVGAndRefusals(t *testing.T) {
	svg := []byte("\xef\xbb\xbf<?xml version=\"1.0\"?>\n<!-- logo -->\n<!DOCTYPE svg>\n<svg xmlns=\"http://www.w3.org/2000/svg\" viewBox=\"0 0 1 1\"/>")
	ic, err := NormalizeIcon(svg)
	if err != nil || ic.Type != "image/svg+xml" || !bytes.Equal(ic.Data, svg) {
		t.Fatalf("svg: %v %q", err, ic.Type)
	}
	big := append([]byte("<svg>"), bytes.Repeat([]byte(" "), 70<<10)...)
	for name, data := range map[string][]byte{
		"empty":   nil,
		"text":    []byte("hello"),
		"html":    []byte("<html><svg/></html>"),
		"big svg": big,
		"ico":     {0, 0, 1, 0, 1, 0},
	} {
		if _, err := NormalizeIcon(data); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestShrinkAveragesAndKeepsWeights(t *testing.T) {
	for _, c := range [][2]int{{1024, 128}, {300, 128}, {129, 128}, {7, 3}} {
		m, n := c[0], c[1]
		total := 0.0
		for t2 := range n {
			sum := 0.0
			for _, s := range boxSpans(t2, m, n) {
				sum += float64(s.w)
				total += float64(s.w)
			}
			if math.Abs(sum-1) > 1e-5 {
				t.Fatalf("%d→%d pixel %d weights sum %v", m, n, t2, sum)
			}
		}
		if math.Abs(total-float64(n)) > 1e-3 {
			t.Fatalf("%d→%d total %v", m, n, total)
		}
	}
	// A 2×1 black-and-white checker shrunk to 1×1 is mid gray.
	src := image.NewRGBA(image.Rect(0, 0, 2, 1))
	copy(src.Pix, []uint8{0, 0, 0, 255, 255, 255, 255, 255})
	out := shrink(src, 1, 1)
	if got := out.Pix[0]; got < 127 || got > 128 {
		t.Fatalf("gray %d", got)
	}
}
