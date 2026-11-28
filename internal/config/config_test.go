package config

import "testing"

func TestLoad(t *testing.T) {
	env := func(m map[string]string) func(string) (string, bool) {
		return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
	}

	c, err := load(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.Addr != DefaultAddr || c.DataDir != DefaultDataDir || c.PGDSN != DefaultPGDSN || c.CHDSN != DefaultCHDSN || c.Env != DefaultEnv {
		t.Fatalf("defaults not applied: %+v", c)
	}

	c, err = load(env(map[string]string{"HACHI_ADDR": "0.0.0.0:1", "HACHI_ENV": "production"}))
	if err != nil {
		t.Fatal(err)
	}
	if c.Addr != "0.0.0.0:1" || c.Env != "production" {
		t.Fatalf("override not applied: %+v", c)
	}

	if _, err := load(env(map[string]string{"HACHI_PG_DSN": ""})); err == nil {
		t.Fatal("explicitly empty DSN must be rejected")
	}
}
