// Package client is the Go HTTP client of hachi's /v1 API, used by the CLI
// and the console. Standard library only. Every method maps to one endpoint
// of docs/wire.md; errors are *api.Error.
package client

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
)

// Defaults.
const (
	DefaultTimeout  = 60 * time.Second // above the 30 s SQL limit
	GzipRequestMin  = 4 << 10          // request bodies at least this big are gzipped
	maxErrorBody    = 64 << 10
	maxResponseBody = 256 << 20
)

// Options tune a Client. The zero value is fine.
type Options struct {
	HTTPClient *http.Client  // default: a new client with Timeout
	Timeout    time.Duration // per request; default DefaultTimeout; ignored when HTTPClient is set
	UserAgent  string        // default "hachi-go-client"
	// NoGzipRequests sends request bodies uncompressed.
	NoGzipRequests bool
}

// Client talks to one hachi server with one token. Safe for concurrent use.
type Client struct {
	base  string
	token string
	hc    *http.Client
	ua    string
	gzip  bool
}

// New returns a client for baseURL (e.g. "https://hachi.example.com") with
// a device or CLI token. token may be empty for Pair.
func New(baseURL, token string, opts Options) *Client {
	hc := opts.HTTPClient
	if hc == nil {
		t := opts.Timeout
		if t == 0 {
			t = DefaultTimeout
		}
		hc = &http.Client{Timeout: t}
	}
	ua := opts.UserAgent
	if ua == "" {
		ua = "hachi-go-client"
	}
	return &Client{
		base:  strings.TrimRight(baseURL, "/"),
		token: token,
		hc:    hc,
		ua:    ua,
		gzip:  !opts.NoGzipRequests,
	}
}

// IssueDeepLink is api.IssueDeepLink, here for callers that only import client.
func IssueDeepLink(shortID string) string { return api.IssueDeepLink(shortID) }

// --- transport ---

type request struct {
	method      string
	path        string // already expanded
	query       url.Values
	body        []byte // nil = no body
	contentType string
	token       string // overrides c.token; "-" = no Authorization
	header      http.Header
}

// do sends req and decodes a 2xx JSON body into out (nil = discard). Non-2xx
// responses become *api.Error.
func (c *Client) do(ctx context.Context, req request, out any) error {
	resp, err := c.send(ctx, req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := readBody(resp, maxResponseBody)
	if err != nil {
		return err
	}
	if out == nil || len(body) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("hachi: decode %s %s response: %w", req.method, req.path, err)
	}
	return nil
}

// send performs the request and returns a 2xx response with its body open,
// or an error (*api.Error for non-2xx).
func (c *Client) send(ctx context.Context, req request) (*http.Response, error) {
	u := c.base + req.path
	if len(req.query) > 0 {
		u += "?" + req.query.Encode()
	}
	var body io.Reader
	gzipped := false
	if req.body != nil {
		b := req.body
		if c.gzip && len(b) >= GzipRequestMin {
			b = gzipBytes(b)
			gzipped = true
		}
		body = bytes.NewReader(b)
	}
	hr, err := http.NewRequestWithContext(ctx, req.method, u, body)
	if err != nil {
		return nil, err
	}
	for k, vs := range req.header {
		hr.Header[k] = vs
	}
	if req.body != nil {
		ct := req.contentType
		if ct == "" {
			ct = api.ContentTypeJSON
		}
		hr.Header.Set("Content-Type", ct)
	}
	if gzipped {
		hr.Header.Set("Content-Encoding", "gzip")
	}
	hr.Header.Set("Accept", api.ContentTypeJSON)
	hr.Header.Set("Accept-Encoding", "gzip") // set explicitly, so we decode ourselves
	hr.Header.Set("User-Agent", c.ua)
	tok := c.token
	if req.token != "" {
		tok = req.token
	}
	if tok != "" && tok != "-" {
		hr.Header.Set("Authorization", api.AuthorizationPrefix+tok)
	}
	resp, err := c.hc.Do(hr)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 == 2 {
		if err := ungzipResponse(resp); err != nil {
			resp.Body.Close()
			return nil, err
		}
		return resp, nil
	}
	defer resp.Body.Close()
	return nil, decodeError(resp)
}

func gzipBytes(b []byte) []byte {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write(b)
	_ = zw.Close()
	return buf.Bytes()
}

func ungzipResponse(resp *http.Response) error {
	if !strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") {
		return nil
	}
	zr, err := gzip.NewReader(resp.Body)
	if err != nil {
		return fmt.Errorf("hachi: gzip response: %w", err)
	}
	resp.Body = struct {
		io.Reader
		io.Closer
	}{zr, resp.Body}
	resp.Header.Del("Content-Encoding")
	resp.Header.Del("Content-Length")
	return nil
}

func readBody(resp *http.Response, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("hachi: response over %d bytes", limit)
	}
	return b, nil
}

// decodeError turns a non-2xx response into *api.Error. A response without
// X-Hachi: 1 or without a hachi error body is marked Edge and gets a code
// derived from the status.
func decodeError(resp *http.Response) error {
	e := &api.Error{Status: resp.StatusCode}
	if ra := resp.Header.Get(api.HeaderRetryAfter); ra != "" {
		if s, err := strconv.Atoi(ra); err == nil && s >= 0 {
			e.RetryAfter = time.Duration(s) * time.Second
		}
	}
	origin := resp.Header.Get(api.HeaderHachi) == api.HachiHeaderValue
	var raw []byte
	if err := ungzipResponse(resp); err == nil {
		raw, _ = readBody(resp, maxErrorBody)
	}
	var er api.ErrorResponse
	if origin && json.Unmarshal(raw, &er) == nil && er.Error != nil && er.Error.Code != "" {
		e.Code = er.Error.Code
		e.Message = er.Error.Message
		return e
	}
	e.Edge = !origin
	e.Code = api.CodeForStatus(resp.StatusCode)
	snippet := strings.TrimSpace(string(raw))
	if len(snippet) > 200 {
		snippet = snippet[:200]
	}
	e.Message = fmt.Sprintf("HTTP %d without a hachi error body", resp.StatusCode)
	if snippet != "" {
		e.Message += ": " + snippet
	}
	return e
}

func doJSON[T any](c *Client, ctx context.Context, r request) (*T, error) {
	var out T
	if err := c.do(ctx, r, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// getJSON sends a GET with q (a flat request struct, or nil) as the query.
func getJSON[T any](c *Client, ctx context.Context, path string, q any) (*T, error) {
	r := request{method: http.MethodGet, path: path}
	if q != nil {
		r.query = api.EncodeQuery(q)
	}
	return doJSON[T](c, ctx, r)
}

func sendJSON[T any](c *Client, ctx context.Context, method, path string, in any) (*T, error) {
	b, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	return doJSON[T](c, ctx, request{method: method, path: path, body: b})
}

// --- /v1/batch ---

// BatchRequest is one /v1/batch call. Key is the ingest key (hk_pub_…),
// used instead of the client token.
type BatchRequest struct {
	Key      string
	BatchID  string // UUID of the segment
	SentAtMs int64  // 0 = now
	Records  []api.Record
	// Body, when set, is sent as-is instead of encoding Records (NDJSON,
	// uncompressed; the client gzips it).
	Body []byte
}

// Batch sends analytics records. It always gzips the body.
func (c *Client) Batch(ctx context.Context, br BatchRequest) (*api.BatchResponse, error) {
	body := br.Body
	if body == nil {
		var err error
		if body, err = api.EncodeBatch(br.Records); err != nil {
			return nil, err
		}
	}
	sent := br.SentAtMs
	if sent == 0 {
		sent = time.Now().UnixMilli()
	}
	h := http.Header{}
	h.Set(api.HeaderBatchID, br.BatchID)
	h.Set(api.HeaderSentAt, strconv.FormatInt(sent, 10))
	h.Set("Content-Encoding", "gzip")
	key := br.Key
	if key == "" {
		key = "-"
	}
	// Gzip here (not in send) so small batches are compressed too.
	nc := *c
	nc.gzip = false
	return doJSON[api.BatchResponse](&nc, ctx, request{
		method: http.MethodPost, path: api.PathBatch, body: gzipBytes(body),
		contentType: api.ContentTypeNDJSON, token: key, header: h,
	})
}

// --- queries ---

func (c *Client) Trends(ctx context.Context, req api.TrendsRequest) (*api.TrendsResponse, error) {
	return sendJSON[api.TrendsResponse](c, ctx, http.MethodPost, api.PathQueryTrends, req)
}

// Web runs the web overview (POST /v1/query/web, added in M7).
func (c *Client) Web(ctx context.Context, req api.WebRequest) (*api.WebResponse, error) {
	return sendJSON[api.WebResponse](c, ctx, http.MethodPost, api.PathQueryWeb, req)
}

func (c *Client) Funnel(ctx context.Context, req api.FunnelRequest) (*api.FunnelResponse, error) {
	return sendJSON[api.FunnelResponse](c, ctx, http.MethodPost, api.PathQueryFunnel, req)
}

func (c *Client) Retention(ctx context.Context, req api.RetentionRequest) (*api.RetentionResponse, error) {
	return sendJSON[api.RetentionResponse](c, ctx, http.MethodPost, api.PathQueryRetention, req)
}

func (c *Client) Events(ctx context.Context, req api.EventsRequest) (*api.EventsResponse, error) {
	return sendJSON[api.EventsResponse](c, ctx, http.MethodPost, api.PathQueryEvents, req)
}

func (c *Client) Persons(ctx context.Context, req api.PersonsRequest) (*api.PersonsResponse, error) {
	return sendJSON[api.PersonsResponse](c, ctx, http.MethodPost, api.PathQueryPersons, req)
}

func (c *Client) Person(ctx context.Context, distinctID string, req api.PersonRequest) (*api.Person, error) {
	return getJSON[api.Person](c, ctx, api.Expand(api.PathPerson, distinctID), req)
}

func (c *Client) PersonTimeline(ctx context.Context, distinctID string, req api.TimelineRequest) (*api.TimelineResponse, error) {
	return getJSON[api.TimelineResponse](c, ctx, api.Expand(api.PathPersonTimeline, distinctID), req)
}

func (c *Client) SQL(ctx context.Context, req api.SQLRequest) (*api.SQLResponse, error) {
	return sendJSON[api.SQLResponse](c, ctx, http.MethodPost, api.PathQuerySQL, req)
}

func (c *Client) CrashFree(ctx context.Context, req api.CrashFreeRequest) (*api.CrashFreeResponse, error) {
	return sendJSON[api.CrashFreeResponse](c, ctx, http.MethodPost, api.PathQueryCrashFree, req)
}

func (c *Client) HomeSummary(ctx context.Context, req api.HomeSummaryRequest) (*api.HomeSummaryResponse, error) {
	return getJSON[api.HomeSummaryResponse](c, ctx, api.PathHomeSummary, req)
}

func (c *Client) EventNames(ctx context.Context, req api.EventNamesRequest) (*api.EventNamesResponse, error) {
	return getJSON[api.EventNamesResponse](c, ctx, api.PathMetaEventNames, req)
}

func (c *Client) PropertyKeys(ctx context.Context, req api.PropertyKeysRequest) (*api.PropertyKeysResponse, error) {
	return getJSON[api.PropertyKeysResponse](c, ctx, api.PathMetaPropKeys, req)
}

// --- crashes ---

func (c *Client) Issues(ctx context.Context, req api.IssueListRequest) (*api.IssueListResponse, error) {
	return getJSON[api.IssueListResponse](c, ctx, api.PathIssues, req)
}

// Issue fetches one issue by numeric id or short ID.
func (c *Client) Issue(ctx context.Context, ref string) (*api.Issue, error) {
	return getJSON[api.Issue](c, ctx, api.Expand(api.PathIssue, ref), nil)
}

func (c *Client) UpdateIssue(ctx context.Context, ref string, p api.IssuePatch) (*api.Issue, error) {
	return sendJSON[api.Issue](c, ctx, http.MethodPatch, api.Expand(api.PathIssue, ref), p)
}

func (c *Client) IssueEvents(ctx context.Context, ref string, req api.IssueEventsRequest) (*api.IssueEventsResponse, error) {
	return getJSON[api.IssueEventsResponse](c, ctx, api.Expand(api.PathIssueEvents, ref), req)
}

func (c *Client) IssueTags(ctx context.Context, ref string, req api.IssueTagsRequest) (*api.IssueTagsResponse, error) {
	return getJSON[api.IssueTagsResponse](c, ctx, api.Expand(api.PathIssueTags, ref), req)
}

func (c *Client) CrashEvent(ctx context.Context, eventID string, req api.CrashEventRequest) (*api.CrashEvent, error) {
	return getJSON[api.CrashEvent](c, ctx, api.Expand(api.PathCrashEvent, eventID), req)
}

// Attachment is the content of GET /v1/attachments/{id}.
type Attachment struct {
	Filename    string
	ContentType string
	Data        []byte
}

func (c *Client) Attachment(ctx context.Context, id int64) (*Attachment, error) {
	resp, err := c.send(ctx, request{method: http.MethodGet, path: api.Expand(api.PathAttachment, strconv.FormatInt(id, 10))})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := readBody(resp, api.MaxAttachmentBytes)
	if err != nil {
		return nil, err
	}
	a := &Attachment{ContentType: resp.Header.Get("Content-Type"), Data: data}
	if cd := resp.Header.Get("Content-Disposition"); cd != "" {
		if _, params, err := mime.ParseMediaType(cd); err == nil {
			a.Filename = params["filename"]
		}
	}
	return a, nil
}

// --- releases and symbols ---

func (c *Client) Releases(ctx context.Context, req api.ReleaseListRequest) (*api.ReleaseListResponse, error) {
	return getJSON[api.ReleaseListResponse](c, ctx, api.PathReleases, req)
}

func (c *Client) DebugFiles(ctx context.Context, req api.DebugFileListRequest) (*api.DebugFileListResponse, error) {
	return getJSON[api.DebugFileListResponse](c, ctx, api.PathDebugFiles, req)
}

// --- admin ---

func (c *Client) Projects(ctx context.Context) (*api.ProjectListResponse, error) {
	return getJSON[api.ProjectListResponse](c, ctx, api.PathProjects, nil)
}

func (c *Client) Project(ctx context.Context, ref string) (*api.Project, error) {
	return getJSON[api.Project](c, ctx, api.Expand(api.PathProject, ref), nil)
}

// ProjectIcon is the content of GET /v1/projects/{project}/icon; version
// is Project.Icon (it makes the response cacheable for good).
func (c *Client) ProjectIcon(ctx context.Context, ref, version string) (*Attachment, error) {
	r := request{method: http.MethodGet, path: api.Expand(api.PathProjectIcon, ref)}
	if version != "" {
		r.query = url.Values{"v": {version}}
	}
	resp, err := c.send(ctx, r)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := readBody(resp, api.MaxProjectIconBytes)
	if err != nil {
		return nil, err
	}
	return &Attachment{ContentType: resp.Header.Get("Content-Type"), Data: data}, nil
}

func (c *Client) CreateProject(ctx context.Context, req api.ProjectCreate) (*api.Project, error) {
	return sendJSON[api.Project](c, ctx, http.MethodPost, api.PathProjects, req)
}

func (c *Client) UpdateProject(ctx context.Context, ref string, p api.ProjectPatch) (*api.Project, error) {
	return sendJSON[api.Project](c, ctx, http.MethodPatch, api.Expand(api.PathProject, ref), p)
}

func (c *Client) Keys(ctx context.Context, req api.KeyListRequest) (*api.KeyListResponse, error) {
	return getJSON[api.KeyListResponse](c, ctx, api.PathKeys, req)
}

func (c *Client) CreateKey(ctx context.Context, req api.KeyCreate) (*api.IngestKey, error) {
	return sendJSON[api.IngestKey](c, ctx, http.MethodPost, api.PathKeys, req)
}

func (c *Client) UpdateKey(ctx context.Context, id int64, p api.KeyPatch) (*api.IngestKey, error) {
	return sendJSON[api.IngestKey](c, ctx, http.MethodPatch, api.Expand(api.PathKey, itoa(id)), p)
}

func (c *Client) Tokens(ctx context.Context) (*api.TokenListResponse, error) {
	return getJSON[api.TokenListResponse](c, ctx, api.PathTokens, nil)
}

func (c *Client) CreateToken(ctx context.Context, req api.TokenCreate) (*api.TokenCreated, error) {
	return sendJSON[api.TokenCreated](c, ctx, http.MethodPost, api.PathTokens, req)
}

// RevokeToken revokes (soft-deletes) a token and returns it with revoked_ms set.
func (c *Client) RevokeToken(ctx context.Context, id int64) (*api.Token, error) {
	return doJSON[api.Token](c, ctx, request{method: http.MethodDelete, path: api.Expand(api.PathToken, itoa(id))})
}

func (c *Client) Devices(ctx context.Context) (*api.DeviceListResponse, error) {
	return getJSON[api.DeviceListResponse](c, ctx, api.PathDevices, nil)
}

func (c *Client) RenameDevice(ctx context.Context, id int64, name string) (*api.Device, error) {
	return sendJSON[api.Device](c, ctx, http.MethodPatch, api.Expand(api.PathDevice, itoa(id)), api.DevicePatch{Name: name})
}

// RevokeDevice revokes a device token and returns the device with revoked_ms set.
func (c *Client) RevokeDevice(ctx context.Context, id int64) (*api.Device, error) {
	return doJSON[api.Device](c, ctx, request{method: http.MethodDelete, path: api.Expand(api.PathDevice, itoa(id))})
}

func (c *Client) CreatePairCode(ctx context.Context, req api.PairCodeCreate) (*api.PairCode, error) {
	return sendJSON[api.PairCode](c, ctx, http.MethodPost, api.PathPairCodes, req)
}

// Pair exchanges a pair code for a device token. It sends no Authorization.
func (c *Client) Pair(ctx context.Context, req api.PairRequest) (*api.PairResponse, error) {
	b, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	return doJSON[api.PairResponse](c, ctx, request{method: http.MethodPost, path: api.PathPair, body: b, token: "-"})
}

func (c *Client) Me(ctx context.Context) (*api.Me, error) {
	return getJSON[api.Me](c, ctx, api.PathMe, nil)
}

func (c *Client) AlertRules(ctx context.Context) (*api.AlertRuleListResponse, error) {
	return getJSON[api.AlertRuleListResponse](c, ctx, api.PathAlertRules, nil)
}

func (c *Client) CreateAlertRule(ctx context.Context, req api.AlertRuleCreate) (*api.AlertRule, error) {
	return sendJSON[api.AlertRule](c, ctx, http.MethodPost, api.PathAlertRules, req)
}

func (c *Client) UpdateAlertRule(ctx context.Context, id int64, p api.AlertRulePatch) (*api.AlertRule, error) {
	return sendJSON[api.AlertRule](c, ctx, http.MethodPatch, api.Expand(api.PathAlertRule, itoa(id)), p)
}

func (c *Client) DeleteAlertRule(ctx context.Context, id int64) error {
	return c.do(ctx, request{method: http.MethodDelete, path: api.Expand(api.PathAlertRule, itoa(id))}, nil)
}

func (c *Client) IngestStats(ctx context.Context, req api.IngestStatsRequest) (*api.IngestStats, error) {
	return getJSON[api.IngestStats](c, ctx, api.PathStatsIngest, req)
}

func (c *Client) Server(ctx context.Context) (*api.ServerInfo, error) {
	return getJSON[api.ServerInfo](c, ctx, api.PathServer, nil)
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// IsCode reports whether err is an *api.Error with this code.
func IsCode(err error, code api.ErrorCode) bool {
	var e *api.Error
	return errors.As(err, &e) && e.Code == code
}
