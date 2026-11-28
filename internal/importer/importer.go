package importer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/jobs"
	"github.com/xcc3641/hachi/internal/store/ch"
)

// JobName is the job_state row holding the import checkpoint and lease.
const JobName = "import-mixpanel"

// Defaults (load tests: an import batch ≤ 10k rows; smaller + a pause
// keeps the dev ClickHouse from pinning its CPUs).
const (
	DefaultBatchRows = 5000
	DefaultPause     = 200 * time.Millisecond
)

var tokyo = mustTokyo()

func mustTokyo() *time.Location {
	l, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		return time.FixedZone("JST", 9*3600) // Japan has no DST
	}
	return l
}

// Options configures one import run.
type Options struct {
	CH     driver.Conn   // nil in dry-run
	PG     *pgxpool.Pool // nil in dry-run
	Mapper *Mapper
	Files  []File
	DryRun bool
	Force  bool // re-import files the checkpoint says are done
	// BatchRows rows per InsertEvents (default DefaultBatchRows); Pause
	// after each batch (default DefaultPause, < 0 = none).
	BatchRows int
	Pause     time.Duration
	TopKeys   int // property keys reported (default 30)
	Log       *slog.Logger
}

// FileResult is what happened to one file.
type FileResult struct {
	File       string           `json:"file"`
	Day        string           `json:"day"`
	Status     string           `json:"status"` // imported | unchanged | scanned (dry-run)
	SHA256     string           `json:"sha256"`
	Bytes      int64            `json:"bytes"`
	Rows       int64            `json:"rows"`     // rows in the file
	Imported   int64            `json:"imported"` // distinct events written (= expected in ClickHouse)
	Skipped    map[string]int64 `json:"skipped,omitempty"`
	Days       map[string]int64 `json:"days"`               // imported rows by Tokyo day of ts
	Projects   map[string]int64 `json:"projects,omitempty"` // imported rows by hachi slug
	DurationMs int64            `json:"duration_ms"`
}

// KeyCount is a property key and how many rows carried it.
type KeyCount struct {
	Key  string `json:"key"`
	Rows int64  `json:"rows"`
	Kept bool   `json:"kept"`
}

// Report sums a run.
type Report struct {
	DryRun     bool             `json:"dry_run"`
	Files      []FileResult     `json:"files"`
	Rows       int64            `json:"rows"`
	Imported   int64            `json:"imported"`
	Unchanged  int              `json:"unchanged_files"`
	Skipped    map[string]int64 `json:"skipped"`
	Days       map[string]int64 `json:"days"`
	Projects   map[string]int64 `json:"projects"`
	Unmapped   map[string]int64 `json:"unmapped_projects,omitempty"` // Mixpanel project → rows skipped
	TopKeys    []KeyCount       `json:"top_keys,omitempty"`
	KeptKeys   int              `json:"kept_keys"` // distinct top-level keys left in props
	Aliases    int              `json:"aliases"`   // alias candidates (written unless dry-run)
	AnonEvents int64            `json:"anon_events"`
	AnonMerged int64            `json:"anon_events_resolved"`
	DurationMs int64            `json:"duration_ms"`
}

// Cursor is job_state.cursor for JobName.
type Cursor struct {
	Files map[string]FileState `json:"files"`
}

// FileState is the checkpoint of one imported file.
type FileState struct {
	SHA256      string           `json:"sha256"`
	Bytes       int64            `json:"bytes"`
	Rows        int64            `json:"rows"`
	Imported    int64            `json:"imported"`
	Skipped     map[string]int64 `json:"skipped,omitempty"`
	Days        map[string]int64 `json:"days"`
	Fingerprint string           `json:"fingerprint"`
	DoneMs      int64            `json:"done_ms"`
}

// Fingerprint identifies the mapping a file was imported with: rules
// version, project map, country flag.
func (m *Mapper) Fingerprint() string {
	parts := []string{"v" + strconv.Itoa(RulesVersion), "country=" + strconv.FormatBool(m.KeepCountry)}
	for k, t := range m.Targets {
		parts = append(parts, k+"="+strconv.FormatInt(t.ID, 10))
	}
	sort.Strings(parts[2:])
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(sum[:8])
}

// identity collects alias evidence across the files read in one run.
type identity struct {
	anon  map[devKey]int64      // (project, device) seen as "$device:<id>" → rows
	owner map[devKey]aliasClaim // (project, device) → user, earliest claim wins
	alias map[devKey]aliasClaim // explicit $identify / $create_alias: (project, anon id) → user
}

type devKey struct {
	project int64
	id      string
}

type aliasClaim struct {
	to string
	ts time.Time
	id string // record id: the claiming event's id
}

func (c aliasClaim) before(o aliasClaim) bool {
	if !c.ts.Equal(o.ts) {
		return c.ts.Before(o.ts)
	}
	return c.id < o.id
}

func newIdentity() *identity {
	return &identity{anon: map[devKey]int64{}, owner: map[devKey]aliasClaim{}, alias: map[devKey]aliasClaim{}}
}

func (s *identity) add(p int64, m Mapped) {
	id := m.Identity
	claim := func(dst map[devKey]aliasClaim, k devKey, to string) {
		c := aliasClaim{to: to, ts: m.Row.TS, id: m.Row.EventID}
		if cur, ok := dst[k]; !ok || c.before(cur) {
			dst[k] = c
		}
	}
	if id.AnonDevice != "" && m.Skip == "" {
		s.anon[devKey{p, id.AnonDevice}]++
	}
	if id.Device != "" {
		claim(s.owner, devKey{p, id.Device}, id.User)
	}
	if id.AliasAnon != "" && id.AliasTo != "" && id.AliasAnon != id.AliasTo {
		claim(s.alias, devKey{p, id.AliasAnon}, id.AliasTo)
	}
}

// Alias is one anonymous id → person mapping the import derived.
type Alias struct {
	ProjectID  int64
	AnonID     string
	DistinctID string
	TS         time.Time
	RecordID   string
}

// aliases resolves the evidence: a device seen anonymously whose device id
// later rode on an identified event becomes "$device:<id>" → user; explicit
// identity events add their own pair. Returns aliases and how many
// anonymous events they cover.
func (s *identity) aliases() ([]Alias, int64) {
	byAnon := map[devKey]aliasClaim{}
	var covered int64
	for k, n := range s.anon {
		c, ok := s.owner[k]
		if !ok || c.to == devicePrefix+k.id {
			continue
		}
		byAnon[devKey{k.project, devicePrefix + k.id}] = c
		covered += n
	}
	for k, c := range s.alias {
		if cur, ok := byAnon[k]; !ok || c.before(cur) {
			byAnon[k] = c
		}
	}
	out := make([]Alias, 0, len(byAnon))
	for k, c := range byAnon {
		out = append(out, Alias{ProjectID: k.project, AnonID: k.id, DistinctID: c.to, TS: c.ts, RecordID: c.id})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ProjectID != out[j].ProjectID {
			return out[i].ProjectID < out[j].ProjectID
		}
		return out[i].AnonID < out[j].AnonID
	})
	return out, covered
}

// Run imports opt.Files. Re-running is idempotent: event ids and versions
// are deterministic, and unchanged files that were fully imported under
// the same mapping are skipped (opt.Force re-imports them).
func Run(ctx context.Context, opt Options) (*Report, error) {
	start := time.Now()
	if opt.BatchRows <= 0 {
		opt.BatchRows = DefaultBatchRows
	}
	if opt.Pause == 0 {
		opt.Pause = DefaultPause
	}
	if opt.TopKeys <= 0 {
		opt.TopKeys = 30
	}
	if opt.Log == nil {
		opt.Log = slog.New(slog.DiscardHandler)
	}
	if !opt.DryRun && (opt.CH == nil || opt.PG == nil) {
		return nil, errors.New("importer: ClickHouse and Postgres are required unless dry-run")
	}
	rep := &Report{DryRun: opt.DryRun, Skipped: map[string]int64{}, Days: map[string]int64{},
		Projects: map[string]int64{}, Unmapped: map[string]int64{}}
	slugs := map[int64]string{}
	for _, t := range opt.Mapper.Targets {
		slugs[t.ID] = t.Slug
	}

	cur := Cursor{Files: map[string]FileState{}}
	var lease *jobs.Lease
	if !opt.DryRun {
		l, err := jobs.AcquireLease(ctx, opt.PG, JobName, jobs.DefaultOwner(), jobs.DefaultLeaseTTL, false)
		if err != nil {
			return nil, err
		}
		lease = l
		ctx2, cancel := context.WithCancel(ctx)
		defer cancel()
		stop := lease.Keep(cancel)
		defer func() {
			stop()
			_ = lease.Release(context.WithoutCancel(ctx))
		}()
		ctx = ctx2
		if len(lease.Cursor) > 0 {
			if err := json.Unmarshal(lease.Cursor, &cur); err != nil {
				return nil, fmt.Errorf("importer: job_state %s cursor: %w", JobName, err)
			}
			if cur.Files == nil {
				cur.Files = map[string]FileState{}
			}
		}
	}
	fp := opt.Mapper.Fingerprint()
	keys := map[string]int64{}
	ids := newIdentity()

	var runErr error
	for _, f := range opt.Files {
		if err := ctx.Err(); err != nil {
			runErr = err
			break
		}
		fr, err := importFile(ctx, opt, f, fp, cur, keys, ids, slugs, rep.Unmapped)
		if err != nil {
			runErr = err
			break
		}
		rep.Files = append(rep.Files, fr)
		rep.Rows += fr.Rows
		if fr.Status == "unchanged" {
			rep.Unchanged++
			continue
		}
		rep.Imported += fr.Imported
		addAll(rep.Skipped, fr.Skipped)
		addAll(rep.Days, fr.Days)
		addAll(rep.Projects, fr.Projects)
		if !opt.DryRun {
			cur.Files[f.Name] = FileState{SHA256: fr.SHA256, Bytes: fr.Bytes, Rows: fr.Rows, Imported: fr.Imported,
				Skipped: fr.Skipped, Days: fr.Days, Fingerprint: fp, DoneMs: time.Now().UnixMilli()}
			if err := saveCursor(ctx, opt.PG, lease, cur); err != nil {
				runErr = err
				break
			}
		}
		opt.Log.Info("import: file done", "file", f.Name, "rows", fr.Rows, "imported", fr.Imported, "took_ms", fr.DurationMs)
	}

	als, covered := ids.aliases()
	rep.Aliases = len(als)
	rep.AnonMerged = covered
	for _, n := range ids.anon {
		rep.AnonEvents += n
	}
	if runErr == nil && !opt.DryRun && len(als) > 0 {
		if err := WriteAliases(ctx, opt.PG, opt.CH, als); err != nil {
			runErr = err
		}
	}

	for k, n := range keys {
		if keepProp(k) {
			rep.KeptKeys++
		}
		rep.TopKeys = append(rep.TopKeys, KeyCount{Key: k, Rows: n, Kept: keepProp(k)})
	}
	sort.Slice(rep.TopKeys, func(i, j int) bool {
		if rep.TopKeys[i].Rows != rep.TopKeys[j].Rows {
			return rep.TopKeys[i].Rows > rep.TopKeys[j].Rows
		}
		return rep.TopKeys[i].Key < rep.TopKeys[j].Key
	})
	if len(rep.TopKeys) > opt.TopKeys {
		rep.TopKeys = rep.TopKeys[:opt.TopKeys]
	}
	rep.DurationMs = time.Since(start).Milliseconds()

	if !opt.DryRun {
		msg := ""
		if runErr != nil {
			msg = runErr.Error()
		}
		_, _ = opt.PG.Exec(context.WithoutCancel(ctx), `
UPDATE job_state SET last_run_at = $2, last_ok_at = CASE WHEN $3 = '' THEN now() ELSE last_ok_at END,
       last_error = NULLIF($3, ''), updated_at = now()
WHERE name = $1`, JobName, start, msg)
	}
	return rep, runErr
}

func importFile(ctx context.Context, opt Options, f File, fp string, cur Cursor, keys map[string]int64,
	ids *identity, slugs map[int64]string, unmapped map[string]int64) (FileResult, error) {
	t0 := time.Now()
	fr := FileResult{File: f.Name, Day: f.Day, Status: "imported", Skipped: map[string]int64{},
		Days: map[string]int64{}, Projects: map[string]int64{}}
	if opt.DryRun {
		fr.Status = "scanned"
	}
	sum, size, err := fileSum(f.Path)
	if err != nil {
		return fr, fmt.Errorf("importer: %s: %w", f.Name, err)
	}
	fr.SHA256, fr.Bytes = sum, size
	if st, ok := cur.Files[f.Name]; ok && !opt.Force && !opt.DryRun && st.SHA256 == sum && st.Fingerprint == fp && st.DoneMs > 0 {
		fr.Status, fr.Rows, fr.Imported, fr.Skipped, fr.Days = "unchanged", st.Rows, st.Imported, st.Skipped, st.Days
		fr.Projects = nil
		fr.DurationMs = time.Since(t0).Milliseconds()
		return fr, nil
	}

	seen := map[string]struct{}{}
	batch := make([]ch.EventRow, 0, opt.BatchRows)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if !opt.DryRun {
			if err := ch.InsertEvents(ctx, opt.CH, batch); err != nil {
				return fmt.Errorf("importer: %s: %w", f.Name, err)
			}
			if opt.Pause > 0 {
				select {
				case <-time.After(opt.Pause):
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		}
		batch = batch[:0]
		return nil
	}
	_, read, err := scanFile(f.Path, func(r RawRow) error {
		m := opt.Mapper.Map(r)
		for _, k := range m.Keys {
			keys[k]++
		}
		if m.Skip == SkipUnmapped {
			unmapped[m.Project]++
		}
		if m.Skip == "" {
			if _, dup := seen[m.Row.EventID]; dup {
				m.Skip = SkipDuplicate
			} else {
				seen[m.Row.EventID] = struct{}{}
			}
		}
		if m.Skip == "" || m.Skip == SkipIdentity {
			ids.add(m.Row.ProjectID, m)
		}
		if m.Skip != "" {
			fr.Skipped[m.Skip]++
			return nil
		}
		fr.Imported++
		fr.Days[m.Row.TS.In(tokyo).Format(time.DateOnly)]++
		fr.Projects[slugs[m.Row.ProjectID]]++
		batch = append(batch, m.Row)
		if len(batch) >= opt.BatchRows {
			return flush()
		}
		return nil
	})
	fr.Rows = read
	if err != nil {
		return fr, err
	}
	if err := flush(); err != nil {
		return fr, err
	}
	if len(fr.Skipped) == 0 {
		fr.Skipped = nil
	}
	fr.DurationMs = time.Since(t0).Milliseconds()
	return fr, nil
}

func saveCursor(ctx context.Context, pg *pgxpool.Pool, l *jobs.Lease, c Cursor) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	tag, err := pg.Exec(ctx, `UPDATE job_state SET cursor = $2, updated_at = now() WHERE name = $1 AND locked_by = $3`,
		JobName, b, l.Owner)
	if err != nil {
		return fmt.Errorf("importer: save checkpoint: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return jobs.ErrLeaseLost
	}
	return nil
}

// LoadCursor reads the checkpoint without taking the lease (verify).
func LoadCursor(ctx context.Context, pg *pgxpool.Pool) (Cursor, error) {
	c := Cursor{Files: map[string]FileState{}}
	var b []byte
	err := pg.QueryRow(ctx, `SELECT cursor FROM job_state WHERE name = $1`, JobName).Scan(&b)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return c, nil
		}
		return c, fmt.Errorf("importer: load checkpoint: %w", err)
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("importer: load checkpoint: %w", err)
	}
	if c.Files == nil {
		c.Files = map[string]FileState{}
	}
	return c, nil
}

// WriteAliases upserts aliases into Postgres with the identify rule of
// the people pipeline (single hop, smaller (ts, record_id) wins, updated_at
// strictly increasing), then writes the winning rows to ClickHouse and
// reloads the alias dictionaries. The people projector would copy them
// too; writing them here makes an import usable without `hachi serve`.
func WriteAliases(ctx context.Context, pg *pgxpool.Pool, conn driver.Conn, als []Alias) error {
	const chunk = 1000
	for i := 0; i < len(als); i += chunk {
		part := als[i:min(i+chunk, len(als))]
		n := len(part)
		p, a, d, ts, rid := make([]int64, n), make([]string, n), make([]string, n), make([]time.Time, n), make([]string, n)
		for j, x := range part {
			p[j], a[j], d[j], ts[j], rid[j] = x.ProjectID, x.AnonID, x.DistinctID, x.TS, x.RecordID
		}
		if _, err := pg.Exec(ctx, `
INSERT INTO aliases (project_id, anon_id, distinct_id, ts, record_id, updated_at)
SELECT p, a, d, t, r::uuid, clock_timestamp()
FROM unnest($1::bigint[], $2::text[], $3::text[], $4::timestamptz[], $5::text[]) AS u(p, a, d, t, r)
ORDER BY p, a
ON CONFLICT (project_id, anon_id) DO UPDATE
   SET distinct_id = EXCLUDED.distinct_id, ts = EXCLUDED.ts, record_id = EXCLUDED.record_id,
       updated_at = GREATEST(clock_timestamp(), aliases.updated_at + interval '1 millisecond')
 WHERE (EXCLUDED.ts, EXCLUDED.record_id) < (aliases.ts, aliases.record_id)`, p, a, d, ts, rid); err != nil {
			return fmt.Errorf("importer: write aliases: %w", err)
		}
		rows, err := pg.Query(ctx, `
SELECT al.project_id, al.anon_id, al.distinct_id, al.updated_at
FROM aliases al JOIN unnest($1::bigint[], $2::text[]) AS u(p, a) ON al.project_id = u.p AND al.anon_id = u.a`, p, a)
		if err != nil {
			return fmt.Errorf("importer: read aliases: %w", err)
		}
		var out []ch.AliasRow
		for rows.Next() {
			var r ch.AliasRow
			if err := rows.Scan(&r.ProjectID, &r.AnonID, &r.DistinctID, &r.UpdatedAt); err != nil {
				rows.Close()
				return fmt.Errorf("importer: read aliases: %w", err)
			}
			out = append(out, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("importer: read aliases: %w", err)
		}
		if err := ch.InsertAliases(ctx, conn, out); err != nil {
			return err
		}
	}
	return ch.ReloadAliases(ctx, conn)
}

func addAll(dst, src map[string]int64) {
	for k, v := range src {
		dst[k] += v
	}
}
