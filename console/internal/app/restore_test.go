package app

import (
	"context"
	"errors"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/pages"
)

// slowSecrets is a keychain that holds every read until gate closes, as
// macOS does while it asks the user to allow it, and then fails as it
// does when they refuse.
type slowSecrets struct{ gate chan struct{} }

func (s *slowSecrets) Get(string) ([]byte, error) {
	<-s.gate
	return nil, errors.New("user refused")
}
func (s *slowSecrets) Set(string, []byte) error { return nil }
func (s *slowSecrets) Delete(string) error      { return nil }

// The app must come up and draw while the keychain is held, and land on
// the pair page when the read is refused (the startup hang of 2026-11-28).
func TestStartDoesNotWaitForKeychain(t *testing.T) {
	srv := httptest.NewServer(&fake{code: testCode})
	t.Cleanup(srv.Close)
	cfg := &MemConfig{}
	cfg.C.Server = srv.URL
	sec := &slowSecrets{gate: make(chan struct{})}

	var mu sync.Mutex
	var q []func()
	up := make(chan *App, 1)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		a := New(Options{Pages: pages.All, Home: pages.Home, Secrets: sec, Config: cfg, Dev: true})
		a.SetPost(func(fn func()) {
			mu.Lock()
			q = append(q, fn)
			mu.Unlock()
		})
		a.Start(ctx)
		up <- a
	}()
	var a *App
	select {
	case a = <-up:
	case <-time.After(3 * time.Second):
		t.Fatal("New or Start waits for the keychain")
	}
	tt := ui.NewTesterWith(a.View, winW, winH, ui.TesterOptions{})
	tt.Frame()
	if !tt.HasText("正在读取凭据…") {
		t.Fatalf("no splash while the keychain is held; texts %q", tt.Texts())
	}

	close(sec.gate)
	deadline := time.Now().Add(3 * time.Second)
	for !tt.HasText(pairHint) {
		if time.Now().After(deadline) {
			t.Fatalf("no pair page after a refused read; texts %q", tt.Texts())
		}
		mu.Lock()
		run := q
		q = nil
		mu.Unlock()
		for _, fn := range run {
			fn()
		}
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
}
