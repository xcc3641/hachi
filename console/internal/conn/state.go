package conn

// State is where the console stands with its server.
type State int

const (
	Unpaired State = iota // no token: the pair page
	Checking              // a token, asking /v1/me
	Online                // the token works
	Offline               // a token, but no good answer: keep the token, retry
	Revoked               // the server said 401: token cleared, pair page with a notice
)

func (s State) String() string {
	return [...]string{"unpaired", "checking", "online", "offline", "revoked"}[s]
}

// Paired says whether the state has a token (the main window shows).
func (s State) Paired() bool { return s == Checking || s == Online || s == Offline }

// After is the state that the outcome err of a request made in state s
// leads to, and whether the token must be dropped. It is the whole
// connection state machine:
//
//	any paired state, 401 from hachi     → Revoked, drop the token
//	Checking, any other failure          → Offline (keep the token)
//	Online, no answer (network)          → Offline
//	Online, a 4xx / 5xx of one request   → Online (the page shows it)
//	Offline / Checking / Online, success → Online
//	canceled                             → unchanged
//	Unpaired / Revoked                   → unchanged (no token to use)
func After(s State, err error) (next State, dropToken bool) {
	if !s.Paired() {
		return s, false
	}
	switch Classify(err) {
	case KindNone:
		return Online, false
	case KindCanceled:
		return s, false
	case KindUnauthorized:
		return Revoked, true
	case KindOffline:
		return Offline, false
	default: // server, request, not hachi
		if s == Checking {
			return Offline, false
		}
		return s, false
	}
}
