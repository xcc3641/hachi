// Package web is the Umami-compatible web analytics ingest (D29 /
// D30): POST /api/send takes Umami tracker payloads, GET /script.js serves
// hachi's own compatible tracker. Each accepted event becomes one internal
// analytics Record (kind track, platform web) in the analytics disk queue,
// so the events consumer, queries and exports need nothing new.
//
// Privacy (P1): the client address is read only through auth.ClientAddr and
// only goes into the visitor hash. It is not stored, queued or logged. See
package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/ingest/analytics"
	"github.com/xcc3641/hachi/internal/spool"
	"github.com/xcc3641/hachi/pkg/api"
)

// Paths (api.Routes). Umami's tracker posts to <script origin>/api/send.
const (
	PathSend   = api.PathWebSend
	PathScript = api.PathWebScript
)

// Defaults; env HACHI_WEB_RATE / HACHI_WEB_BURST override (0 rate = off).
const (
	DefaultRatePerSec = 50  // requests per second per website
	DefaultBurst      = 200 // bucket size per website
	DefaultFlushEvery = 10 * time.Second

	MaxBody = 64 << 10 // bytes

	// SDK is the events.sdk value of web events.
	SDK = "hachi_web"
)

// WebsiteResolver maps a website id to its project from memory
// (*auth.Service.WebsiteKey).
type WebsiteResolver interface {
	WebsiteKey(ctx context.Context, websiteID string) (auth.ProjectRef, error)
}

// Options configure New. Keys, Spool and Salts are required.
type Options struct {
	Keys  WebsiteResolver
	Spool *spool.Spool
	Salts *Salts
	PG    Execer // ingest_counters; nil = in memory only
	Log   *slog.Logger

	RatePerSec  float64 // 0 = env / default; < 0 = unlimited
	Burst       int
	MaxVisitors int // visit table size, default DefaultMaxVisitors
	FlushEvery  time.Duration
	Now         func() time.Time
}

// Handler serves /api/send and /script.js.
type Handler struct {
	o        Options
	limit    *limiter
	visits   *visits
	counters *counters
}

// New builds the handler.
func New(o Options) *Handler {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.FlushEvery <= 0 {
		o.FlushEvery = DefaultFlushEvery
	}
	rate := o.RatePerSec
	if rate == 0 {
		rate = envNum(o.Log, "HACHI_WEB_RATE", DefaultRatePerSec)
		if rate == 0 {
			rate = -1
		}
	}
	burst := o.Burst
	if burst == 0 {
		burst = int(envNum(o.Log, "HACHI_WEB_BURST", DefaultBurst))
	}
	return &Handler{o: o, limit: newLimiter(rate, burst), visits: newVisits(o.MaxVisitors), counters: newCounters()}
}

func envNum(log *slog.Logger, name string, def float64) float64 {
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

// Register mounts the routes.
func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST "+PathSend, h.send)
	mux.HandleFunc("OPTIONS "+PathSend, h.preflight)
	mux.HandleFunc("GET "+PathScript, serveScript)
}

// Run flushes the counters every FlushEvery and once more at the end.
func (h *Handler) Run(ctx context.Context) error {
	if h.o.PG == nil {
		<-ctx.Done()
		return nil
	}
	t := time.NewTicker(h.o.FlushEvery)
	defer t.Stop()
	failing := false
	flush := func(parent context.Context) {
		fctx, cancel := context.WithTimeout(parent, 5*time.Second)
		defer cancel()
		err := h.counters.flush(fctx, h.o.PG, h.o.Log)
		if err != nil && !failing {
			h.o.Log.Warn("web ingest counters flush failed; keeping deltas in memory", "err", err)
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

// --- CORS ---

// allowHeaders are the request headers Umami's tracker sends.
const allowHeaders = "Content-Type, x-umami-website-id, x-umami-hostname, x-umami-cache"

func cors(w http.ResponseWriter) {
	hd := w.Header()
	hd.Set("Access-Control-Allow-Origin", "*")
	hd.Set("Access-Control-Expose-Headers", "Retry-After")
}

func (h *Handler) preflight(w http.ResponseWriter, r *http.Request) {
	cors(w)
	hd := w.Header()
	hd.Set("Access-Control-Allow-Methods", "POST, OPTIONS")
	allow := allowHeaders
	if req := strings.TrimSpace(r.Header.Get("Access-Control-Request-Headers")); req != "" && len(req) <= 512 {
		allow = req // no credentials are involved, so echoing what was asked is safe
	}
	hd.Set("Access-Control-Allow-Headers", allow)
	hd.Set("Access-Control-Max-Age", "86400")
	w.WriteHeader(http.StatusNoContent)
}

// --- responses (Umami's shapes) ---

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type errBody struct {
	Error errDetail `json:"error"`
}

type errDetail struct {
	Message string `json:"message"`
	Code    string `json:"code"`
	Status  int    `json:"status"`
}

func fail(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, errBody{errDetail{Message: msg, Code: code, Status: status}})
}

func badRequest(w http.ResponseWriter, msg string) {
	fail(w, http.StatusBadRequest, "bad-request", msg)
}

// SendResponse is the 200 body. Umami also returns a signed cache token the
// tracker echoes in x-umami-cache; hachi keeps visit state on the server
// and sends none (the tracker then simply sends no header).
type SendResponse struct {
	SessionID string `json:"sessionId,omitempty"` // the visitor id (Umami calls the visitor a session)
	VisitID   string `json:"visitId,omitempty"`
}

// --- POST /api/send ---

func (h *Handler) send(w http.ResponseWriter, r *http.Request) {
	cors(w)
	now := h.o.Now()
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBody))
	if err != nil {
		var mb *http.MaxBytesError
		if errors.As(err, &mb) {
			fail(w, http.StatusRequestEntityTooLarge, "payload-too-large", "Payload too large")
			return
		}
		badRequest(w, "Bad request")
		return
	}
	// application/json from fetch, text/plain from sendBeacon or hachi's
	// tracker: the body is JSON either way.
	var req Request
	if err := json.Unmarshal(body, &req); err != nil {
		badRequest(w, "Invalid JSON.")
		return
	}
	switch req.Type {
	case "event", "identify", "performance":
	default:
		badRequest(w, "Invalid type.")
		return
	}
	site := strings.ToLower(strings.TrimSpace(req.Payload.Website))
	if !isUUID(site) {
		badRequest(w, "Invalid website.")
		return
	}
	ref, err := h.o.Keys.WebsiteKey(r.Context(), site)
	switch {
	case errors.Is(err, auth.ErrInvalidKey):
		badRequest(w, "Website not found.")
		return
	case errors.Is(err, auth.ErrDisabled):
		h.counters.add(ref.ID, now, KindRejected, "disabled")
		badRequest(w, "Website not found.")
		return
	case err != nil:
		h.o.Log.Error("website lookup failed", "err", err)
		w.Header().Set("Retry-After", "30")
		fail(w, http.StatusServiceUnavailable, "service-unavailable", "Service unavailable")
		return
	}

	ua := r.Header.Get("User-Agent")
	if strings.TrimSpace(ua) == "" {
		h.counters.add(ref.ID, now, KindBot, "no_ua")
		writeJSON(w, http.StatusOK, map[string]string{"beep": "boop"})
		return
	}
	if IsBot(ua) {
		h.counters.add(ref.ID, now, KindBot, "bot")
		writeJSON(w, http.StatusOK, map[string]string{"beep": "boop"})
		return
	}
	if ok, wait := h.limit.allow(site, now); !ok {
		h.counters.add(ref.ID, now, KindRejected, "rate_limited")
		w.Header().Set("Retry-After", strconv.Itoa(retryAfterSeconds(wait)))
		fail(w, http.StatusTooManyRequests, "too-many-requests", "Too many requests")
		return
	}
	if req.Type == "performance" { // Umami web vitals: not stored by hachi
		writeJSON(w, http.StatusOK, SendResponse{})
		return
	}

	// Visitor and visit (D30). The address goes into the hash and nowhere else.
	hostname := strings.ToLower(strings.TrimSpace(req.Payload.Hostname))
	visitor := VisitorID(h.o.Salts.Current(now), site, hostname, auth.ClientAddr(r), ua)
	in := Input{
		ProjectID: ref.ID, Now: now, Visitor: visitor, UA: ua,
		Country: auth.Country(ref, r), Payload: req.Payload,
	}
	var recs []analytics.Record
	switch req.Type {
	case "event":
		in.VisitID = h.visits.touch(visitor, now)
		rec, err := EventRecord(in)
		if err != nil {
			h.counters.add(ref.ID, now, KindRejected, "bad_request")
			badRequest(w, strings.TrimPrefix(err.Error(), errBadPayload.Error()+"\n"))
			return
		}
		recs = append(recs, rec)
	case "identify":
		rs, err := IdentifyRecords(in)
		if err != nil {
			h.counters.add(ref.ID, now, KindRejected, "bad_request")
			badRequest(w, strings.TrimPrefix(err.Error(), errBadPayload.Error()+"\n"))
			return
		}
		recs = rs
	}
	payloads := make([][]byte, 0, len(recs))
	for _, rec := range recs {
		people := rec.Kind == analytics.KindPeopleSet
		if analytics.StripPersonal(rec.Props, people) && len(rec.Props) == 0 && people {
			continue // nothing left to set
		}
		p, err := analytics.Encode(rec)
		if err != nil {
			h.counters.add(ref.ID, now, KindRejected, "bad_request")
			badRequest(w, "Bad request")
			return
		}
		payloads = append(payloads, p)
	}
	if len(payloads) > 0 {
		if _, err := h.o.Spool.Append(r.Context(), payloads...); err != nil {
			h.appendFailed(w, err)
			return
		}
	}
	h.counters.add(ref.ID, now, KindAccepted, req.Type)
	writeJSON(w, http.StatusOK, SendResponse{SessionID: visitor, VisitID: in.VisitID})
}

func (h *Handler) appendFailed(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, spool.ErrFull), errors.Is(err, spool.ErrClosed),
		errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		w.Header().Set("Retry-After", "30")
		fail(w, http.StatusServiceUnavailable, "service-unavailable", "Service unavailable")
	default:
		h.o.Log.Error("web spool append failed", "err", err)
		fail(w, http.StatusInternalServerError, "server-error", "Server error")
	}
}

func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	_, err := uuid.Parse(s)
	return err == nil
}

// Counted reports how many requests were counted under kind / reason since
// the process started (tests and debugging; ingest_counters is the record).
func (h *Handler) Counted(kind, reason string) int64 { return h.counters.get(kind, reason) }
