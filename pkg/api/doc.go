// Package api is hachi's wire contract: the JSON types of every endpoint,
// the error model, the path and role table, and the pure helpers both sides
// share. The HTTP client lives in pkg/api/client. docs/wire.md documents the
// same contract with one example per endpoint; those examples are the files
// in testdata/ and a test keeps the two in sync.
//
// Dependencies: standard library only, never internal/.
//
// Files:
//
//	batch.go       /v1/batch NDJSON records, limits, DecodeLine / EncodeLine,
//	               ValidateLine / ValidateRecord, ClockCorrection (D3)
//	errors.go      ErrorCode, *Error, {"error":{"code","message"}}
//	filter.go      Filter, Condition, PropRef, Op: the common query filter
//	query.go       trends, funnel, retention, events, persons, timeline,
//	               SQL, meta, crash-free; cursors
//	crash.go       Issue, IssuePatch (with Sentry / crashlite aliases),
//	               CrashEvent, frames, attachments, deep links
//	release.go     Release, DebugFile
//	admin.go       projects, ingest keys, tokens, devices, pairing, me,
//	               alert rules, ingest stats, server info
//	routes.go      Path* constants, Role, AuthKind, the Routes table
//	querystring.go EncodeQuery / DecodeQuery for GET parameters
//
// Conventions:
//   - JSON names are snake_case. The only camelCase names are the Sentry /
//     crashlite aliases in IssuePatch (statusDetails, inRelease,
//     inNextRelease, resolvedInRelease).
//   - Time points and durations are integer Unix milliseconds in fields
//     ending in _ms, except ts (D3 and event times). Everything is UTC; tz
//     only decides how day / week / month buckets are cut.
//   - Optional fields use omitempty. Enums are named string types with
//     constants; a client must accept values it does not know.
//   - Lists page with cursor + limit in the request and next_cursor in the
//     response; an empty next_cursor means no more pages.
//   - Property values and other free-form JSON stay json.RawMessage so big
//     integers are not rounded through float64.
//   - Contract rule: add, never change. Unknown fields are ignored.
package api
