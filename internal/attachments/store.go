// Ported from crashlite internal/attachments/store.go and the download
// headers of internal/api/crashlite_attachments.go @7ce0ebf (author: Hugo).

// Package attachments stores Sentry envelope attachment items on disk, linked
// to their crash event by (project, Sentry event id), indexed in the
// Postgres table attachments.
//
// Disk layout is crashlite's: <data>/attachments/<sentry_project>/<uuid>.
// The file name is a UUID, never what the SDK sent, so no client name reaches
// the file system; the cleaned client name is only stored in the row. hachi
// derives the UUID from (project, event id, attachment index), so replaying
// an envelope rewrites the same file and finds the same row.
package attachments

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Limits (architecture §9, pkg/api.MaxAttachmentBytes).
const (
	DefaultMaxBytes    = 1 << 20
	DefaultMaxPerEvent = 10
)

// Drop reasons, the ingest_counters reason of kind crash_dropped.
const (
	ReasonTooLarge  = "attachment_too_large"
	ReasonOverLimit = "attachment_over_limit"
	ReasonFailed    = "attachment_store_failed"
)

var (
	ErrTooLarge = errors.New("attachment exceeds the size limit")
	ErrNotFound = errors.New("attachment not found")
	// ErrDisk wraps Save failures that are not the database's: the file
	// could not be written, or the project / event id cannot name a file.
	// Retrying will not help; everything else Save returns is Postgres.
	ErrDisk = errors.New("attachment not stored")
)

// DB is the part of *pgxpool.Pool the store uses.
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Project names a project both ways: ID keys the rows, SentryProject (the
// DSN path segment, a UUID) names the directory, as in crashlite.
type Project struct {
	ID            int64
	SentryProject string
}

// Input is one attachment item of an envelope.
type Input struct {
	Filename       string
	ContentType    string
	AttachmentType string
	Data           []byte
}

// Attachment is one attachments row.
type Attachment struct {
	ID             int64
	ProjectID      int64
	EventID        string // 32 lowercase hex
	Filename       string
	ContentType    string
	AttachmentType string
	Size           int64
	RelPath        string // relative to the data dir
	CreatedAt      time.Time
}

// Options are the limits; zero fields take the defaults.
type Options struct {
	MaxBytes    int64 // per attachment, default 1 MiB
	MaxPerEvent int   // attachments kept per event, default 10
}

// Store keeps attachment files under <dataDir>/attachments.
type Store struct {
	dataDir string
	db      DB
	opt     Options
}

// New returns a store rooted at dataDir ($HACHI_DATA_DIR).
func New(dataDir string, db DB, o Options) *Store {
	if o.MaxBytes <= 0 {
		o.MaxBytes = DefaultMaxBytes
	}
	if o.MaxPerEvent <= 0 {
		o.MaxPerEvent = DefaultMaxPerEvent
	}
	return &Store{dataDir: dataDir, db: db, opt: o}
}

// MaxBytes is the per-attachment limit.
func (s *Store) MaxBytes() int64 { return s.opt.MaxBytes }

// Plan picks the attachments an event keeps, in order: each at most maxBytes,
// at most maxPerEvent of them. dropped counts the rest by reason
// (ReasonTooLarge, ReasonOverLimit). The event itself is always kept.
func Plan(items []Input, maxBytes int64, maxPerEvent int) (keep []int, dropped map[string]int) {
	add := func(r string) {
		if dropped == nil {
			dropped = map[string]int{}
		}
		dropped[r]++
	}
	for i, it := range items {
		switch {
		case int64(len(it.Data)) > maxBytes:
			add(ReasonTooLarge)
		case len(keep) >= maxPerEvent:
			add(ReasonOverLimit)
		default:
			keep = append(keep, i)
		}
	}
	return keep, dropped
}

// Plan applies the store's limits.
func (s *Store) Plan(items []Input) ([]int, map[string]int) {
	return Plan(items, s.opt.MaxBytes, s.opt.MaxPerEvent)
}

// DiskName is the file name of the index-th attachment of an event: a UUID
// derived from (project, event id, index), so a replay lands on the same file.
func DiskName(projectID int64, eventID string, index int) string {
	return uuid.NewSHA1(diskNS, []byte(fmt.Sprintf("%d/%s/%d", projectID, eventID, index))).String()
}

var diskNS = uuid.NewSHA1(uuid.NameSpaceURL, []byte("hachi:attachments"))

// RelPath returns attachments/<sentry_project>/<name>. sentry_project must be
// a UUID (it names a directory), as in crashlite.
func RelPath(p Project, name string) (string, error) {
	pu, err := uuid.Parse(p.SentryProject)
	if err != nil {
		return "", fmt.Errorf("attachments: sentry project %q is not a UUID", p.SentryProject)
	}
	nu, err := uuid.Parse(name)
	if err != nil {
		return "", fmt.Errorf("attachments: file name %q is not a UUID", name)
	}
	return filepath.ToSlash(filepath.Join("attachments", pu.String(), nu.String())), nil
}

// Save stores the index-th attachment of the event. The file is written
// (temp file, fsync, rename) before the row, so a listed attachment always
// has its contents. Saving the same (project, event, index) again replaces
// the file and returns the existing row: replays are idempotent.
func (s *Store) Save(ctx context.Context, p Project, eventID string, index int, in Input) (Attachment, error) {
	if int64(len(in.Data)) > s.opt.MaxBytes {
		return Attachment{}, ErrTooLarge
	}
	eid, err := normEventID(eventID)
	if err != nil {
		return Attachment{}, fmt.Errorf("%w: %v", ErrDisk, err)
	}
	rel, err := RelPath(p, DiskName(p.ID, eid, index))
	if err != nil {
		return Attachment{}, fmt.Errorf("%w: %v", ErrDisk, err)
	}
	if err := writeFileAtomic(filepath.Join(s.dataDir, filepath.FromSlash(rel)), in.Data); err != nil {
		return Attachment{}, fmt.Errorf("%w: %v", ErrDisk, err)
	}
	a := Attachment{
		ProjectID:      p.ID,
		EventID:        eid,
		Filename:       CleanFilename(in.Filename),
		ContentType:    truncate(in.ContentType, 200),
		AttachmentType: truncate(in.AttachmentType, 100),
		Size:           int64(len(in.Data)),
		RelPath:        rel,
	}
	if a.AttachmentType == "" {
		a.AttachmentType = "event.attachment"
	}
	err = s.db.QueryRow(ctx, `
		INSERT INTO attachments (project_id, event_id, filename, content_type, attachment_type, size, rel_path)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (rel_path) DO UPDATE SET size = EXCLUDED.size
		RETURNING id, created_at`,
		a.ProjectID, uuidOf(eid), a.Filename, a.ContentType, a.AttachmentType, a.Size, a.RelPath).Scan(&a.ID, &a.CreatedAt)
	if err != nil {
		return Attachment{}, err
	}
	return a, nil
}

func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // no-op after the rename
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

const columns = `id, project_id, replace(event_id::text, '-', ''), filename, content_type, attachment_type, size, rel_path, created_at`

func scan(row pgx.Row) (Attachment, error) {
	var a Attachment
	err := row.Scan(&a.ID, &a.ProjectID, &a.EventID, &a.Filename, &a.ContentType, &a.AttachmentType, &a.Size, &a.RelPath, &a.CreatedAt)
	return a, err
}

// Get returns the row, or ErrNotFound.
func (s *Store) Get(ctx context.Context, id int64) (Attachment, error) {
	a, err := scan(s.db.QueryRow(ctx, `SELECT `+columns+` FROM attachments WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Attachment{}, ErrNotFound
	}
	return a, err
}

// Open returns the attachment and its contents (GET /v1/attachments/{id},
// M3-5). The caller checks the token's project scope against a.ProjectID,
// sets SetDownloadHeaders and closes the file.
func (s *Store) Open(ctx context.Context, id int64) (Attachment, *os.File, error) {
	a, err := s.Get(ctx, id)
	if err != nil {
		return Attachment{}, nil, err
	}
	if !filepath.IsLocal(filepath.FromSlash(a.RelPath)) {
		return Attachment{}, nil, fmt.Errorf("attachments: rel_path %q escapes the data dir", a.RelPath)
	}
	f, err := os.Open(filepath.Join(s.dataDir, filepath.FromSlash(a.RelPath)))
	if errors.Is(err, fs.ErrNotExist) {
		return Attachment{}, nil, ErrNotFound
	}
	return a, f, err
}

// ListForEvent returns the event's attachments, oldest first.
func (s *Store) ListForEvent(ctx context.Context, projectID int64, eventID string) ([]Attachment, error) {
	eid, err := normEventID(eventID)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, `SELECT `+columns+` FROM attachments WHERE project_id = $1 AND event_id = $2 ORDER BY created_at, id`, projectID, uuidOf(eid))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Attachment, error) { return scan(r) })
}

// DeleteForEvents removes the attachments of these events, rows first, then
// files. Retention (M3-9) calls it for the events it deletes inside a
// partition it keeps; for whole dropped months Purge by age is enough.
func (s *Store) DeleteForEvents(ctx context.Context, projectID int64, eventIDs []string) (files int, bytes int64, err error) {
	ids := make([]string, 0, len(eventIDs))
	for _, e := range eventIDs {
		eid, err := normEventID(e)
		if err != nil {
			return 0, 0, err
		}
		ids = append(ids, uuidOf(eid))
	}
	if len(ids) == 0 {
		return 0, 0, nil
	}
	rows, err := s.db.Query(ctx, `DELETE FROM attachments WHERE project_id = $1 AND event_id = ANY($2::uuid[]) RETURNING rel_path, size`, projectID, ids)
	if err != nil {
		return 0, 0, err
	}
	return s.removeRows(rows)
}

// Purge deletes attachments created before cutoff, in batches of 1000.
func (s *Store) Purge(ctx context.Context, cutoff time.Time) (files int, bytes int64, err error) {
	for ctx.Err() == nil {
		rows, err := s.db.Query(ctx, `
			DELETE FROM attachments WHERE id = ANY(ARRAY(
				SELECT id FROM attachments WHERE created_at < $1 ORDER BY created_at LIMIT 1000))
			RETURNING rel_path, size`, cutoff)
		if err != nil {
			return files, bytes, err
		}
		n, b, err := s.removeRows(rows)
		files, bytes = files+n, bytes+b
		if err != nil {
			return files, bytes, err
		}
		if n < 1000 {
			break
		}
	}
	return files, bytes, ctx.Err()
}

func (s *Store) removeRows(rows pgx.Rows) (files int, bytes int64, err error) {
	defer rows.Close()
	for rows.Next() {
		var rel string
		var size int64
		if err := rows.Scan(&rel, &size); err != nil {
			return files, bytes, err
		}
		files++
		bytes += size
		if !filepath.IsLocal(filepath.FromSlash(rel)) {
			continue
		}
		p := filepath.Join(s.dataDir, filepath.FromSlash(rel))
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("attachments: remove", "path", p, "err", err)
		}
	}
	return files, bytes, rows.Err()
}

// CleanFilename keeps the base name of what the SDK sent, without path
// separators or control characters, at most 200 bytes.
func CleanFilename(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		name = name[i+1:]
	}
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '"' {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." {
		name = "attachment"
	}
	return truncate(name, 200)
}

// Content types served as is; anything else downloads as octet-stream, so an
// uploaded HTML or SVG file can never render on this origin.
var inlineSafeTypes = map[string]bool{
	"text/plain": true, "application/json": true, "image/png": true, "image/jpeg": true, "image/webp": true,
}

// SetDownloadHeaders sets the response headers for downloading a: always a
// download (Content-Disposition: attachment), nosniff, a sandboxing CSP, and
// the stored content type only when it is one of a few inert types.
func SetDownloadHeaders(h http.Header, a Attachment) {
	ct := "application/octet-stream"
	if mt, _, err := mime.ParseMediaType(a.ContentType); err == nil && inlineSafeTypes[mt] {
		ct = mt
		if mt == "text/plain" || mt == "application/json" {
			ct += "; charset=utf-8"
		}
	}
	h.Set("Content-Type", ct)
	h.Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(a.Filename))
	h.Set("Content-Length", strconv.FormatInt(a.Size, 10))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("Cache-Control", "private, max-age=300")
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// normEventID returns 32 lowercase hex.
func normEventID(id string) (string, error) {
	u, err := uuid.Parse(id)
	if err != nil {
		return "", fmt.Errorf("attachments: event id %q is not a UUID", id)
	}
	return strings.ReplaceAll(u.String(), "-", ""), nil
}

// uuidOf turns 32 hex into the dashed form Postgres reads.
func uuidOf(hex32 string) string { return uuid.MustParse(hex32).String() }
