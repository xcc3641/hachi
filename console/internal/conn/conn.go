// Package conn is the console's connection to its hachi server: the
// server address and the device token (kept in the keychain), the
// pkg/api/client of the session, the /v1/me probe, and what a 401 or a
// network failure does to it (state.go). Safe for concurrent use.
package conn

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/api/client"
)

// ErrNoSecret is what Secrets.Get returns for a key it does not have.
var ErrNoSecret = errors.New("no such secret")

// Secrets keeps the device tokens: mygo.Secrets in the app, a map in
// tests.
type Secrets interface {
	Get(key string) ([]byte, error) // ErrNoSecret when absent
	Set(key string, value []byte) error
	Delete(key string) error // nil when absent
}

// Timeouts of the console's requests.
const (
	DialTimeout  = 10 * time.Second
	ProbeTimeout = 15 * time.Second
	// Heartbeat is how often a paired console asks /v1/me, so that a
	// revoked device leaves within the server's 30 s token cache plus
	// this, and an offline one comes back on its own.
	Heartbeat = 15 * time.Second
)

// Options of a Conn.
type Options struct {
	Secrets Secrets
	// Transport under the console's requests; nil = a clone of
	// http.DefaultTransport with DialTimeout.
	Transport http.RoundTripper
	UserAgent string
	// OnChange runs, on any goroutine, after the state, the identity or
	// the error changed.
	OnChange func()
}

// Status is a snapshot of a Conn.
type Status struct {
	State  State
	Server string  // normalized origin; the last one even when unpaired
	Me     *api.Me // nil until a probe or the pairing told
	Err    error   // why the state is Offline or Revoked
	Pairs  int     // pairings that succeeded: a re-pair while paired shows as a change
}

// Conn is the connection of one console window to one server.
type Conn struct {
	opts Options
	base http.RoundTripper

	mu      sync.Mutex
	st      Status
	token   string
	api     *client.Client
	session context.Context
	end     context.CancelFunc
}

// New makes an unpaired Conn.
func New(opts Options) *Conn {
	base := opts.Transport
	if base == nil {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.DialContext = (&net.Dialer{Timeout: DialTimeout, KeepAlive: 30 * time.Second}).DialContext
		t.TLSHandshakeTimeout = DialTimeout
		t.ResponseHeaderTimeout = client.DefaultTimeout
		base = t
	}
	if opts.UserAgent == "" {
		opts.UserAgent = "hachi-console"
	}
	c := &Conn{opts: opts, base: base}
	c.session, c.end = context.WithCancel(context.Background())
	return c
}

// Status returns a snapshot.
func (c *Conn) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.st
}

// API is the client of the session, nil without a token. Its requests
// report to the Conn: a 401 from hachi revokes, a network failure goes
// offline, a success comes back online.
func (c *Conn) API() *client.Client {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.api
}

// Session is canceled when the token goes (revoked, disconnected), and
// with it every request made under it.
func (c *Conn) Session() context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.session
}

func (c *Conn) changed() {
	if c.opts.OnChange != nil {
		c.opts.OnChange()
	}
}

// useToken starts a session with server and token; mu is held.
func (c *Conn) useToken(server, token string) {
	c.end()
	c.session, c.end = context.WithCancel(context.Background())
	c.token = token
	c.st.Server = server
	c.api = client.New(server, token, client.Options{
		HTTPClient: &http.Client{Transport: &observer{base: c.base, c: c, token: token}},
		UserAgent:  c.opts.UserAgent,
	})
}

// dropToken ends the session and forgets the token; mu is held. It returns
// the keychain key to delete: the caller passes it to forget AFTER it has
// released mu. Never call the keychain with mu held: on macOS a keychain
// call can spin the run loop, which draws a frame, whose View calls Status
// and waits for mu on the same thread (the startup hang of 2026-11-28).
func (c *Conn) dropToken() (key string) {
	c.end()
	c.session, c.end = context.WithCancel(context.Background())
	if c.st.Server != "" && c.opts.Secrets != nil {
		key = TokenKey(c.st.Server)
	}
	c.token, c.api, c.st.Me = "", nil, nil
	return key
}

// forget deletes a keychain key returned by dropToken; mu must NOT be held.
func (c *Conn) forget(key string) {
	if key != "" && c.opts.Secrets != nil {
		_ = c.opts.Secrets.Delete(key)
	}
}

// Point sets the server of an unpaired connection without touching the
// keychain: the address shows at once, the token comes with Restore.
func (c *Conn) Point(server string) {
	c.mu.Lock()
	c.st = Status{State: Unpaired, Server: server}
	c.mu.Unlock()
}

// Restore reads the token of server from the keychain: Checking when
// there is one (call Probe next), Unpaired otherwise. A keychain error
// other than a missing entry is kept in Status.Err.
func (c *Conn) Restore(server string) State {
	// Read the keychain before taking mu (see dropToken).
	var tok []byte
	var err error
	if server != "" && c.opts.Secrets != nil {
		tok, err = c.opts.Secrets.Get(TokenKey(server))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.st = Status{State: Unpaired, Server: server}
	if server == "" || c.opts.Secrets == nil {
		return Unpaired
	}
	if err != nil {
		if !errors.Is(err, ErrNoSecret) {
			c.st.Err = err
		}
		return Unpaired
	}
	c.useToken(server, string(tok))
	c.st.State = Checking
	return Checking
}

// Probe asks /v1/me and moves the state by After. It returns the
// request's error.
func (c *Conn) Probe(ctx context.Context) error {
	c.mu.Lock()
	cl, tok, session := c.api, c.token, c.session
	c.mu.Unlock()
	if cl == nil {
		return ErrNotConnected
	}
	ctx, cancel := context.WithTimeout(ctx, ProbeTimeout)
	defer cancel()
	stop := context.AfterFunc(session, cancel)
	defer stop()
	me, err := cl.Me(ctx)
	c.settle(tok, me, err)
	return err
}

// settle applies the outcome of a request made with tok.
func (c *Conn) settle(tok string, me *api.Me, err error) {
	c.mu.Lock()
	if tok != c.token || tok == "" { // a request of an older session
		c.mu.Unlock()
		return
	}
	before := c.st
	next, drop := After(c.st.State, err)
	forgetKey := ""
	if drop {
		forgetKey = c.dropToken()
	}
	defer c.forget(forgetKey) // runs after the Unlock below
	c.st.State = next
	switch {
	case err == nil:
		c.st.Err = nil
		if me != nil && !sameMe(me, c.st.Me) {
			c.st.Me = me
		}
	case next != before.State || next == Offline:
		if Classify(err) != KindCanceled {
			c.st.Err = err
		}
	}
	now := c.st
	c.mu.Unlock()
	if now.State != before.State || now.Err != before.Err || !sameMe(now.Me, before.Me) {
		c.changed()
	}
}

// Pair trades a pair code for a device token at server, keeps the token
// in the keychain and goes Online. server and code are normalized here
// too. On failure the state is left as it was.
func (c *Conn) Pair(ctx context.Context, server, code, deviceName string) (*api.PairResponse, error) {
	srv, err := NormalizeServer(server)
	if err != nil {
		return nil, err
	}
	code, _ = NormalizeCode(code)
	cl := client.New(srv, "", client.Options{
		HTTPClient: &http.Client{Transport: originOnly{c.base}},
		UserAgent:  c.opts.UserAgent,
	})
	ctx, cancel := context.WithTimeout(ctx, ProbeTimeout)
	defer cancel()
	resp, err := cl.Pair(ctx, api.PairRequest{Code: code, DeviceName: strings.TrimSpace(deviceName)})
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(resp.Token, "hk_dev_") {
		return nil, ErrNotHachi
	}
	if c.opts.Secrets != nil {
		if err := c.opts.Secrets.Set(TokenKey(srv), []byte(resp.Token)); err != nil {
			return nil, err
		}
	}
	c.mu.Lock()
	c.useToken(srv, resp.Token)
	d := resp.Device
	c.st = Status{State: Online, Server: srv, Me: &api.Me{Kind: api.TokenDevice, ID: d.ID, Name: d.Name, Role: d.Role, Projects: d.Projects}, Pairs: c.st.Pairs + 1}
	c.mu.Unlock()
	c.changed()
	return resp, nil
}

// Disconnect forgets the token. An admin device first revokes itself on
// the server (DELETE /v1/devices/{id}, best effort): wire.md has no
// self-revoke for member and viewer devices, which only forget it here.
func (c *Conn) Disconnect(ctx context.Context) error {
	c.mu.Lock()
	cl, me := c.api, c.st.Me
	c.mu.Unlock()
	var err error
	if cl != nil && me != nil && me.Role == api.RoleAdmin && me.ID > 0 {
		ctx, cancel := context.WithTimeout(ctx, ProbeTimeout)
		_, err = cl.RevokeDevice(ctx, me.ID)
		cancel()
	}
	c.mu.Lock()
	forgetKey := c.dropToken()
	c.st = Status{State: Unpaired, Server: c.st.Server, Pairs: c.st.Pairs}
	c.mu.Unlock()
	c.forget(forgetKey)
	c.changed()
	return err
}

// Run asks /v1/me every Heartbeat while paired, until ctx ends.
func (c *Conn) Run(ctx context.Context) {
	t := time.NewTicker(Heartbeat)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if c.Status().State.Paired() {
				_ = c.Probe(ctx)
			}
		}
	}
}

// observer reports what each request of the session's client met.
type observer struct {
	base  http.RoundTripper
	c     *Conn
	token string
}

func (o *observer) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := o.base.RoundTrip(r)
	switch {
	case err != nil:
		o.c.settle(o.token, nil, err)
	case resp.StatusCode == http.StatusUnauthorized && resp.Header.Get(api.HeaderHachi) == api.HachiHeaderValue:
		o.c.settle(o.token, nil, &api.Error{Code: api.CodeUnauthorized, Status: resp.StatusCode})
	case resp.StatusCode/100 == 2:
		if o.c.Status().State == Offline {
			o.c.settle(o.token, nil, nil)
		}
	}
	return resp, err
}

// originOnly fails a 2xx answer without X-Hachi: 1, which is not hachi's.
type originOnly struct{ base http.RoundTripper }

func (o originOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := o.base.RoundTrip(r)
	if err == nil && resp.StatusCode/100 == 2 && resp.Header.Get(api.HeaderHachi) != api.HachiHeaderValue {
		resp.Body.Close()
		return nil, ErrNotHachi
	}
	return resp, err
}

func sameMe(a, b *api.Me) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Kind == b.Kind && a.ID == b.ID && a.Name == b.Name && a.Role == b.Role &&
		strings.Join(a.Projects, ",") == strings.Join(b.Projects, ",")
}
