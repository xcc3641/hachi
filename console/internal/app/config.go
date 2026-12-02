package app

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/xcc3641/hachi/console/internal/nav"
	"github.com/xcc3641/hachi/console/internal/servers"
)

// Config is what the console remembers outside the keychain, in
// config.json of the user data directory: the servers (each with its
// last project, range and page) and the current one. No secrets: each
// device token is in the keychain under conn.TokenKey(server address).
type Config struct {
	servers.List

	// Theme remembers the appearance preference ("light", "dark", "system").
	Theme string `json:"theme,omitempty"`

	// The single-server config of before (M4): Migrate moves it into the
	// list once and clears it.
	Server  string     `json:"server,omitempty"`
	Project string     `json:"project,omitempty"`
	Range   nav.Preset `json:"range,omitempty"`
}

// Migrate is the config a start uses: the old single server becomes the
// current entry of the list (its token stays where it is, keyed by
// address), and the default slots are seeded once.
func Migrate(c Config) Config {
	c.List = servers.Migrate(c.List, c.Server, c.Project, string(c.Range))
	c.Server, c.Project, c.Range = "", "", ""
	return c
}

// ConfigStore loads and saves the Config.
type ConfigStore interface {
	Load() (Config, error)
	Save(Config) error
}

// FileConfig keeps the Config as JSON in a file.
type FileConfig struct{ Path string }

func (f FileConfig) Load() (Config, error) {
	var c Config
	b, err := os.ReadFile(f.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	return c, json.Unmarshal(b, &c)
}

func (f FileConfig) Save(c Config) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(f.Path), 0o700); err != nil {
		return err
	}
	tmp := f.Path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, f.Path)
}

// MemConfig keeps the Config in memory, for tests.
type MemConfig struct {
	mu sync.Mutex
	C  Config
}

func (m *MemConfig) Load() (Config, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.C, nil
}

func (m *MemConfig) Save(c Config) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.C = c
	return nil
}
