package query

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/xcc3641/hachi/pkg/api"
)

// The SQL escape hatch (POST /v1/query/sql). Two layers:
//
//  1. checkSQL here, a lexer-level gate for clear 403s: exactly one
//     statement (one trailing ";" allowed) whose first keyword is SELECT,
//     WITH, SHOW, DESCRIBE / DESC, EXPLAIN or EXISTS.
//  2. readonly = 1 on the server (exec.go), the real guarantee: no writes,
//     no DDL, no SETTINGS overrides, no url / file / remote table functions.

const maxSQLBytes = 100 << 10

var readKeywords = map[string]bool{
	"SELECT": true, "WITH": true, "SHOW": true, "DESCRIBE": true, "DESC": true, "EXPLAIN": true, "EXISTS": true,
}

// checkSQL returns the statement without its trailing ";", or 403 forbidden
// (write / multi-statement) / 400 invalid_request (empty, too long).
func checkSQL(sql string) (string, *api.Error) {
	if len(sql) > maxSQLBytes {
		return "", api.Errorf(api.CodeInvalidRequest, "sql over %d KiB", maxSQLBytes>>10)
	}
	first := ""
	end := -1 // index of the first top-level ';'
	for i := 0; i < len(sql); {
		c := sql[i]
		switch {
		case c == '\'' || c == '"' || c == '`':
			j := skipQuoted(sql, i)
			if j < 0 {
				return "", api.Errorf(api.CodeQueryFailed, "unterminated quote")
			}
			if end >= 0 {
				return "", multiStmt()
			}
			i = j
			continue
		case c == '-' && i+1 < len(sql) && sql[i+1] == '-',
			c == '#' && i+1 < len(sql) && (sql[i+1] == ' ' || sql[i+1] == '!'):
			for i < len(sql) && sql[i] != '\n' {
				i++
			}
			continue
		case c == '/' && i+1 < len(sql) && sql[i+1] == '*':
			j := skipBlockComment(sql, i)
			if j < 0 {
				return "", api.Errorf(api.CodeQueryFailed, "unterminated comment")
			}
			i = j
			continue
		case c == ';':
			if end >= 0 {
				return "", multiStmt()
			}
			end = i
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f':
		default:
			if end >= 0 {
				return "", multiStmt()
			}
			if first == "" && c != '(' {
				j := i
				for j < len(sql) && (isWordByte(sql[j])) {
					j++
				}
				if j == i {
					return "", notRead()
				}
				first = strings.ToUpper(sql[i:j])
				if !readKeywords[first] {
					return "", notRead()
				}
				i = j
				continue
			}
		}
		i++
	}
	if first == "" {
		return "", api.Errorf(api.CodeInvalidRequest, "sql is empty")
	}
	if end >= 0 {
		sql = sql[:end]
	}
	return strings.TrimSpace(sql), nil
}

func multiStmt() *api.Error {
	return api.Errorf(api.CodeForbidden, "only one statement is allowed")
}

func notRead() *api.Error {
	return api.Errorf(api.CodeForbidden, "only read statements are allowed (SELECT, WITH, SHOW, DESCRIBE, EXPLAIN, EXISTS)")
}

func isWordByte(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// skipQuoted returns the index after the quoted token starting at i, or -1.
// Backslash escapes and doubled quotes are both ClickHouse syntax.
func skipQuoted(s string, i int) int {
	q := s[i]
	for j := i + 1; j < len(s); j++ {
		switch s[j] {
		case '\\':
			j++
		case q:
			if j+1 < len(s) && s[j+1] == q {
				j++
				continue
			}
			return j + 1
		}
	}
	return -1
}

// skipBlockComment handles nested /* */ like the ClickHouse lexer.
func skipBlockComment(s string, i int) int {
	depth := 0
	for j := i; j+1 < len(s); j++ {
		switch {
		case s[j] == '/' && s[j+1] == '*':
			depth++
			j++
		case s[j] == '*' && s[j+1] == '/':
			depth--
			j++
			if depth == 0 {
				return j + 1
			}
		}
	}
	return -1
}

// --- result values → JSON ---

// jsonValue renders one scanned value. 64-bit and wider integers become JSON
// strings (wire §5.8), times RFC 3339 with the column's zone, NaN / ±Inf the
// strings "nan" / "inf" / "-inf".
func jsonValue(v reflect.Value) (json.RawMessage, error) {
	if !v.IsValid() {
		return json.RawMessage("null"), nil
	}
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return json.RawMessage("null"), nil
		}
		v = v.Elem()
	}
	if v.CanInterface() {
		switch x := v.Interface().(type) {
		case time.Time:
			return quote(x.Format(time.RFC3339Nano)), nil
		case big.Int:
			return quote(x.String()), nil
		case json.RawMessage:
			return x, nil
		case fmt.Stringer:
			if v.Kind() != reflect.Slice && v.Kind() != reflect.Map {
				return quote(x.String()), nil
			}
		}
	}
	switch v.Kind() {
	case reflect.Bool:
		return json.RawMessage(strconv.FormatBool(v.Bool())), nil
	case reflect.Int8, reflect.Int16, reflect.Int32:
		return json.RawMessage(strconv.FormatInt(v.Int(), 10)), nil
	case reflect.Uint8, reflect.Uint16, reflect.Uint32:
		return json.RawMessage(strconv.FormatUint(v.Uint(), 10)), nil
	case reflect.Int, reflect.Int64:
		return quote(strconv.FormatInt(v.Int(), 10)), nil
	case reflect.Uint, reflect.Uint64:
		return quote(strconv.FormatUint(v.Uint(), 10)), nil
	case reflect.Float32, reflect.Float64:
		f := v.Float()
		switch {
		case math.IsNaN(f):
			return quote("nan"), nil
		case math.IsInf(f, 1):
			return quote("inf"), nil
		case math.IsInf(f, -1):
			return quote("-inf"), nil
		}
		bits := 64
		if v.Kind() == reflect.Float32 {
			bits = 32
		}
		return json.RawMessage(strconv.FormatFloat(f, 'g', -1, bits)), nil
	case reflect.String:
		return quote(v.String()), nil
	case reflect.Slice, reflect.Array:
		parts := make([]string, v.Len())
		for i := range v.Len() {
			b, err := jsonValue(v.Index(i))
			if err != nil {
				return nil, err
			}
			parts[i] = string(b)
		}
		return json.RawMessage("[" + strings.Join(parts, ",") + "]"), nil
	case reflect.Map:
		type kv struct{ k, v string }
		var kvs []kv
		it := v.MapRange()
		for it.Next() {
			b, err := jsonValue(it.Value())
			if err != nil {
				return nil, err
			}
			kvs = append(kvs, kv{fmt.Sprint(it.Key().Interface()), string(b)})
		}
		sort.Slice(kvs, func(i, j int) bool { return kvs[i].k < kvs[j].k })
		parts := make([]string, len(kvs))
		for i, p := range kvs {
			parts[i] = string(quote(p.k)) + ":" + p.v
		}
		return json.RawMessage("{" + strings.Join(parts, ",") + "}"), nil
	}
	b, err := json.Marshal(v.Interface())
	if err != nil {
		return quote(fmt.Sprint(v.Interface())), nil
	}
	return b, nil
}

func quote(s string) json.RawMessage {
	b, _ := json.Marshal(strings.ToValidUTF8(s, string(unicode.ReplacementChar)))
	return b
}
