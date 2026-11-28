package servers

import (
	"strings"
	"testing"
)

func TestInferEnv(t *testing.T) {
	for addr, want := range map[string]Env{
		"http://127.0.0.1:18100":    Local,
		"http://localhost:8080":     Local,
		"http://[::1]:18100":        Local,
		"http://192.168.1.20:18100": Local,
		"http://10.0.0.5":           Local,
		"http://172.16.3.4":         Local,
		"http://studio.local:18100": Local,
		"https://hachi.example.com": Production,
		"https://8.8.8.8":           Production,
		"https://172.32.0.1":        Production,
	} {
		if got := InferEnv(addr); got != want {
			t.Errorf("InferEnv(%s) = %s, want %s", addr, got, want)
		}
	}
	on := true
	if !(Server{Env: Production}).NotifyOn() || (Server{Env: Local}).NotifyOn() || !(Server{Env: Local, Notify: &on}).NotifyOn() {
		t.Error("NotifyOn defaults: production on, local off, the switch wins")
	}
}

func ids(l List) []string {
	var out []string
	for _, s := range l.Servers {
		out = append(out, s.ID)
	}
	return out
}

func eq(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestSeedOnceAndDeletedStayGone(t *testing.T) {
	l := Seed(List{})
	if !eq(ids(l), []string{LocalID, ProdID}) || l.Current != LocalID || !l.Seeded {
		t.Fatalf("first start: %v current %q", ids(l), l.Current)
	}
	if l.Servers[1].Env != Production || l.Servers[0].Env != Local || l.Servers[1].Addr != "https://hachi.example.com" {
		t.Fatalf("defaults %+v", l.Servers)
	}
	if _, err := l.Remove(ProdID); err != nil {
		t.Fatal(err)
	}
	l = Seed(l)
	if !eq(ids(l), []string{LocalID}) {
		t.Fatalf("a deleted default came back: %v", ids(l))
	}
	// Renamed defaults stay as they are.
	l2 := Seed(List{})
	_ = l2.Rename(LocalID, "我的 Mac")
	l2 = Seed(l2)
	if l2.Servers[0].Name != "我的 Mac" || len(l2.Servers) != 2 {
		t.Fatalf("%+v", l2.Servers)
	}
}

func TestMigrate(t *testing.T) {
	// The local instance of before merges into the 本地 slot, current,
	// with its project.
	l := Migrate(List{}, "http://127.0.0.1:18100/", "demo", "30d")
	if !eq(ids(l), []string{LocalID, ProdID}) || l.Current != LocalID {
		t.Fatalf("local: %v current %q", ids(l), l.Current)
	}
	if s := l.ByID(LocalID); s.Project != "demo" || s.Range != "30d" || s.Name != "本地" {
		t.Fatalf("local slot %+v", s)
	}
	// Production: the 线上 slot.
	l = Migrate(List{}, "hachi.example.com", "clipapp", "")
	if l.Current != ProdID || l.ByID(ProdID).Project != "clipapp" || len(l.Servers) != 2 {
		t.Fatalf("prod: %+v", l)
	}
	// Another one: a third entry named by its host, env inferred.
	l = Migrate(List{}, "http://127.0.0.1:18141", "demo-local", "")
	s := l.Cur()
	if len(l.Servers) != 3 || s.Addr != "http://127.0.0.1:18141" || s.Name != "127.0.0.1:18141" || s.Env != Local || s.Project != "demo-local" {
		t.Fatalf("other: %+v", l.Servers)
	}
	if s.ID != "127-0-0-1-18141" {
		t.Errorf("id %q", s.ID)
	}
	// Nothing before: just the defaults; a bad address is dropped.
	if l := Migrate(List{}, "", "", ""); len(l.Servers) != 2 {
		t.Fatal(l)
	}
	if l := Migrate(List{}, "ftp://x", "p", ""); len(l.Servers) != 2 || l.Current != LocalID {
		t.Fatal(l)
	}
	// Run twice (a list already migrated): nothing changes.
	l = Migrate(List{}, "http://127.0.0.1:18141", "demo-local", "")
	again := Migrate(l, "", "", "")
	if !eq(ids(again), ids(l)) || again.Current != l.Current {
		t.Fatalf("again %v %q", ids(again), again.Current)
	}
}

func TestAddRenameRemove(t *testing.T) {
	l := Seed(List{})
	id, err := l.Add("http://127.0.0.1:18142/", "")
	if err != nil || id != "127-0-0-1-18142" {
		t.Fatalf("add %q %v", id, err)
	}
	if again, _ := l.Add("HTTP://127.0.0.1:18142", "x"); again != id || len(l.Servers) != 3 {
		t.Fatal("the same address added twice")
	}
	if _, err := l.Add("not a url/with/path", ""); err == nil {
		t.Error("bad address added")
	}
	if _, err := l.Add("https://b.example.com", "本地"); err == nil {
		t.Error("a taken name added")
	}
	if err := l.Rename(id, "  "); err == nil {
		t.Error("an empty name")
	}
	if err := l.Rename(id, "线上"); err == nil {
		t.Error("a duplicate name")
	}
	if err := l.Rename(id, "B"); err != nil || l.ByID(id).Name != "B" {
		t.Fatal(err)
	}
	l.SetEnv(id, Production)
	l.SetNotify(id, false)
	if s := l.ByID(id); s.Env != Production || s.NotifyOn() {
		t.Fatalf("%+v", s)
	}
	// Deleting the current one moves to the next; the last stays.
	l.Current = ProdID
	if _, err := l.Remove(ProdID); err != nil || l.Current != id {
		t.Fatalf("remove current: %v → %q", err, l.Current)
	}
	if _, err := l.Remove(id); err != nil || l.Current != LocalID {
		t.Fatalf("remove the last of the list: %v → %q", err, l.Current)
	}
	if _, err := l.Remove(LocalID); err != ErrLast || len(l.Servers) != 1 {
		t.Fatalf("removed the only one: %v", err)
	}
}

func TestResolve(t *testing.T) {
	l := Seed(List{})
	id, _ := l.Add("http://127.0.0.1:18142", "")
	_ = l.Rename(id, "Staging")
	for ref, want := range map[string]string{
		"http://127.0.0.1:18142":      id,
		"http://127.0.0.1:18142/":     id,
		"staging":                     id,
		"线上":                          ProdID,
		"https://hachi.example.com":   ProdID,
		"hachi.example.com":           ProdID,
		"local":                       LocalID,
		"https://unknown.example.com": "",
		"":                            "",
	} {
		got := ""
		if s := l.Resolve(ref); s != nil {
			got = s.ID
		}
		if got != want {
			t.Errorf("Resolve(%q) = %q, want %q", ref, got, want)
		}
	}
}

func TestSetAddr(t *testing.T) {
	l := Seed(List{})
	id, _ := l.Add("http://127.0.0.1:18142", "")
	if d := l.SetAddr(LocalID, "http://127.0.0.1:18148"); d != "" || l.ByID(LocalID).Addr != "http://127.0.0.1:18148" {
		t.Fatal("move")
	}
	l.Current = id
	if d := l.SetAddr(LocalID, "http://127.0.0.1:18142"); d != id || len(l.Servers) != 2 || l.Current != LocalID {
		t.Fatalf("onto another: dropped %q, %v current %q", d, ids(l), l.Current)
	}
}

func TestStarKeepsOrder(t *testing.T) {
	var s Server
	if !s.Star("yak", true) || !s.Star("clipapp", true) || s.Star("yak", true) {
		t.Fatal("star")
	}
	if got := strings.Join(s.Starred, ","); got != "yak,clipapp" {
		t.Fatalf("order %s", got)
	}
	if !s.Star("yak", false) || s.Star("yak", false) || !s.Star("clipapp", false) || s.Starred != nil {
		t.Fatalf("unstar %v", s.Starred)
	}
}
