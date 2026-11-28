// Ported from crashlite internal/api/sentrycli.go @7ce0ebf (author: Hugo).

package sentrycli

import (
	"context"
	"crypto/sha1"
	"debug/elf"
	"debug/macho"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/debugfiles"
)

// Assemble states (sentry-cli ChunkedFileState). hachi assembles
// synchronously, so "created" / "assembling" are never returned: a file is
// not_found (chunks missing), ok (stored, already stored, or not a kind
// symbolication uses) or error.
const (
	stateNotFound = "not_found"
	stateOK       = "ok"
	stateError    = "error"
)

const maxAssembleBody = 8 << 20

type assembleFile struct {
	Name    string   `json:"name"`
	DebugID string   `json:"debug_id"`
	Chunks  []string `json:"chunks"`
}

type assembleResult struct {
	State         string   `json:"state"`
	MissingChunks []string `json:"missingChunks"`
	Detail        string   `json:"detail,omitempty"`
}

func errorResult(detail string) assembleResult {
	return assembleResult{State: stateError, MissingChunks: []string{}, Detail: detail}
}

var okResult = assembleResult{State: stateOK, MissingChunks: []string{}}

// --- POST /api/0/projects/{org}/{project}/files/difs/assemble/ ---

func (h *Handler) handleAssemble(w http.ResponseWriter, r *http.Request) {
	proj, ok := h.project(w, r, r.PathValue("project"))
	if !ok {
		return
	}
	var req map[string]assembleFile
	if err := json.NewDecoder(io.LimitReader(r.Body, maxAssembleBody)).Decode(&req); err != nil {
		writeDetail(w, http.StatusBadRequest, "invalid json body")
		return
	}
	scope := scopeOf(principal(r).TokenID)
	keys := make([]string, 0, len(req))
	for k := range req {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	resp := make(map[string]assembleResult, len(req))
	var consumed []string
	for _, k := range keys {
		sum := strings.ToLower(strings.TrimSpace(k))
		res, used := h.assembleOne(r.Context(), proj, scope, sum, req[k])
		resp[k] = res
		consumed = append(consumed, used.chunks...)
		if used.chunks != nil {
			// Before the chunks go: an assemble of the same file that finds
			// them gone must see it finished.
			h.finished.add(finishedKey{scope, proj.ID, sum}, res, used.debugID)
		}
	}
	// Finished files' chunks go only after every file of the request is
	// done: two files may share a chunk.
	for _, c := range consumed {
		h.chunks.remove(scope, c)
	}
	writeJSON(w, http.StatusOK, resp)
}

// freed is what assembleOne finished with: chunks that may now be deleted
// (nil = keep them) and the debug id the file was stored under ("" =
// accepted, not stored).
type freed struct {
	chunks  []string
	debugID string
}

// assembleOne returns the file's state and, when it is done with them, the
// chunks that may now be deleted.
func (h *Handler) assembleOne(ctx context.Context, proj auth.ProjectRef, scope, sum string, f assembleFile) (assembleResult, freed) {
	if !isSHA1Hex(sum) {
		return errorResult("invalid file checksum"), freed{}
	}
	if len(f.Chunks) == 0 {
		return errorResult("empty chunks list"), freed{}
	}
	chunks := make([]string, len(f.Chunks))
	for i, c := range f.Chunks {
		c = strings.ToLower(strings.TrimSpace(c))
		if !isSHA1Hex(c) {
			return errorResult("invalid chunk checksum"), freed{}
		}
		chunks[i] = c
	}
	// Never Dart symbols (the engine, Vulkan layers): done before the upload,
	// so CI does not send their hundreds of MB.
	if h.filter.IgnoredName(f.Name) {
		v := debugfiles.Verdict{Reason: debugfiles.IgnoredName}
		h.ignored(ctx, proj, f.Name, "", -1, v)
		return ignoredResult(v), freed{}
	}
	// Same content already stored under the id the client names: done
	// without its chunks (re-runs, --wait polls after the chunks were freed).
	if hint := hintDebugID(f); hint != "" {
		if stored, err := h.stored(ctx, proj.ID, sum, hint); err != nil {
			h.o.Log.Error("sentrycli: checksum lookup", "err", err)
		} else if stored {
			return okResult, freed{}
		}
	}
	var missing []string
	seen := map[string]bool{}
	for _, c := range chunks {
		if seen[c] {
			continue
		}
		seen[c] = true
		if !h.chunks.has(scope, c) {
			missing = append(missing, c)
		}
	}
	if len(missing) > 0 {
		if res, ok := h.finishedBefore(ctx, proj, scope, sum, hintDebugID(f)); ok {
			return res, freed{}
		}
		return assembleResult{State: stateNotFound, MissingChunks: missing}, freed{}
	}

	cat, err := openChunks(h.chunks, scope, chunks)
	if err != nil {
		if res, ok := h.finishedBefore(ctx, proj, scope, sum, hintDebugID(f)); ok {
			return res, freed{}
		}
		return assembleResult{State: stateNotFound, MissingChunks: chunks}, freed{}
	}
	defer cat.Close()
	if cat.size > MaxFileSize {
		return errorResult("assembled file exceeds max size"), freed{}
	}
	badChunk, wholeOK, err := cat.verify(sum)
	switch {
	case err != nil:
		h.o.Log.Error("sentrycli: read staged chunk", "err", err)
		return errorResult("failed to read chunk"), freed{}
	case badChunk != "":
		// A staged chunk is damaged (e.g. torn write before a crash): drop it
		// and ask for it again.
		h.chunks.remove(scope, badChunk)
		return assembleResult{State: stateNotFound, MissingChunks: []string{badChunk}}, freed{}
	case !wholeOK:
		return errorResult("assembled file checksum mismatch"), freed{}
	}

	var head [4096]byte
	n, _ := cat.ReadAt(head[:], 0)
	kind, supported := debugfiles.Detect(head[:n])
	if !supported {
		// Source bundles (--include-sources), PDBs, …: accepted, not stored
		// (crashlite docs/contract.md).
		return okResult, freed{}
	}
	meta := inspect(cat, kind, f.DebugID, f.Name)
	if !meta.useful {
		// Stripped .so / dylib copies sentry_dart_plugin also finds share the
		// debug_id of the DWARF file; never let them replace it.
		return okResult, freed{}
	}
	// Accepted, not stored: not a Dart symbol file, or more DWARF than
	// symbolication parses. Its chunks go like a stored file's.
	if v := debugfiles.Classify(f.Name, kind, cat, h.filter); !v.Keep {
		h.ignored(ctx, proj, f.Name, kind, cat.size, v)
		return ignoredResult(v), freed{chunks: chunks}
	}
	if meta.debugID == "" {
		return errorResult("could not determine debug_id"), freed{}
	}
	info, err := h.o.Store.Put(ctx, debugfiles.Project{ID: proj.ID, SentryProject: proj.SentryProject},
		meta.debugID, kind, io.NewSectionReader(cat, 0, cat.size),
		debugfiles.PutOptions{ObjectName: objectName(f.Name), Arch: meta.arch})
	if err != nil {
		h.o.Log.Error("sentrycli: store debug file", "project", proj.Slug, "debug_id", meta.debugID, "kind", kind, "err", err)
		return errorResult("failed to store debug file"), freed{}
	}
	if info.Checksum != sum {
		return errorResult("assembled file checksum mismatch"), freed{}
	}
	h.o.Log.Info("sentrycli: stored debug file", "project", proj.Slug, "debug_id", info.DebugID,
		"kind", kind, "size", info.Size, "name", info.ObjectName)
	return okResult, freed{chunks: chunks, debugID: info.DebugID}
}

// finishedBefore reports the result of an earlier assemble of the file
// (same token, project and checksum) that freed its chunks: another build
// uploading the same files at the same time had its chunk upload
// deduplicated against them. A stored file counts only under the debug id
// the request names (if any) and while its row still holds this content.
func (h *Handler) finishedBefore(ctx context.Context, proj auth.ProjectRef, scope, sum, hint string) (assembleResult, bool) {
	res, debugID, ok := h.finished.get(finishedKey{scope, proj.ID, sum})
	if !ok {
		return assembleResult{}, false
	}
	if debugID == "" {
		return res, true
	}
	if hint != "" && hint != debugID {
		return assembleResult{}, false
	}
	stored, err := h.stored(ctx, proj.ID, sum, debugID)
	if err != nil {
		h.o.Log.Error("sentrycli: checksum lookup", "err", err)
	}
	return res, stored
}

func ignoredResult(v debugfiles.Verdict) assembleResult {
	return assembleResult{State: stateOK, MissingChunks: []string{}, Detail: v.Detail()}
}

// ignored logs and counts a debug file accepted but not stored
// (ingest_counters kind debugfile_ignored, reason = v.Reason; /v1/stats/ingest).
// size < 0 = not uploaded.
func (h *Handler) ignored(ctx context.Context, proj auth.ProjectRef, name string, kind debugfiles.Kind, size int64, v debugfiles.Verdict) {
	h.o.Log.Info("sentrycli: ignored debug file", "project", proj.Slug, "name", name, "kind", kind,
		"reason", v.Reason, "size", size, "soname", v.SONAME, "dwarf_bytes", v.DWARFBytes)
	if _, err := h.o.DB.Exec(ctx, `INSERT INTO ingest_counters (project_id, day, kind, reason, n)
		VALUES ($1, $2::date, 'debugfile_ignored', $3, 1)
		ON CONFLICT (project_id, day, kind, reason) DO UPDATE SET n = ingest_counters.n + 1`,
		proj.ID, h.now().UTC().Format(time.DateOnly), v.Reason); err != nil {
		h.o.Log.Error("sentrycli: count ignored debug file", "err", err)
	}
}

func (h *Handler) stored(ctx context.Context, projectID int64, sum, debugID string) (bool, error) {
	var ok bool
	err := h.o.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM debug_files
		WHERE project_id = $1 AND checksum = $2 AND debug_id = $3)`, projectID, sum, debugID).Scan(&ok)
	return ok, err
}

// hintDebugID is the debug id the request itself names: debug_id, or the
// ProGuard UUID sentry-cli puts in name ("/proguard/<uuid>.txt").
func hintDebugID(f assembleFile) string {
	if id, err := debugfiles.NormalizeDebugID(f.DebugID); err == nil {
		return id
	}
	return proguardNameUUID(f.Name)
}

func objectName(name string) string {
	name = strings.TrimSpace(name)
	if len(name) > 256 {
		name = name[len(name)-256:]
	}
	return name
}

// --- staged chunks as one file ---

// catFile reads the chunks of one file back to back without copying them:
// io.ReaderAt for the ELF / Mach-O parsers, a SectionReader for Put.
type catFile struct {
	files []*os.File
	sums  []string
	offs  []int64 // start offset of each chunk
	size  int64
}

func openChunks(cs *chunkStore, scope string, chunks []string) (*catFile, error) {
	c := &catFile{}
	for _, sum := range chunks {
		f, err := os.Open(cs.path(scope, sum))
		if err != nil {
			c.Close()
			return nil, err
		}
		st, err := f.Stat()
		if err != nil {
			f.Close()
			c.Close()
			return nil, err
		}
		c.files = append(c.files, f)
		c.sums = append(c.sums, sum)
		c.offs = append(c.offs, c.size)
		c.size += st.Size()
	}
	return c, nil
}

func (c *catFile) Close() error {
	for _, f := range c.files {
		f.Close()
	}
	return nil
}

func (c *catFile) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, os.ErrInvalid
	}
	if len(p) == 0 {
		return 0, nil
	}
	if off >= c.size {
		return 0, io.EOF
	}
	i := sort.Search(len(c.offs), func(i int) bool { return c.offs[i] > off }) - 1
	total := 0
	for len(p) > 0 && i < len(c.files) {
		n, err := c.files[i].ReadAt(p, off-c.offs[i])
		total += n
		p = p[n:]
		off += int64(n)
		if err != nil && err != io.EOF {
			return total, err
		}
		if len(p) > 0 {
			i++
		}
	}
	if len(p) > 0 {
		return total, io.EOF
	}
	return total, nil
}

// verify hashes every chunk and the whole file in one pass. It returns the
// first chunk whose content does not match its name, and whether the whole
// file matches sum.
func (c *catFile) verify(sum string) (badChunk string, wholeOK bool, err error) {
	whole := sha1.New()
	buf := make([]byte, 64<<10)
	for i, f := range c.files {
		part := sha1.New()
		if _, err := io.CopyBuffer(io.MultiWriter(whole, part), io.NewSectionReader(f, 0, c.chunkLen(i)), buf); err != nil {
			return "", false, err
		}
		if hex.EncodeToString(part.Sum(nil)) != c.sums[i] {
			return c.sums[i], false, nil
		}
	}
	return "", hex.EncodeToString(whole.Sum(nil)) == sum, nil
}

func (c *catFile) chunkLen(i int) int64 {
	if i+1 < len(c.offs) {
		return c.offs[i+1] - c.offs[i]
	}
	return c.size - c.offs[i]
}

// --- what is in the file ---

type fileMeta struct {
	debugID string
	arch    string
	useful  bool // false for ELF / Mach-O without DWARF
}

// inspect reads the canonical debug id from an ELF GNU build-id or a Mach-O
// LC_UUID (falling back to the client's debug_id), the architecture, and
// whether a binary carries DWARF. Dart symbol maps use the client's
// debug_id; ProGuard mappings the debug_id or the UUID in name.
func inspect(r io.ReaderAt, kind debugfiles.Kind, clientID, name string) fileMeta {
	m := fileMeta{useful: true}
	var parsed string
	switch kind {
	case debugfiles.KindDartELF:
		ef, err := elf.NewFile(r)
		if err != nil {
			return fileMeta{}
		}
		parsed = elfDebugID(ef)
		m.arch = elfArch(ef.Machine)
		m.useful = ef.Section(".debug_info") != nil || ef.Section(".zdebug_info") != nil
	case debugfiles.KindDSYM:
		parsed, m.arch, m.useful = machoInfo(r, clientID)
	case debugfiles.KindProguard:
		if id, err := debugfiles.NormalizeDebugID(clientID); err == nil {
			m.debugID = id
		} else {
			m.debugID = proguardNameUUID(name)
		}
		return m
	}
	if id, err := debugfiles.NormalizeDebugID(parsed); err == nil {
		m.debugID = id
	} else if id, err := debugfiles.NormalizeDebugID(clientID); err == nil {
		m.debugID = id
	}
	return m
}

// proguardNameUUID pulls the mapping UUID out of sentry-cli's assemble name
// ("/proguard/62c33ca8-….txt" or "<uuid>.txt").
func proguardNameUUID(name string) string {
	cleaned := strings.ReplaceAll(strings.TrimSpace(name), "\\", "/")
	if cleaned == "" {
		return ""
	}
	base := strings.TrimSuffix(path.Base(cleaned), ".txt")
	if id, err := debugfiles.NormalizeDebugID(base); err == nil {
		return id
	}
	return ""
}

// elfDebugID converts the GNU build-id to Sentry's debug_id (first 16 bytes,
// first three fields byte-swapped on little-endian), matching dartsym and
// sentry_dart's _convertBuildIdToDebugId.
func elfDebugID(ef *elf.File) string {
	var buildID []byte
	if sec := ef.Section(".note.gnu.build-id"); sec != nil {
		if data, err := sec.Data(); err == nil {
			buildID = gnuBuildIDNote(data, ef.ByteOrder)
		}
	}
	if len(buildID) == 0 {
		for _, sec := range ef.Sections {
			if sec.Type != elf.SHT_NOTE || sec.Size > 1<<20 {
				continue
			}
			if data, err := sec.Data(); err == nil {
				if id := gnuBuildIDNote(data, ef.ByteOrder); len(id) > 0 {
					buildID = id
					break
				}
			}
		}
	}
	if len(buildID) == 0 {
		return ""
	}
	id := make([]byte, 16)
	copy(id, buildID)
	if ef.Data == elf.ELFDATA2LSB {
		for _, span := range [][2]int{{0, 4}, {4, 6}, {6, 8}} {
			for i, j := span[0], span[1]-1; i < j; i, j = i+1, j-1 {
				id[i], id[j] = id[j], id[i]
			}
		}
	}
	return formatUUID(id)
}

func gnuBuildIDNote(data []byte, order binary.ByteOrder) []byte {
	const ntGNUBuildID = 3
	off := 0
	for off+12 <= len(data) {
		nameSz := int(order.Uint32(data[off : off+4]))
		descSz := int(order.Uint32(data[off+4 : off+8]))
		noteType := order.Uint32(data[off+8 : off+12])
		nameStart := off + 12
		nameEnd := nameStart + nameSz
		descStart := nameStart + ((nameSz + 3) &^ 3)
		descEnd := descStart + descSz
		if nameSz < 0 || descSz < 0 || nameEnd > len(data) || descEnd > len(data) {
			break
		}
		name := strings.TrimRight(string(data[nameStart:nameEnd]), "\x00")
		if noteType == ntGNUBuildID && name == "GNU" && descSz > 0 {
			return data[descStart:descEnd]
		}
		off = descStart + ((descSz + 3) &^ 3)
	}
	return nil
}

func elfArch(m elf.Machine) string {
	switch m {
	case elf.EM_AARCH64:
		return "arm64"
	case elf.EM_ARM:
		return "arm"
	case elf.EM_X86_64:
		return "x86_64"
	case elf.EM_386:
		return "x86"
	}
	return ""
}

// machoInfo reads LC_UUID, CPU and DWARF presence from a thin or fat Mach-O.
// For a fat file it prefers the slice matching clientID.
func machoInfo(r io.ReaderAt, clientID string) (uuid, arch string, dwarf bool) {
	if mf, err := macho.NewFile(r); err == nil {
		return machoUUID(mf), machoArch(mf.Cpu), machoHasDWARF(mf)
	}
	ff, err := macho.NewFatFile(r)
	if err != nil {
		return "", "", false
	}
	want, _ := debugfiles.NormalizeDebugID(clientID)
	for _, a := range ff.Arches {
		if machoHasDWARF(a.File) {
			dwarf = true
		}
		u := machoUUID(a.File)
		if u == "" {
			continue
		}
		if uuid == "" || (want != "" && u == want) {
			uuid, arch = u, machoArch(a.Cpu)
		}
	}
	return uuid, arch, dwarf
}

func machoUUID(mf *macho.File) string {
	const lcUUID = 0x1b
	for _, load := range mf.Loads {
		raw := load.Raw()
		if len(raw) >= 24 && mf.ByteOrder.Uint32(raw[:4]) == lcUUID {
			return formatUUID(raw[8:24])
		}
	}
	return ""
}

func machoHasDWARF(mf *macho.File) bool {
	for _, sec := range mf.Sections {
		if sec.Seg == "__DWARF" && sec.Name == "__debug_info" {
			return true
		}
	}
	return false
}

func machoArch(c macho.Cpu) string {
	switch c {
	case macho.CpuArm64:
		return "arm64"
	case macho.CpuArm:
		return "arm"
	case macho.CpuAmd64:
		return "x86_64"
	case macho.Cpu386:
		return "x86"
	}
	return ""
}

func formatUUID(b []byte) string {
	if len(b) < 16 {
		return ""
	}
	h := hex.EncodeToString(b[:16])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}
