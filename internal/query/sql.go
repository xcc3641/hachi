// Package query serves the analytics read API on ClickHouse (M1-6): trends,
// the event stream, the read-only SQL escape hatch and the dropdown metadata.
//
// SQL generation is pure (request → Stmt) and lives in trends.go, events.go,
// meta.go and filter.go; exec.go runs statements with the shared limits and
// maps ClickHouse errors; handler.go is the HTTP layer. User input never
// reaches SQL text: values are bound as query parameters, property names are
// checked against a safe character set and backtick-quoted, everything else
// (columns, operators, intervals) comes from whitelists. See
package query

import (
	"sort"
	"strconv"
	"strings"
)

// Stmt is one generated ClickHouse statement with its named parameters
// ({name:Type} in SQL). Param values are the text the server parses for the
// type (strings already escaped, see escapeParam).
type Stmt struct {
	SQL    string
	Params map[string]string
}

// String renders the statement for golden files: SQL, then the parameters in
// name order.
func (s Stmt) String() string {
	var b strings.Builder
	b.WriteString(s.SQL)
	b.WriteString("\n-- params:\n")
	keys := make([]string, 0, len(s.Params))
	for k := range s.Params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		b.WriteString("--   " + k + " = " + strconv.Quote(s.Params[k]) + "\n")
	}
	return b.String()
}

// binder hands out parameter placeholders. The SQL type of a placeholder is
// always one of the constants below, never user input.
type binder struct {
	params map[string]string
	n      int
}

func newBinder() *binder { return &binder{params: map[string]string{}} }

const (
	tString  = "String"
	tInt64   = "Int64"
	tUInt32  = "UInt32"
	tFloat64 = "Float64"
	tBool    = "Bool"
)

// named binds a parameter under a fixed name (p, from, to, tz …).
func (b *binder) named(name, typ, val string) string {
	b.params[name] = paramText(typ, val)
	return "{" + name + ":" + typ + "}"
}

// bind binds an anonymous value v0, v1, ….
func (b *binder) bind(typ, val string) string {
	name := "v" + strconv.Itoa(b.n)
	b.n++
	return b.named(name, typ, val)
}

func (b *binder) str(v string) string { return b.bind(tString, v) }

func (b *binder) stmt(sql string) Stmt { return Stmt{SQL: sql, Params: b.params} }

// paramText is the wire text of a parameter value. clickhouse-go quotes the
// value as a Field dump; the server then reads it back with the *escaped*
// text format, so backslashes and control characters in strings must be
// escaped once more here or "\t" in a user value would turn into a tab.
func paramText(typ, val string) string {
	if typ == tString {
		return escapeParam(val)
	}
	return val
}

var paramEscaper = strings.NewReplacer(
	`\`, `\\`,
	"\t", `\t`,
	"\n", `\n`,
	"\r", `\r`,
	"\x00", `\0`,
	"\b", `\b`,
	"\f", `\f`,
)

func escapeParam(s string) string { return paramEscaper.Replace(s) }

// quoteIdent backtick-quotes an identifier / JSON path segment. Names reach it
// only after validName, which already refuses backticks and backslashes; the
// escaping is a second line of defence.
func quoteIdent(s string) string {
	return "`" + strings.NewReplacer(`\`, `\\`, "`", "\\`").Replace(s) + "`"
}

// maxNameLen bounds property and event names.
const maxNameLen = 200

// validName reports whether a property name is safe to put in SQL as a
// backtick-quoted JSON path: 1–200 bytes of valid UTF-8, no control
// characters, no quotes / backticks / backslashes / semicolons, and dots only
// between non-empty segments ("utm.source").
func validName(s string) bool {
	if s == "" || len(s) > maxNameLen {
		return false
	}
	if s[0] == '.' || s[len(s)-1] == '.' || strings.Contains(s, "..") {
		return false
	}
	for _, r := range s {
		switch {
		case r == 0xFFFD: // invalid UTF-8 decodes to RuneError
			return false
		case r < 0x20 || r == 0x7f:
			return false
		case r == '`' || r == '\\' || r == '\'' || r == '"' || r == ';':
			return false
		}
	}
	return true
}

func itoa(n int) string                      { return strconv.Itoa(n) }
func i64(n int64) string                     { return strconv.FormatInt(n, 10) }
func join(parts []string, sep string) string { return strings.Join(parts, sep) }
