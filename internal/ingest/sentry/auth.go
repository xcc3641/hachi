package sentry

import (
	"net/http"
	"net/url"
	"strings"
)

// publicKeyFromRequest finds the DSN public key in the places Sentry SDKs put
// it, in order: X-Sentry-Auth, Authorization: Sentry …, ?sentry_key=. The
// envelope header "dsn" is the fourth source and is read after parsing
// (publicKeyFromDSN).
func publicKeyFromRequest(r *http.Request) string {
	if k := keyFromAuthHeader(r.Header.Get("X-Sentry-Auth")); k != "" {
		return k
	}
	if k := keyFromAuthHeader(r.Header.Get("Authorization")); k != "" {
		return k
	}
	return strings.TrimSpace(r.URL.Query().Get("sentry_key"))
}

// keyFromAuthHeader parses `Sentry sentry_key=…, sentry_version=7, …`.
// The "Sentry " scheme prefix is optional (some SDKs omit it in
// X-Sentry-Auth); values may be quoted.
func keyFromAuthHeader(h string) string {
	h = strings.TrimSpace(h)
	if h == "" {
		return ""
	}
	if scheme, rest, ok := strings.Cut(h, " "); ok && strings.EqualFold(scheme, "sentry") {
		h = rest
	}
	for _, part := range strings.Split(h, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if ok && strings.EqualFold(strings.TrimSpace(k), "sentry_key") {
			return strings.Trim(strings.TrimSpace(v), `"`)
		}
	}
	return ""
}

// publicKeyFromDSN takes the user part of a DSN
// (https://<public>[:<secret>]@host/<project>).
func publicKeyFromDSN(dsn string) string {
	u, err := url.Parse(strings.TrimSpace(dsn))
	if err != nil || u.User == nil {
		return ""
	}
	return u.User.Username()
}
