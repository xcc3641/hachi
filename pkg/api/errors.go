package api

import (
	"fmt"
	"net/http"
	"time"
)

// ErrorCode is the stable, machine-readable error enum carried in
// {"error":{"code":…}}. New codes may be added; existing ones never change
// meaning. Clients must treat an unknown code by its HTTP status class.
type ErrorCode string

const (
	// /v1/batch (D3).
	CodeBadBatch        ErrorCode = "bad_batch"        // 400: the whole batch cannot be read
	CodeInvalidKey      ErrorCode = "invalid_key"      // 401: ingest key / DSN key unknown
	CodeProjectDisabled ErrorCode = "project_disabled" // 403: project or key disabled
	CodeTooLarge        ErrorCode = "too_large"        // 413: body over a size / line limit
	CodeRateLimited     ErrorCode = "rate_limited"     // 429 + Retry-After
	CodeSpoolFull       ErrorCode = "spool_full"       // 503 + Retry-After: disk queue full

	// General.
	CodeUnauthorized     ErrorCode = "unauthorized"       // 401: missing / unknown / revoked token
	CodeForbidden        ErrorCode = "forbidden"          // 403: role or project scope too small
	CodeNotFound         ErrorCode = "not_found"          // 404
	CodeMethodNotAllowed ErrorCode = "method_not_allowed" // 405
	CodeInvalidRequest   ErrorCode = "invalid_request"    // 400: bad JSON, bad parameter, bad enum
	CodeConflict         ErrorCode = "conflict"           // 409: slug / prefix taken, ambiguous id
	CodePairCodeInvalid  ErrorCode = "pair_code_invalid"  // 401: pair code unknown, used or expired
	CodeQueryFailed      ErrorCode = "query_failed"       // 400: the query engine rejected the query (SQL error)
	CodeQueryTimeout     ErrorCode = "query_timeout"      // 504: query hit the 30 s limit
	CodeQueryTooLarge    ErrorCode = "query_too_large"    // 422: query hit the memory / scan limit
	CodeInternal         ErrorCode = "internal"           // 500
	CodeUnavailable      ErrorCode = "unavailable"        // 503: a database is down; retry later
)

// Status returns the HTTP status the server uses for code. Unknown codes map
// to 500.
func (c ErrorCode) Status() int {
	switch c {
	case CodeBadBatch, CodeInvalidRequest, CodeQueryFailed:
		return http.StatusBadRequest
	case CodeInvalidKey, CodeUnauthorized, CodePairCodeInvalid:
		return http.StatusUnauthorized
	case CodeProjectDisabled, CodeForbidden:
		return http.StatusForbidden
	case CodeNotFound:
		return http.StatusNotFound
	case CodeMethodNotAllowed:
		return http.StatusMethodNotAllowed
	case CodeConflict:
		return http.StatusConflict
	case CodeTooLarge:
		return http.StatusRequestEntityTooLarge
	case CodeQueryTooLarge:
		return http.StatusUnprocessableEntity
	case CodeRateLimited:
		return http.StatusTooManyRequests
	case CodeSpoolFull, CodeUnavailable:
		return http.StatusServiceUnavailable
	case CodeQueryTimeout:
		return http.StatusGatewayTimeout
	default:
		return http.StatusInternalServerError
	}
}

// CodeForStatus guesses a code for a response that carried no hachi error
// body (edge / proxy pages, or an older server).
func CodeForStatus(status int) ErrorCode {
	switch {
	case status == http.StatusUnauthorized:
		return CodeUnauthorized
	case status == http.StatusForbidden:
		return CodeForbidden
	case status == http.StatusNotFound:
		return CodeNotFound
	case status == http.StatusMethodNotAllowed:
		return CodeMethodNotAllowed
	case status == http.StatusConflict:
		return CodeConflict
	case status == http.StatusRequestEntityTooLarge:
		return CodeTooLarge
	case status == http.StatusTooManyRequests:
		return CodeRateLimited
	case status == http.StatusGatewayTimeout:
		return CodeQueryTimeout
	case status >= 500:
		return CodeUnavailable
	case status >= 400:
		return CodeInvalidRequest
	default:
		return CodeInternal
	}
}

// Error is the error object of every non-2xx hachi response and the error
// type returned by the client.
type Error struct {
	Code    ErrorCode `json:"code"`
	Message string    `json:"message"`

	// Filled by the client, never on the wire.
	Status     int           `json:"-"` // HTTP status
	RetryAfter time.Duration `json:"-"` // from Retry-After, 0 if absent
	// Edge is true when the response did not carry X-Hachi: 1, i.e. it came
	// from Cloudflare / a proxy and not from the hachi origin.
	Edge bool `json:"-"`
}

func (e *Error) Error() string {
	if e.Message == "" {
		return string(e.Code)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// Is makes errors.Is(err, &api.Error{Code: X}) match on code.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Code == e.Code
}

// Errorf builds an *Error with the default status of code.
func Errorf(code ErrorCode, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...), Status: code.Status()}
}

// ErrorResponse is the body of every non-2xx hachi response:
// {"error":{"code":"…","message":"…"}}.
type ErrorResponse struct {
	Error *Error `json:"error"`
}
