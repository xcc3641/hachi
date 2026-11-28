// Package config reads hachi's runtime configuration from environment variables.
package config

import (
	"fmt"
	"os"
)

// Defaults point at the local dev compose stack (deploy/dev), so `hachi serve`
// with no environment works against `make dev-up`. Production sets every value
// explicitly.
const (
	DefaultAddr    = "127.0.0.1:18100"
	DefaultDataDir = "./data"
	DefaultPGDSN   = "postgres://hachi:hachi_dev_pw@127.0.0.1:18200/hachi?sslmode=disable"
	DefaultCHDSN   = "clickhouse://hachi:hachi_dev_pw@127.0.0.1:18202/default"
	DefaultEnv     = "dev"
)

type Config struct {
	Addr    string // HACHI_ADDR: HTTP listen address
	DataDir string // HACHI_DATA_DIR: symbols, attachments, spool, exports
	PGDSN   string // HACHI_PG_DSN: pgx connection string
	CHDSN   string // HACHI_CH_DSN: clickhouse-go native protocol DSN (clickhouse://…:9000/db)
	Env     string // HACHI_ENV: dev / production / …

	// PublicHost is the host printed in DSNs and upload URLs
	// (HACHI_PUBLIC_HOST, e.g. sentry.example.com); "" = the request's Host.
	PublicHost string
	// Version is the build's git sha; `hachi serve` fills it in, not the environment.
	Version string
}

// Load reads the process environment.
func Load() (Config, error) { return load(os.LookupEnv) }

func load(lookup func(string) (string, bool)) (Config, error) {
	get := func(key, def string) string {
		if v, ok := lookup(key); ok {
			return v
		}
		return def
	}
	c := Config{
		Addr:    get("HACHI_ADDR", DefaultAddr),
		DataDir: get("HACHI_DATA_DIR", DefaultDataDir),
		PGDSN:   get("HACHI_PG_DSN", DefaultPGDSN),
		CHDSN:   get("HACHI_CH_DSN", DefaultCHDSN),
		Env:     get("HACHI_ENV", DefaultEnv),

		PublicHost: get("HACHI_PUBLIC_HOST", ""),
	}
	for key, v := range map[string]string{
		"HACHI_ADDR": c.Addr, "HACHI_DATA_DIR": c.DataDir,
		"HACHI_PG_DSN": c.PGDSN, "HACHI_CH_DSN": c.CHDSN,
	} {
		if v == "" {
			return Config{}, fmt.Errorf("config: %s is set but empty", key)
		}
	}
	return c, nil
}
