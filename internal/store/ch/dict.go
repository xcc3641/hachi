package ch

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// Dictionaries whose CLICKHOUSE() source logs in again with the DSN's
// credentials (dict_alias, dict_alias_key) carry those credentials in their
// DDL: after a password change they stop loading. EnsureDictionaries
// re-creates them with the current credentials.
//
// There is one source of truth for the DDL: the embedded migration files.
// dictionaryDDL takes every CREATE DICTIONARY statement from them (the last
// definition of a name wins, a later DROP DICTIONARY removes it) and renders
// it with the same render() the migrator uses, only as CREATE OR REPLACE. A
// future migration that redefines a dictionary is picked up automatically.

var (
	createDictRe = regexp.MustCompile(`(?is)^CREATE\s+(?:OR\s+REPLACE\s+)?DICTIONARY\s+(?:IF\s+NOT\s+EXISTS\s+)?` + "`?" + `([A-Za-z0-9_]+)` + "`?")
	dropDictRe   = regexp.MustCompile(`(?is)^DROP\s+DICTIONARY\s+(?:IF\s+EXISTS\s+)?` + "`?" + `([A-Za-z0-9_]+)` + "`?")
)

// dictDDL is one dictionary's current definition, unrendered.
type dictDDL struct {
	Name string
	Stmt string // "CREATE OR REPLACE DICTIONARY name …" with placeholders
}

// dictionaryDDL extracts the current definition of every dictionary from ms
// (in version order), in order of first creation.
func dictionaryDDL(ms []Migration) []dictDDL {
	var order []string
	defs := map[string]string{}
	for _, m := range ms {
		for _, s := range m.Statements {
			body := stripLeadingComments(s)
			if loc := createDictRe.FindStringSubmatchIndex(body); loc != nil {
				name := body[loc[2]:loc[3]]
				if _, seen := defs[name]; !seen {
					order = append(order, name)
				}
				defs[name] = "CREATE OR REPLACE DICTIONARY " + name + body[loc[1]:]
				continue
			}
			if m := dropDictRe.FindStringSubmatch(body); m != nil {
				delete(defs, m[1])
			}
		}
	}
	out := make([]dictDDL, 0, len(defs))
	for _, n := range order {
		if s, ok := defs[n]; ok {
			out = append(out, dictDDL{Name: n, Stmt: s})
		}
	}
	return out
}

// stripLeadingComments drops the "--" lines (and blank lines) a migration
// chunk may start with.
func stripLeadingComments(s string) string {
	for {
		s = strings.TrimLeft(s, " \t\r\n")
		if !strings.HasPrefix(s, "--") {
			return s
		}
		i := strings.IndexByte(s, '\n')
		if i < 0 {
			return ""
		}
		s = s[i+1:]
	}
}

// EnsureDictionaries re-creates every dictionary of the embedded migrations
// in the connection's current database with cred (CREATE OR REPLACE), so a
// changed ClickHouse password heals by itself on the next start. Run it after
// Migrate (the source tables must exist); Ready.Run does. Idempotent.
func EnsureDictionaries(ctx context.Context, conn driver.Conn, cred Credentials) error {
	ms, err := Migrations()
	if err != nil {
		return err
	}
	db, err := currentDB(ctx, conn)
	if err != nil {
		return err
	}
	for _, d := range dictionaryDDL(ms) {
		if err := conn.Exec(ctx, render(d.Stmt, db, cred)); err != nil {
			return fmt.Errorf("ch: ensure dictionary %s: %w", d.Name, err)
		}
	}
	slog.Debug("ch: dictionaries ensured")
	return nil
}
