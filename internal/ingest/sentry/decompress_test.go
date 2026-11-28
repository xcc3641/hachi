package sentry

import (
	"bytes"
	"errors"
	"testing"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/flate"
	"github.com/klauspost/compress/gzip"
	"github.com/klauspost/compress/zlib"
	"github.com/klauspost/compress/zstd"
)

func compress(t testing.TB, enc string, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	var w interface {
		Write([]byte) (int, error)
		Close() error
	}
	switch enc {
	case "gzip":
		w = gzip.NewWriter(&buf)
	case "deflate":
		w = zlib.NewWriter(&buf)
	case "rawdeflate":
		w, _ = flate.NewWriter(&buf, flate.DefaultCompression)
	case "br":
		w = brotli.NewWriter(&buf)
	case "zstd":
		zw, err := zstd.NewWriter(&buf)
		if err != nil {
			t.Fatal(err)
		}
		w = zw
	default:
		return b
	}
	if _, err := w.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestDecompressFormats(t *testing.T) {
	plain := append([]byte("{\"event_id\":\"9ec79c33ec9942ab8353589fcb2e04dc\"}\n{\"type\":\"attachment\",\"length\":"+itoa(len(binaryBlob))+"}\n"), binaryBlob...)
	cases := []struct {
		name, enc, header string
	}{
		{"identity", "", ""},
		{"identity declared", "", "identity"},
		{"gzip", "gzip", "gzip"},
		{"gzip uppercase", "gzip", "GZIP"},
		{"x-gzip", "gzip", "x-gzip"},
		{"deflate (zlib)", "deflate", "deflate"},
		{"deflate (raw)", "rawdeflate", "deflate"},
		{"br", "br", "br"},
		{"zstd", "zstd", "zstd"},
		{"gzip sniffed", "gzip", ""},
		{"zstd sniffed", "zstd", ""},
		{"zlib sniffed", "deflate", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, err := decompress(compress(t, c.enc, plain), c.header, 1<<20)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(out, plain) {
				t.Fatalf("got %d bytes, want %d", len(out), len(plain))
			}
		})
	}
	t.Run("stacked gzip, br", func(t *testing.T) {
		body := compress(t, "br", compress(t, "gzip", plain))
		out, err := decompress(body, "gzip, br", 1<<20)
		if err != nil || !bytes.Equal(out, plain) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestDecompressBombs(t *testing.T) {
	const max = 1 << 20
	zeros := make([]byte, 16<<20) // 16 MiB of zeros compresses to a few KiB
	for _, enc := range []string{"gzip", "deflate", "rawdeflate", "br", "zstd"} {
		t.Run(enc, func(t *testing.T) {
			body := compress(t, enc, zeros)
			if len(body) > 1<<20 {
				t.Fatalf("bomb is not small: %d", len(body))
			}
			hdr := enc
			if enc == "rawdeflate" {
				hdr = "deflate"
			}
			if _, err := decompress(body, hdr, max); !errors.Is(err, ErrTooLarge) {
				t.Fatalf("err = %v, want ErrTooLarge", err)
			}
		})
	}
	t.Run("plain over limit", func(t *testing.T) {
		if _, err := decompress(make([]byte, max+1), "", max); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestDecompressErrors(t *testing.T) {
	if _, err := decompress([]byte("{}"), "gzip", 1<<20); !errors.Is(err, ErrInvalidEnvelope) {
		t.Errorf("declared gzip, plain body: %v", err)
	}
	if _, err := decompress([]byte("{}"), "compress", 1<<20); !errors.Is(err, errUnsupportedEncoding) {
		t.Errorf("unknown encoding: %v", err)
	}
	truncated := compress(t, "gzip", bytes.Repeat([]byte("abc"), 1000))
	if _, err := decompress(truncated[:len(truncated)/2], "gzip", 1<<20); !errors.Is(err, ErrInvalidEnvelope) {
		t.Errorf("truncated gzip: %v", err)
	}
}
