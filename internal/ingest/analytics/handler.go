package analytics

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/httpd"
	"github.com/xcc3641/hachi/internal/spool"
	"github.com/xcc3641/hachi/pkg/api"
)

// Defaults of the tunables; each can be overridden by an env var (see Options).
const (
	DefaultRatePerSec = 200              // requests per second per ingest key
	DefaultBurst      = 400              // bucket size per ingest key
	DefaultFlushEvery = 10 * time.Second // rejection counters → ingest_counters

	spoolFullRetryAfter = "30" // seconds
	flushTimeout        = 5 * time.Second
	maxEchoedID         = 64 // longer ids are not echoed back in rejected[]
)

// Options configure New. Keys and Spool are required.
type Options struct {
	Keys  auth.KeyResolver
	Spool *spool.Spool
	PG    Execer       // ingest_counters; nil = counters stay in memory
	Log   *slog.Logger // nil = slog.Default()

	// RatePerSec and Burst size the per-key token bucket. 0 = env
	// HACHI_BATCH_RATE / HACHI_BATCH_BURST, else the default. RatePerSec < 0
	// (or HACHI_BATCH_RATE=0) turns limiting off.
	RatePerSec float64
	Burst      int
	// FlushEvery is the ingest_counters flush period. 0 = env
	// HACHI_INGEST_COUNTERS_FLUSH (Go duration), else DefaultFlushEvery.
	FlushEvery time.Duration

	Now func() time.Time // nil = time.Now; tests only
}

// Handler serves POST /v1/batch.
type Handler struct {
	keys       auth.KeyResolver
	spool      *spool.Spool
	pg         Execer
	log        *slog.Logger
	now        func() time.Time
	flushEvery time.Duration
	limit      *limiter
	counters   *counters
}

// New builds the handler. Bad env values are logged and replaced by defaults.
func New(o Options) *Handler {
	h := &Handler{keys: o.Keys, spool: o.Spool, pg: o.PG, log: o.Log, now: o.Now, counters: newCounters()}
	if h.log == nil {
		h.log = slog.Default()
	}
	if h.now == nil {
		h.now = time.Now
	}
	rate := o.RatePerSec
	if rate == 0 {
		rate = envFloat(h.log, "HACHI_BATCH_RATE", DefaultRatePerSec)
		if rate == 0 {
			rate = -1
		}
	}
	burst := o.Burst
	if burst == 0 {
		burst = int(envFloat(h.log, "HACHI_BATCH_BURST", DefaultBurst))
	}
	h.limit = newLimiter(rate, burst)
	h.flushEvery = o.FlushEvery
	if h.flushEvery <= 0 {
		h.flushEvery = DefaultFlushEvery
		if v := os.Getenv("HACHI_INGEST_COUNTERS_FLUSH"); v != "" {
			if d, err := time.ParseDuration(v); err == nil && d > 0 {
				h.flushEvery = d
			} else {
				h.log.Warn("bad env, using default", "var", "HACHI_INGEST_COUNTERS_FLUSH", "default", DefaultFlushEvery.String())
			}
		}
	}
	return h
}

func envFloat(log *slog.Logger, name string, def float64) float64 {
	v := os.Getenv(name)
	if v == "" {
		return def
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f < 0 {
		log.Warn("bad env, using default", "var", name, "default", def)
		return def
	}
	return f
}

// Register mounts the handler on mux.
func (h *Handler) Register(mux *http.ServeMux) { mux.Handle("POST "+api.PathBatch, h) }

// Rejected is a read-only snapshot of rejected lines per (project, reason)
// since the process started. /v1/stats/ingest reads it.
func (h *Handler) Rejected() []RejectCount { return h.counters.snapshot() }

// Run flushes the rejection counters to ingest_counters every FlushEvery
// until ctx is cancelled, then once more. A failing Postgres never blocks
// ingest: deltas stay in memory until a flush succeeds.
func (h *Handler) Run(ctx context.Context) error {
	if h.pg == nil {
		<-ctx.Done()
		return nil
	}
	t := time.NewTicker(h.flushEvery)
	defer t.Stop()
	failing := false
	flush := func(parent context.Context) {
		fctx, cancel := context.WithTimeout(parent, flushTimeout)
		defer cancel()
		err := h.counters.flush(fctx, h.pg, h.log)
		switch {
		case err != nil && !failing:
			h.log.Warn("ingest counters flush failed; keeping deltas in memory", "err", err)
		case err == nil && failing:
			h.log.Info("ingest counters flush recovered")
		}
		failing = err != nil
	}
	for {
		select {
		case <-ctx.Done():
			flush(context.WithoutCancel(ctx))
			return nil
		case <-t.C:
			flush(ctx)
		}
	}
}

// ServeHTTP handles one batch. Privacy rule P1: nothing here reads the client
// address (RemoteAddr, X-Forwarded-For, CF-Connecting-IP, X-Real-IP,
// True-Client-IP), and no header or body content is logged.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	now := h.now()
	nowMs := now.UnixMilli()

	key, ok := bearer(r.Header.Get("Authorization"))
	if !ok {
		fail(w, api.CodeInvalidKey, "missing or malformed ingest key")
		return
	}
	ref, err := h.keys.IngestKey(r.Context(), key)
	switch {
	case errors.Is(err, auth.ErrInvalidKey):
		fail(w, api.CodeInvalidKey, "unknown ingest key")
		return
	case errors.Is(err, auth.ErrDisabled):
		fail(w, api.CodeProjectDisabled, "project or key disabled")
		return
	case err != nil:
		h.log.Error("ingest key lookup failed", "err", err)
		w.Header().Set(api.HeaderRetryAfter, spoolFullRetryAfter)
		fail(w, api.CodeUnavailable, "key lookup unavailable, retry later")
		return
	}

	if ok, wait := h.limit.allow(key, now); !ok {
		w.Header().Set(api.HeaderRetryAfter, strconv.Itoa(retryAfterSeconds(wait)))
		fail(w, api.CodeRateLimited, "too many requests for this key")
		return
	}

	batchID := strings.ToLower(strings.TrimSpace(r.Header.Get(api.HeaderBatchID)))
	if !api.IsUUID(batchID) {
		fail(w, api.CodeBadBatch, "X-Hachi-Batch-Id missing or not a UUID")
		return
	}
	sentAt, _ := strconv.ParseInt(strings.TrimSpace(r.Header.Get(api.HeaderSentAt)), 10, 64)

	body, apiErr := readBody(w, r)
	if apiErr != nil {
		fail(w, apiErr.Code, apiErr.Message)
		return
	}
	lines := splitLines(body)
	if n := countRecords(lines); n > api.MaxBatchLines {
		fail(w, api.CodeTooLarge, "batch has more than 2000 lines")
		return
	}

	b := batch{
		projectID: ref.ID, batchID: batchID, receivedAt: nowMs,
		correction: api.ClockCorrection(nowMs, sentAt), country: auth.Country(ref, r), variant: ref.Variant,
	}
	resp, payloads := b.process(lines)

	if len(payloads) > 0 {
		if _, err := h.spool.Append(r.Context(), payloads...); err != nil {
			h.appendFailed(w, err)
			return
		}
	}
	h.counters.add(ref.ID, utcDay(nowMs), resp.Rejected)
	h.counters.accepted(ref.ID, utcDay(nowMs), len(payloads))
	httpd.WriteJSON(w, http.StatusOK, resp)
}

func (h *Handler) appendFailed(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, spool.ErrFull):
		w.Header().Set(api.HeaderRetryAfter, spoolFullRetryAfter)
		fail(w, api.CodeSpoolFull, "disk queue is full, retry later")
	case errors.Is(err, spool.ErrTooLarge):
		fail(w, api.CodeTooLarge, "batch too large for the disk queue")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded), errors.Is(err, spool.ErrClosed):
		w.Header().Set(api.HeaderRetryAfter, spoolFullRetryAfter)
		fail(w, api.CodeUnavailable, "server shutting down, retry later")
	default:
		h.log.Error("analytics spool append failed", "err", err)
		fail(w, api.CodeInternal, "could not persist batch")
	}
}

func fail(w http.ResponseWriter, code api.ErrorCode, msg string) {
	httpd.WriteError(w, code.Status(), string(code), msg)
}

// bearer extracts an hk_pub_ key from an Authorization header.
func bearer(h string) (string, bool) {
	const p = api.AuthorizationPrefix
	if len(h) < len(p) || !strings.EqualFold(h[:len(p)], p) {
		return "", false
	}
	key := strings.TrimSpace(h[len(p):])
	return key, strings.HasPrefix(key, "hk_pub_")
}

// readBody reads the request body within the D3 limits. gzip is bounded by
// a LimitReader on the decompressed side, so a gzip bomb stops at 8MB + 1.
func readBody(w http.ResponseWriter, r *http.Request) ([]byte, *api.Error) {
	var src io.Reader = http.MaxBytesReader(w, r.Body, api.MaxBatchCompressed)
	switch enc := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding"))); enc {
	case "", "identity":
	case "gzip", "x-gzip":
		zr, err := gzip.NewReader(src)
		if err != nil {
			return nil, readErr(err)
		}
		defer zr.Close()
		src = zr
	default:
		return nil, api.Errorf(api.CodeBadBatch, "unsupported Content-Encoding %q", enc)
	}
	body, err := io.ReadAll(io.LimitReader(src, api.MaxBatchDecompressed+1))
	if err != nil {
		return nil, readErr(err)
	}
	if len(body) > api.MaxBatchDecompressed {
		return nil, api.Errorf(api.CodeTooLarge, "batch over 8MB decompressed")
	}
	return body, nil
}

func readErr(err error) *api.Error {
	var mb *http.MaxBytesError
	if errors.As(err, &mb) {
		return api.Errorf(api.CodeTooLarge, "batch over 1MB on the wire")
	}
	return api.Errorf(api.CodeBadBatch, "body cannot be read: %v", err)
}

// splitLines splits on '\n'; the empty tail after a final newline is dropped.
func splitLines(body []byte) [][]byte {
	lines := bytes.Split(body, []byte{'\n'})
	if n := len(lines); n > 0 && len(lines[n-1]) == 0 {
		lines = lines[:n-1]
	}
	return lines
}

func countRecords(lines [][]byte) int {
	n := 0
	for _, l := range lines {
		if len(bytes.TrimSpace(l)) > 0 {
			n++
		}
	}
	return n
}

// batch is the per-request enrichment state.
type batch struct {
	projectID  int64
	batchID    string
	receivedAt int64
	correction int64
	country    string
	variant    string // the key's App variant (D34)
}

// process validates every line and builds the queue payloads. ctx lines
// count as accepted and set the device context for the lines after them.
func (b batch) process(lines [][]byte) (api.BatchResponse, [][]byte) {
	resp := api.BatchResponse{Rejected: []api.Rejection{}}
	payloads := make([][]byte, 0, len(lines))
	var dc api.DeviceContext
	// ValidateRecord checks ts+correction against [now−31 d, now+1 d]; the
	// same window shifted by −correction checks the raw ts.
	checkAt := b.receivedAt - b.correction
	for i, line := range lines {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		in, reason, ok := api.ValidateLine(line, checkAt)
		if !ok {
			resp.Rejected = append(resp.Rejected, rejection(in.ID, i+1, reason))
			continue
		}
		if in.T == api.RecordCtx {
			dc = in.DeviceContext
			resp.Accepted++
			continue
		}
		people := in.T == api.RecordPeopleSet || in.T == api.RecordPeopleSetOnce
		if StripPersonal(in.P, people) && len(in.P) == 0 && people {
			resp.Accepted++ // nothing left to set
			continue
		}
		p, err := Encode(b.record(in, dc))
		if err != nil { // unreachable: every raw value was decoded from valid JSON
			resp.Rejected = append(resp.Rejected, rejection(in.ID, i+1, api.RejectInvalidJSON))
			continue
		}
		payloads = append(payloads, p)
		resp.Accepted++
	}
	return resp, payloads
}

func rejection(id string, line int, reason api.RejectReason) api.Rejection {
	if len(id) > maxEchoedID {
		id = ""
	}
	return api.Rejection{ID: id, Line: line, Reason: reason}
}

func (b batch) record(in api.Record, dc api.DeviceContext) Record {
	return Record{
		V: Version, Kind: Kind(in.T), ProjectID: b.projectID,
		ID: strings.ToLower(in.ID), TS: in.TS + b.correction, ClientTS: in.TS,
		ReceivedAt: b.receivedAt, BatchID: b.batchID,
		Name: in.N, DistinctID: in.D, AnonID: in.A, SessionID: in.S,
		Props: in.P, UnsetKeys: in.K, Dropped: in.Dropped,
		Platform: dc.Platform, OS: dc.OS, OSVersion: dc.OSVersion, AppVersion: dc.AppVersion,
		Build: dc.Build, DeviceModel: dc.DeviceModel, Locale: dc.Locale, TZOffset: dc.TZOffset,
		SDK: dc.SDK, Env: dc.Env,
		Country: b.country,
		Variant: b.variant,
	}
}
