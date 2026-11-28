package app

import (
	"context"

	"github.com/xcc3641/hachi/internal/attachments"
	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/pipeline/crash"
	"github.com/xcc3641/hachi/internal/symbolicate"
)

// crashPipeline runs the crash consumer (M3-4: sentry queue → symbolicate →
// group → issue transaction → $exception into the analytics queue) and
// shares its debug file store, symbolicator and attachment store on d for
// the sentry-cli upload API (M3-2) and the issue API (M3-5).
func crashPipeline(ctx context.Context, d *Deps) error {
	d.DebugFiles = debugfiles.New(d.Cfg.DataDir, d.PG)
	if n, err := d.DebugFiles.CleanTmp(); err != nil || n > 0 {
		d.Log.Info("debugfiles: cleaned temp files", "files", n, "err", err)
	}
	d.Symbolicator = symbolicate.New(d.DebugFiles, symbolicate.Options{Logger: d.Log})
	d.Attachments = attachments.New(d.Cfg.DataDir, d.PG, attachments.Options{})
	p := crash.New(crash.Options{
		Spool: d.SentrySpool, Analytics: d.AnalyticsSpool, DB: d.PG,
		Symbolicator: d.Symbolicator, Attachments: d.Attachments,
		Notifier: crashNotifier(d), Log: d.Log,
	})
	d.Go("crash-consumer", replay(d.SentrySpool, "crash", p.Run))
	d.crashSnapshot = p.Snapshot
	return nil
}
