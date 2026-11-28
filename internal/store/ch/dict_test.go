package ch_test

import (
	"context"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/xcc3641/hachi/internal/store/ch"
)

func dictLookup(ctx context.Context, conn driver.Conn) (string, error) {
	var v string
	err := conn.QueryRow(ctx, `SELECT dictGet('dict_alias', 'distinct_id', (toInt64(1), 'anon-1'))`).Scan(&v)
	return v, err
}

// A dictionary created with stale credentials fails to load; EnsureDictionaries
// with the current ones heals it.
func TestEnsureDictionariesHealsStaleCredentials(t *testing.T) {
	ctx := context.Background()
	conn := migrated(t)
	cred := testCred(t)
	if err := ch.InsertAliases(ctx, conn, []ch.AliasRow{{ProjectID: 1, AnonID: "anon-1", DistinctID: "user-1", UpdatedAt: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	if err := ch.ReloadAliases(ctx, conn); err != nil {
		t.Fatal(err)
	}
	if v, err := dictLookup(ctx, conn); err != nil || v != "user-1" {
		t.Fatalf("before: %q, %v", v, err)
	}

	// Simulate a password change: the dictionary now holds a wrong password.
	stale := cred
	stale.Password = "not-the-password"
	if err := ch.EnsureDictionaries(ctx, conn, stale); err != nil {
		t.Fatal(err)
	}
	if err := ch.ReloadAliases(ctx, conn); err == nil {
		t.Fatal("reload with a wrong password succeeded; the test cannot show healing")
	}
	if _, err := dictLookup(ctx, conn); err == nil {
		t.Fatal("dictGet with a wrong password succeeded")
	}

	if err := ch.EnsureDictionaries(ctx, conn, cred); err != nil {
		t.Fatal(err)
	}
	if v, err := dictLookup(ctx, conn); err != nil || v != "user-1" {
		t.Fatalf("after ensure: %q, %v", v, err)
	}
	// Idempotent.
	if err := ch.EnsureDictionaries(ctx, conn, cred); err != nil {
		t.Fatal(err)
	}
}

// Ready.Run leaves the dictionaries loadable with the credentials it was given.
func TestReadyRunEnsuresDictionaries(t *testing.T) {
	ctx := context.Background()
	conn := migrated(t)
	cred := testCred(t)
	stale := cred
	stale.Password = "not-the-password"
	if err := ch.EnsureDictionaries(ctx, conn, stale); err != nil {
		t.Fatal(err)
	}
	r := ch.NewReady()
	if err := r.Run(ctx, conn, cred); err != nil {
		t.Fatal(err)
	}
	if err := ch.ReloadAliases(ctx, conn); err != nil {
		t.Fatalf("after Ready.Run: %v", err)
	}
}
