// Package servers is the console's list of hachi servers (pure, tested):
// each with a stable id, a name, its normalized address, an environment
// (local / production) and what the window last showed on it. The device
// token of each is in the keychain under conn.TokenKey(Addr). Two default
// slots, 本地 and 线上, are added once (Seeded); deleted, they stay gone.
package servers

import (
	"errors"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/xcc3641/hachi/console/internal/conn"
)

// Env is what a server is to its user: where they develop, or production.
type Env string

const (
	Local      Env = "local"
	Production Env = "production"
)

// Label is the env in words.
func (e Env) Label() string {
	if e == Production {
		return "线上"
	}
	return "本地"
}

// Envs in the pickers' order.
var Envs = []Env{Local, Production}

// The default slots.
const (
	LocalID   = "local"
	LocalAddr = "http://127.0.0.1:18100"
	ProdID    = "prod"
	ProdAddr  = conn.DefaultServer
)

// Server is one entry of the list. No secrets.
type Server struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Addr string `json:"addr"` // normalized origin (conn.NormalizeServer)
	Env  Env    `json:"env"`
	// Notify is this server's notification switch; nil follows the env
	// (production on, local off).
	Notify  *bool  `json:"notify,omitempty"`
	Project string `json:"project,omitempty"` // slug last chosen
	Range   string `json:"range,omitempty"`   // last preset (custom is not kept)
	Path    string `json:"path,omitempty"`    // page last shown
	// Starred are the projects starred (特别关注) on this server, in the
	// order they were starred; the 总览 page shows them.
	Starred []string `json:"starred,omitempty"`
	SeenMs  int64    `json:"last_connected_ms,omitempty"`
}

// Star adds slug to the starred projects (on) or takes it out, keeping
// the order; it reports a change.
func (s *Server) Star(slug string, on bool) bool {
	i := slices.Index(s.Starred, slug)
	switch {
	case on && i < 0:
		s.Starred = append(s.Starred, slug)
	case !on && i >= 0:
		s.Starred = slices.Delete(s.Starred, i, i+1)
		if len(s.Starred) == 0 {
			s.Starred = nil
		}
	default:
		return false
	}
	return true
}

// NotifyOn says whether this server's new issues are notified.
func (s Server) NotifyOn() bool {
	if s.Notify != nil {
		return *s.Notify
	}
	return s.Env == Production
}

// Host is the address without its scheme, for labels.
func (s Server) Host() string { return conn.HostOf(s.Addr) }

// List is the servers and the current one.
type List struct {
	Servers []Server `json:"servers,omitempty"`
	Current string   `json:"current,omitempty"` // id
	Seeded  bool     `json:"defaults_seeded,omitempty"`
}

// Defaults are the two slots a first start has.
func Defaults() []Server {
	return []Server{
		{ID: LocalID, Name: "本地", Addr: LocalAddr, Env: Local},
		{ID: ProdID, Name: "线上", Addr: ProdAddr, Env: Production},
	}
}

// InferEnv is local for this machine and private networks (loopback,
// RFC 1918 / ULA, link-local, localhost, *.local), production otherwise.
func InferEnv(addr string) Env {
	u, err := url.Parse(addr)
	if err != nil {
		return Production
	}
	h := strings.ToLower(u.Hostname())
	if h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local") {
		return Local
	}
	if ip := net.ParseIP(h); ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified()) {
		return Local
	}
	return Production
}

// Index is the position of the server with id, or -1.
func (l *List) Index(id string) int {
	for i := range l.Servers {
		if l.Servers[i].ID == id {
			return i
		}
	}
	return -1
}

// ByID is the server with id, or nil.
func (l *List) ByID(id string) *Server {
	if i := l.Index(id); i >= 0 {
		return &l.Servers[i]
	}
	return nil
}

// ByAddr is the server at a normalized address, or nil.
func (l *List) ByAddr(addr string) *Server {
	for i := range l.Servers {
		if l.Servers[i].Addr == addr {
			return &l.Servers[i]
		}
	}
	return nil
}

// Cur is the current server; nil only for an empty list.
func (l *List) Cur() *Server {
	if s := l.ByID(l.Current); s != nil {
		return s
	}
	if len(l.Servers) > 0 {
		return &l.Servers[0]
	}
	return nil
}

// Resolve finds the server a deep link's ?server= names: an address
// (normalized first), else a name (any case), else an id.
func (l *List) Resolve(ref string) *Server {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil
	}
	if addr, err := conn.NormalizeServer(ref); err == nil {
		if s := l.ByAddr(addr); s != nil {
			return s
		}
	}
	for i := range l.Servers {
		if strings.EqualFold(l.Servers[i].Name, ref) {
			return &l.Servers[i]
		}
	}
	return l.ByID(ref)
}

// Seed adds the default slots the list lacks (by address), once: after
// it Seeded is set and deleted ones are not added back. It keeps Current
// on a server of the list.
func Seed(l List) List {
	l.Servers = append([]Server(nil), l.Servers...)
	if !l.Seeded {
		var head []Server
		for _, d := range Defaults() {
			if l.ByAddr(d.Addr) == nil && l.ByID(d.ID) == nil {
				head = append(head, d)
			}
		}
		l.Servers = append(head, l.Servers...)
		l.Seeded = true
	}
	if c := l.Cur(); c != nil {
		l.Current = c.ID
	}
	return l
}

// Migrate turns the single-server config of before (its server, project
// and range) into the list: that server becomes the current one, merged
// into a default slot at the same address, and keeps its project and
// range. The token needs no move: its keychain key is by address. The
// defaults are seeded too.
func Migrate(l List, server, project, rng string) List {
	l = Seed(l)
	addr, err := conn.NormalizeServer(server)
	if server == "" || err != nil {
		return l
	}
	s := l.ByAddr(addr)
	if s == nil {
		l.Servers = append(l.Servers, newServer(&l, addr, ""))
		s = &l.Servers[len(l.Servers)-1]
	}
	if s.Project == "" {
		s.Project = project
	}
	if s.Range == "" {
		s.Range = rng
	}
	l.Current = s.ID
	return l
}

// ErrLast refuses to delete the only server.
var ErrLast = errors.New("至少保留一台服务器")

// Add adds a server at addr (normalized here) named name, the host when
// empty, its env inferred; an address the list has gives that server.
// It returns the id.
func (l *List) Add(addr, name string) (string, error) {
	a, err := conn.NormalizeServer(addr)
	if err != nil {
		return "", err
	}
	if s := l.ByAddr(a); s != nil {
		return s.ID, nil
	}
	name = strings.TrimSpace(name)
	if name != "" && l.nameTaken("", name) {
		return "", errors.New("已有一台叫「" + name + "」的服务器")
	}
	s := newServer(l, a, name)
	l.Servers = append(l.Servers, s)
	return s.ID, nil
}

// newServer makes an entry at a normalized addr with a fresh id; the name
// is the host when empty (a number is added while another has it).
func newServer(l *List, addr, name string) Server {
	host := conn.HostOf(addr)
	if name == "" {
		name = host
		for n := 2; l.nameTaken("", name); n++ {
			name = host + " " + itoa(n)
		}
	}
	base := slug(host)
	id := base
	for n := 2; l.ByID(id) != nil; n++ {
		id = base + "-" + itoa(n)
	}
	return Server{ID: id, Name: name, Addr: addr, Env: InferEnv(addr)}
}

func (l *List) nameTaken(except, name string) bool {
	for _, s := range l.Servers {
		if s.ID != except && strings.EqualFold(s.Name, name) {
			return true
		}
	}
	return false
}

// Rename names a server; names are unique, any case, and not empty.
func (l *List) Rename(id, name string) error {
	s := l.ByID(id)
	if s == nil {
		return errors.New("没有这台服务器")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("填写名称")
	}
	if l.nameTaken(id, name) {
		return errors.New("已有一台叫「" + name + "」的服务器")
	}
	s.Name = name
	return nil
}

// SetEnv sets a server's environment.
func (l *List) SetEnv(id string, e Env) {
	if s := l.ByID(id); s != nil && (e == Local || e == Production) {
		s.Env = e
	}
}

// SetNotify sets a server's notification switch.
func (l *List) SetNotify(id string, on bool) {
	if s := l.ByID(id); s != nil {
		s.Notify = &on
	}
}

// Remove deletes a server, but the last one. Deleting the current one
// makes the next current (the previous for the last of the list).
func (l *List) Remove(id string) (Server, error) {
	i := l.Index(id)
	if i < 0 {
		return Server{}, errors.New("没有这台服务器")
	}
	if len(l.Servers) == 1 {
		return Server{}, ErrLast
	}
	gone := l.Servers[i]
	l.Servers = append(l.Servers[:i:i], l.Servers[i+1:]...)
	if l.Current == id {
		l.Current = l.Servers[min(i, len(l.Servers)-1)].ID
	}
	return gone, nil
}

// SetAddr moves a server to another normalized address (it was paired
// there). Another server at that address is removed, its id returned:
// the keychain key is by address, so two cannot share one.
func (l *List) SetAddr(id, addr string) (dropped string) {
	s := l.ByID(id)
	if s == nil || s.Addr == addr {
		return ""
	}
	if o := l.ByAddr(addr); o != nil {
		dropped = o.ID
		if l.Current == dropped {
			l.Current = id
		}
		j := l.Index(dropped)
		l.Servers = append(l.Servers[:j:j], l.Servers[j+1:]...)
		s = l.ByID(id)
	}
	s.Addr = addr
	return dropped
}

func slug(host string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(host) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	s := strings.Trim(b.String(), "-")
	if s == "" {
		s = "server"
	}
	return s
}

func itoa(n int) string { return strconv.Itoa(n) }
