// Package admin serves the management endpoints under /v1 (wire.md §8):
// pairing, projects, ingest keys, tokens, devices, /v1/me and /v1/server.
// Every route is registered through httpd.Handle, so role checks come from
// api.Routes; project scope is checked here.
package admin

import (
	"context"
	"errors"
	"net/http"
	"runtime/debug"
	"slices"
	"strconv"
	"time"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/httpd"
	"github.com/xcc3641/hachi/pkg/api"
)

// Options configure the handlers.
type Options struct {
	Version    string // GET /v1/server; default from build info
	Commit     string // default vcs.revision from build info
	TZ         string // default query time zone; default Asia/Tokyo
	PublicHost string // host in DSNs (sentry.example.com); "" = the request's Host
	Now        func() time.Time
}

// API holds the management handlers.
type API struct {
	svc *auth.Service
	opt Options
}

// New builds the handlers on svc.
func New(svc *auth.Service, opt Options) *API {
	if opt.TZ == "" {
		opt.TZ = "Asia/Tokyo"
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		if opt.Version == "" && bi.Main.Version != "" {
			opt.Version = bi.Main.Version
		}
		for _, s := range bi.Settings {
			if s.Key == "vcs.revision" && opt.Commit == "" {
				opt.Commit = s.Value[:min(7, len(s.Value))]
			}
		}
	}
	if opt.Version == "" {
		opt.Version = "dev"
	}
	return &API{svc: svc, opt: opt}
}

// Register adds every management route to mux.
func (a *API) Register(mux *http.ServeMux) {
	h := func(method, path string, f http.HandlerFunc) {
		httpd.HandleFunc(mux, a.svc, httpd.Route(method, path), f)
	}
	const (
		get, post, patch, del = http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodDelete
	)
	h(post, api.PathPair, a.pair)
	h(post, api.PathPairCodes, a.createPairCode)
	h(get, api.PathMe, a.me)
	h(get, api.PathServer, a.server)
	h(get, api.PathProjects, a.listProjects)
	h(post, api.PathProjects, a.createProject)
	h(get, api.PathProject, a.getProject)
	h(patch, api.PathProject, a.updateProject)
	h(get, api.PathProjectIcon, a.projectIcon)
	h(get, api.PathKeys, a.listKeys)
	h(post, api.PathKeys, a.createKey)
	h(patch, api.PathKey, a.updateKey)
	h(get, api.PathTokens, a.listTokens)
	h(post, api.PathTokens, a.createToken)
	h(del, api.PathToken, a.revokeToken)
	h(get, api.PathDevices, a.listDevices)
	h(patch, api.PathDevice, a.renameDevice)
	h(del, api.PathDevice, a.revokeDevice)
}

func (a *API) serverInfo() api.ServerInfo {
	return api.ServerInfo{Version: a.opt.Version, Commit: a.opt.Commit, TimeMs: a.opt.Now().UnixMilli(), TZ: a.opt.TZ}
}

func (a *API) host(r *http.Request) string {
	if a.opt.PublicHost != "" {
		return a.opt.PublicHost
	}
	return r.Host
}

// principal is always present behind httpd.Handle on token routes.
func principal(r *http.Request) auth.Principal {
	p, _ := httpd.PrincipalFrom(r.Context())
	return p
}

// within reports whether a resource scoped to ids (nil = all projects) is
// fully inside p's scope.
func within(p auth.Principal, ids []int64) bool {
	if p.AllProjects() {
		return true
	}
	if ids == nil {
		return false
	}
	for _, id := range ids {
		if !p.CanProject(id) {
			return false
		}
	}
	return true
}

var errOutOfScope = api.Errorf(api.CodeForbidden, "outside this token's project scope")

// scope resolves the project slugs of a new credential. Empty means the
// creator's own scope; a project-scoped creator cannot grant more than it has.
func (a *API) scope(ctx context.Context, p auth.Principal, slugs []string) ([]int64, error) {
	ids, err := a.svc.ProjectIDs(ctx, slugs)
	if err != nil {
		return nil, err
	}
	if ids == nil {
		return slices.Clone(p.ProjectIDs), nil
	}
	if !within(p, ids) {
		return nil, errOutOfScope
	}
	return ids, nil
}

func (a *API) slugs(ctx context.Context, ids []int64) []string {
	if ids == nil {
		return nil
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if p, err := a.svc.ResolveProject(ctx, strconv.FormatInt(id, 10)); err == nil {
			out = append(out, p.Slug)
		}
	}
	slices.Sort(out)
	return out
}

func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		httpd.WriteError(w, http.StatusBadRequest, string(api.CodeInvalidRequest), "id must be a positive integer")
		return 0, false
	}
	return id, true
}

// --- pairing ---

func (a *API) pair(w http.ResponseWriter, r *http.Request) {
	if retry, blocked := a.svc.AuthBlocked(r); blocked {
		httpd.WriteRateLimited(w, retry)
		return
	}
	if retry, ok := a.svc.AllowPair(); !ok {
		httpd.WriteRateLimited(w, retry)
		return
	}
	var req api.PairRequest
	if !httpd.ReadJSON(w, r, &req) {
		return
	}
	res, err := a.svc.RedeemPairCode(r.Context(), req.Code, req.DeviceName)
	if err != nil {
		if errors.Is(err, auth.ErrPairCode) {
			a.svc.AuthFailed(r)
		}
		httpd.WriteAPIError(w, r, err)
		return
	}
	httpd.WriteJSON(w, http.StatusOK, api.PairResponse{Token: res.Token, Device: res.Device.Device, Server: a.serverInfo()})
}

func (a *API) createPairCode(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	var req api.PairCodeCreate
	if !httpd.ReadJSON(w, r, &req) {
		return
	}
	ids, err := a.scope(r.Context(), p, req.Projects)
	if err != nil {
		httpd.WriteAPIError(w, r, err)
		return
	}
	code, exp, err := a.svc.CreatePairCode(r.Context(), p.Actor(), req.Role, ids, req.DeviceName)
	if err != nil {
		httpd.WriteAPIError(w, r, err)
		return
	}
	httpd.WriteJSON(w, http.StatusCreated, api.PairCode{Code: code, Role: req.Role, Projects: a.slugs(r.Context(), ids),
		ExpiresMs: exp.UnixMilli()})
}

// --- me, server ---

func (a *API) me(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	httpd.WriteJSON(w, http.StatusOK, api.Me{Kind: p.Kind, ID: p.TokenID, Name: p.Name, Role: p.Role,
		Projects: a.slugs(r.Context(), p.ProjectIDs)})
}

func (a *API) server(w http.ResponseWriter, r *http.Request) {
	httpd.WriteJSON(w, http.StatusOK, a.serverInfo())
}

// --- projects ---

func (a *API) listProjects(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	all, err := a.svc.ListProjects(r.Context())
	if err != nil {
		httpd.WriteAPIError(w, r, err)
		return
	}
	out := api.ProjectListResponse{Projects: []api.Project{}}
	for _, pr := range all {
		if p.CanProject(pr.ID) {
			out.Projects = append(out.Projects, auth.WithDSN(a.host(r), pr))
		}
	}
	httpd.WriteJSON(w, http.StatusOK, out)
}

func (a *API) createProject(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if !p.AllProjects() {
		httpd.WriteAPIError(w, r, api.Errorf(api.CodeForbidden, "project-scoped tokens cannot create projects"))
		return
	}
	var req api.ProjectCreate
	if !httpd.ReadJSON(w, r, &req) {
		return
	}
	pr, err := a.svc.CreateProject(r.Context(), p.Actor(), req)
	if err != nil {
		httpd.WriteAPIError(w, r, err)
		return
	}
	httpd.WriteJSON(w, http.StatusCreated, auth.WithDSN(a.host(r), pr))
}

// projectInScope loads the {project} of the path and checks scope.
func (a *API) projectInScope(w http.ResponseWriter, r *http.Request) (api.Project, bool) {
	pr, err := a.svc.GetProject(r.Context(), r.PathValue("project"))
	if err == nil {
		err = httpd.RequireProject(r.Context(), pr.ID)
	}
	if err != nil {
		httpd.WriteAPIError(w, r, err)
		return api.Project{}, false
	}
	return pr, true
}

func (a *API) getProject(w http.ResponseWriter, r *http.Request) {
	if pr, ok := a.projectInScope(w, r); ok {
		httpd.WriteJSON(w, http.StatusOK, auth.WithDSN(a.host(r), pr))
	}
}

func (a *API) updateProject(w http.ResponseWriter, r *http.Request) {
	pr, ok := a.projectInScope(w, r)
	if !ok {
		return
	}
	var patch api.ProjectPatch
	if !httpd.ReadJSON(w, r, &patch) {
		return
	}
	pr, err := a.svc.UpdateProject(r.Context(), principal(r).Actor(), strconv.FormatInt(pr.ID, 10), patch)
	if err != nil {
		httpd.WriteAPIError(w, r, err)
		return
	}
	httpd.WriteJSON(w, http.StatusOK, auth.WithDSN(a.host(r), pr))
}

// projectIcon serves the project's icon. The ETag is its version; a
// request naming that version (?v=, as Project.Icon gives it) may be kept
// for good, any other is revalidated.
func (a *API) projectIcon(w http.ResponseWriter, r *http.Request) {
	pr, ok := a.projectInScope(w, r)
	if !ok {
		return
	}
	icon, err := a.svc.ProjectIcon(r.Context(), pr.ID)
	if err != nil {
		httpd.WriteAPIError(w, r, err)
		return
	}
	h := w.Header()
	h.Set("ETag", `"`+icon.SHA+`"`)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	if r.URL.Query().Get("v") == icon.SHA {
		h.Set("Cache-Control", "private, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "private, no-cache")
	}
	if inm := r.Header.Get("If-None-Match"); inm != "" && inm == `"`+icon.SHA+`"` {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Type", icon.Type)
	h.Set("Content-Length", strconv.Itoa(len(icon.Data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(icon.Data)
}

// --- ingest keys ---

func (a *API) listKeys(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	var req api.KeyListRequest
	if err := api.DecodeQuery(r.URL.Query(), &req); err != nil {
		httpd.WriteAPIError(w, r, err)
		return
	}
	if req.Project != "" {
		pr, err := a.svc.ResolveProject(r.Context(), req.Project)
		if err == nil {
			err = httpd.RequireProject(r.Context(), pr.ID)
		}
		if err != nil {
			httpd.WriteAPIError(w, r, err)
			return
		}
	}
	kind := req.Kind
	switch kind {
	case "":
		kind = auth.KeyAnalytics
	case "all":
		kind = ""
	case auth.KeyAnalytics, auth.KeySentry, auth.KeyUmami:
	default:
		httpd.WriteAPIError(w, r, api.Errorf(api.CodeInvalidRequest, "kind must be analytics, sentry, umami or all"))
		return
	}
	keys, err := a.svc.ListKeys(r.Context(), req.Project, kind)
	if err != nil {
		httpd.WriteAPIError(w, r, err)
		return
	}
	out := api.KeyListResponse{Keys: []api.IngestKey{}}
	for _, k := range keys {
		if p.CanProject(k.ProjectID) {
			out.Keys = append(out.Keys, k.API())
		}
	}
	httpd.WriteJSON(w, http.StatusOK, out)
}

func (a *API) createKey(w http.ResponseWriter, r *http.Request) {
	var req api.KeyCreate
	if !httpd.ReadJSON(w, r, &req) {
		return
	}
	pr, err := a.svc.ResolveProject(r.Context(), req.Project)
	if err == nil {
		err = httpd.RequireProject(r.Context(), pr.ID)
	}
	if err != nil {
		httpd.WriteAPIError(w, r, err)
		return
	}
	k, err := a.svc.CreateIngestKey(r.Context(), principal(r).Actor(), strconv.FormatInt(pr.ID, 10), auth.KeyAnalytics, req.Name)
	if err != nil {
		httpd.WriteAPIError(w, r, err)
		return
	}
	httpd.WriteJSON(w, http.StatusCreated, k.API())
}

func (a *API) updateKey(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	k, err := a.svc.GetKey(r.Context(), id)
	if err == nil {
		err = httpd.RequireProject(r.Context(), k.ProjectID)
	}
	if err != nil {
		httpd.WriteAPIError(w, r, err)
		return
	}
	var patch api.KeyPatch
	if !httpd.ReadJSON(w, r, &patch) {
		return
	}
	k, err = a.svc.UpdateKey(r.Context(), principal(r).Actor(), id, patch)
	if err != nil {
		httpd.WriteAPIError(w, r, err)
		return
	}
	httpd.WriteJSON(w, http.StatusOK, k.API())
}

// --- tokens ---

func (a *API) listTokens(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	ts, err := a.svc.ListTokens(r.Context(), false)
	if err != nil {
		httpd.WriteAPIError(w, r, err)
		return
	}
	out := api.TokenListResponse{Tokens: []api.Token{}}
	for _, t := range ts {
		if within(p, t.ProjectIDs) {
			out.Tokens = append(out.Tokens, t.Token)
		}
	}
	httpd.WriteJSON(w, http.StatusOK, out)
}

func (a *API) createToken(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	var req api.TokenCreate
	if !httpd.ReadJSON(w, r, &req) {
		return
	}
	ids, err := a.scope(r.Context(), p, req.Projects)
	if err != nil {
		httpd.WriteAPIError(w, r, err)
		return
	}
	req.Projects = a.slugs(r.Context(), ids)
	created, err := a.svc.CreateToken(r.Context(), p.Actor(), req)
	if err != nil {
		httpd.WriteAPIError(w, r, err)
		return
	}
	httpd.WriteJSON(w, http.StatusCreated, created)
}

func (a *API) revokeToken(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	p := principal(r)
	t, err := a.svc.GetToken(r.Context(), id)
	if err == nil && !within(p, t.ProjectIDs) {
		err = errOutOfScope
	}
	if err == nil {
		t, err = a.svc.RevokeToken(r.Context(), p.Actor(), id)
	}
	if err != nil {
		httpd.WriteAPIError(w, r, err)
		return
	}
	httpd.WriteJSON(w, http.StatusOK, t.Token)
}

// --- devices ---

func current(p auth.Principal, d auth.DeviceInfo) api.Device {
	dev := d.Device
	dev.Current = p.Kind == api.TokenDevice && p.TokenID == d.ID
	return dev
}

func (a *API) listDevices(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	ds, err := a.svc.ListDevices(r.Context(), false)
	if err != nil {
		httpd.WriteAPIError(w, r, err)
		return
	}
	out := api.DeviceListResponse{Devices: []api.Device{}}
	for _, d := range ds {
		if within(p, d.ProjectIDs) {
			out.Devices = append(out.Devices, current(p, d))
		}
	}
	httpd.WriteJSON(w, http.StatusOK, out)
}

func (a *API) deviceInScope(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, ok := pathID(w, r)
	if !ok {
		return 0, false
	}
	d, err := a.svc.GetDevice(r.Context(), id)
	if err == nil && !within(principal(r), d.ProjectIDs) {
		err = errOutOfScope
	}
	if err != nil {
		httpd.WriteAPIError(w, r, err)
		return 0, false
	}
	return id, true
}

func (a *API) renameDevice(w http.ResponseWriter, r *http.Request) {
	id, ok := a.deviceInScope(w, r)
	if !ok {
		return
	}
	var req api.DevicePatch
	if !httpd.ReadJSON(w, r, &req) {
		return
	}
	p := principal(r)
	d, err := a.svc.RenameDevice(r.Context(), p.Actor(), id, req.Name)
	if err != nil {
		httpd.WriteAPIError(w, r, err)
		return
	}
	httpd.WriteJSON(w, http.StatusOK, current(p, d))
}

func (a *API) revokeDevice(w http.ResponseWriter, r *http.Request) {
	id, ok := a.deviceInScope(w, r)
	if !ok {
		return
	}
	p := principal(r)
	d, err := a.svc.RevokeDevice(r.Context(), p.Actor(), id)
	if err != nil {
		httpd.WriteAPIError(w, r, err)
		return
	}
	httpd.WriteJSON(w, http.StatusOK, current(p, d))
}
