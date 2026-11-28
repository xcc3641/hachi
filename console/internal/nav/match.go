package nav

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// Registry is the pages, in sidebar order.
type Registry []Page

// ByID finds a page.
func (r Registry) ByID(id string) *Page {
	for i := range r {
		if r[i].ID == id {
			return &r[i]
		}
	}
	return nil
}

// Match finds the page whose pattern matches path, with its params, as
// the router matches them.
func (r Registry) Match(path string) (*Page, map[string]string, bool) {
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	for i := range r {
		if params, ok := MatchPattern(r[i].Pattern(), path); ok {
			return &r[i], params, true
		}
	}
	return nil, nil, false
}

// Check reports duplicate IDs, patterns or deep links, and links whose
// params the page's path cannot take: a registry mistake, found at start.
func (r Registry) Check() error {
	ids, pats, links := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, p := range r {
		if p.ID == "" || p.Title == "" || p.Build == nil {
			return fmt.Errorf("nav: page %q needs ID, Title and Build", p.ID)
		}
		if ids[p.ID] || pats[p.Pattern()] {
			return fmt.Errorf("nav: page %q registered twice", p.ID)
		}
		ids[p.ID], pats[p.Pattern()] = true, true
		need := map[string]bool{}
		for _, n := range paramNames(p.Pattern()) {
			need[n] = true
		}
		for _, l := range p.Links {
			if links[l] {
				return fmt.Errorf("nav: deep link %q registered twice", l)
			}
			links[l] = true
			have := map[string]bool{}
			for _, n := range paramNames(l) {
				have[n] = true
			}
			for n := range need {
				if !have[n] {
					return fmt.Errorf("nav: deep link %q of %q lacks {%s}", l, p.ID, n)
				}
			}
		}
	}
	return nil
}

func segments(p string) []string {
	p = strings.Trim(p, "/")
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}

func paramNames(pattern string) []string {
	var out []string
	for _, s := range segments(pattern) {
		if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
			out = append(out, strings.TrimSuffix(strings.Trim(s, "{}"), "..."))
		}
	}
	return out
}

// MatchPattern matches a path ("/issues/CLIPAPP-26", escaped parts
// allowed) against a pattern ("/issues/{ref}"): {name} takes one
// non-empty part, {name...} the rest. Params come back unescaped.
func MatchPattern(pattern, path string) (map[string]string, bool) {
	ps, xs := segments(pattern), segments(path)
	params := map[string]string{}
	for i, s := range ps {
		if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "...}") {
			rest := strings.Join(xs[min(i, len(xs)):], "/")
			v, err := url.PathUnescape(rest)
			if err != nil {
				return nil, false
			}
			params[strings.TrimSuffix(strings.Trim(s, "{}"), "...")] = v
			return params, true
		}
		if i >= len(xs) {
			return nil, false
		}
		if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
			v, err := url.PathUnescape(xs[i])
			if err != nil || v == "" {
				return nil, false
			}
			params[strings.Trim(s, "{}")] = v
			continue
		}
		if s != xs[i] {
			return nil, false
		}
	}
	if len(xs) != len(ps) {
		return nil, false
	}
	return params, true
}

// Expand fills a pattern's params, escaped.
func Expand(pattern string, params map[string]string) (string, error) {
	var b strings.Builder
	for _, s := range segments(pattern) {
		b.WriteByte('/')
		if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
			name := strings.TrimSuffix(strings.Trim(s, "{}"), "...")
			v, ok := params[name]
			if !ok || v == "" {
				return "", fmt.Errorf("nav: no {%s} for %s", name, pattern)
			}
			b.WriteString(url.PathEscape(v))
			continue
		}
		b.WriteString(s)
	}
	if b.Len() == 0 {
		return "/", nil
	}
	return b.String(), nil
}

// Target is where a deep link goes.
type Target struct {
	Page    *Page
	Path    string // router path: "/issues/DEMO-1"
	Project string // switch to this project first; "" keeps it
	// Server is the link's ?server=: an address or a name of the list, to
	// switch to first ("" = the current one); pair's is the address to pair.
	Server string
	Query  url.Values // the link's query (pair: server, code)
}

// ErrNotOurs is a URL of another scheme.
var ErrNotOurs = errors.New("not a hachi:// link")

// ParseLink resolves a hachi:// deep link against the pages' Links:
//
//	hachi://issue/CLIPAPP-26          → /issues/CLIPAPP-26
//	hachi://project/clipapp/issues    → /issues, project clipapp
//	hachi://pair?server=…&code=…      → the pair page, its query kept
//	hachi://issue/X?server=线上         → /issues/X on the server 线上
func (r Registry) ParseLink(raw string) (Target, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return Target{}, fmt.Errorf("deep link %q: %w", raw, err)
	}
	if !strings.EqualFold(u.Scheme, "hachi") {
		return Target{}, ErrNotOurs
	}
	// hachi://issue/X parses as host "issue", path "/X"; hachi:issue/X
	// (no slashes) as opaque "issue/X".
	route := u.Opaque
	if route == "" {
		route = u.Host + u.EscapedPath()
	}
	route = strings.Trim(route, "/")
	for i := range r {
		p := &r[i]
		for _, l := range p.Links {
			params, ok := MatchPattern(l, route)
			if !ok {
				continue
			}
			q := u.Query()
			t := Target{Page: p, Project: params["project"], Server: strings.TrimSpace(q.Get("server")), Query: q}
			delete(params, "project")
			path, err := Expand(p.Pattern(), params)
			if err != nil {
				return Target{}, err
			}
			t.Path = path
			return t, nil
		}
	}
	return Target{}, fmt.Errorf("deep link %q: no page answers it", raw)
}
