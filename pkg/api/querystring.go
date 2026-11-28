package api

import (
	"fmt"
	"net/url"
	"reflect"
	"strconv"
	"strings"
)

// GET endpoints take their parameters as a query string. The parameter names
// are the json tag names of the request struct (IssueListRequest,
// TimelineRequest, …), so one struct serves both the client and the server.
// Only flat structs of string, bool and integer fields are supported; zero
// values are omitted.

// EncodeQuery turns a flat request struct into url.Values.
func EncodeQuery(v any) url.Values {
	out := url.Values{}
	rv := reflect.Indirect(reflect.ValueOf(v))
	rt := rv.Type()
	for i := 0; i < rt.NumField(); i++ {
		name := queryName(rt.Field(i))
		if name == "" {
			continue
		}
		f := rv.Field(i)
		if f.IsZero() {
			continue
		}
		switch f.Kind() {
		case reflect.String:
			out.Set(name, f.String())
		case reflect.Bool:
			out.Set(name, strconv.FormatBool(f.Bool()))
		case reflect.Int, reflect.Int32, reflect.Int64:
			out.Set(name, strconv.FormatInt(f.Int(), 10))
		default:
			panic(fmt.Sprintf("api.EncodeQuery: unsupported field %s.%s", rt.Name(), rt.Field(i).Name))
		}
	}
	return out
}

// DecodeQuery fills the flat request struct pointed to by v from q. Unknown
// parameters are ignored. A malformed number or bool is an *Error with
// CodeInvalidRequest.
func DecodeQuery(q url.Values, v any) error {
	rv := reflect.ValueOf(v).Elem()
	rt := rv.Type()
	for i := 0; i < rt.NumField(); i++ {
		name := queryName(rt.Field(i))
		if name == "" || !q.Has(name) {
			continue
		}
		s := q.Get(name)
		f := rv.Field(i)
		switch f.Kind() {
		case reflect.String:
			f.SetString(s)
		case reflect.Bool:
			b, err := strconv.ParseBool(s)
			if err != nil {
				return Errorf(CodeInvalidRequest, "parameter %s: not a bool", name)
			}
			f.SetBool(b)
		case reflect.Int, reflect.Int32, reflect.Int64:
			n, err := strconv.ParseInt(s, 10, f.Type().Bits())
			if err != nil {
				return Errorf(CodeInvalidRequest, "parameter %s: not an integer", name)
			}
			f.SetInt(n)
		default:
			panic(fmt.Sprintf("api.DecodeQuery: unsupported field %s.%s", rt.Name(), rt.Field(i).Name))
		}
	}
	return nil
}

func queryName(f reflect.StructField) string {
	if !f.IsExported() {
		return ""
	}
	name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
	if name == "-" {
		return ""
	}
	if name == "" {
		return f.Name
	}
	return name
}
