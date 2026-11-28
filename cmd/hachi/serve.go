package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/xcc3641/hachi/internal/app"
	"github.com/xcc3641/hachi/internal/config"
)

func init() { register("serve", "run the server (config from HACHI_* env)", runServe) }

func runServe(args []string) int {
	if len(args) > 0 {
		fmt.Fprintln(os.Stderr, "usage: hachi serve   (configure with HACHI_ADDR, HACHI_DATA_DIR, HACHI_PG_DSN, HACHI_CH_DSN, HACHI_ENV)")
		return 2
	}
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "hachi:", err)
		return 1
	}
	cfg.Version = gitSHA
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.Run(ctx, cfg); err != nil {
		fmt.Fprintln(os.Stderr, "hachi:", err)
		return 1
	}
	return 0
}
