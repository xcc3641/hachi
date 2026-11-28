package importer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/parquet-go/parquet-go"

	"github.com/xcc3641/hachi/internal/ingest/web"
	"github.com/xcc3641/hachi/internal/jobs"
	"github.com/xcc3641/hachi/internal/store/ch"
)

// Umami history import (M7-3, D29 / D30): data-lake's
// data/umami/raw/raw_<day>.parquet (one row per Umami website_event) plus
// data/umami/event_data/event_data_<day>.parquet (custom event properties,
// one row per key) straight into ClickHouse, with the same event names,
// property keys and value spellings as live /api/send events. See

// SourceUmami is events.import_source for Umami history.
const SourceUmami = "umami"

// UmamiJobName is the job_state row of the Umami import's checkpoint and lease.
const UmamiJobName = "import-umami"

// UmamiRulesVersion changes whenever the mapping changes what lands in a
// row; a changed version re-imports files that are otherwise unchanged.
const UmamiRulesVersion = 1

// Umami event types (website_event.event_type).
const (
	umamiPageview = 1
	umamiCustom   = 2
)

// SkipOtherType: link / pixel / performance rows (not web page events).
const SkipOtherType = "other_type"

// UmamiRaw is one row of raw_<day>.parquet (every column optional).
type UmamiRaw struct {
	Date           *int32  `parquet:"date,date"`
	Time           *int64  `parquet:"time,timestamp(millisecond)"`
	WebsiteID      *string `parquet:"website_id"`
	WebsiteName    *string `parquet:"website_name"`
	Domain         *string `parquet:"domain"`
	SessionID      *string `parquet:"session_id"`
	EventType      *int32  `parquet:"event_type"`
	EventName      *string `parquet:"event_name"`
	URLPath        *string `parquet:"url_path"`
	URLQuery       *string `parquet:"url_query"`
	ReferrerDomain *string `parquet:"referrer_domain"`
	ReferrerPath   *string `parquet:"referrer_path"`
	Country        *string `parquet:"country"`
	City           *string `parquet:"city"`
	Device         *string `parquet:"device"`
	OS             *string `parquet:"os"`
	Browser        *string `parquet:"browser"`
	PageTitle      *string `parquet:"page_title"`
}

// UmamiData is one row of event_data_<day>.parquet.
type UmamiData struct {
	Date        *int32   `parquet:"date,date"`
	Time        *int64   `parquet:"time,timestamp(millisecond)"`
	WebsiteID   *string  `parquet:"website_id"`
	WebsiteName *string  `parquet:"website_name"`
	SessionID   *string  `parquet:"session_id"`
	EventID     *string  `parquet:"event_id"`
	EventName   *string  `parquet:"event_name"`
	URLPath     *string  `parquet:"url_path"`
	DataKey     *string  `parquet:"data_key"`
	DataType    *int32   `parquet:"data_type"`
	StringValue *string  `parquet:"string_value"`
	NumberValue *float64 `parquet:"number_value"`
}

func sv(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// UmamiDay is one lake day: its raw file and, when present, its event data.
type UmamiDay struct {
	Day  string // YYYY-MM-DD, Tokyo (the lake's partition)
	Raw  string // path of raw_<day>.parquet
	Data string // path of event_data_<day>.parquet; "" = none
}

var umamiRawRE = regexp.MustCompile(`^raw_(\d{4}-\d{2}-\d{2})\.parquet$`)

// ListUmamiDays finds the days in dir, which is the lake's data/umami (with
// raw/ and event_data/) or its raw/ directory itself. from / to are
// inclusive Tokyo days, "" = unbounded.
func ListUmamiDays(dir, from, to string) ([]UmamiDay, error) {
	rawDir := dir
	if st, err := os.Stat(filepath.Join(dir, "raw")); err == nil && st.IsDir() {
		rawDir = filepath.Join(dir, "raw")
	}
	dataDir := filepath.Join(filepath.Dir(rawDir), "event_data")
	ents, err := os.ReadDir(rawDir)
	if err != nil {
		return nil, fmt.Errorf("importer: %w", err)
	}
	var out []UmamiDay
	for _, e := range ents {
		m := umamiRawRE.FindStringSubmatch(e.Name())
		if m == nil || e.IsDir() || (from != "" && m[1] < from) || (to != "" && m[1] > to) {
			continue
		}
		d := UmamiDay{Day: m[1], Raw: filepath.Join(rawDir, e.Name())}
		if p := filepath.Join(dataDir, "event_data_"+m[1]+".parquet"); fileExists(p) {
			d.Data = p
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Day < out[j].Day })
	return out, nil
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// UmamiMapper maps Umami website ids or names to hachi projects.
type UmamiMapper struct {
	Targets map[string]Target // website id (lower case) or website name → project
}

func (m *UmamiMapper) target(id, name string) (Target, bool) {
	if t, ok := m.Targets[strings.ToLower(id)]; ok {
		return t, true
	}
	t, ok := m.Targets[name]
	return t, ok
}

// Fingerprint identifies the mapping a day was imported with.
func (m *UmamiMapper) Fingerprint() string {
	parts := []string{"umami v" + strconv.Itoa(UmamiRulesVersion)}
	for k, t := range m.Targets {
		parts = append(parts, k+"="+strconv.FormatInt(t.ID, 10))
	}
	sort.Strings(parts[1:])
	return shortHash(strings.Join(parts, "\n"))
}

var umamiNS = uuid.NewSHA1(uuid.NameSpaceURL, []byte("https://hachi.dev/import/umami"))

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

// scanParquet streams every row of a Parquet file through fn, readChunk rows
// at a time. It returns the footer's row count and the rows read.
func scanParquet[T any](path string, fn func(T) error) (footer, read int64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return 0, 0, err
	}
	pf, err := parquet.OpenFile(f, st.Size())
	if err != nil {
		return 0, 0, err
	}
	r := parquet.NewGenericReader[T](pf)
	defer r.Close()
	footer = pf.NumRows()
	buf := make([]T, readChunk)
	var zero T
	for {
		n, rerr := r.Read(buf)
		for i := 0; i < n; i++ {
			if err := fn(buf[i]); err != nil {
				return footer, read, err
			}
			read++
			buf[i] = zero
		}
		if errors.Is(rerr, io.EOF) {
			return footer, read, nil
		}
		if rerr != nil {
			return footer, read, rerr
		}
	}
}

// --- name normalisation: Umami's detect-browser / detectOS names → the
// families hachi's own UA parser reports (internal/ingest/web/ua.go) ---

var umamiBrowsers = map[string]string{
	"chrome": web.BrowserChrome, "crios": web.BrowserChrome, "chromium-webview": web.BrowserChrome,
	"silk": web.BrowserChrome, "miui": web.BrowserChrome, "yandexbrowser": web.BrowserChrome,
	"safari": web.BrowserSafari, "ios": web.BrowserSafari, "ios-webview": web.BrowserSafari,
	"firefox": web.BrowserFirefox, "fxios": web.BrowserFirefox,
	"edge": web.BrowserEdge, "edge-chromium": web.BrowserEdge, "edge-ios": web.BrowserEdge,
	"opera": web.BrowserOpera, "opera-mini": web.BrowserOpera,
	"samsung": web.BrowserSamsung,
	"wechat":  web.BrowserWeChat, "micromessenger": web.BrowserWeChat,
}

// inAppBrowsers run on the system web view: Safari on iOS, Chrome elsewhere
// (what hachi's parser reports for the same UA).
var inAppBrowsers = map[string]bool{"facebook": true, "instagram": true, "kakaotalk": true}

// UmamiBrowser normalises an Umami browser name (os is hachi's OS family).
func UmamiBrowser(b, os string) string {
	b = strings.ToLower(strings.TrimSpace(b))
	if v, ok := umamiBrowsers[b]; ok {
		return v
	}
	if inAppBrowsers[b] {
		if os == web.OSiOS {
			return web.BrowserSafari
		}
		return web.BrowserChrome
	}
	if b == "" {
		return ""
	}
	return web.BrowserOther
}

// UmamiOS normalises an Umami OS name.
func UmamiOS(o string) string {
	switch o = strings.TrimSpace(o); {
	case o == "":
		return ""
	case o == "iOS":
		return web.OSiOS
	case o == "Android OS":
		return web.OSAndroid
	case o == "Mac OS":
		return web.OSmacOS
	case strings.HasPrefix(o, "Windows"):
		return web.OSWindows
	case o == "Linux":
		return web.OSLinux
	case o == "Chrome OS":
		return web.OSChromeOS
	}
	return web.OSOther
}

// --- mapping ---

type dataKey struct {
	website, session string
	ts               int64
	name, path       string
}

// umamiDataValue renders one event_data row as JSON: numbers as numbers
// (Umami keeps 4 decimals, "75.0000" → 75), booleans as booleans, the rest
// (strings, dates, arrays Umami stored as text) as strings.
func umamiDataValue(r UmamiData) json.RawMessage {
	switch {
	case r.DataType != nil && *r.DataType == 2 && r.NumberValue != nil:
		return json.RawMessage(strconv.FormatFloat(*r.NumberValue, 'f', -1, 64))
	case r.DataType != nil && *r.DataType == 3 && (sv(r.StringValue) == "true" || sv(r.StringValue) == "false"):
		return json.RawMessage(sv(r.StringValue))
	}
	b, _ := json.Marshal(sv(r.StringValue))
	return b
}

// readUmamiData loads a day's event data keyed by the raw row it belongs to
// (website, session, time, event name, path).
func readUmamiData(path string) (map[dataKey]map[string]json.RawMessage, error) {
	out := map[dataKey]map[string]json.RawMessage{}
	if path == "" {
		return out, nil
	}
	_, _, err := scanParquet(path, func(r UmamiData) error {
		if r.Time == nil || sv(r.DataKey) == "" {
			return nil
		}
		k := dataKey{strings.ToLower(sv(r.WebsiteID)), sv(r.SessionID), *r.Time, sv(r.EventName), sv(r.URLPath)}
		m := out[k]
		if m == nil {
			m = map[string]json.RawMessage{}
			out[k] = m
		}
		if _, dup := m[sv(r.DataKey)]; !dup {
			m[sv(r.DataKey)] = umamiDataValue(r)
		}
		return nil
	})
	return out, err
}

// umamiRow is a raw row after the first pass.
type umamiRow struct {
	r     UmamiRaw
	t     Target
	ts    int64
	visit string
	skip  string
}

// assignVisits gives every row its visit id: per (website, Umami session),
// in time order, a new visit after 30 minutes without an event (D29, the
// same rule as live /api/send). Visit id = UUIDv5 of website, session and
// the visit's first event time, so a re-run gets the same ids. Visits are
// cut at the day file boundary (a day is imported on its own).
func assignVisits(rows []*umamiRow) {
	type sk struct{ website, session string }
	by := map[sk][]*umamiRow{}
	for _, r := range rows {
		if r.skip == "" {
			k := sk{strings.ToLower(sv(r.r.WebsiteID)), sv(r.r.SessionID)}
			by[k] = append(by[k], r)
		}
	}
	gap := web.VisitTimeout.Milliseconds()
	for k, rs := range by {
		sort.SliceStable(rs, func(i, j int) bool { return rs[i].ts < rs[j].ts })
		var id string
		var last int64
		for i, r := range rs {
			if i == 0 || r.ts-last >= gap {
				id = uuid.NewSHA1(umamiNS, []byte(strings.Join([]string{"v", k.website, k.session, strconv.FormatInt(r.ts, 10)}, "\x1f"))).String()
			}
			r.visit, last = id, r.ts
		}
	}
}

// UmamiEvent maps one raw row (with its event data) to an events row. Pure.
func UmamiEvent(r UmamiRaw, t Target, visit string, data map[string]json.RawMessage) ch.EventRow {
	ts := time.UnixMilli(*r.Time).UTC()
	typ := *r.EventType
	name := web.EventPageview
	if typ == umamiCustom {
		name = web.EventName(sv(r.EventName))
	}
	osName := UmamiOS(sv(r.OS))
	q, utm, clicks := web.SplitQuery(sv(r.URLQuery))
	pg := web.Page{
		Path: sv(r.URLPath), Query: q, Hostname: strings.ToLower(sv(r.Domain)), Title: sv(r.PageTitle),
		ReferrerDomain: sv(r.ReferrerDomain), UTM: utm, ClickIDs: clicks,
	}
	switch rd, rp := sv(r.ReferrerDomain), sv(r.ReferrerPath); {
	case rd != "":
		pg.Referrer = "https://" + rd + rp
	case rp != "":
		pg.Referrer = rp // same-site referrer: Umami kept only the path
	}
	c := web.Client{Browser: UmamiBrowser(sv(r.Browser), osName), OS: osName, Device: strings.ToLower(sv(r.Device))}
	props := web.Props(pg, c, "", "", "", data)
	id := uuid.NewSHA1(umamiNS, []byte(strings.Join([]string{"e", strings.ToLower(sv(r.WebsiteID)), sv(r.SessionID),
		strconv.FormatInt(*r.Time, 10), strconv.Itoa(int(typ)), sv(r.EventName), sv(r.URLPath), sv(r.URLQuery),
		sv(r.ReferrerDomain), sv(r.ReferrerPath), sv(r.PageTitle)}, "\x1f")))
	b, _ := json.Marshal(props) // keys sorted; values are valid JSON
	return ch.EventRow{
		ProjectID: t.ID, EventID: id.String(), TS: ts, ClientTS: ts, ReceivedAt: ts,
		Name: name, DistinctID: "u_" + sv(r.SessionID), SessionID: visit,
		Platform: "web", OS: osName, Environment: "production", Country: strings.ToUpper(sv(r.Country)),
		SDK: "umami", Props: string(b), ImportSource: SourceUmami,
	}
}

// --- run ---

// UmamiOptions configures one import run.
type UmamiOptions struct {
	CH        driver.Conn   // nil in dry-run
	PG        *pgxpool.Pool // nil in dry-run
	Mapper    *UmamiMapper
	Days      []UmamiDay
	DryRun    bool
	Force     bool
	BatchRows int
	Pause     time.Duration // < 0 = none
	Log       *slog.Logger
}

// UmamiDayResult is what happened to one day.
type UmamiDayResult struct {
	Day        string           `json:"day"`
	Status     string           `json:"status"` // imported | unchanged | scanned
	Rows       int64            `json:"rows"`
	Imported   int64            `json:"imported"`
	Skipped    map[string]int64 `json:"skipped,omitempty"`
	Days       map[string]int64 `json:"days"` // imported rows by Tokyo day of ts
	Projects   map[string]int64 `json:"projects,omitempty"`
	WithData   int64            `json:"with_data"` // custom events that got event data
	DurationMs int64            `json:"duration_ms"`
}

// UmamiReport sums a run.
type UmamiReport struct {
	DryRun     bool             `json:"dry_run"`
	Days       []UmamiDayResult `json:"files"`
	Rows       int64            `json:"rows"`
	Imported   int64            `json:"imported"`
	Unchanged  int              `json:"unchanged_files"`
	Skipped    map[string]int64 `json:"skipped"`
	Projects   map[string]int64 `json:"projects"`
	Unmapped   map[string]int64 `json:"unmapped_websites,omitempty"` // website name (id) → rows skipped
	DurationMs int64            `json:"duration_ms"`
}

// UmamiCursor is job_state.cursor of UmamiJobName.
type UmamiCursor struct {
	Days map[string]UmamiDayState `json:"days"`
}

// UmamiDayState is one imported day's checkpoint.
type UmamiDayState struct {
	RawSHA256   string           `json:"raw_sha256"`
	DataSHA256  string           `json:"data_sha256,omitempty"`
	Rows        int64            `json:"rows"`
	Imported    int64            `json:"imported"`
	Skipped     map[string]int64 `json:"skipped,omitempty"`
	Days        map[string]int64 `json:"days"`
	Fingerprint string           `json:"fingerprint"`
	DoneMs      int64            `json:"done_ms"`
}

// RunUmami imports opt.Days. Re-running is idempotent (deterministic ids and
// versions); days whose files and mapping did not change are skipped unless
// Force.
func RunUmami(ctx context.Context, opt UmamiOptions) (*UmamiReport, error) {
	start := time.Now()
	if opt.BatchRows <= 0 {
		opt.BatchRows = DefaultBatchRows
	}
	if opt.Pause == 0 {
		opt.Pause = DefaultPause
	}
	if opt.Log == nil {
		opt.Log = slog.New(slog.DiscardHandler)
	}
	if !opt.DryRun && (opt.CH == nil || opt.PG == nil) {
		return nil, errors.New("importer: ClickHouse and Postgres are required unless dry-run")
	}
	rep := &UmamiReport{DryRun: opt.DryRun, Skipped: map[string]int64{}, Projects: map[string]int64{}, Unmapped: map[string]int64{}}
	cur := UmamiCursor{Days: map[string]UmamiDayState{}}
	var lease *jobs.Lease
	if !opt.DryRun {
		l, err := jobs.AcquireLease(ctx, opt.PG, UmamiJobName, jobs.DefaultOwner(), jobs.DefaultLeaseTTL, false)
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
				return nil, fmt.Errorf("importer: job_state %s cursor: %w", UmamiJobName, err)
			}
			if cur.Days == nil {
				cur.Days = map[string]UmamiDayState{}
			}
		}
	}
	fp := opt.Mapper.Fingerprint()
	var runErr error
	for _, d := range opt.Days {
		if err := ctx.Err(); err != nil {
			runErr = err
			break
		}
		dr, st, err := importUmamiDay(ctx, opt, d, fp, cur, rep.Unmapped)
		if err != nil {
			runErr = err
			break
		}
		rep.Days = append(rep.Days, dr)
		rep.Rows += dr.Rows
		if dr.Status == "unchanged" {
			rep.Unchanged++
			continue
		}
		rep.Imported += dr.Imported
		addAll(rep.Skipped, dr.Skipped)
		addAll(rep.Projects, dr.Projects)
		if !opt.DryRun {
			cur.Days[d.Day] = st
			if err := saveJobCursor(ctx, opt.PG, lease, UmamiJobName, cur); err != nil {
				runErr = err
				break
			}
		}
		opt.Log.Info("import umami: day done", "day", d.Day, "rows", dr.Rows, "imported", dr.Imported, "took_ms", dr.DurationMs)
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
WHERE name = $1`, UmamiJobName, start, msg)
	}
	return rep, runErr
}

func daySums(d UmamiDay) (raw, data string, err error) {
	if raw, _, err = fileSum(d.Raw); err != nil {
		return "", "", err
	}
	if d.Data != "" {
		if data, _, err = fileSum(d.Data); err != nil {
			return "", "", err
		}
	}
	return raw, data, nil
}

// mapUmamiDay reads and maps one day: the rows to write (de-duplicated by
// event id) and the per-day result counts.
func mapUmamiDay(opt UmamiOptions, d UmamiDay, unmapped map[string]int64) ([]ch.EventRow, UmamiDayResult, error) {
	dr := UmamiDayResult{Day: d.Day, Status: "imported", Skipped: map[string]int64{}, Days: map[string]int64{}, Projects: map[string]int64{}}
	if opt.DryRun {
		dr.Status = "scanned"
	}
	data, err := readUmamiData(d.Data)
	if err != nil {
		return nil, dr, fmt.Errorf("importer: %s: %w", filepath.Base(d.Data), err)
	}
	var rows []*umamiRow
	_, read, err := scanParquet(d.Raw, func(r UmamiRaw) error {
		x := &umamiRow{r: r}
		t, ok := opt.Mapper.target(sv(r.WebsiteID), sv(r.WebsiteName))
		switch {
		case !ok:
			x.skip = SkipUnmapped
			unmapped[sv(r.WebsiteName)+" ("+sv(r.WebsiteID)+")"]++
		case r.Time == nil:
			x.skip = SkipNoTime
		case r.EventType == nil || (*r.EventType != umamiPageview && *r.EventType != umamiCustom):
			x.skip = SkipOtherType
		case *r.EventType == umamiCustom && strings.TrimSpace(sv(r.EventName)) == "":
			x.skip = SkipNoName
		default:
			x.t, x.ts = t, *r.Time
		}
		rows = append(rows, x)
		return nil
	})
	dr.Rows = read
	if err != nil {
		return nil, dr, fmt.Errorf("importer: %s: %w", filepath.Base(d.Raw), err)
	}
	assignVisits(rows)
	seen := map[string]bool{}
	out := make([]ch.EventRow, 0, len(rows))
	for _, x := range rows {
		if x.skip != "" {
			dr.Skipped[x.skip]++
			continue
		}
		var props map[string]json.RawMessage
		if *x.r.EventType == umamiCustom {
			props = data[dataKey{strings.ToLower(sv(x.r.WebsiteID)), sv(x.r.SessionID), x.ts, sv(x.r.EventName), sv(x.r.URLPath)}]
		}
		ev := UmamiEvent(x.r, x.t, x.visit, props)
		if seen[ev.EventID] {
			dr.Skipped[SkipDuplicate]++
			continue
		}
		seen[ev.EventID] = true
		if len(props) > 0 {
			dr.WithData++
		}
		out = append(out, ev)
		dr.Imported++
		dr.Days[ev.TS.In(tokyo).Format(time.DateOnly)]++
		dr.Projects[x.t.Slug]++
	}
	if len(dr.Skipped) == 0 {
		dr.Skipped = nil
	}
	return out, dr, nil
}

func importUmamiDay(ctx context.Context, opt UmamiOptions, d UmamiDay, fp string, cur UmamiCursor,
	unmapped map[string]int64) (UmamiDayResult, UmamiDayState, error) {
	t0 := time.Now()
	rawSum, dataSum, err := daySums(d)
	if err != nil {
		return UmamiDayResult{}, UmamiDayState{}, fmt.Errorf("importer: %s: %w", d.Day, err)
	}
	if st, ok := cur.Days[d.Day]; ok && !opt.Force && !opt.DryRun && st.RawSHA256 == rawSum && st.DataSHA256 == dataSum &&
		st.Fingerprint == fp && st.DoneMs > 0 {
		return UmamiDayResult{Day: d.Day, Status: "unchanged", Rows: st.Rows, Imported: st.Imported, Skipped: st.Skipped,
			Days: st.Days, DurationMs: time.Since(t0).Milliseconds()}, st, nil
	}
	rows, dr, err := mapUmamiDay(opt, d, unmapped)
	if err != nil {
		return dr, UmamiDayState{}, err
	}
	if !opt.DryRun {
		for i := 0; i < len(rows); i += opt.BatchRows {
			if err := ch.InsertEvents(ctx, opt.CH, rows[i:min(i+opt.BatchRows, len(rows))]); err != nil {
				return dr, UmamiDayState{}, fmt.Errorf("importer: %s: %w", d.Day, err)
			}
			if opt.Pause > 0 {
				select {
				case <-time.After(opt.Pause):
				case <-ctx.Done():
					return dr, UmamiDayState{}, ctx.Err()
				}
			}
		}
	}
	dr.DurationMs = time.Since(t0).Milliseconds()
	st := UmamiDayState{RawSHA256: rawSum, DataSHA256: dataSum, Rows: dr.Rows, Imported: dr.Imported, Skipped: dr.Skipped,
		Days: dr.Days, Fingerprint: fp, DoneMs: time.Now().UnixMilli()}
	return dr, st, nil
}

func saveJobCursor(ctx context.Context, pg *pgxpool.Pool, l *jobs.Lease, name string, c any) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	tag, err := pg.Exec(ctx, `UPDATE job_state SET cursor = $2, updated_at = now() WHERE name = $1 AND locked_by = $3`, name, b, l.Owner)
	if err != nil {
		return fmt.Errorf("importer: save checkpoint: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return jobs.ErrLeaseLost
	}
	return nil
}

// LoadUmamiCursor reads the checkpoint without the lease (verify).
func LoadUmamiCursor(ctx context.Context, pg *pgxpool.Pool) (UmamiCursor, error) {
	c := UmamiCursor{Days: map[string]UmamiDayState{}}
	var b []byte
	err := pg.QueryRow(ctx, `SELECT cursor FROM job_state WHERE name = $1`, UmamiJobName).Scan(&b)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, nil
	}
	if err != nil {
		return c, fmt.Errorf("importer: load checkpoint: %w", err)
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("importer: load checkpoint: %w", err)
	}
	if c.Days == nil {
		c.Days = map[string]UmamiDayState{}
	}
	return c, nil
}

// --- verify ---

// UmamiVerifyOptions configures `hachi admin import verify --source umami`.
type UmamiVerifyOptions struct {
	CH      driver.Conn
	PG      *pgxpool.Pool
	Mapper  *UmamiMapper
	Days    []UmamiDay
	Recount bool // re-read every day instead of trusting the checkpoint
}

// VerifyUmami compares, per Tokyo day, the events the files map to with
// count() FINAL of import_source = 'umami' rows of the mapped projects.
// The report has the shape of the Mixpanel one.
func VerifyUmami(ctx context.Context, o UmamiVerifyOptions) (*VerifyReport, error) {
	if len(o.Days) == 0 {
		return &VerifyReport{OK: true}, nil
	}
	cur := UmamiCursor{Days: map[string]UmamiDayState{}}
	if o.PG != nil {
		c, err := LoadUmamiCursor(ctx, o.PG)
		if err != nil {
			return nil, err
		}
		cur = c
	}
	fp := o.Mapper.Fingerprint()
	days := map[string]*VerifyDay{}
	day := func(d string) *VerifyDay {
		v, ok := days[d]
		if !ok {
			v = &VerifyDay{Day: d}
			days[d] = v
		}
		return v
	}
	for _, d := range o.Days {
		st, ok := cur.Days[d.Day]
		src := "checkpoint"
		if ok && !o.Recount {
			rawSum, dataSum, err := daySums(d)
			if err != nil {
				return nil, err
			}
			ok = st.RawSHA256 == rawSum && st.DataSHA256 == dataSum && st.Fingerprint == fp
		}
		if !ok || o.Recount {
			src = "file"
			_, dr, err := mapUmamiDay(UmamiOptions{Mapper: o.Mapper, DryRun: true}, d, map[string]int64{})
			if err != nil {
				return nil, err
			}
			st = UmamiDayState{Rows: dr.Rows, Skipped: dr.Skipped, Days: dr.Days}
		}
		n, err := footerRows(d.Raw)
		if err != nil {
			return nil, fmt.Errorf("importer: %s: %w", d.Day, err)
		}
		v := day(d.Day)
		v.FileRows += n
		v.Source = src
		for _, s := range st.Skipped {
			v.Skipped += s
		}
		for k, c := range st.Days {
			day(k).Expected += c
		}
	}
	var projects []int64
	seenP := map[int64]bool{}
	for _, t := range o.Mapper.Targets {
		if !seenP[t.ID] {
			seenP[t.ID] = true
			projects = append(projects, t.ID)
		}
	}
	sort.Slice(projects, func(i, j int) bool { return projects[i] < projects[j] })
	var first, last string
	for d := range days {
		if first == "" || d < first {
			first = d
		}
		if d > last {
			last = d
		}
	}
	from, _ := time.ParseInLocation(time.DateOnly, first, tokyo)
	to, _ := time.ParseInLocation(time.DateOnly, last, tokyo)
	to = to.AddDate(0, 0, 1)
	qctx := clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"max_threads": 2}))
	rows, err := o.CH.Query(qctx, `
SELECT toString(toDate(ts, 'Asia/Tokyo')) AS d, count() AS n
FROM events FINAL
WHERE import_source = 'umami' AND project_id IN {p:Array(Int64)}
  AND ts >= {from:DateTime64(3, 'UTC')} AND ts < {to:DateTime64(3, 'UTC')}
GROUP BY d`, clickhouse.Named("p", projects), clickhouse.Named("from", from.UTC()), clickhouse.Named("to", to.UTC()))
	if err != nil {
		return nil, fmt.Errorf("importer: verify: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var d string
		var n uint64
		if err := rows.Scan(&d, &n); err != nil {
			return nil, fmt.Errorf("importer: verify: %w", err)
		}
		day(d).InCH = int64(n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("importer: verify: %w", err)
	}
	rep := &VerifyReport{OK: true}
	for _, d := range days {
		d.Diff = d.InCH - d.Expected
		if d.Diff != 0 {
			rep.OK = false
		}
		rep.FileRows += d.FileRows
		rep.Skipped += d.Skipped
		rep.Expected += d.Expected
		rep.InCH += d.InCH
		rep.Days = append(rep.Days, *d)
	}
	sort.Slice(rep.Days, func(i, j int) bool { return rep.Days[i].Day < rep.Days[j].Day })
	return rep, nil
}
