// Ported from crashlite internal/debugfiles/disk.go @7ce0ebf (author: Hugo).

package debugfiles

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Project names a project both ways the store needs: ID keys the debug_files
// rows, SentryProject (the DSN path segment, a UUID; D1) names
// the legacy directory on disk, as in crashlite.
type Project struct {
	ID            int64
	SentryProject string
}

// DB is the part of *pgxpool.Pool the store uses.
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Begin(ctx context.Context) (pgx.Tx, error)
}

// Info is one debug_files row.
type Info struct {
	ProjectID  int64
	DebugID    string
	Kind       Kind
	Size       int64  // original bytes (what symbolication reads)
	StoredSize int64  // bytes on disk: the blob (shared by rows with the same content) or the legacy file
	Checksum   string // SHA-1 hex of the whole file
	BlobSHA256 string // SHA-256 hex of the content = blob name; "" for the legacy layout
	Codec      string // CodecZstd, or "" for a legacy uncompressed file at RelPath
	ObjectName string // assemble request name; "" for migrated rows
	Arch       string
	RelPath    string // relative to the data dir
	CreatedAt  time.Time
	LastUsedAt *time.Time
}

// PutOptions carries what the upload request knows besides the content.
type PutOptions struct {
	ObjectName string // e.g. "app.android-arm64.symbols"
	Arch       string
	// CreatedAt / LastUsedAt keep a migrated file's history (crashlite
	// import, legacy-layout conversion): retention reads them. Zero / nil =
	// now / keep the row's.
	CreatedAt  time.Time
	LastUsedAt *time.Time
}

// Store keeps file contents as content-addressed zstd blobs under
// <dataDir>/debugfiles/blobs/ (blob.go) and one debug_files row per
// (project, debug_id, kind) pointing at its blob (listing, retention, size
// accounting, reference counting). Rows of the legacy layout (codec "") point
// at an uncompressed <dataDir>/debugfiles/<sentry_project>/<debug_id>.<kind>
// and are still read. It is safe for concurrent use.
type Store struct {
	dataDir string
	db      DB
	now     func() time.Time
}

// New returns a store rooted at dataDir ($HACHI_DATA_DIR). db may be nil for
// read-only use of the legacy layout (Open); everything else needs it.
func New(dataDir string, db DB) *Store {
	return &Store{dataDir: dataDir, db: db, now: time.Now}
}

var errNoDB = errors.New("debugfiles: no database")

// RelPath returns the legacy file path relative to the data dir and the
// normalized debug id. It also validates the key.
func RelPath(p Project, debugID string, kind Kind) (rel, id string, err error) {
	if !kind.Valid() {
		return "", "", ErrInvalidKind
	}
	pid, err := uuid.Parse(p.SentryProject)
	if err != nil {
		return "", "", fmt.Errorf("invalid sentry project %q: %w", p.SentryProject, err)
	}
	id, err = NormalizeDebugID(debugID)
	if err != nil {
		return "", "", err
	}
	return filepath.ToSlash(filepath.Join("debugfiles", pid.String(), id+"."+string(kind))), id, nil
}

func (s *Store) abs(rel string) string { return filepath.Join(s.dataDir, filepath.FromSlash(rel)) }

// Put stores r for the key (Stage + Commit): compressed, deduplicated by
// content, replacing an earlier upload of the key atomically. Callers decide
// beforehand whether the file is worth keeping (Classify).
func (s *Store) Put(ctx context.Context, p Project, debugID string, kind Kind, r io.Reader, opt PutOptions) (Info, error) {
	if s.db == nil {
		return Info{}, errNoDB
	}
	if _, _, err := RelPath(p, debugID, kind); err != nil {
		return Info{}, err
	}
	st, err := s.Stage(r)
	if err != nil {
		return Info{}, err
	}
	defer st.Discard()
	return s.Commit(ctx, st, p, debugID, kind, opt)
}

// Commit moves a staged content into its blob (unless the blob is already
// there) and points the key's row at it, under the blob's lock. The blob the
// row pointed at before is released afterwards (removed when nothing else
// references it); a legacy file of the key is removed. st is consumed.
func (s *Store) Commit(ctx context.Context, st *Staged, p Project, debugID string, kind Kind, opt PutOptions) (Info, error) {
	defer st.Discard()
	if s.db == nil {
		return Info{}, errNoDB
	}
	_, id, err := RelPath(p, debugID, kind)
	if err != nil {
		return Info{}, err
	}
	sha := st.SHA256
	rel := BlobRelPath(sha)
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return Info{}, err
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck // no-op after commit
	if err := lockBlob(ctx, tx, sha); err != nil {
		return Info{}, err
	}
	var old struct {
		sha, codec, rel string
		found           bool
	}
	err = tx.QueryRow(ctx, `SELECT coalesce(blob_sha256, ''), codec, rel_path FROM debug_files
		WHERE project_id = $1 AND debug_id = $2 AND kind = $3 FOR UPDATE`, p.ID, id, string(kind)).Scan(&old.sha, &old.codec, &old.rel)
	switch {
	case err == nil:
		old.found = true
	case !errors.Is(err, pgx.ErrNoRows):
		return Info{}, err
	}
	stored, err := s.placeBlob(st)
	if err != nil {
		return Info{}, err
	}
	info := Info{
		ProjectID: p.ID, DebugID: id, Kind: kind, Size: st.Size, StoredSize: stored,
		Checksum: st.SHA1, BlobSHA256: sha, Codec: CodecZstd,
		ObjectName: opt.ObjectName, Arch: opt.Arch, RelPath: rel,
	}
	var created any
	if !opt.CreatedAt.IsZero() {
		created = opt.CreatedAt
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO debug_files (project_id, debug_id, kind, size, checksum, object_name, arch, rel_path,
		                         blob_sha256, stored_size, codec, created_at, last_used_at)
		VALUES ($1, $2, $3, $4, $5, NULLIF($6, ''), NULLIF($7, ''), $8, $9, $10, 'zstd', coalesce($11::timestamptz, now()), $12)
		ON CONFLICT (project_id, debug_id, kind) DO UPDATE SET
			size = EXCLUDED.size, checksum = EXCLUDED.checksum,
			object_name = EXCLUDED.object_name, arch = EXCLUDED.arch, rel_path = EXCLUDED.rel_path,
			blob_sha256 = EXCLUDED.blob_sha256, stored_size = EXCLUDED.stored_size, codec = EXCLUDED.codec,
			created_at = EXCLUDED.created_at,
			last_used_at = coalesce(EXCLUDED.last_used_at, debug_files.last_used_at)
		RETURNING created_at, last_used_at`,
		p.ID, id, string(kind), st.Size, st.SHA1, opt.ObjectName, opt.Arch, rel, sha, stored, created, opt.LastUsedAt,
	).Scan(&info.CreatedAt, &info.LastUsedAt)
	if err != nil {
		return Info{}, fmt.Errorf("debugfiles: index %s/%s/%s: %w", p.SentryProject, id, kind, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Info{}, err
	}
	if old.found && old.sha != sha {
		s.release(ctx, old.sha, old.codec, old.rel)
	}
	return info, nil
}

// placeBlob renames the staged file to its blob path unless the blob exists
// (same name = same content). The caller holds the blob's lock. It returns
// the blob's size on disk.
func (s *Store) placeBlob(st *Staged) (int64, error) {
	dst := s.blobPath(st.SHA256)
	if fi, err := os.Stat(dst); err == nil && fi.Mode().IsRegular() {
		return fi.Size(), nil // dedup: st is removed by Discard
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return 0, err
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if err := os.Chmod(st.path, 0o640); err != nil {
		return 0, err
	}
	if err := os.Rename(st.path, dst); err != nil {
		return 0, err
	}
	st.moved = true
	return st.StoredSize, nil
}

// release drops what a deleted or replaced row pointed at: its blob when no
// other row references it, or its legacy file. Failures leave an orphan for
// GC and are not reported to the caller (its row change is committed).
func (s *Store) release(ctx context.Context, sha, codec, rel string) {
	if codec == "" {
		if rel != "" {
			os.Remove(s.abs(rel))
		}
		return
	}
	if isSHA256Hex(sha) {
		_, _, _ = s.dropBlobIfUnreferenced(ctx, sha)
	}
}

// Open returns the stored file, or ErrNotFound. A blob is decompressed into
// an unlinked temp file under debugfiles/tmp/, so the File behaves like the
// original (ReaderAt, Seek, size = Info.Size) and nothing is left behind
// when it is closed (or the process dies). Without a database only the
// legacy layout can be read.
func (s *Store) Open(ctx context.Context, p Project, debugID string, kind Kind) (File, error) {
	rel, id, err := RelPath(p, debugID, kind)
	if err != nil {
		return nil, err
	}
	if s.db != nil {
		var sha, codec, rowRel string
		err := s.db.QueryRow(ctx, `SELECT coalesce(blob_sha256, ''), codec, rel_path FROM debug_files
			WHERE project_id = $1 AND debug_id = $2 AND kind = $3`, p.ID, id, string(kind)).Scan(&sha, &codec, &rowRel)
		switch {
		case err == nil && codec == CodecZstd:
			return s.openBlob(sha)
		case err == nil:
			rel = rowRel
		case errors.Is(err, pgx.ErrNoRows):
			// fall through to the legacy path (a file without a row)
		default:
			return nil, err
		}
	}
	f, err := os.Open(s.abs(rel))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return f, nil
}

func (s *Store) openBlob(sha string) (File, error) {
	src, err := os.Open(s.blobPath(sha))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	defer src.Close()
	if err := os.MkdirAll(s.tmpPath(), 0o750); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(s.tmpPath(), ".open-*")
	if err != nil {
		return nil, err
	}
	os.Remove(tmp.Name()) // unlinked: gone on Close
	dec, err := newDecoder(src)
	if err == nil {
		_, err = io.Copy(tmp, dec)
		dec.Close()
	}
	if err == nil {
		_, err = tmp.Seek(0, io.SeekStart)
	}
	if err != nil {
		tmp.Close()
		return nil, fmt.Errorf("debugfiles: decompress blob %s: %w", sha, err)
	}
	return tmp, nil
}

const infoCols = `project_id, debug_id, kind, size, coalesce(stored_size, size), checksum, coalesce(blob_sha256, ''), codec,
	coalesce(object_name, ''), coalesce(arch, ''), rel_path, created_at, last_used_at`

func scanInfo(row pgx.Row) (Info, error) {
	var i Info
	var kind string
	err := row.Scan(&i.ProjectID, &i.DebugID, &kind, &i.Size, &i.StoredSize, &i.Checksum, &i.BlobSHA256, &i.Codec,
		&i.ObjectName, &i.Arch, &i.RelPath, &i.CreatedAt, &i.LastUsedAt)
	i.Kind = Kind(kind)
	return i, err
}

// Get returns the index row for the key, or ErrNotFound.
func (s *Store) Get(ctx context.Context, projectID int64, debugID string, kind Kind) (Info, error) {
	if s.db == nil {
		return Info{}, errNoDB
	}
	if !kind.Valid() {
		return Info{}, ErrInvalidKind
	}
	id, err := NormalizeDebugID(debugID)
	if err != nil {
		return Info{}, err
	}
	i, err := scanInfo(s.db.QueryRow(ctx, `SELECT `+infoCols+` FROM debug_files
		WHERE project_id = $1 AND debug_id = $2 AND kind = $3`, projectID, id, string(kind)))
	if errors.Is(err, pgx.ErrNoRows) {
		return Info{}, ErrNotFound
	}
	return i, err
}

// ListOptions pages List. Zero values list everything, newest first.
type ListOptions struct {
	DebugID string    // only this debug id (any kind)
	Before  time.Time // only rows created before this (cursor)
	Limit   int       // 0 = no limit
}

// List returns a project's rows, newest upload first.
func (s *Store) List(ctx context.Context, projectID int64, opt ListOptions) ([]Info, error) {
	if s.db == nil {
		return nil, errNoDB
	}
	var id any
	if opt.DebugID != "" {
		n, err := NormalizeDebugID(opt.DebugID)
		if err != nil {
			return nil, err
		}
		id = n
	}
	var before any
	if !opt.Before.IsZero() {
		before = opt.Before
	}
	var limit any
	if opt.Limit > 0 {
		limit = opt.Limit
	}
	rows, err := s.db.Query(ctx, `SELECT `+infoCols+` FROM debug_files
		WHERE project_id = $1 AND ($2::text IS NULL OR debug_id = $2) AND ($3::timestamptz IS NULL OR created_at < $3)
		ORDER BY created_at DESC, debug_id, kind LIMIT $4`, projectID, id, before, limit)
	if err != nil {
		return nil, err
	}
	return collect(rows)
}

func collect(rows pgx.Rows) ([]Info, error) {
	defer rows.Close()
	var out []Info
	for rows.Next() {
		i, err := scanInfo(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// TouchLastUsed records that symbolication loaded the file (retention keeps
// used files). It writes at most once a day per file; a missing row is not an
// error.
func (s *Store) TouchLastUsed(ctx context.Context, p Project, debugID string, kind Kind) error {
	if s.db == nil {
		return nil
	}
	if !kind.Valid() {
		return ErrInvalidKind
	}
	id, err := NormalizeDebugID(debugID)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `UPDATE debug_files SET last_used_at = now()
		WHERE project_id = $1 AND debug_id = $2 AND kind = $3
		  AND (last_used_at IS NULL OR last_used_at < now() - interval '1 day')`, p.ID, id, string(kind))
	return err
}

// Delete removes the key's row and releases its blob (removed when no other
// row references it) or legacy file. It returns the deleted row, or
// ErrNotFound.
func (s *Store) Delete(ctx context.Context, projectID int64, debugID string, kind Kind) (Info, error) {
	return s.deleteRow(ctx, projectID, debugID, kind, time.Time{})
}

// DeleteExpired deletes the key's row only if it was uploaded and last used
// before cutoff (retention: a re-upload or a use racing the pass keeps the
// row; ErrNotFound then), releasing its blob like Delete.
func (s *Store) DeleteExpired(ctx context.Context, projectID int64, debugID string, kind Kind, cutoff time.Time) (Info, error) {
	if cutoff.IsZero() {
		return Info{}, errors.New("debugfiles: DeleteExpired needs a cutoff")
	}
	return s.deleteRow(ctx, projectID, debugID, kind, cutoff)
}

// deleteRow deletes one row; a non-zero cutoff guards it (DeleteExpired).
func (s *Store) deleteRow(ctx context.Context, projectID int64, debugID string, kind Kind, cutoff time.Time) (Info, error) {
	if s.db == nil {
		return Info{}, errNoDB
	}
	if !kind.Valid() {
		return Info{}, ErrInvalidKind
	}
	id, err := NormalizeDebugID(debugID)
	if err != nil {
		return Info{}, err
	}
	var c any
	if !cutoff.IsZero() {
		c = cutoff
	}
	info, err := scanInfo(s.db.QueryRow(ctx, `DELETE FROM debug_files
		WHERE project_id = $1 AND debug_id = $2 AND kind = $3
		  AND ($4::timestamptz IS NULL OR (created_at < $4 AND (last_used_at IS NULL OR last_used_at < $4)))
		RETURNING `+infoCols, projectID, id, string(kind), c))
	if errors.Is(err, pgx.ErrNoRows) {
		return Info{}, ErrNotFound
	}
	if err != nil {
		return Info{}, err
	}
	if info.Codec == "" && !cutoff.IsZero() {
		// Legacy file: keep one rewritten after the cutoff (as before blobs).
		if fi, err := os.Stat(s.abs(info.RelPath)); err == nil && fi.ModTime().After(cutoff) {
			return info, nil
		}
	}
	s.release(ctx, info.BlobSHA256, info.Codec, info.RelPath)
	return info, nil
}

// KindStats is one kind's storage in Stats.
type KindStats struct {
	Kind        string `json:"kind"` // "" = all kinds
	Rows        int64  `json:"rows"`
	Bytes       int64  `json:"bytes"`        // original size of every row
	StoredBytes int64  `json:"stored_bytes"` // on disk after compression and dedup
	Blobs       int64  `json:"blobs"`        // distinct blobs
	LegacyRows  int64  `json:"legacy_rows"`  // uncompressed legacy-layout rows (counted in StoredBytes at full size)
}

// Stats sums the index per kind, plus a total (Kind ""). A blob shared by
// rows counts once.
func (s *Store) Stats(ctx context.Context) ([]KindStats, error) {
	if s.db == nil {
		return nil, errNoDB
	}
	rows, err := s.db.Query(ctx, `
		WITH k AS (
			SELECT kind, count(*) AS n, sum(size) AS bytes, count(*) FILTER (WHERE codec = '') AS legacy,
			       coalesce(sum(size) FILTER (WHERE codec = ''), 0) AS legacy_bytes
			FROM debug_files GROUP BY kind),
		b AS (
			SELECT kind, count(*) AS blobs, sum(stored_size) AS stored
			FROM (SELECT DISTINCT kind, blob_sha256, stored_size FROM debug_files WHERE blob_sha256 IS NOT NULL) d GROUP BY kind),
		t AS (
			SELECT count(*) AS blobs, coalesce(sum(stored_size), 0) AS stored
			FROM (SELECT DISTINCT blob_sha256, stored_size FROM debug_files WHERE blob_sha256 IS NOT NULL) d)
		SELECT k.kind, k.n, k.bytes, coalesce(b.stored, 0) + k.legacy_bytes, coalesce(b.blobs, 0), k.legacy
		FROM k LEFT JOIN b USING (kind)
		UNION ALL
		SELECT '', coalesce(sum(k.n), 0), coalesce(sum(k.bytes), 0), (SELECT stored FROM t) + coalesce(sum(k.legacy_bytes), 0),
		       (SELECT blobs FROM t), coalesce(sum(k.legacy), 0)
		FROM k
		ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (KindStats, error) {
		var k KindStats
		err := r.Scan(&k.Kind, &k.Rows, &k.Bytes, &k.StoredBytes, &k.Blobs, &k.LegacyRows)
		return k, err
	})
}
