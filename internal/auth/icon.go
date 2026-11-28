package auth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/draw"
	_ "image/gif" // icons given as GIF
	_ "image/jpeg"
	"image/png"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/xcc3641/hachi/pkg/api"
)

// IconSize is the side of a stored bitmap icon in pixels: the console
// shows icons at up to 40 points, 80 pixels on a Retina screen.
const IconSize = 128

// Icon is a project's icon as stored in projects.settings.icon.
type Icon struct {
	Type string // image/png or image/svg+xml
	Data []byte
	SHA  string // first 12 hex digits of the SHA-256 of Data
}

// NormalizeIcon turns an uploaded file into a stored icon: a bitmap (PNG,
// JPEG, GIF) is fitted into an IconSize square, centered on transparency,
// and encoded as PNG; an SVG is kept as given. Anything else, or more
// than api.MaxProjectIconBytes after that, is refused.
func NormalizeIcon(data []byte) (Icon, error) {
	if len(data) == 0 {
		return Icon{}, invalid("icon file is empty")
	}
	if isSVG(data) {
		if len(data) > api.MaxProjectIconBytes {
			return Icon{}, invalid("svg icon is %d bytes, over %d", len(data), api.MaxProjectIconBytes)
		}
		return iconOf("image/svg+xml", data), nil
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return Icon{}, invalid("icon must be a PNG, JPEG, GIF or SVG file")
	}
	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&buf, FitSquare(src, IconSize)); err != nil {
		return Icon{}, err
	}
	if buf.Len() > api.MaxProjectIconBytes {
		return Icon{}, invalid("icon is %d bytes after resizing, over %d", buf.Len(), api.MaxProjectIconBytes)
	}
	return iconOf("image/png", buf.Bytes()), nil
}

func iconOf(typ string, data []byte) Icon {
	sum := sha256.Sum256(data)
	return Icon{Type: typ, Data: data, SHA: hex.EncodeToString(sum[:6])}
}

// isSVG reports whether data is an SVG document: its first element, past
// a byte order mark, an XML declaration, comments and a doctype, is <svg.
func isSVG(data []byte) bool {
	d := bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	for {
		d = bytes.TrimLeft(d, " \t\r\n")
		switch {
		case bytes.HasPrefix(d, []byte("<svg")):
			return true
		case bytes.HasPrefix(d, []byte("<?")), bytes.HasPrefix(d, []byte("<!")):
			end := []byte(">")
			if bytes.HasPrefix(d, []byte("<!--")) {
				end = []byte("-->")
			}
			i := bytes.Index(d, end)
			if i < 0 {
				return false
			}
			d = d[i+len(end):]
		default:
			return false
		}
	}
}

// FitSquare scales src to fit a size × size square (never up) and centers
// it there on transparency. Shrinking averages the source pixels each
// target pixel covers, so a 1024 px logo keeps its edges smooth.
func FitSquare(src image.Image, size int) *image.RGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	rgba := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(rgba, rgba.Bounds(), src, b.Min, draw.Src)
	side := max(w, h)
	tw, th := w, h
	if side > size {
		tw = max(1, (w*size+side/2)/side)
		th = max(1, (h*size+side/2)/side)
		side = size
	}
	scaled := rgba
	if tw != w || th != h {
		scaled = shrink(rgba, tw, th)
	}
	out := image.NewRGBA(image.Rect(0, 0, side, side))
	off := image.Pt((side-tw)/2, (side-th)/2)
	draw.Draw(out, image.Rectangle{Min: off, Max: off.Add(image.Pt(tw, th))}, scaled, image.Point{}, draw.Src)
	return out
}

// shrink is a box filter from src (premultiplied, origin 0,0) to tw × th,
// one axis at a time.
func shrink(src *image.RGBA, tw, th int) *image.RGBA {
	w, h := src.Rect.Dx(), src.Rect.Dy()
	// Horizontal: w × h → tw × h, in float channels.
	mid := make([]float32, tw*h*4)
	for x := range tw {
		spans := boxSpans(x, w, tw)
		for y := range h {
			row := src.Pix[y*src.Stride:]
			var acc [4]float32
			for _, s := range spans {
				p := row[s.i*4 : s.i*4+4]
				for k := range 4 {
					acc[k] += float32(p[k]) * s.w
				}
			}
			copy(mid[(y*tw+x)*4:], acc[:])
		}
	}
	out := image.NewRGBA(image.Rect(0, 0, tw, th))
	for y := range th {
		spans := boxSpans(y, h, th)
		for x := range tw {
			var acc [4]float32
			for _, s := range spans {
				p := mid[(s.i*tw+x)*4:]
				for k := range 4 {
					acc[k] += p[k] * s.w
				}
			}
			o := out.Pix[y*out.Stride+x*4:]
			for k := range 4 {
				o[k] = uint8(min(255, acc[k]+0.5))
			}
		}
	}
	return out
}

type span struct {
	i int
	w float32
}

// boxSpans are the source pixels target pixel t of n covers out of m
// source pixels (m ≥ n), each with the share of it inside, summing to 1.
func boxSpans(t, m, n int) []span {
	scale := float64(m) / float64(n)
	lo, hi := float64(t)*scale, float64(t+1)*scale
	var out []span
	for i := int(lo); i < m && float64(i) < hi; i++ {
		a, b := max(lo, float64(i)), min(hi, float64(i+1))
		if b > a {
			out = append(out, span{i, float32((b - a) / scale)})
		}
	}
	return out
}

type storedIcon struct {
	Type string `json:"type"`
	SHA  string `json:"sha"`
	Data string `json:"data"` // base64
}

// SetProjectIcon stores data, normalized by NormalizeIcon, as the icon of
// project ref; nil data removes it.
func (s *Service) SetProjectIcon(ctx context.Context, a Actor, ref string, data []byte) (api.Project, error) {
	var (
		icon Icon
		err  error
	)
	if data != nil {
		if icon, err = NormalizeIcon(data); err != nil {
			return api.Project{}, err
		}
	}
	var p api.Project
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		cur, err := s.getProject(ctx, tx, ref, true)
		if err != nil {
			return err
		}
		details := map[string]any{"cleared": true}
		if data == nil {
			_, err = tx.Exec(ctx, `UPDATE projects SET settings = settings - 'icon' WHERE id = $1`, cur.ID)
		} else {
			raw, _ := json.Marshal(storedIcon{Type: icon.Type, SHA: icon.SHA, Data: base64.StdEncoding.EncodeToString(icon.Data)})
			_, err = tx.Exec(ctx, `UPDATE projects SET settings = jsonb_set(settings, '{icon}', $2::jsonb) WHERE id = $1`, cur.ID, raw)
			details = map[string]any{"type": icon.Type, "sha": icon.SHA, "bytes": len(icon.Data)}
		}
		if err != nil {
			return err
		}
		if err := audit(ctx, tx, a, "project.icon", cur.ID, "project", strconv.FormatInt(cur.ID, 10), details); err != nil {
			return err
		}
		p, err = s.getProject(ctx, tx, strconv.FormatInt(cur.ID, 10), false)
		return err
	})
	if err != nil {
		return api.Project{}, dbErr(err)
	}
	s.Invalidate()
	return p, nil
}

// ProjectIcon is the stored icon of the project with id; 404 when it has
// none.
func (s *Service) ProjectIcon(ctx context.Context, id int64) (Icon, error) {
	var raw []byte
	err := s.pool.QueryRow(ctx, `SELECT settings->'icon' FROM projects WHERE id = $1`, id).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return Icon{}, notFound("project %d not found", id)
	}
	if err != nil {
		return Icon{}, dbErr(err)
	}
	var st storedIcon
	if len(raw) == 0 || json.Unmarshal(raw, &st) != nil || st.Data == "" {
		return Icon{}, notFound("project has no icon")
	}
	data, err := base64.StdEncoding.DecodeString(st.Data)
	if err != nil {
		return Icon{}, notFound("project has no icon")
	}
	return Icon{Type: st.Type, Data: data, SHA: st.SHA}, nil
}
