package conn

import (
	"context"
	"testing"
	"time"
)

// reentrantSecrets is a keychain that, like macOS's when it spins the run
// loop, lets "a frame" run in the middle of every call: the frame reads the
// connection's status on the same goroutine. With the connection's mutex held
// around a keychain call that is a self-deadlock: the app never showed its
// window (2026-11-28).
type reentrantSecrets struct {
	c     *Conn
	store map[string][]byte
	calls int
}

func (s *reentrantSecrets) frame() {
	s.calls++
	if s.c != nil {
		_ = s.c.Status()
		_ = s.c.Session()
	}
}

func (s *reentrantSecrets) Get(key string) ([]byte, error) {
	s.frame()
	v, ok := s.store[key]
	if !ok {
		return nil, ErrNoSecret
	}
	return v, nil
}

func (s *reentrantSecrets) Set(key string, v []byte) error {
	s.frame()
	s.store[key] = v
	return nil
}

func (s *reentrantSecrets) Delete(key string) error {
	s.frame()
	delete(s.store, key)
	return nil
}

func within(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { fn(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("%s: deadlock: the connection held its mutex across a keychain call", what)
	}
}

func TestKeychainCallsDoNotHoldTheMutex(t *testing.T) {
	const server = "http://127.0.0.1:1" // nothing listens: Probe fails fast, no network needed
	sec := &reentrantSecrets{store: map[string][]byte{TokenKey(server): []byte("hk_dev_test")}}
	c := New(Options{Secrets: sec})
	sec.c = c

	within(t, "Restore with a stored token", func() {
		if st := c.Restore(server); st != Checking {
			t.Errorf("Restore = %v, want Checking", st)
		}
	})
	within(t, "Restore without a token", func() {
		if st := c.Restore("http://127.0.0.1:2"); st != Unpaired {
			t.Errorf("Restore = %v, want Unpaired", st)
		}
	})
	within(t, "Disconnect (drops the token)", func() {
		c.Restore(server)
		_ = c.Disconnect(context.Background())
	})
	if _, ok := sec.store[TokenKey(server)]; ok {
		t.Error("Disconnect left the token in the keychain")
	}
	if sec.calls < 3 {
		t.Errorf("keychain called %d times, the test did not exercise it", sec.calls)
	}
}
