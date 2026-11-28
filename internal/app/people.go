package app

import (
	"context"

	"github.com/xcc3641/hachi/internal/pipeline/people"
)

// peoplePipeline runs the M1-3 profile pipeline: the applier consumes
// "people" from the analytics queue into Postgres; the projector copies
// changed profiles / aliases to ClickHouse once it is migrated. The two never
// wait on each other.
func peoplePipeline(ctx context.Context, d *Deps) error {
	a := people.NewApplier(people.ApplierOptions{PG: d.PG, Consumer: d.AnalyticsSpool.Consumer("people"), Log: d.Log})
	p := people.NewProjector(people.ProjectorOptions{PG: d.PG, Sink: people.CHSink(d.CH), Ready: d.CHReady, Log: d.Log})
	d.Go("people-apply", replay(d.AnalyticsSpool, "people", a.Run))
	d.Go("people-project", p.Run)
	return nil
}
