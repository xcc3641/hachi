package sentry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/spool"
	"github.com/xcc3641/hachi/pkg/api"
)

// Appender is the slice of *spool.Spool the handler writes to.
type Appender interface {
	Append(ctx context.Context, payloads ...[]byte) (spool.Pos, error)
}

// Options configures the handler. Keys and Spool are required.
type Options struct {
	Keys  auth.KeyResolver
	Spool Appender
	PG    DB // ingest_counters flush; nil = keep counts in memory only
	Log   *slog.Logger

	Limits Limits // zero fields → DefaultLimits

	// RateLimit is requests per second per project (0 → 100; < 0 → off);
	// RateBurst is the bucket size (0 → 1000).
	RateLimit float64
	RateBurst int

	FlushInterval time.Duration    // ingest_counters flush period, 0 → 10s
	Now           func() time.Time // tests
}

// Environment overrides read by FromEnv.
const (
	EnvMaxBodyBytes         = "HACHI_SENTRY_MAX_BODY_BYTES"
	EnvMaxDecompressedBytes = "HACHI_SENTRY_MAX_DECOMPRESSED_BYTES"
	EnvRateLimit            = "HACHI_SENTRY_RATE_LIMIT"
	EnvRateBurst            = "HACHI_SENTRY_RATE_BURST"
)

// FromEnv applies the HACHI_SENTRY_* overrides that are set.
func (o *Options) FromEnv(lookup func(string) (string, bool)) error {
	num := func(key string, set func(float64)) error {
		v, ok := lookup(key)
		if !ok || v == "" {
			return nil
		}
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		set(f)
		return nil
	}
	return errors.Join(
		num(EnvMaxBodyBytes, func(f float64) { o.Limits.MaxBodyBytes = int64(f) }),
		num(EnvMaxDecompressedBytes, func(f float64) { o.Limits.MaxDecompressedBytes = int64(f) }),
		num(EnvRateLimit, func(f float64) { o.RateLimit = f }),
		num(EnvRateBurst, func(f float64) { o.RateBurst = int(f) }),
	)
}

// Handler serves the Sentry ingest routes.
type Handler struct {
	keys     auth.KeyResolver
	spool    Appender
	db       DB
	log      *slog.Logger
	limits   Limits
	limiter  *limiter
	counters *counters
	flushInt time.Duration
	now      func() time.Time
}

// New builds a handler. Call Register to mount it and Run to flush counters.
func New(o Options) *Handler {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.RateLimit == 0 {
		o.RateLimit = 100
	}
	if o.RateBurst <= 0 {
		o.RateBurst = 1000
	}
	if o.FlushInterval <= 0 {
		o.FlushInterval = 10 * time.Second
	}
	return &Handler{
		keys: o.Keys, spool: o.Spool, db: o.PG, log: o.Log,
		limits:   o.Limits.withDefaults(),
		limiter:  newLimiter(o.RateLimit, o.RateBurst),
		counters: newCounters(),
		flushInt: o.FlushInterval,
		now:      o.Now,
	}
}

// Register mounts envelope and store, with and without the trailing slash,
// plus their CORS preflight.
func (h *Handler) Register(mux *http.ServeMux) {
	for _, p := range []struct {
		path  string
		store bool
	}{
		{api.PathSentryEnvelope, false},
		{strings.TrimSuffix(api.PathSentryEnvelope, "/{$}"), false},
		{api.PathSentryStore, true},
		{strings.TrimSuffix(api.PathSentryStore, "/{$}"), true},
	} {
		store := p.store
		mux.HandleFunc("POST "+p.path, func(w http.ResponseWriter, r *http.Request) { h.serve(w, r, store) })
		mux.HandleFunc("OPTIONS "+p.path, h.preflight)
	}
}

// Run flushes dropped-item counters to Postgres every FlushInterval until
// ctx ends, then once more.
func (h *Handler) Run(ctx context.Context) error {
	if h.db == nil {
		<-ctx.Done()
		return nil
	}
	t := time.NewTicker(h.flushInt)
	defer t.Stop()
	failing := false
	for {
		select {
		case <-ctx.Done():
			fctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := h.counters.flush(fctx, h.db, h.log); err != nil {
				h.log.Warn("sentry ingest: final counter flush failed", "err", err)
			}
			return nil
		case <-t.C:
			err := h.counters.flush(ctx, h.db, h.log)
			if (err != nil) != failing {
				failing = err != nil
				if failing {
					h.log.Warn("sentry ingest: counter flush failed, keeping counts", "err", err)
				} else {
					h.log.Info("sentry ingest: counter flush recovered")
				}
			}
		}
	}
}

// Flush writes pending counters now (tests and shutdown hooks).
func (h *Handler) Flush(ctx context.Context) error { return h.counters.flush(ctx, h.db, h.log) }

// DroppedSnapshot returns dropped items per project id and item type since
// process start. The maps are copies.
func (h *Handler) DroppedSnapshot() map[int64]map[string]int64 { return h.counters.snapshot() }

// --- request path ---

func setCORS(w http.ResponseWriter) {
	hd := w.Header()
	hd.Set("Access-Control-Allow-Origin", "*")
	hd.Set("Access-Control-Allow-Methods", "POST, OPTIONS")
	hd.Set("Access-Control-Allow-Headers", "x-sentry-auth, x-requested-with, origin, accept, content-type, content-encoding, authorization, authentication, sentry-trace, baggage")
	hd.Set("Access-Control-Expose-Headers", "x-sentry-error, x-sentry-rate-limits, retry-after")
	hd.Set("Access-Control-Max-Age", "3600")
}

func (h *Handler) preflight(w http.ResponseWriter, _ *http.Request) {
	setCORS(w)
	w.WriteHeader(http.StatusOK)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// fail answers in the shape Sentry SDKs and relay use: {"detail":…} plus
// X-Sentry-Error.
func fail(w http.ResponseWriter, status int, detail string) {
	w.Header().Set("X-Sentry-Error", detail)
	writeJSON(w, status, map[string]string{"detail": detail})
}

func (h *Handler) serve(w http.ResponseWriter, r *http.Request, store bool) {
	setCORS(w)
	project := r.PathValue("project")
	now := h.now()

	var ref auth.ProjectRef
	authed := false
	authorize := func(key string) bool {
		var err error
		ref, err = h.keys.SentryKey(r.Context(), project, key)
		switch {
		case err == nil:
		case errors.Is(err, auth.ErrDisabled):
			fail(w, http.StatusForbidden, "project or key disabled")
			return false
		case errors.Is(err, auth.ErrInvalidKey):
			// Same answer for unknown project and wrong key.
			fail(w, http.StatusUnauthorized, "invalid project or public key")
			return false
		default:
			h.log.Error("sentry ingest: key lookup", "err", err)
			fail(w, http.StatusServiceUnavailable, "key lookup unavailable")
			return false
		}
		if ok, wait := h.limiter.allow(ref.ID, now); !ok {
			secs := strconv.Itoa(int(wait / time.Second))
			w.Header().Set("Retry-After", secs)
			w.Header().Set("X-Sentry-Rate-Limits", secs+"::project:hachi_project_rate")
			fail(w, http.StatusTooManyRequests, "rate limited")
			return false
		}
		authed = true
		return true
	}
	if key := publicKeyFromRequest(r); key != "" && !authorize(key) {
		return
	}

	body, err := h.readBody(w, r)
	if err != nil {
		h.failBody(w, err)
		return
	}

	var env Envelope
	if store {
		env, err = storeEnvelope(body)
	} else {
		env, err = parse(body, h.limits)
	}
	if err != nil {
		h.failBody(w, err)
		return
	}

	if !authed {
		var hd envelopeHeader
		_ = json.Unmarshal(env.Header, &hd)
		key := publicKeyFromDSN(hd.DSN)
		if key == "" {
			fail(w, http.StatusUnauthorized, "missing public key")
			return
		}
		if !authorize(key) {
			return
		}
	}

	kept, dropped := splitItems(env.Items)
	env.Items = kept
	eventID, err := prepareEnvelope(&env, auth.Country(ref, r), ref.Variant)
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}

	if len(kept) > 0 {
		rec, err := EncodeSpoolRecord(SpoolRecord{ProjectID: ref.ID, ReceivedAt: now, EventID: eventID, Envelope: env.Encode()})
		if err != nil {
			fail(w, http.StatusBadRequest, err.Error())
			return
		}
		if _, err := h.spool.Append(r.Context(), rec); err != nil {
			switch {
			case errors.Is(err, spool.ErrFull):
				// D20: no response. SDKs drop an envelope on any 4xx / 5xx
				// but keep it in their disk cache on a network error, so the
				// connection is cut instead. http.ErrAbortHandler passes the
				// httpd recover middleware and net/http closes quietly.
				h.log.Warn("sentry ingest: queue full, dropping the connection", "project_id", ref.ID)
				panic(http.ErrAbortHandler)
			case errors.Is(err, spool.ErrTooLarge):
				fail(w, http.StatusRequestEntityTooLarge, "envelope too large")
			default:
				h.log.Error("sentry ingest: spool append", "project_id", ref.ID, "err", err)
				fail(w, http.StatusServiceUnavailable, "ingest queue unavailable")
			}
			return
		}
		for _, it := range kept {
			h.counters.accepted(ref.ID, now, it.Type, 1)
		}
	}
	for typ, n := range dropped {
		h.counters.add(ref.ID, now, typ, n)
	}
	if eventID == "" {
		writeJSON(w, http.StatusOK, struct{}{})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"id": eventID})
}

func (h *Handler) readBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	if r.ContentLength > h.limits.MaxBodyBytes {
		return nil, fmt.Errorf("%w: body is %d bytes", ErrTooLarge, r.ContentLength)
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, h.limits.MaxBodyBytes))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return nil, fmt.Errorf("%w: body over %d bytes", ErrTooLarge, h.limits.MaxBodyBytes)
		}
		return nil, fmt.Errorf("%w: reading body: %v", ErrInvalidEnvelope, err)
	}
	return decompress(raw, r.Header.Get("Content-Encoding"), h.limits.MaxDecompressedBytes)
}

func (h *Handler) failBody(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrTooLarge):
		fail(w, http.StatusRequestEntityTooLarge, err.Error())
	case errors.Is(err, errUnsupportedEncoding):
		fail(w, http.StatusUnsupportedMediaType, err.Error())
	default:
		fail(w, http.StatusBadRequest, err.Error())
	}
}

// storeEnvelope wraps a legacy /store/ body (one event JSON object) as an
// envelope with a single event item.
func storeEnvelope(body []byte) (Envelope, error) {
	b := body
	for len(b) > 0 && (b[0] == ' ' || b[0] == '\n' || b[0] == '\r' || b[0] == '\t') {
		b = b[1:]
	}
	if len(b) == 0 || b[0] != '{' || !json.Valid(b) {
		return Envelope{}, fmt.Errorf("%w: store body is not a JSON object", ErrInvalidEnvelope)
	}
	return Envelope{
		Header: json.RawMessage(`{}`),
		Items:  []Item{{Type: "event", Header: json.RawMessage(`{"type":"event"}`), Payload: b}},
	}, nil
}

// splitItems keeps event and attachment items (D2) and counts the rest by
// type.
func splitItems(items []Item) (kept []Item, dropped map[string]int64) {
	for _, it := range items {
		if it.Type == "event" || it.Type == "attachment" {
			kept = append(kept, it)
			continue
		}
		if dropped == nil {
			dropped = map[string]int64{}
		}
		dropped[it.Type]++
	}
	return kept, dropped
}

// normalizeEventID accepts a UUID in any form uuid.Parse knows and returns
// 32 lowercase hex, or "" when s is empty or not a UUID.
func normalizeEventID(s string) string {
	u, err := uuid.Parse(s)
	if err != nil || s == "" {
		return ""
	}
	return strings.ReplaceAll(u.String(), "-", "")
}

// prepareEnvelope settles the event id and strips client addresses from the
// envelope header and every event item. The event id is the header's, else
// the first event payload's, else a new random one when there is an event;
// it is written back (normalized) to the header and to event payloads that
// lack it. A non-empty country becomes the tag CountryTag of every event
// that has none (D33); a non-empty variant (the DSN key's, D34) becomes the
// tag VariantTag.
func prepareEnvelope(env *Envelope, country, variant string) (string, error) {
	hms, err := parseObject(env.Header)
	if err != nil {
		return "", fmt.Errorf("envelope header: %v", err)
	}
	hms, hChanged := deleteMembers(hms, ipFields)

	var headerID, headerRaw string
	raw, hasHeaderID := getMember(hms, "event_id")
	if hasHeaderID {
		_ = json.Unmarshal(raw, &headerRaw)
		headerID = normalizeEventID(headerRaw)
	}

	type ev struct {
		idx int
		ms  []member
		id  string
	}
	var events []ev
	for i, it := range env.Items {
		if it.Type != "event" {
			continue
		}
		ms, err := parseObject(it.Payload)
		if err != nil {
			return "", fmt.Errorf("event item %d is not a JSON object", i)
		}
		var s string
		if raw, ok := getMember(ms, "event_id"); ok {
			_ = json.Unmarshal(raw, &s)
		}
		events = append(events, ev{i, ms, normalizeEventID(s)})
	}

	id := headerID
	if id == "" && len(events) > 0 {
		id = events[0].id
		if id == "" {
			id = strings.ReplaceAll(uuid.NewString(), "-", "")
		}
	}
	switch {
	case id != "" && headerRaw != id:
		hms = setMember(hms, "event_id", encodeString(id))
		hChanged = true
	case id == "" && hasHeaderID: // present but not a UUID
		hms, _ = deleteMembers(hms, map[string]bool{"event_id": true})
		hChanged = true
	}
	if hChanged {
		env.Header = writeObject(hms)
	}

	for _, e := range events {
		ms, changed := scrubEvent(e.ms)
		for _, t := range [][2]string{{CountryTag, country}, {VariantTag, variant}} {
			tag, v := t[0], t[1]
			if v == "" {
				continue
			}
			var tagged bool
			if ms, tagged = setTag(ms, tag, v); tagged {
				changed = true
			}
		}
		if e.id == "" {
			ms = setMember(ms, "event_id", encodeString(id))
			changed = true
		}
		if changed {
			env.Items[e.idx].Payload = writeObject(ms)
		}
	}
	return id, nil
}
