package app

import (
	"context"
	"os"

	"github.com/xcc3641/hachi/internal/jobs"
)

// backgroundJobs runs the scheduled jobs (M1-7): events-export and
// crash-export (Parquet for data-lake, daily 00:20 / 00:25 Asia/Tokyo,
// catch-up at startup). Tunables: HACHI_EXPORT_DIR, HACHI_EXPORT_DAYS,
// HACHI_EXPORT_TODAY, HACHI_EXPORT_AT, HACHI_EXPORT_ROW_GROUP,
// HACHI_EXPORT_SHARD_ROWS.
func backgroundJobs(ctx context.Context, d *Deps) error {
	c, err := jobs.ExportConfigFromEnv(os.LookupEnv, d.Cfg.DataDir)
	if err != nil {
		return err
	}
	r := jobs.New(jobs.Options{PG: d.PG, Log: d.Log})
	for _, j := range jobs.Builtin(jobs.Deps{PG: d.PG, CH: d.CH, Ready: d.CHReady, Log: d.Log}, c) {
		r.Register(j)
	}
	d.Go("jobs", r.Run)
	return nil
}
