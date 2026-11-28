package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/xcc3641/hachi/pkg/api"
)

// Output and exit codes of the client commands.
//
// --json prints the server's response body re-encoded from the pkg/api
// struct (field order fixed by the struct, two-space indent, nothing else),
// so the same response gives the same bytes. Errors print
// {"error":{"code","message"}} on stdout under --json, a line on stderr
// otherwise.
const (
	exitOK    = 0
	exitFail  = 1 // request or server error
	exitUsage = 2 // bad flags / arguments (nothing was sent)
	exitAuth  = 3 // 401 / 403, or no token
)

// usageError is a local usage mistake.
type usageError struct{ msg string }

func (u *usageError) Error() string { return u.msg }

func usagef(format string, args ...any) error { return &usageError{fmt.Sprintf(format, args...)} }

// fail reports err and returns the exit code.
func (e *cliEnv) fail(asJSON bool, err error) int {
	code, ae := exitFail, &api.Error{}
	var ue *usageError
	switch {
	case errors.As(err, &ue):
		code, ae = exitUsage, &api.Error{Code: api.CodeInvalidRequest, Message: ue.msg}
	case errors.As(err, &ae):
		if ae.Code == api.CodeUnauthorized || ae.Code == api.CodeForbidden {
			code = exitAuth
		}
	default:
		ae = &api.Error{Code: api.CodeUnavailable, Message: err.Error()}
	}
	if asJSON {
		e.printJSON(api.ErrorResponse{Error: &api.Error{Code: ae.Code, Message: ae.Message}})
	} else {
		fmt.Fprintf(e.stderr, "hachi: %s: %s\n", ae.Code, ae.Message)
	}
	return code
}

func (e *cliEnv) printJSON(v any) int {
	enc := json.NewEncoder(e.stdout)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		fmt.Fprintln(e.stderr, "hachi:", err)
		return exitFail
	}
	return exitOK
}

func (e *cliEnv) table(header []string, rows [][]string) {
	tw := tabwriter.NewWriter(e.stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, strings.Join(header, "\t"))
	for _, r := range rows {
		fmt.Fprintln(tw, strings.Join(r, "\t"))
	}
	_ = tw.Flush()
}

// parseArgs parses flags and positionals in any order ("sql 'SELECT 1' --json").
func parseArgs(e *cliEnv, fl *flag.FlagSet, args []string) ([]string, bool) {
	fl.SetOutput(e.stderr)
	var pos []string
	for {
		if err := fl.Parse(args); err != nil {
			return nil, false
		}
		if fl.NArg() == 0 {
			return pos, true
		}
		pos = append(pos, fl.Arg(0))
		args = fl.Args()[1:]
	}
}

// multiFlag is a repeatable string flag.
type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }
