package sentry

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/flate"
	"github.com/klauspost/compress/gzip"
	"github.com/klauspost/compress/zlib"
	"github.com/klauspost/compress/zstd"
)

// errUnsupportedEncoding: Content-Encoding we do not speak (→ 415).
var errUnsupportedEncoding = errors.New("sentry: unsupported content encoding")

var (
	gzipMagic = []byte{0x1f, 0x8b}
	zstdMagic = []byte{0x28, 0xb5, 0x2f, 0xfd}
)

// decompress undoes Content-Encoding (a comma list is applied right to left)
// and returns at most max bytes; more → ErrTooLarge. With no encoding (or
// "identity") the body is sniffed: some SDKs gzip without saying so.
// Brotli has no magic number and is only honoured when declared.
func decompress(body []byte, contentEncoding string, max int64) ([]byte, error) {
	var encs []string
	for _, e := range strings.Split(contentEncoding, ",") {
		e = strings.ToLower(strings.TrimSpace(e))
		if e != "" && e != "identity" {
			encs = append(encs, e)
		}
	}
	if len(encs) == 0 {
		if e := sniff(body); e != "" {
			encs = []string{e}
		}
	}
	out := body
	for i := len(encs) - 1; i >= 0; i-- {
		var err error
		if out, err = decodeOne(out, encs[i], max); err != nil {
			return nil, err
		}
	}
	if int64(len(out)) > max {
		return nil, fmt.Errorf("%w: %d bytes after decompression", ErrTooLarge, len(out))
	}
	return out, nil
}

func sniff(b []byte) string {
	switch {
	case bytes.HasPrefix(b, gzipMagic):
		return "gzip"
	case bytes.HasPrefix(b, zstdMagic):
		return "zstd"
	case isZlibHeader(b):
		return "deflate"
	}
	return ""
}

// isZlibHeader: RFC 1950 CMF/FLG check. A JSON body starts with '{' (0x7b),
// which never passes it.
func isZlibHeader(b []byte) bool {
	return len(b) >= 2 && b[0]&0x0f == 8 && b[0]>>4 <= 7 && (uint16(b[0])<<8|uint16(b[1]))%31 == 0
}

func decodeOne(b []byte, enc string, max int64) ([]byte, error) {
	var r io.Reader
	switch enc {
	case "gzip", "x-gzip":
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, fmt.Errorf("%w: gzip: %v", ErrInvalidEnvelope, err)
		}
		defer zr.Close()
		r = zr
	case "deflate":
		// HTTP "deflate" is zlib (RFC 1950); some clients send raw RFC 1951.
		if isZlibHeader(b) {
			zr, err := zlib.NewReader(bytes.NewReader(b))
			if err != nil {
				return nil, fmt.Errorf("%w: deflate: %v", ErrInvalidEnvelope, err)
			}
			defer zr.Close()
			r = zr
		} else {
			fr := flate.NewReader(bytes.NewReader(b))
			defer fr.Close()
			r = fr
		}
	case "br":
		r = brotli.NewReader(bytes.NewReader(b))
	case "zstd":
		zr, err := zstd.NewReader(bytes.NewReader(b), zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(uint64(max)+1))
		if err != nil {
			return nil, fmt.Errorf("%w: zstd: %v", ErrInvalidEnvelope, err)
		}
		defer zr.Close()
		r = zr
	default:
		return nil, fmt.Errorf("%w: %q", errUnsupportedEncoding, enc)
	}
	out, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		if errors.Is(err, zstd.ErrDecoderSizeExceeded) || errors.Is(err, zstd.ErrWindowSizeExceeded) {
			return nil, fmt.Errorf("%w: zstd frame exceeds %d bytes", ErrTooLarge, max)
		}
		return nil, fmt.Errorf("%w: %s: %v", ErrInvalidEnvelope, enc, err)
	}
	if int64(len(out)) > max {
		return nil, fmt.Errorf("%w: more than %d bytes after decompression", ErrTooLarge, max)
	}
	return out, nil
}
