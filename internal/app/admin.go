package app

import (
	"context"
	"fmt"

	"github.com/xcc3641/hachi/internal/admin"
)

// adminAPI loads the auth caches, keeps them fresh and serves the management
// endpoints: pairing, projects, keys, tokens, devices, /v1/me, /v1/server
// (M1-5). HACHI_PUBLIC_HOST is the host printed in DSNs (default: request Host).
func adminAPI(ctx context.Context, d *Deps) error {
	if err := d.Auth.Load(ctx); err != nil {
		return fmt.Errorf("auth: load keys: %w", err)
	}
	d.Go("auth-refresh", d.Auth.Run)
	admin.New(d.Auth, admin.Options{PublicHost: d.Cfg.PublicHost, Version: d.Cfg.Version, Commit: d.Cfg.Version}).Register(d.Mux)
	return nil
}
