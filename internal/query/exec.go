package query

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/xcc3641/hachi/pkg/api"
)

// Execution: every statement runs with the same limits (architecture §8):
// readonly = 1, max_execution_time, max_memory_usage. readonly = 1 also stops
// a SETTINGS clause from raising the limits and blocks table functions that
// reach outside (url, file, remote, s3 …).

// Limits.
const (
	DefaultTimeout   = time.Duration(api.SQLTimeoutMs) * time.Millisecond
	DefaultMaxMemory = int64(api.SQLMaxMemoryBytes)
)

// runner executes statements on one connection.
type runner struct {
	conn      driver.Conn
	timeout   time.Duration
	maxMemory int64
	redact    []string
	user      string
}

// progress collects rows / bytes read from the server's progress packets.
type progress struct{ rows, bytes atomic.Int64 }

func (r *runner) settings(extra clickhouse.Settings) clickhouse.Settings {
	s := clickhouse.Settings{
		"readonly":           1,
		"max_execution_time": max(1, int(r.timeout/time.Second)),
		"max_memory_usage":   r.maxMemory,
	}
	for k, v := range extra {
		s[k] = v
	}
	return s
}

// call is one running statement. Close releases the rows and the timer.
type call struct {
	driver.Rows
	r        *runner
	stop     func()
	timedOut atomic.Bool
}

func (c *call) Close() error {
	err := c.Rows.Close()
	c.stop()
	return err
}

// err maps an error seen while reading the rows.
func (c *call) err(err error) error { return c.r.mapErr(c.timedOut.Load(), err) }

// query runs st. The query context carries no deadline on purpose:
// clickhouse-go turns a context deadline into max_execution_time = remaining
// + 5 s, overriding ours. A timer cancels the query instead, 5 s after the
// server limit, in case the server never answers.
func (r *runner) query(parent context.Context, st Stmt, extra clickhouse.Settings, pr *progress) (*call, error) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	c := &call{r: r}
	stopParent := context.AfterFunc(parent, cancel)
	timer := time.AfterFunc(r.timeout+5*time.Second, func() { c.timedOut.Store(true); cancel() })
	c.stop = func() { timer.Stop(); stopParent(); cancel() }
	opts := []clickhouse.QueryOption{clickhouse.WithSettings(r.settings(extra))}
	if len(st.Params) > 0 {
		opts = append(opts, clickhouse.WithParameters(clickhouse.Parameters(st.Params)))
	}
	if pr != nil {
		opts = append(opts, clickhouse.WithProgress(func(p *clickhouse.Progress) {
			pr.rows.Add(int64(p.Rows))
			pr.bytes.Add(int64(p.Bytes))
		}))
	}
	rows, err := r.conn.Query(clickhouse.Context(ctx, opts...), st.SQL)
	if err != nil {
		c.stop()
		return nil, r.mapErr(c.timedOut.Load(), err)
	}
	c.Rows = rows
	return c, nil
}

// each runs st and calls scan for every row.
func (r *runner) each(ctx context.Context, st Stmt, extra clickhouse.Settings, scan func(driver.Rows) error) error {
	c, err := r.query(ctx, st, extra, nil)
	if err != nil {
		return err
	}
	defer c.Close()
	for c.Next() {
		if err := scan(c.Rows); err != nil {
			return c.err(err)
		}
	}
	if err := c.Rows.Err(); err != nil {
		return c.err(err)
	}
	return nil
}

// ClickHouse error codes we map.
const (
	chTooManyRows         = 158
	chTimeoutExceeded     = 159
	chTooSlow             = 160
	chReadonly            = 164
	chCannotAllocate      = 173
	chMemoryLimitExceeded = 241
	chTooManyBytes        = 307
	chQueryWasCancelled   = 394
	chTooManyRowsOrBytes  = 396
	chAccessDenied        = 497
)

var versionSuffix = regexp.MustCompile(`\s*\(version [^)]*\)`)

// mapErr turns a driver error into an *api.Error. Messages shown to the
// client never carry the server's host, user or version.
func (r *runner) mapErr(timedOut bool, err error) error {
	var ae *api.Error
	if errors.As(err, &ae) {
		return err
	}
	var ex *clickhouse.Exception
	if errors.As(err, &ex) {
		switch ex.Code {
		case chTimeoutExceeded, chTooSlow:
			return r.timeoutErr()
		case chQueryWasCancelled:
			if timedOut {
				return r.timeoutErr()
			}
		case chMemoryLimitExceeded, chCannotAllocate, chTooManyRows, chTooManyBytes, chTooManyRowsOrBytes:
			return api.Errorf(api.CodeQueryTooLarge, "query exceeded a limit: %s", r.clean(ex.Message))
		case chReadonly, chAccessDenied:
			return api.Errorf(api.CodeForbidden, "read-only: %s", r.clean(ex.Message))
		}
		return api.Errorf(api.CodeQueryFailed, "%s (%s)", r.clean(ex.Message), ex.Name)
	}
	if timedOut || errors.Is(err, context.DeadlineExceeded) {
		return r.timeoutErr()
	}
	if errors.Is(err, context.Canceled) {
		return err // client went away; nothing to report
	}
	return &api.Error{Code: api.CodeUnavailable, Message: "clickhouse unavailable", Status: api.CodeUnavailable.Status()}
}

func (r *runner) timeoutErr() *api.Error {
	return api.Errorf(api.CodeQueryTimeout, "query exceeded %s", r.timeout)
}

// clean strips "user: " prefixes, the version suffix and any configured
// host / user strings from a server message.
func (r *runner) clean(msg string) string {
	msg = versionSuffix.ReplaceAllString(msg, "")
	if r.user != "" {
		msg = strings.TrimPrefix(msg, r.user+": ")
	}
	for _, s := range r.redact {
		if s != "" {
			msg = strings.ReplaceAll(msg, s, "…")
		}
	}
	msg = strings.TrimSpace(msg)
	if len(msg) > 500 {
		msg = msg[:500] + "…"
	}
	return msg
}
