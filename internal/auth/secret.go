package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/xcc3641/hachi/pkg/api"
)

// Credential prefixes (D8).
const (
	PrefixIngestKey    = "hk_pub_" // + 32 hex, stored in clear
	PrefixDevice       = "hk_dev_" // + 64 hex, SHA-256 stored
	PrefixCLI          = "hk_cli_" // + 64 hex, SHA-256 stored
	PrefixUpload       = "hk_up_"  // + 64 hex, SHA-256 stored
	PrefixLegacyUpload = "tindra_" // + 64 hex, migrated from crashlite; hash carried over
)

// prefixHintLen is how much of a new secret is kept in tokens.prefix_hint.
const prefixHintLen = 12

// HashToken is the stored form of a bearer secret: lowercase hex SHA-256.
func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// TokenKindOf classifies a bearer secret by its prefix and checks the
// "<prefix><64 lowercase hex>" shape. It never touches the database.
func TokenKindOf(raw string) (api.TokenKind, bool) {
	for _, c := range []struct {
		prefix string
		kind   api.TokenKind
	}{
		{PrefixDevice, api.TokenDevice},
		{PrefixCLI, api.TokenCLI},
		{PrefixUpload, api.TokenUpload},
		{PrefixLegacyUpload, api.TokenUpload},
	} {
		if rest, ok := strings.CutPrefix(raw, c.prefix); ok {
			return c.kind, isHex(rest, 64)
		}
	}
	return "", false
}

func isHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// isUUID reports whether s is a lower-case 8-4-4-4-12 hex UUID.
func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if s[i] != '-' {
				return false
			}
			continue
		}
		if c := s[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b) // crypto/rand.Read never fails (Go ≥ 1.24)
	return hex.EncodeToString(b)
}

func newSecret(prefix string) string { return prefix + randomHex(32) }
func newIngestKey() string           { return PrefixIngestKey + randomHex(16) }
func newDSNKey() string              { return randomHex(16) }

func prefixHint(raw string) string {
	if len(raw) > prefixHintLen {
		return raw[:prefixHintLen]
	}
	return raw
}

// --- pair codes ---

// pairAlphabet has no look-alikes: no 0/O, 1/I/L.
const pairAlphabet = "23456789ABCDEFGHJKMNPQRSTUVWXYZ"

const pairCodeLen = 8

func newPairCode() string {
	out := make([]byte, 0, pairCodeLen)
	limit := byte(256 - 256%len(pairAlphabet)) // rejection sampling: no modulo bias
	var b [1]byte
	for len(out) < pairCodeLen {
		_, _ = rand.Read(b[:])
		if b[0] >= limit {
			continue
		}
		out = append(out, pairAlphabet[int(b[0])%len(pairAlphabet)])
	}
	return string(out)
}

// NormalizePairCode drops spaces and dashes and upper-cases, so "k7qx-4m9p"
// and "K7QX 4M9P" are the same code. ok is false when the result cannot be a
// pair code at all (wrong length or a character outside the alphabet).
func NormalizePairCode(code string) (string, bool) {
	var b strings.Builder
	for _, r := range code {
		switch r {
		case ' ', '-', '\t', '\n', '\r':
			continue
		}
		b.WriteRune(r)
	}
	s := strings.ToUpper(b.String())
	if len(s) != pairCodeLen {
		return s, false
	}
	for i := 0; i < len(s); i++ {
		if strings.IndexByte(pairAlphabet, s[i]) < 0 {
			return s, false
		}
	}
	return s, true
}
