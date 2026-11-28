package crashlite

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestMapStatus(t *testing.T) {
	for in, want := range map[string][2]string{
		"open":      {"unresolved", ""},
		"regressed": {"unresolved", "regressed"},
		"resolved":  {"resolved", ""},
		"ignored":   {"ignored", ""},
	} {
		s, sub := MapStatus(in)
		if s != want[0] || sub != want[1] {
			t.Errorf("MapStatus(%q) = %q, %q; want %v", in, s, sub, want)
		}
	}
}

func TestEventsWindow(t *testing.T) {
	now := time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)
	if s, inc, err := EventsWindow("all", now); err != nil || !inc || !s.IsZero() {
		t.Fatalf("all: %v %v %v", s, inc, err)
	}
	if _, inc, err := EventsWindow("none", now); err != nil || inc {
		t.Fatalf("none: %v %v", inc, err)
	}
	if s, inc, err := EventsWindow("90d", now); err != nil || !inc || !s.Equal(now.AddDate(0, 0, -90)) {
		t.Fatalf("90d: %v %v %v", s, inc, err)
	}
	for _, bad := range []string{"90", "0d", "-3d", "xd", "1w"} {
		if _, _, err := EventsWindow(bad, now); err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
}

func TestResolveClaimsFirstSeenWinsInAnyOrder(t *testing.T) {
	t0 := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	six := Claim{ProjectID: 1, Fingerprint: "f", IssueID: 60, ShortID: "CLIPAPP-6", ShortNumber: 6, FirstSeen: t0}
	late := Claim{ProjectID: 1, Fingerprint: "f", IssueID: 26, ShortID: "CLIPAPP-26", ShortNumber: 26, FirstSeen: t0.Add(48 * time.Hour)}
	other := Claim{ProjectID: 2, Fingerprint: "f", IssueID: 9, ShortID: "YAK-1", ShortNumber: 1, FirstSeen: t0.Add(time.Hour)}
	orders := [][]Claim{
		{six, six, six, late, other},
		{late, other, six, six, six},
		{other, six, late, six, six},
	}
	var first []Claim
	for i, cs := range orders {
		w, c := ResolveClaims(cs)
		byProject := map[int64]Claim{}
		for _, x := range w {
			byProject[x.ProjectID] = x
		}
		if len(w) != 2 || byProject[1].IssueID != 60 || byProject[1].Events != 3 || byProject[2].IssueID != 9 {
			t.Fatalf("order %d: winners %+v", i, w)
		}
		if len(c) != 1 || c[0].Kept != "CLIPAPP-6" || c[0].Lost != "CLIPAPP-26" || c[0].Events != 1 {
			t.Fatalf("order %d: conflicts %+v", i, c)
		}
		if first == nil {
			first = []Claim{byProject[1], byProject[2]}
		} else if !reflect.DeepEqual(first, []Claim{byProject[1], byProject[2]}) {
			t.Fatalf("order %d: result depends on order", i)
		}
	}
}

func TestResolveClaimsTieBreak(t *testing.T) {
	t0 := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	a := Claim{ProjectID: 1, Fingerprint: "f", IssueID: 5, ShortNumber: 9, ShortID: "X-9", FirstSeen: t0}
	b := Claim{ProjectID: 1, Fingerprint: "f", IssueID: 7, ShortNumber: 3, ShortID: "X-3", FirstSeen: t0}
	w, _ := ResolveClaims([]Claim{a, b})
	if w[0].ShortID != "X-3" {
		t.Fatalf("same first_seen: smaller short number wins, got %s", w[0].ShortID)
	}
}

func TestDecideCopy(t *testing.T) {
	cases := []struct {
		src    int64
		srcOK  bool
		dst    int64
		dstOK  bool
		action FileAction
	}{
		{10, false, 0, false, ActMissing},
		{10, true, 0, false, ActCopy},
		{10, true, 10, true, ActSkip},
		{10, true, 4, true, ActCopy}, // half-copied by something else: redo
	}
	for _, c := range cases {
		if got := DecideCopy(c.src, c.srcOK, c.dst, c.dstOK); got != c.action {
			t.Errorf("%+v: got %s", c, got)
		}
	}
}

func TestCopyFromDirAndTarResume(t *testing.T) {
	src := t.TempDir()
	files := map[string]string{
		"debugfiles/p1/aaaa.dsym": "dwarf-bytes",
		"attachments/p1/att-1":    "log line\n",
	}
	var entries []FileEntry
	for rel, body := range files {
		p := filepath.Join(src, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, FileEntry{RelPath: rel, Size: int64(len(body))})
	}
	entries = append(entries, FileEntry{RelPath: "debugfiles/p1/gone.dart_elf", Size: 3})

	// --dry-run: counts, writes nothing.
	dst := t.TempDir()
	st, err := CopyFromDir(entries, src, dst, true)
	if err != nil || st.Copied != 2 || st.Missing != 1 {
		t.Fatalf("dry run: %+v %v", st, err)
	}
	if n, _ := countOnDisk(entries, dst); n != 0 {
		t.Fatalf("dry run wrote %d files", n)
	}
	st, err = CopyFromDir(entries, src, dst, false)
	if err != nil || st.Copied != 2 || st.CopiedBytes != int64(len("dwarf-bytes")+len("log line\n")) || st.Missing != 1 {
		t.Fatalf("copy: %+v %v", st, err)
	}
	if st, _ = CopyFromDir(entries, src, dst, false); st.Copied != 0 || st.Skipped != 2 {
		t.Fatalf("re-run must skip: %+v", st)
	}

	// Same from a tar.gz, crashlite-backup style ("./" prefixed members), resuming
	// after one file already landed.
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	_ = tw.WriteHeader(&tar.Header{Name: "./debugfiles/", Typeflag: tar.TypeDir, Mode: 0o755})
	for rel, body := range files {
		_ = tw.WriteHeader(&tar.Header{Name: "./" + rel, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))})
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.WriteHeader(&tar.Header{Name: "./debugfiles/p2/unwanted.dsym", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1})
	_, _ = tw.Write([]byte("x"))
	_ = tw.Close()
	_ = zw.Close()
	tarPath := filepath.Join(t.TempDir(), "crashlite-data.tar.gz")
	if err := os.WriteFile(tarPath, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	dst2 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dst2, "attachments/p1"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dst2, "attachments/p1/att-1"), []byte("log line\n"), 0o644)
	st, err = CopyFromTar(entries, tarPath, dst2, false)
	if err != nil || st.Copied != 1 || st.Skipped != 1 || st.Missing != 1 || st.MissingPaths[0] != "debugfiles/p1/gone.dart_elf" {
		t.Fatalf("tar: %+v %v", st, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dst2, "debugfiles/p1/aaaa.dsym")); string(b) != "dwarf-bytes" {
		t.Fatalf("tar copy content %q", b)
	}
	if _, err := os.Stat(filepath.Join(dst2, "debugfiles/p2/unwanted.dsym")); err == nil {
		t.Fatal("unplanned member unpacked")
	}
}
