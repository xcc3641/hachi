package conn

import (
	"errors"
	"net"
	"net/url"
	"strings"
)

// DefaultServer is what the pair page offers first.
const DefaultServer = "https://hachi.example.com"

// CodeAlphabet is the pair code's: no 0/O, 1/I/L (D8).
const CodeAlphabet = "23456789ABCDEFGHJKMNPQRSTUVWXYZ"

// CodeLen is the length of a pair code.
const CodeLen = 8

// NormalizeServer checks a server address and returns its origin,
// "scheme://host[:port]" in lower case without a trailing slash, which
// is also the keychain key's (TokenKey). An address without a scheme
// gets https://. The error is a sentence for the user.
func NormalizeServer(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", errors.New("填写服务器地址")
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", errors.New("地址写法不对，例如 https://hachi.example.com")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return "", errors.New("地址要以 https:// 或 http:// 开头")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", errors.New("地址里缺主机名，例如 https://hachi.example.com")
	}
	if u.User != nil {
		return "", errors.New("地址里不要带用户名或密码")
	}
	if p := strings.Trim(u.Path, "/"); p != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("只填服务器地址，不要带路径，例如 https://hachi.example.com")
	}
	if strings.ContainsAny(host, " _") {
		return "", errors.New("主机名里有不能用的字符")
	}
	out := scheme + "://"
	if strings.Contains(host, ":") { // IPv6
		out += "[" + host + "]"
	} else {
		out += host
	}
	if port := u.Port(); port != "" {
		if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
			port = ""
		}
		if port != "" {
			out += ":" + port
		}
	}
	return out, nil
}

// HostOf is the host[:port] of a normalized server, for the sidebar.
func HostOf(server string) string {
	u, err := url.Parse(server)
	if err != nil {
		return server
	}
	return u.Host
}

// IsLoopback says whether the server is this machine, where plain http
// is fine.
func IsLoopback(server string) bool {
	u, err := url.Parse(server)
	if err != nil {
		return false
	}
	h := u.Hostname()
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// TokenKey is the keychain account the device token of server is kept
// under: the normalized origin + " 设备令牌", one per server, so that the
// entry reads as what it is in Keychain Access.
func TokenKey(server string) string { return server + " 设备令牌" }

// NormalizeCode upper-cases a typed or pasted pair code and drops spaces
// and hyphens. ok is false when a character outside CodeAlphabet is
// left; the result then keeps only the alphabet's.
func NormalizeCode(s string) (code string, ok bool) {
	var b strings.Builder
	ok = true
	for _, r := range strings.ToUpper(s) {
		switch {
		case r == '-' || r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '–' || r == '—':
		case strings.ContainsRune(CodeAlphabet, r):
			b.WriteRune(r)
		default:
			ok = false
		}
	}
	return b.String(), ok
}
