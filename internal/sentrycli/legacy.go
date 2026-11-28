package sentrycli

import (
	"archive/zip"
	"bufio"
	"compress/flate"
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/debugfiles"
)

// MaxLegacyUpload caps one POST …/files/dsyms/ body (the zip).
const MaxLegacyUpload = 1 << 30

// difJSON is sentry-cli's DebugInfoFile.
type difJSON struct {
	ID          string            `json:"id"`
	UUID        string            `json:"uuid"`
	DebugID     string            `json:"debugId"`
	ObjectName  string            `json:"objectName"`
	CPUName     string            `json:"cpuName"`
	SymbolType  string            `json:"symbolType"`
	Headers     map[string]string `json:"headers"`
	Size        int64             `json:"size"`
	SHA1        string            `json:"sha1"`
	DateCreated string            `json:"dateCreated"`
	Data        map[string]any    `json:"data"`
}

// handleLegacyDsyms is POST /api/0/projects/{org}/{project}/files/dsyms/,
// the pre-chunking upload: multipart field "file" holding a zip. sentry-cli
// 2.x `upload-proguard` (and so the Sentry Gradle plugin's bundled CLI) sends
// its mappings this way as proguard/<uuid>.txt entries. Entries are streamed
// out of the zip into the store; anything that is not a ProGuard mapping is
// skipped (chunked assemble handles every other kind).
func (h *Handler) handleLegacyDsyms(w http.ResponseWriter, r *http.Request) {
	proj, ok := h.project(w, r, r.PathValue("project"))
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxLegacyUpload)
	mr, err := r.MultipartReader()
	if err != nil {
		writeDetail(w, http.StatusBadRequest, "expected multipart/form-data")
		return
	}
	out := []difJSON{}
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			h.chunkError(w, r, err)
			return
		}
		if part.FormName() != "file" {
			_ = part.Close()
			continue
		}
		difs, err := h.legacyPart(r, proj, part)
		_ = part.Close()
		if err != nil {
			h.chunkError(w, r, err)
			return
		}
		out = append(out, difs...)
	}
	writeJSON(w, http.StatusOK, out)
}

// legacyPart spools the part to a temp file (zip needs random access) and
// stores its mappings.
func (h *Handler) legacyPart(r *http.Request, proj auth.ProjectRef, part io.Reader) ([]difJSON, error) {
	dir := filepath.Join(h.chunks.dir, "legacy")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(dir, ".upload-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	size, err := io.Copy(tmp, part)
	if err != nil {
		return nil, err
	}
	zr, err := zip.NewReader(tmp, size)
	if err != nil {
		return nil, badRequest("upload is not a zip archive")
	}
	var out []difJSON
	for _, zf := range zr.File {
		if zf.FileInfo().IsDir() {
			continue
		}
		d, ok, err := h.legacyEntry(r, proj, zf)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, d)
		}
	}
	return out, nil
}

func (h *Handler) legacyEntry(r *http.Request, proj auth.ProjectRef, zf *zip.File) (difJSON, bool, error) {
	if h.filter.IgnoredName(zf.Name) {
		h.ignored(r.Context(), proj, zf.Name, "", int64(zf.UncompressedSize64), debugfiles.Verdict{Reason: debugfiles.IgnoredName})
		return difJSON{}, false, nil
	}
	id := proguardNameUUID(zf.Name)
	if id == "" {
		return difJSON{}, false, nil
	}
	rc, err := zf.Open()
	if err != nil {
		return difJSON{}, false, badRequest("corrupt zip entry %s", path.Base(zf.Name))
	}
	defer rc.Close()
	br := bufio.NewReaderSize(rc, 4096)
	head, _ := br.Peek(4096)
	if kind, ok := debugfiles.Detect(head); !ok || kind != debugfiles.KindProguard {
		return difJSON{}, false, nil
	}
	// ProGuard mappings are always kept (debugfiles.Classify); nothing else
	// gets past the check above.
	info, err := h.o.Store.Put(r.Context(), debugfiles.Project{ID: proj.ID, SentryProject: proj.SentryProject},
		id, debugfiles.KindProguard, io.LimitReader(br, MaxFileSize), debugfiles.PutOptions{ObjectName: objectName(zf.Name)})
	var corrupt flate.CorruptInputError
	if errors.Is(err, zip.ErrChecksum) || errors.Is(err, zip.ErrFormat) || errors.As(err, &corrupt) {
		return difJSON{}, false, badRequest("corrupt zip entry %s", path.Base(zf.Name))
	}
	if err != nil {
		return difJSON{}, false, err
	}
	h.o.Log.Info("sentrycli: stored debug file", "project", proj.Slug, "debug_id", info.DebugID,
		"kind", info.Kind, "size", info.Size, "name", info.ObjectName, "via", "files/dsyms")
	return difJSON{
		ID: strconv.FormatInt(proj.ID, 10) + "/" + info.DebugID, UUID: info.DebugID, DebugID: info.DebugID,
		ObjectName: strings.TrimPrefix(info.ObjectName, "/"), CPUName: "any", SymbolType: "proguard",
		Headers: map[string]string{"Content-Type": "text/x-proguard+plain"},
		Size:    info.Size, SHA1: info.Checksum, DateCreated: ts(info.CreatedAt),
		Data: map[string]any{"features": []string{"mapping"}},
	}, true, nil
}
