package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/api/client"
)

// Interval is how often the server is asked.
const Interval = 60 * time.Second

// Limit is how many issues each list asks for.
const Limit = 20

// Sender shows a notification: System in the app, a recorder in tests.
type Sender interface {
	Send(ctx context.Context, n Notice) error
}

// File is notify.json: the switches and each server's marks. No secrets.
type File struct {
	Prefs  Prefs            `json:"prefs"`
	States map[string]State `json:"states,omitempty"` // by normalized server origin
}

// Store loads and saves the File.
type Store interface {
	Load() (File, bool, error) // false: there is none yet
	Save(File) error
}

// Source is one server to ask: every paired one, so that working on 本地
// still tells of a new crash on 线上.
type Source struct {
	Server string         // normalized origin: the marks' key and the link's ?server=
	Name   string         // the server's name in the list
	Label  bool           // say which server: more than one is paired
	Client *client.Client // nil while not online: not asked
	On     bool           // this server's switch (Prefs.Enabled is the master)
}

// Sources lists the servers to ask; safe from any goroutine.
type Sources func() []Source

// Options of a Notifier.
type Options struct {
	Store   Store
	Sender  Sender
	Sources Sources
}

// Notifier polls and notifies. Prefs and SetPrefs are safe from any
// goroutine.
type Notifier struct {
	o    Options
	mu   sync.Mutex
	file File
	poll sync.Mutex // one Poll at a time
}

// New loads the File; a missing or unreadable one starts from DefaultPrefs.
func New(o Options) *Notifier {
	n := &Notifier{o: o, file: File{Prefs: DefaultPrefs}}
	if o.Store != nil {
		f, ok, err := o.Store.Load()
		if err != nil {
			log.Printf("hachi-console: notify: %v", err)
		} else if ok {
			n.file = f
		}
	}
	return n
}

// Prefs are the current switches.
func (n *Notifier) Prefs() Prefs {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.file.Prefs
}

// SetPrefs changes the switches and saves them.
func (n *Notifier) SetPrefs(p Prefs) {
	n.mu.Lock()
	n.file.Prefs = p
	f := n.copyFile()
	n.mu.Unlock()
	n.save(f)
}

// State is a server's marks, for tests.
func (n *Notifier) State(server string) State {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.file.States[server]
}

func (n *Notifier) copyFile() File {
	f := File{Prefs: n.file.Prefs, States: map[string]State{}}
	for k, v := range n.file.States {
		f.States[k] = v
	}
	return f
}

func (n *Notifier) save(f File) {
	if n.o.Store == nil {
		return
	}
	if err := n.o.Store.Save(f); err != nil {
		log.Printf("hachi-console: notify: save: %v", err)
	}
}

// Poll asks each online server once and notifies what Decide says,
// tagged with the server (Tag). A server without GET /v1/issues (404) is
// not an error (ErrNoIssueAPI when no other failed): the next poll asks
// again. One server failing does not stop the others.
func (n *Notifier) Poll(ctx context.Context) ([]Notice, error) {
	n.poll.Lock()
	defer n.poll.Unlock()
	if n.o.Sources == nil {
		return nil, nil
	}
	var all []Notice
	var first error
	for _, src := range n.o.Sources() {
		if src.Client == nil {
			continue
		}
		out, err := n.pollOne(ctx, src)
		if err != nil && (first == nil || errors.Is(first, ErrNoIssueAPI)) {
			first = err
		}
		all = append(all, out...)
	}
	return all, first
}

func (n *Notifier) pollOne(ctx context.Context, src Source) ([]Notice, error) {
	cl := src.Client
	newest, err := cl.Issues(ctx, api.IssueListRequest{Status: api.IssueStatusAll, Sort: api.SortFirstSeen, Limit: Limit})
	if err != nil {
		return nil, quiet(err)
	}
	regressed, err := cl.Issues(ctx, api.IssueListRequest{Status: string(api.StatusRegressed), Sort: api.SortLastSeen, Limit: Limit})
	if err != nil {
		return nil, quiet(err)
	}
	n.mu.Lock()
	p := n.file.Prefs
	p.Enabled = p.Enabled && src.On
	st, out := Decide(n.file.States[src.Server], p, newest.Issues, regressed.Issues)
	if n.file.States == nil {
		n.file.States = map[string]State{}
	}
	n.file.States[src.Server] = st
	f := n.copyFile()
	n.mu.Unlock()
	n.save(f)
	out = Tag(out, src)
	if n.o.Sender != nil {
		for _, no := range out {
			if err := n.o.Sender.Send(ctx, no); err != nil {
				return out, err
			}
		}
	}
	return out, nil
}

// ErrNoIssueAPI is Poll's error for a server without GET /v1/issues yet.
var ErrNoIssueAPI = errors.New("notify: the server has no issue list yet")

func quiet(err error) error {
	if client.IsCode(err, api.CodeNotFound) || client.IsCode(err, api.CodeMethodNotAllowed) {
		return ErrNoIssueAPI
	}
	return err
}

// Run polls every Interval until ctx ends; errors are logged, but
// ErrNoIssueAPI, cancellation and a denied permission are quiet.
func (n *Notifier) Run(ctx context.Context) {
	t := time.NewTicker(Interval)
	defer t.Stop()
	for {
		pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		_, err := n.Poll(pctx)
		cancel()
		if err != nil && !errors.Is(err, ErrNoIssueAPI) && !errors.Is(err, ErrDenied) && ctx.Err() == nil {
			log.Printf("hachi-console: notify: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// ErrDenied is a Sender's error when the user does not allow notifications.
var ErrDenied = errors.New("notify: notifications are not allowed")

// FileStore keeps the File as JSON at Path.
type FileStore struct{ Path string }

func (s FileStore) Load() (File, bool, error) {
	var f File
	b, err := os.ReadFile(s.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return f, false, nil
	}
	if err != nil {
		return f, false, err
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return File{}, false, err
	}
	return f, true, nil
}

func (s FileStore) Save(f File) error {
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
		return err
	}
	tmp := s.Path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.Path)
}

// MemStore keeps the File in memory, for tests.
type MemStore struct {
	mu sync.Mutex
	F  File
	OK bool
}

func (m *MemStore) Load() (File, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.F, m.OK, nil
}

func (m *MemStore) Save(f File) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.F, m.OK = f, true
	return nil
}

// Recorder is a Sender that keeps what it was given, for tests.
type Recorder struct {
	mu   sync.Mutex
	Sent []Notice
}

func (r *Recorder) Send(_ context.Context, n Notice) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Sent = append(r.Sent, n)
	return nil
}

// Notices is a copy of what was sent.
func (r *Recorder) Notices() []Notice {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Notice(nil), r.Sent...)
}
