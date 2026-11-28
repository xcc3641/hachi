// Ported from crashlite internal/attachments/store_test.go @7ce0ebf (author: Hugo).

package attachments_test

import (
	"bytes"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/attachments"
	"github.com/xcc3641/hachi/internal/store/pg"
	"github.com/xcc3641/hachi/internal/testutil"
)

const sentryProject = "071a55d7-1bbb-425b-92b1-e128e53da411"

func setup(t *testing.T) (*pgxpool.Pool, attachments.Project) {
	t.Helper()
	pool := testutil.PG(t)
	ctx := t.Context()
	if err := pg.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := pool.QueryRow(ctx, `WITH p AS (INSERT INTO short_prefixes (prefix) VALUES ('ATT') RETURNING prefix)
		INSERT INTO projects (slug, short_prefix, sentry_project, name) SELECT 'att', prefix, $1, 'att' FROM p RETURNING id`, sentryProject).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return pool, attachments.Project{ID: id, SentryProject: sentryProject}
}

func TestCleanFilename(t *testing.T) {
	for in, want := range map[string]string{
		"export_log.txt":   "export_log.txt",
		"../../etc/passwd": "passwd",
		`C:\logs\a"b.txt`:  "ab.txt",
		"line\nbreak.txt":  "linebreak.txt",
		"":                 "attachment",
		"..":               "attachment",
		"日志.txt":           "日志.txt",
	} {
		if got := attachments.CleanFilename(in); got != want {
			t.Errorf("CleanFilename(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPlan(t *testing.T) {
	items := []attachments.Input{
		{Data: make([]byte, 10)}, {Data: make([]byte, 11)}, {Data: make([]byte, 3)}, {Data: make([]byte, 4)}, {Data: make([]byte, 5)},
	}
	keep, dropped := attachments.Plan(items, 10, 2)
	if len(keep) != 2 || keep[0] != 0 || keep[1] != 2 {
		t.Fatalf("keep = %v", keep)
	}
	if dropped[attachments.ReasonTooLarge] != 1 || dropped[attachments.ReasonOverLimit] != 2 {
		t.Fatalf("dropped = %v", dropped)
	}
	if keep, dropped := attachments.Plan(nil, 10, 2); keep != nil || dropped != nil {
		t.Fatalf("empty: %v %v", keep, dropped)
	}
}

func TestDownloadHeaders(t *testing.T) {
	for ct, want := range map[string]string{
		"text/plain":               "text/plain; charset=utf-8",
		"text/html":                "application/octet-stream",
		"image/svg+xml":            "application/octet-stream",
		"application/json; x=1":    "application/json; charset=utf-8",
		"":                         "application/octet-stream",
		"image/png":                "image/png",
		"application/octet-stream": "application/octet-stream",
	} {
		h := http.Header{}
		attachments.SetDownloadHeaders(h, attachments.Attachment{Filename: "日志 a.txt", ContentType: ct, Size: 7})
		if h.Get("Content-Type") != want {
			t.Errorf("%q → Content-Type %q, want %q", ct, h.Get("Content-Type"), want)
		}
		if h.Get("Content-Disposition") != "attachment; filename*=UTF-8''%E6%97%A5%E5%BF%97%20a.txt" ||
			h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Content-Length") != "7" ||
			h.Get("Content-Security-Policy") == "" {
			t.Errorf("%q: headers %v", ct, h)
		}
	}
}

func TestSaveOpenDeletePurge(t *testing.T) {
	pool, p := setup(t)
	ctx := t.Context()
	dir := t.TempDir()
	s := attachments.New(dir, pool, attachments.Options{MaxBytes: 16})
	const ev = "8204b38b73d532e849a73fe2dc9ea5b8"

	if _, err := s.Save(ctx, p, ev, 0, attachments.Input{Filename: "a.txt", Data: make([]byte, 17)}); !errors.Is(err, attachments.ErrTooLarge) {
		t.Fatalf("oversized Save err = %v", err)
	}
	a, err := s.Save(ctx, p, ev, 0, attachments.Input{Filename: "../../etc/passwd", ContentType: "text/plain", Data: []byte("old")})
	if err != nil {
		t.Fatal(err)
	}
	if a.Filename != "passwd" || a.AttachmentType != "event.attachment" || a.EventID != ev ||
		a.RelPath != "attachments/"+sentryProject+"/"+attachments.DiskName(p.ID, ev, 0) {
		t.Fatalf("saved %+v", a)
	}
	// Replay: same row, same file.
	again, err := s.Save(ctx, p, ev, 0, attachments.Input{Filename: "../../etc/passwd", ContentType: "text/plain", Data: []byte("old")})
	if err != nil || again.ID != a.ID {
		t.Fatalf("replay = %+v, %v", again, err)
	}
	b, err := s.Save(ctx, p, ev, 1, attachments.Input{Filename: "new.txt", Data: []byte("new")})
	if err != nil {
		t.Fatal(err)
	}
	got, f, err := s.Open(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(f)
	f.Close()
	if buf.String() != "old" || got.Filename != "passwd" || got.ContentType != "text/plain" {
		t.Fatalf("Open = %+v %q", got, buf.String())
	}
	if _, _, err := s.Open(ctx, 999999); !errors.Is(err, attachments.ErrNotFound) {
		t.Fatalf("Open missing: %v", err)
	}
	list, err := s.ListForEvent(ctx, p.ID, ev)
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %+v, %v", list, err)
	}

	// Purge by age removes row and file.
	if _, err := pool.Exec(ctx, `UPDATE attachments SET created_at = now() - interval '91 days' WHERE id = $1`, a.ID); err != nil {
		t.Fatal(err)
	}
	files, n, err := s.Purge(ctx, time.Now().AddDate(0, 0, -90))
	if err != nil || files != 1 || n != 3 {
		t.Fatalf("Purge = %d files, %d bytes, %v", files, n, err)
	}
	if _, err := os.Stat(filepath.Join(dir, a.RelPath)); !os.IsNotExist(err) {
		t.Fatalf("purged file still on disk: %v", err)
	}
	// Deleting with the event.
	files, _, err = s.DeleteForEvents(ctx, p.ID, []string{ev})
	if err != nil || files != 1 {
		t.Fatalf("DeleteForEvents = %d, %v", files, err)
	}
	if _, err := os.Stat(filepath.Join(dir, b.RelPath)); !os.IsNotExist(err) {
		t.Fatalf("deleted file still on disk: %v", err)
	}
}
