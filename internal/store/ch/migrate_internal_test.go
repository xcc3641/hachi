package ch

import (
	"reflect"
	"testing"
	"testing/fstest"
)

func TestSplitStatements(t *testing.T) {
	src := `-- header comment;
CREATE TABLE a
(
    x UInt8 -- trailing comment
);

-- only a comment
CREATE VIEW b AS SELECT 'x;y' AS s;
  SELECT 1 ;
-- tail`
	got := splitStatements(src)
	want := []string{
		"-- header comment;\nCREATE TABLE a\n(\n    x UInt8 -- trailing comment\n)",
		"-- only a comment\nCREATE VIEW b AS SELECT 'x;y' AS s",
		"SELECT 1",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	if s := splitStatements("-- nothing\n\n"); len(s) != 0 {
		t.Fatalf("comments only: %q", s)
	}
}

func TestLoadMigrations(t *testing.T) {
	ms, err := loadMigrations(fstest.MapFS{
		"0002_b.sql": {Data: []byte("SELECT 2;\nSELECT 3;")},
		"0001_a.sql": {Data: []byte("SELECT 1")},
		"README.md":  {Data: []byte("ignored")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 2 || ms[0].Name != "0001_a" || len(ms[1].Statements) != 2 || len(ms[0].Checksum) != 64 {
		t.Fatalf("got %+v", ms)
	}
	for name, fsys := range map[string]fstest.MapFS{
		"bad name":  {"1_a.sql": {Data: []byte("x")}},
		"uppercase": {"0001_A.sql": {Data: []byte("x")}},
		"zero":      {"0000_a.sql": {Data: []byte("x")}},
		"duplicate": {"0001_a.sql": {Data: []byte("x")}, "0001_b.sql": {Data: []byte("y")}},
		"empty":     {"0001_a.sql": {Data: []byte("-- nothing")}},
	} {
		if _, err := loadMigrations(fsys); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestRender(t *testing.T) {
	got := render("FROM `{{db}}`.aliases USER '{{user}}' PASSWORD '{{password}}'", "hachi", Credentials{User: "u", Password: `p'w\x`})
	want := "FROM `hachi`.aliases USER 'u' PASSWORD 'p\\'w\\\\x'"
	if got != want {
		t.Fatalf("got %s\nwant %s", got, want)
	}
}

func TestFixNumbers(t *testing.T) {
	for in, want := range map[string]string{
		`{}`: `{}`,
		`{"a":1,"b":-2.5e3,"c":"123456789012345678901234"}`: `{"a":1,"b":-2.5e3,"c":"123456789012345678901234"}`,
		`{"big":18446744073709551615}`:                      `{"big":18446744073709551615}`,
		`{"huge":123456789012345678901234}`:                 `{"huge":"123456789012345678901234"}`,
		`{"neg":-9223372036854775809,"x":1}`:                `{"neg":"-9223372036854775809","x":1}`,
		`{"f":1e400,"arr":[1,2e999]}`:                       `{"f":"1e400","arr":[1,"2e999"]}`,
		`{"s":"a\"1e400","n":{"k":7}}`:                      `{"s":"a\"1e400","n":{"k":7}}`,
		`{"1e400":true}`:                                    `{"1e400":true}`,
	} {
		if got := fixNumbers(in); got != want {
			t.Errorf("fixNumbers(%s) = %s, want %s", in, got, want)
		}
	}
}
