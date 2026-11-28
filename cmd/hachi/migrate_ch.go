package main

import (
	"context"
	"fmt"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/xcc3641/hachi/internal/config"
	"github.com/xcc3641/hachi/internal/store/ch"
)

// ClickHouse half of `hachi migrate` (hooks declared in migrate.go). Unlike
// `hachi serve`, the command fails fast when ClickHouse is unreachable.
func init() {
	migrateCH = func(ctx context.Context, cfg config.Config) error {
		conn, cred, err := openCH(ctx, cfg)
		if err != nil {
			return err
		}
		defer conn.Close()
		return ch.Migrate(ctx, conn, cred)
	}
	statusCH = func(ctx context.Context, cfg config.Config) (any, []string, error) {
		conn, _, err := openCH(ctx, cfg)
		if err != nil {
			return nil, nil, err
		}
		defer conn.Close()
		st, err := ch.Status(ctx, conn)
		if err != nil {
			return nil, nil, err
		}
		lines := make([]string, 0, len(st))
		for _, s := range st {
			at := ""
			if s.AppliedAt != nil {
				at = s.AppliedAt.Format(time.RFC3339)
			}
			lines = append(lines, fmt.Sprintf("%-36s %-9s %s", s.Name, s.State, at))
		}
		return st, lines, nil
	}
}

func openCH(ctx context.Context, cfg config.Config) (driver.Conn, ch.Credentials, error) {
	cred, err := ch.CredentialsFromDSN(cfg.CHDSN)
	if err != nil {
		return nil, cred, err
	}
	conn, err := ch.Open(cfg.CHDSN)
	if err != nil {
		return nil, cred, err
	}
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := ch.Ping(pctx, conn); err != nil {
		conn.Close()
		return nil, cred, fmt.Errorf("unreachable: %w", err)
	}
	return conn, cred, nil
}
