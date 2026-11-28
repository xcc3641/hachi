package client

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
)

func origin(h http.HandlerFunc) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(api.HeaderHachi, api.HachiHeaderValue)
		h(w, r)
	}))
}

func writeErr(w http.ResponseWriter, code api.ErrorCode, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code.Status())
	_ = json.NewEncoder(w).Encode(api.ErrorResponse{Error: &api.Error{Code: code, Message: msg}})
}

func TestErrorDecoding(t *testing.T) {
	t.Run("origin error body", func(t *testing.T) {
		srv := origin(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "7")
			writeErr(w, api.CodeSpoolFull, "disk queue is full")
		})
		defer srv.Close()
		_, err := New(srv.URL, "hk_cli_x", Options{}).Me(context.Background())
		var e *api.Error
		if !errors.As(err, &e) {
			t.Fatalf("got %T %v", err, err)
		}
		if e.Code != api.CodeSpoolFull || e.Status != 503 || e.RetryAfter != 7*time.Second || e.Edge || e.Message != "disk queue is full" {
			t.Fatalf("got %+v", e)
		}
		if !IsCode(err, api.CodeSpoolFull) {
			t.Fatal("IsCode")
		}
	})
	t.Run("edge page without X-Hachi", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(403)
			_, _ = io.WriteString(w, "<html>Access denied | Cloudflare</html>")
		}))
		defer srv.Close()
		_, err := New(srv.URL, "t", Options{}).Me(context.Background())
		var e *api.Error
		if !errors.As(err, &e) || !e.Edge || e.Code != api.CodeForbidden || e.Status != 403 || !strings.Contains(e.Message, "Cloudflare") {
			t.Fatalf("got %+v", e)
		}
	})
	t.Run("json error body without X-Hachi is still edge", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeErr(w, api.CodeNotFound, "spoofed")
		}))
		defer srv.Close()
		_, err := New(srv.URL, "t", Options{}).Issue(context.Background(), "CLIPAPP-1")
		var e *api.Error
		if !errors.As(err, &e) || !e.Edge || e.Code != api.CodeNotFound {
			t.Fatalf("got %+v", e)
		}
	})
	t.Run("gzipped origin error", func(t *testing.T) {
		srv := origin(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(409)
			zw := gzip.NewWriter(w)
			_ = json.NewEncoder(zw).Encode(api.ErrorResponse{Error: &api.Error{Code: api.CodeConflict, Message: "slug taken"}})
			_ = zw.Close()
		})
		defer srv.Close()
		_, err := New(srv.URL, "t", Options{}).CreateProject(context.Background(), api.ProjectCreate{Slug: "x"})
		if !IsCode(err, api.CodeConflict) {
			t.Fatalf("got %v", err)
		}
	})
}

func TestRequestShapeAndGzipResponse(t *testing.T) {
	var gotAuth, gotPath, gotQuery, gotAccept string
	srv := origin(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotPath, gotQuery, gotAccept = r.Header.Get("Authorization"), r.URL.EscapedPath(), r.URL.RawQuery, r.Header.Get("Accept-Encoding")
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		zw := gzip.NewWriter(w)
		_ = json.NewEncoder(zw).Encode(api.IssueEventsResponse{Events: []api.CrashEventSummary{{EventID: "e1", TS: 5}}})
		_ = zw.Close()
	})
	defer srv.Close()
	resp, err := New(srv.URL+"/", "hk_dev_abc", Options{}).IssueEvents(context.Background(), "CLIPAPP-26",
		api.IssueEventsRequest{Release: "com.acme.tide@1.5.1+27", Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Events) != 1 || resp.Events[0].EventID != "e1" {
		t.Fatalf("got %+v", resp)
	}
	if gotAuth != "Bearer hk_dev_abc" || gotPath != "/v1/issues/CLIPAPP-26/events" || gotAccept != "gzip" {
		t.Fatalf("auth %q path %q accept %q", gotAuth, gotPath, gotAccept)
	}
	if gotQuery != "limit=20&release=com.acme.tide%401.5.1%2B27" {
		t.Fatalf("query %q", gotQuery)
	}
}

func TestLargeRequestBodyIsGzipped(t *testing.T) {
	var enc string
	var body api.SQLRequest
	srv := origin(func(w http.ResponseWriter, r *http.Request) {
		enc = r.Header.Get("Content-Encoding")
		var rd io.Reader = r.Body
		if enc == "gzip" {
			zr, err := gzip.NewReader(r.Body)
			if err != nil {
				t.Error(err)
				return
			}
			rd = zr
		}
		_ = json.NewDecoder(rd).Decode(&body)
		_ = json.NewEncoder(w).Encode(api.SQLResponse{ElapsedMs: 1})
	})
	defer srv.Close()
	c := New(srv.URL, "t", Options{})
	big := "SELECT 1 -- " + strings.Repeat("x", GzipRequestMin)
	if _, err := c.SQL(context.Background(), api.SQLRequest{SQL: big}); err != nil {
		t.Fatal(err)
	}
	if enc != "gzip" || body.SQL != big {
		t.Fatalf("large: enc %q, body ok %v", enc, body.SQL == big)
	}
	if _, err := c.SQL(context.Background(), api.SQLRequest{SQL: "SELECT 1"}); err != nil {
		t.Fatal(err)
	}
	if enc != "" || body.SQL != "SELECT 1" {
		t.Fatalf("small: enc %q", enc)
	}
	nc := New(srv.URL, "t", Options{NoGzipRequests: true})
	if _, err := nc.SQL(context.Background(), api.SQLRequest{SQL: big}); err != nil || enc != "" {
		t.Fatalf("NoGzipRequests: enc %q err %v", enc, err)
	}
}

func TestBatch(t *testing.T) {
	var got struct {
		auth, batchID, sentAt, ctype, enc string
		lines                             []string
	}
	srv := origin(func(w http.ResponseWriter, r *http.Request) {
		got.auth = r.Header.Get("Authorization")
		got.batchID = r.Header.Get(api.HeaderBatchID)
		got.sentAt = r.Header.Get(api.HeaderSentAt)
		got.ctype = r.Header.Get("Content-Type")
		got.enc = r.Header.Get("Content-Encoding")
		zr, err := gzip.NewReader(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		raw, _ := io.ReadAll(zr)
		got.lines = strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
		_ = json.NewEncoder(w).Encode(api.BatchResponse{Accepted: 1, Rejected: []api.Rejection{{Line: 2, Reason: api.RejectBadID, ID: "x"}}})
	})
	defer srv.Close()
	c := New(srv.URL, "hk_cli_should_not_be_used", Options{})
	resp, err := c.Batch(context.Background(), BatchRequest{
		Key: "hk_pub_k", BatchID: "b1", SentAtMs: 1795749165123,
		Records: []api.Record{{T: api.RecordCtx, DeviceContext: api.DeviceContext{Platform: "ios"}}, {T: api.RecordTrack, ID: "x", TS: 1, N: "e", D: "u"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Accepted != 1 || len(resp.Rejected) != 1 || resp.Rejected[0].Reason != api.RejectBadID {
		t.Fatalf("resp %+v", resp)
	}
	if got.auth != "Bearer hk_pub_k" || got.batchID != "b1" || got.sentAt != "1795749165123" ||
		got.ctype != api.ContentTypeNDJSON || got.enc != "gzip" || len(got.lines) != 2 || got.lines[0] != `{"t":"ctx","platform":"ios"}` {
		t.Fatalf("request %+v", got)
	}
}

func TestPairSendsNoAuthorization(t *testing.T) {
	var auth []string
	srv := origin(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Values("Authorization")
		_ = json.NewEncoder(w).Encode(api.PairResponse{Token: "hk_dev_x"})
	})
	defer srv.Close()
	resp, err := New(srv.URL, "hk_dev_old", Options{}).Pair(context.Background(), api.PairRequest{Code: "K7QX4M9P", DeviceName: "Mac"})
	if err != nil || resp.Token != "hk_dev_x" || len(auth) != 0 {
		t.Fatalf("resp %+v err %v auth %v", resp, err, auth)
	}
}

func TestTimeoutAndCancel(t *testing.T) {
	release := make(chan struct{})
	srv := origin(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	defer srv.Close()
	defer close(release)

	start := time.Now()
	_, err := New(srv.URL, "t", Options{Timeout: 50 * time.Millisecond}).Server(context.Background())
	if err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("timeout: err %v after %v", err, time.Since(start))
	}
	var ne interface{ Timeout() bool }
	if !errors.As(err, &ne) || !ne.Timeout() {
		t.Fatalf("want a timeout error, got %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(30*time.Millisecond, cancel)
	_, err = New(srv.URL, "t", Options{}).Server(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: got %v", err)
	}
}

func TestAttachment(t *testing.T) {
	srv := origin(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/attachments/20" {
			writeErr(w, api.CodeNotFound, "no")
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Content-Disposition", `attachment; filename="export_log.txt"`)
		_, _ = io.WriteString(w, "log line\n")
	})
	defer srv.Close()
	a, err := New(srv.URL, "t", Options{}).Attachment(context.Background(), 20)
	if err != nil || a.Filename != "export_log.txt" || a.ContentType != "text/plain" || !bytes.Equal(a.Data, []byte("log line\n")) {
		t.Fatalf("got %+v %v", a, err)
	}
}

func TestDeleteAlertRuleNoContent(t *testing.T) {
	var method, path string
	srv := origin(func(w http.ResponseWriter, r *http.Request) {
		method, path = r.Method, r.URL.Path
		w.WriteHeader(http.StatusNoContent)
	})
	defer srv.Close()
	if err := New(srv.URL, "t", Options{}).DeleteAlertRule(context.Background(), 2); err != nil {
		t.Fatal(err)
	}
	if method != http.MethodDelete || path != "/v1/alert-rules/2" {
		t.Fatalf("%s %s", method, path)
	}
}
