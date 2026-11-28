package ch

import (
	"strings"
	"testing"
)

func TestDictionaryDDLFromMigrations(t *testing.T) {
	ms := []Migration{
		{Version: 1, Statements: []string{
			"CREATE TABLE t (x UInt8) ENGINE = Memory",
			"-- comment line\n-- another\nCREATE DICTIONARY IF NOT EXISTS d1\n(k UInt64, v String)\nPRIMARY KEY k\nSOURCE(CLICKHOUSE(USER '{{user}}' PASSWORD '{{password}}'))",
			"CREATE DICTIONARY d2 (k UInt64) PRIMARY KEY k",
			"CREATE DICTIONARY `d3` (k UInt64) PRIMARY KEY k",
		}},
		{Version: 2, Statements: []string{
			"CREATE OR REPLACE DICTIONARY d1 (k UInt64, v String) PRIMARY KEY k LAYOUT(DIRECT())",
			"DROP DICTIONARY IF EXISTS d2",
		}},
	}
	got := dictionaryDDL(ms)
	if len(got) != 2 || got[0].Name != "d1" || got[1].Name != "d3" {
		t.Fatalf("got %+v", got)
	}
	if got[0].Stmt != "CREATE OR REPLACE DICTIONARY d1 (k UInt64, v String) PRIMARY KEY k LAYOUT(DIRECT())" {
		t.Errorf("d1: later definition must win: %q", got[0].Stmt)
	}
	if got[1].Stmt != "CREATE OR REPLACE DICTIONARY d3 (k UInt64) PRIMARY KEY k" {
		t.Errorf("d3: %q", got[1].Stmt)
	}
}

// The embedded migrations define exactly the two credentialed dictionaries,
// and their rendered DDL carries the credentials given.
func TestEmbeddedDictionaryDDL(t *testing.T) {
	ms, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	ds := dictionaryDDL(ms)
	if len(ds) != 2 || ds[0].Name != "dict_alias" || ds[1].Name != "dict_alias_key" {
		t.Fatalf("got %+v", ds)
	}
	for _, d := range ds {
		s := render(d.Stmt, "mydb", Credentials{User: "u", Password: "p'w"})
		if !strings.HasPrefix(s, "CREATE OR REPLACE DICTIONARY "+d.Name+"\n") {
			t.Errorf("%s: prefix: %q", d.Name, s[:60])
		}
		for _, want := range []string{"USER 'u'", `PASSWORD 'p\'w'`, "`mydb`.aliases"} {
			if !strings.Contains(s, want) {
				t.Errorf("%s: missing %q in\n%s", d.Name, want, s)
			}
		}
	}
}
