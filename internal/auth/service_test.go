package auth

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/store/pg"
	"github.com/xcc3641/hachi/internal/testutil"
	"github.com/xcc3641/hachi/pkg/api"
)

func newService(t *testing.T, opt Options) (*Service, *pgxpool.Pool) {
	t.Helper()
	pool := testutil.PG(t)
	if err := pg.Migrate(context.Background(), pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	s := New(pool, opt)
	if err := s.Load(context.Background()); err != nil {
		t.Fatalf("load: %v", err)
	}
	return s, pool
}

func mustProject(t *testing.T, s *Service, slug, prefix string) api.Project {
	t.Helper()
	p, err := s.CreateProject(context.Background(), ServerActor, api.ProjectCreate{Slug: slug, ShortPrefix: prefix})
	if err != nil {
		t.Fatalf("create project %s: %v", slug, err)
	}
	return p
}

func analyticsKey(t *testing.T, s *Service, p api.Project) Key {
	t.Helper()
	ks, err := s.ListKeys(context.Background(), p.Slug, KeyAnalytics)
	if err != nil || len(ks) == 0 {
		t.Fatalf("list keys: %v %v", ks, err)
	}
	return ks[0]
}

func isCode(err error, code api.ErrorCode) bool {
	var ae *api.Error
	return errors.As(err, &ae) && ae.Code == code
}

// --- pairing ---

func TestPairCodeOneTimeUnderConcurrency(t *testing.T) {
	s, pool := newService(t, Options{})
	ctx := context.Background()
	code, exp, err := s.CreatePairCode(ctx, ServerActor, api.RoleAdmin, nil, "小明的 MacBook")
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Until(exp); d < 9*time.Minute || d > 11*time.Minute {
		t.Fatalf("expires in %v, want ~10m", d)
	}

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		wins []Redeemed
		errs []error
	)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := s.RedeemPairCode(ctx, code, "")
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			wins = append(wins, r)
		}()
	}
	wg.Wait()
	if len(wins) != 1 || len(errs) != 9 {
		t.Fatalf("wins=%d errs=%d, want 1 and 9", len(wins), len(errs))
	}
	for _, err := range errs {
		if !errors.Is(err, ErrPairCode) {
			t.Fatalf("loser error %v, want ErrPairCode", err)
		}
	}
	r := wins[0]
	if !strings.HasPrefix(r.Token, PrefixDevice) || len(r.Token) != len(PrefixDevice)+64 {
		t.Fatalf("token %q", r.Token[:12])
	}
	if r.Device.Name != "小明的 MacBook" || r.Device.Role != api.RoleAdmin {
		t.Fatalf("device %+v", r.Device)
	}
	p, err := s.Authenticate(ctx, r.Token)
	if err != nil || p.Kind != api.TokenDevice || p.Role != api.RoleAdmin || !p.AllProjects() {
		t.Fatalf("authenticate: %+v %v", p, err)
	}

	// Postgres holds only hashes: neither the token, its secret part nor the
	// pair code appears anywhere in tokens, pair_codes or audit_log.
	secret := strings.TrimPrefix(r.Token, PrefixDevice)
	for _, needle := range []string{r.Token, secret, code} {
		var n int
		if err := pool.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM tokens t WHERE t::text LIKE '%' || $1 || '%') +
			(SELECT count(*) FROM pair_codes c WHERE c::text LIKE '%' || $1 || '%') +
			(SELECT count(*) FROM audit_log a WHERE a::text LIKE '%' || $1 || '%')`, needle).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("plaintext %q… found in %d rows", needle[:6], n)
		}
	}
	var stored string
	if err := pool.QueryRow(ctx, `SELECT token_hash FROM tokens WHERE id = $1`, p.TokenID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != HashToken(r.Token) {
		t.Fatal("stored hash is not SHA-256 of the token")
	}
}

func TestPairCodeExpiredWrongAndNormalized(t *testing.T) {
	s, pool := newService(t, Options{})
	ctx := context.Background()

	code, _, err := s.CreatePairCode(ctx, ServerActor, api.RoleViewer, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE pair_codes SET expires_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RedeemPairCode(ctx, code, "x"); !errors.Is(err, ErrPairCode) {
		t.Fatalf("expired: %v", err)
	}

	for _, bad := range []string{"", "short", "ABCDEFG0", "22222222"} {
		if _, err := s.RedeemPairCode(ctx, bad, "x"); !errors.Is(err, ErrPairCode) {
			t.Fatalf("%q: %v", bad, err)
		}
	}

	code, _, err = s.CreatePairCode(ctx, ServerActor, api.RoleMember, []int64{42}, "")
	if err != nil {
		t.Fatal(err)
	}
	messy := " " + strings.ToLower(code[:4]) + "-" + strings.ToLower(code[4:]) + " "
	r, err := s.RedeemPairCode(ctx, messy, "Studio")
	if err != nil {
		t.Fatalf("normalized redeem: %v", err)
	}
	if r.Principal.Role != api.RoleMember || len(r.Principal.ProjectIDs) != 1 || r.Principal.ProjectIDs[0] != 42 {
		t.Fatalf("principal %+v", r.Principal)
	}
}

func TestNormalizePairCode(t *testing.T) {
	for _, c := range []struct {
		in   string
		want string
		ok   bool
	}{
		{"k7qx-4m9p", "K7QX4M9P", true},
		{" K7QX 4M9P ", "K7QX4M9P", true},
		{"K7QX4M9", "K7QX4M9", false},
		{"K7QX4M9O", "K7QX4M9O", false}, // O is a look-alike, not in the alphabet
		{"K7QX4M91", "K7QX4M91", false},
	} {
		got, ok := NormalizePairCode(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("%q → %q %v, want %q %v", c.in, got, ok, c.want, c.ok)
		}
	}
	for i := 0; i < 200; i++ {
		c := newPairCode()
		if _, ok := NormalizePairCode(c); !ok || strings.ContainsAny(c, "0O1IL") {
			t.Fatalf("generated %q", c)
		}
	}
}

// --- tokens ---

func TestTokenKindsLegacyAndExpiry(t *testing.T) {
	s, pool := newService(t, Options{})
	ctx := context.Background()
	p := mustProject(t, s, "clipapp", "CLIPAPP")

	cli, err := s.CreateToken(ctx, ServerActor, api.TokenCreate{Kind: api.TokenCLI, Name: "lake", Role: api.RoleViewer,
		Projects: []string{"clipapp"}})
	if err != nil {
		t.Fatal(err)
	}
	if cli.Token.Prefix != cli.Secret[:12] || !strings.HasPrefix(cli.Secret, PrefixCLI) {
		t.Fatalf("prefix %q secret %q…", cli.Token.Prefix, cli.Secret[:12])
	}
	pr, err := s.Authenticate(ctx, cli.Secret)
	if err != nil || pr.Kind != api.TokenCLI || !pr.CanProject(p.ID) || pr.CanProject(p.ID+1) || pr.Can(api.RoleMember) {
		t.Fatalf("cli principal %+v %v", pr, err)
	}

	up, err := s.CreateToken(ctx, ServerActor, api.TokenCreate{Kind: api.TokenUpload, Name: "ci", Projects: []string{"clipapp"}})
	if err != nil {
		t.Fatal(err)
	}
	pr, err = s.Authenticate(ctx, up.Secret)
	if err != nil || pr.Kind != api.TokenUpload || pr.Can(api.RoleViewer) {
		t.Fatalf("upload principal %+v %v", pr, err)
	}
	if _, err := s.CreateToken(ctx, ServerActor, api.TokenCreate{Kind: api.TokenUpload, Name: "ci"}); !isCode(err, api.CodeInvalidRequest) {
		t.Fatalf("upload without project: %v", err)
	}

	// Migrated crashlite token: only the hash is known.
	legacy := PrefixLegacyUpload + strings.Repeat("8c1e4", 12) + "abcd"
	if _, err := pool.Exec(ctx, `INSERT INTO tokens (token_hash, kind, project_ids, name) VALUES ($1, 'upload', $2, 'legacy')`,
		HashToken(legacy), []int64{p.ID}); err != nil {
		t.Fatal(err)
	}
	pr, err = s.Authenticate(ctx, legacy)
	if err != nil || pr.Kind != api.TokenUpload || pr.Name != "legacy" {
		t.Fatalf("tindra_: %+v %v", pr, err)
	}

	// Expired, unknown and malformed tokens are refused.
	expired := PrefixLegacyUpload + strings.Repeat("e", 64)
	if _, err := pool.Exec(ctx, `INSERT INTO tokens (token_hash, kind, project_ids, name, expires_at)
		VALUES ($1, 'upload', $2, 'old', now() - interval '1 day')`, HashToken(expired), []int64{p.ID}); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{expired, PrefixCLI + strings.Repeat("0", 64), "hk_cli_short", "Bearer x", ""} {
		if _, err := s.Authenticate(ctx, raw); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("%q: %v", raw[:min(len(raw), 10)], err)
		}
	}
	// A device token's hash presented with a cli prefix does not match the kind.
	if _, err := s.Authenticate(ctx, PrefixDevice+strings.TrimPrefix(cli.Secret, PrefixCLI)); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("kind swap: %v", err)
	}
}

func TestRevocationTTLAndImmediateInvalidate(t *testing.T) {
	s, pool := newService(t, Options{TokenTTL: 200 * time.Millisecond})
	ctx := context.Background()
	mk := func(name string) api.TokenCreated {
		c, err := s.CreateToken(ctx, ServerActor, api.TokenCreate{Kind: api.TokenCLI, Name: name, Role: api.RoleAdmin})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Authenticate(ctx, c.Secret); err != nil {
			t.Fatal(err)
		}
		return c
	}

	// Revoked by another process: the cache serves it until the TTL runs out.
	a := mk("a")
	if _, err := pool.Exec(ctx, `UPDATE tokens SET revoked_at = now() WHERE id = $1`, a.Token.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, a.Secret); err != nil {
		t.Fatalf("within TTL: %v", err)
	}
	time.Sleep(250 * time.Millisecond)
	if _, err := s.Authenticate(ctx, a.Secret); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("after TTL: %v", err)
	}

	// Revoked through the service: immediate.
	b := mk("b")
	if _, err := s.RevokeToken(ctx, ServerActor, b.Token.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, b.Secret); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("after RevokeToken: %v", err)
	}
	again, err := s.RevokeToken(ctx, ServerActor, b.Token.ID)
	if err != nil || again.RevokedMs == 0 {
		t.Fatalf("revoke twice: %+v %v", again, err)
	}
}

// --- key resolver ---

func TestKeyResolverCacheAndOutage(t *testing.T) {
	s, pool := newService(t, Options{})
	ctx := context.Background()
	p := mustProject(t, s, "notepad", "NOTEPAD")
	k := analyticsKey(t, s, p)

	ref, err := s.IngestKey(ctx, k.Key)
	if err != nil || ref.ID != p.ID || ref.Slug != "notepad" || ref.SentryProject != p.SentryProject {
		t.Fatalf("IngestKey: %+v %v", ref, err)
	}
	before := s.dbCalls.Load()
	for i := 0; i < 100; i++ {
		if _, err := s.IngestKey(ctx, k.Key); err != nil {
			t.Fatal(err)
		}
		if _, err := s.SentryKey(ctx, p.SentryProject, p.DSNPublicKey); err != nil {
			t.Fatal(err)
		}
	}
	if n := s.dbCalls.Load() - before; n != 0 {
		t.Fatalf("cache hits made %d queries", n)
	}

	// Negative cache: an unknown key costs one lookup, then none.
	unknown := PrefixIngestKey + strings.Repeat("a", 32)
	before = s.dbCalls.Load()
	for i := 0; i < 5; i++ {
		if _, err := s.IngestKey(ctx, unknown); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("unknown: %v", err)
		}
	}
	if n := s.dbCalls.Load() - before; n != 1 {
		t.Fatalf("unknown key made %d queries, want 1", n)
	}
	// Malformed keys never reach the database.
	before = s.dbCalls.Load()
	for _, bad := range []string{"", "hk_pub_xyz", "nothex"} {
		if _, err := s.IngestKey(ctx, bad); !errors.Is(err, ErrInvalidKey) {
			t.Fatal(err)
		}
	}
	if _, err := s.SentryKey(ctx, p.SentryProject, "zz"); !errors.Is(err, ErrInvalidKey) {
		t.Fatal(err)
	}
	if _, err := s.SentryKey(ctx, "other-project", p.DSNPublicKey); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("key of another project segment: %v", err)
	}
	if n := s.dbCalls.Load() - before; n != 1 { // only the well-formed wrong-segment lookup
		t.Fatalf("malformed keys made %d queries", n)
	}

	// A key inserted by another process (hachi admin) is found on first use.
	fresh := PrefixIngestKey + strings.Repeat("b", 32)
	if _, err := pool.Exec(ctx, `INSERT INTO ingest_keys (key, project_id, kind) VALUES ($1, $2, 'analytics')`, fresh, p.ID); err != nil {
		t.Fatal(err)
	}
	if ref, err := s.IngestKey(ctx, fresh); err != nil || ref.ID != p.ID {
		t.Fatalf("fresh key: %+v %v", ref, err)
	}

	// Postgres gone: the old cache keeps answering.
	pool.Close()
	if err := s.Refresh(ctx); err == nil {
		t.Fatal("refresh on a closed pool succeeded")
	}
	for _, key := range []string{k.Key, fresh} {
		if ref, err := s.IngestKey(ctx, key); err != nil || ref.ID != p.ID {
			t.Fatalf("after outage: %+v %v", ref, err)
		}
	}
	if _, err := s.SentryKey(ctx, p.SentryProject, p.DSNPublicKey); err != nil {
		t.Fatalf("sentry after outage: %v", err)
	}
	if _, err := s.IngestKey(ctx, PrefixIngestKey+strings.Repeat("c", 32)); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("unknown during outage: %v", err)
	}
}

func TestKeyDisableInvalidateAndDevFallback(t *testing.T) {
	static := NewStatic()
	devKey := PrefixIngestKey + strings.Repeat("d", 32)
	static.AddIngestKey(devKey, ProjectRef{ID: 99, Slug: "dev"})
	s, _ := newService(t, Options{Static: static, DevFallback: true})
	ctx := context.Background()
	p := mustProject(t, s, "yak", "YAK")
	k := analyticsKey(t, s, p)

	if _, err := s.IngestKey(ctx, k.Key); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetKeyDisabled(ctx, ServerActor, k.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.IngestKey(ctx, k.Key); !errors.Is(err, ErrDisabled) {
		t.Fatalf("disabled key: %v", err)
	}
	if _, err := s.SetKeyDisabled(ctx, ServerActor, k.ID, false); err != nil {
		t.Fatal(err)
	}
	disabled := true
	if _, err := s.UpdateProject(ctx, ServerActor, "yak", api.ProjectPatch{Disabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SentryKey(ctx, p.SentryProject, p.DSNPublicKey); !errors.Is(err, ErrDisabled) {
		t.Fatalf("disabled project: %v", err)
	}

	// A key created through the service is usable at once, no lookup needed.
	nk, err := s.CreateIngestKey(ctx, ServerActor, "yak", KeyAnalytics, "second")
	if err != nil {
		t.Fatal(err)
	}
	before := s.dbCalls.Load()
	if _, err := s.IngestKey(ctx, nk.Key); !errors.Is(err, ErrDisabled) { // project still disabled
		t.Fatalf("new key: %v", err)
	}
	if s.dbCalls.Load() != before {
		t.Fatal("new key was not in the cache after Invalidate")
	}

	if ref, err := s.IngestKey(ctx, devKey); err != nil || ref.ID != 99 {
		t.Fatalf("dev fallback: %+v %v", ref, err)
	}
	s.opt.DevFallback = false
	if _, err := s.IngestKey(ctx, devKey); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("fallback off: %v", err)
	}
}

// --- projects ---

func TestCreateProjectIsAtomic(t *testing.T) {
	s, pool := newService(t, Options{})
	ctx := context.Background()
	p := mustProject(t, s, "clipapp", "clipapp") // prefix is upper-cased
	if p.ShortPrefix != "CLIPAPP" || len(p.SentryProject) != 36 || len(p.DSNPublicKey) != 32 {
		t.Fatalf("project %+v", p)
	}
	var counters, keys, audits int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM issue_counters WHERE project_id = $1),
		(SELECT count(*) FROM ingest_keys WHERE project_id = $1),
		(SELECT count(*) FROM audit_log WHERE action = 'project.create')`, p.ID).Scan(&counters, &keys, &audits); err != nil {
		t.Fatal(err)
	}
	if counters != 1 || keys != 2 || audits != 1 {
		t.Fatalf("counters=%d keys=%d audits=%d", counters, keys, audits)
	}

	// Prefix taken.
	if _, err := s.CreateProject(ctx, ServerActor, api.ProjectCreate{Slug: "other", ShortPrefix: "CLIPAPP"}); !isCode(err, api.CodeConflict) {
		t.Fatalf("taken prefix: %v", err)
	}
	// Slug taken: the new prefix must not stay claimed.
	if _, err := s.CreateProject(ctx, ServerActor, api.ProjectCreate{Slug: "clipapp", ShortPrefix: "FRESH"}); !isCode(err, api.CodeConflict) {
		t.Fatalf("taken slug: %v", err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM short_prefixes WHERE prefix = 'FRESH'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("FRESH leaked into short_prefixes: n=%d %v", n, err)
	}
	if _, err := s.CreateProject(ctx, ServerActor, api.ProjectCreate{Slug: "fresh", ShortPrefix: "FRESH"}); err != nil {
		t.Fatalf("FRESH after rollback: %v", err)
	}
	// Orphan prefix (used once, no project now) is never reusable.
	if _, err := pool.Exec(ctx, `INSERT INTO short_prefixes (prefix) VALUES ('CRASHDEMO')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateProject(ctx, ServerActor, api.ProjectCreate{Slug: "demo", ShortPrefix: "CRASHDEMO"}); !isCode(err, api.CodeConflict) {
		t.Fatalf("orphan prefix: %v", err)
	}
	if _, err := s.CreateProject(ctx, ServerActor, api.ProjectCreate{Slug: "Bad Slug", ShortPrefix: "BAD"}); !isCode(err, api.CodeInvalidRequest) {
		t.Fatalf("bad slug: %v", err)
	}
}

func TestProjectSettingsRoundTrip(t *testing.T) {
	s, pool := newService(t, Options{})
	ctx := context.Background()
	p, err := s.CreateProject(ctx, ServerActor, api.ProjectCreate{Slug: "notepad", Name: "NotePad", ShortPrefix: "NOTEPAD",
		Settings: &api.ProjectSettings{GeoEnabled: false, EventRetentionDays: 760, CrashRetentionDays: 90},
		Sources:  []api.Source{api.SourceWeb, api.SourceApp}})
	if err != nil {
		t.Fatal(err)
	}
	if p.Settings.GeoEnabled || p.Settings.EventRetentionDays != 760 || p.Settings.CrashRetentionDays != 90 ||
		len(p.Sources) != 2 || p.Sources[0] != api.SourceApp {
		t.Fatalf("settings %+v sources %v", p.Settings, p.Sources)
	}
	var raw string
	if err := pool.QueryRow(ctx, `SELECT settings::text FROM projects WHERE id = $1`, p.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if raw != `{"sources": ["app", "web"], "geo_enabled": false}` { // only non-default keys are stored (geo is on by default, D33)
		t.Fatalf("stored settings %s", raw)
	}
	crash, fields, geo := 120, []string{"email"}, true
	p, err = s.UpdateProject(ctx, ServerActor, "notepad", api.ProjectPatch{CrashRetentionDays: &crash, ScrubFields: &fields, GeoEnabled: &geo})
	if err != nil {
		t.Fatal(err)
	}
	if p.Settings.CrashRetentionDays != 120 || len(p.Settings.ScrubFields) != 1 || !p.Settings.GeoEnabled || p.Name != "NotePad" {
		t.Fatalf("patched %+v", p)
	}
	ref, err := s.ResolveProject(ctx, "notepad")
	if err != nil || !ref.Geo {
		t.Fatalf("resolve after patch: %+v %v", ref, err)
	}
	if got := DSN("sentry.example.com", p.DSNPublicKey, p.SentryProject); got != "https://"+p.DSNPublicKey+"@sentry.example.com/"+p.SentryProject {
		t.Fatalf("dsn %s", got)
	}
}

func TestLastUsedFlushIsCoalesced(t *testing.T) {
	s, pool := newService(t, Options{})
	ctx := context.Background()
	p := mustProject(t, s, "clipapp", "CLIPAPP")
	k := analyticsKey(t, s, p)
	for i := 0; i < 50; i++ {
		if _, err := s.IngestKey(ctx, k.Key); err != nil {
			t.Fatal(err)
		}
	}
	var used *time.Time
	if err := pool.QueryRow(ctx, `SELECT last_used_at FROM ingest_keys WHERE id = $1`, k.ID).Scan(&used); err != nil || used != nil {
		t.Fatalf("written before flush: %v %v", used, err)
	}
	s.FlushUsage(ctx)
	if err := pool.QueryRow(ctx, `SELECT last_used_at FROM ingest_keys WHERE id = $1`, k.ID).Scan(&used); err != nil || used == nil {
		t.Fatalf("not written by flush: %v %v", used, err)
	}
}
