package alert

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/httpd"
	"github.com/xcc3641/hachi/pkg/api"
)

// ProjectResolver turns project slugs (or ids) into ids; *auth.Service.
type ProjectResolver interface {
	ProjectIDs(ctx context.Context, refs []string) ([]int64, error)
}

// API serves GET/POST/PATCH/DELETE /v1/alert-rules (admin).
type API struct {
	Store     *Store
	Projects  ProjectResolver
	Auth      httpd.Authenticator
	OnChange  func()   // the dispatcher's Invalidate
	AllowHTTP []string // extra plain-http hosts (HACHI_ALERT_ALLOW_HTTP_HOSTS)
}

// Limits of a rule.
const (
	maxName        = 200
	maxCooldown    = 7 * 24 * time.Hour
	minSpikeWindow = 10 * time.Second
	maxSpikeWindow = 7 * 24 * time.Hour
)

// Register adds the four routes to mux.
func (a *API) Register(mux *http.ServeMux) {
	httpd.HandleFunc(mux, a.Auth, httpd.Route(http.MethodGet, api.PathAlertRules), a.list)
	httpd.HandleFunc(mux, a.Auth, httpd.Route(http.MethodPost, api.PathAlertRules), a.create)
	httpd.HandleFunc(mux, a.Auth, httpd.Route(http.MethodPatch, api.PathAlertRule), a.patch)
	httpd.HandleFunc(mux, a.Auth, httpd.Route(http.MethodDelete, api.PathAlertRule), a.del)
}

func invalid(format string, args ...any) error {
	return api.Errorf(api.CodeInvalidRequest, format, args...)
}

func principal(r *http.Request) auth.Principal {
	p, _ := httpd.PrincipalFrom(r.Context())
	return p
}

// visible: a project-scoped admin sees only rules limited to its projects;
// rules for all projects need an all-projects token.
func visible(p auth.Principal, r Rule) bool {
	if p.AllProjects() {
		return true
	}
	if r.ProjectIDs == nil {
		return false
	}
	for _, id := range r.ProjectIDs {
		if !p.CanProject(id) {
			return false
		}
	}
	return true
}

// ToAPI is the wire form; the webhook URL is masked to its host.
func ToAPI(r Rule, slugs map[int64]string) api.AlertRule {
	out := api.AlertRule{
		ID: r.ID, Name: r.Name, Enabled: r.Enabled, Trigger: r.Trigger, MinLevel: r.MinLevel,
		Environments: r.Environments, CooldownMs: r.Cooldown.Milliseconds(), WebhookURL: MaskURL(r.WebhookURL),
		Format: r.Format, CreatedMs: r.CreatedAt.UnixMilli(),
	}
	if r.Trigger == api.TriggerSpike {
		out.SpikeThreshold, out.SpikeWindowMs = r.SpikeThreshold, r.SpikeWindow.Milliseconds()
	}
	for _, id := range r.ProjectIDs {
		if s, ok := slugs[id]; ok {
			out.Projects = append(out.Projects, s)
		} else {
			out.Projects = append(out.Projects, strconv.FormatInt(id, 10))
		}
	}
	if !r.LastFiredAt.IsZero() {
		out.LastFiredMs = r.LastFiredAt.UnixMilli()
	}
	return out
}

// Validate normalises r in place and reports the first problem.
func Validate(r *Rule, allowHTTP []string) error {
	r.Name = strings.TrimSpace(r.Name)
	if r.Name == "" || len([]rune(r.Name)) > maxName {
		return invalid("name must be 1–%d characters", maxName)
	}
	switch r.Trigger {
	case api.TriggerNewIssue, api.TriggerRegressed, api.TriggerNewOrRegressed, api.TriggerSpike:
	default:
		return invalid("trigger must be new_issue, regressed, new_or_regressed or spike")
	}
	if r.Format == "" {
		r.Format = api.WebhookJSON
	}
	if r.Format != api.WebhookJSON && r.Format != api.WebhookDiscord {
		return invalid("format must be json or discord")
	}
	r.WebhookURL = strings.TrimSpace(r.WebhookURL)
	if err := CheckWebhookURL(r.WebhookURL, allowHTTP); err != nil {
		return invalid("%s", err.Error())
	}
	if r.MinLevel != "" && !ValidLevel(r.MinLevel) {
		return invalid("min_level must be fatal, error, warning, info or debug")
	}
	if len(r.Environments) == 0 {
		r.Environments = nil
	}
	for _, e := range r.Environments {
		if strings.TrimSpace(e) == "" {
			return invalid("environments must not contain empty names")
		}
	}
	if r.Cooldown < 0 || r.Cooldown > maxCooldown {
		return invalid("cooldown_ms must be 0–%d", maxCooldown.Milliseconds())
	}
	if r.Trigger == api.TriggerSpike {
		if r.SpikeThreshold <= 0 {
			return invalid("spike rules need spike_threshold ≥ 1")
		}
		if r.SpikeWindow < minSpikeWindow || r.SpikeWindow > maxSpikeWindow {
			return invalid("spike_window_ms must be %d–%d", minSpikeWindow.Milliseconds(), maxSpikeWindow.Milliseconds())
		}
	} else {
		r.SpikeThreshold, r.SpikeWindow = 0, 0
	}
	return nil
}

// scope resolves project refs and checks them against the caller.
func (a *API) scope(ctx context.Context, p auth.Principal, refs []string) ([]int64, error) {
	if len(refs) == 0 {
		if !p.AllProjects() {
			return nil, api.Errorf(api.CodeForbidden, "a project-scoped token must list projects")
		}
		return nil, nil
	}
	ids, err := a.Projects.ProjectIDs(ctx, refs)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if !p.CanProject(id) {
			return nil, api.Errorf(api.CodeForbidden, "project %d is outside this token's scope", id)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

func (a *API) changed() {
	if a.OnChange != nil {
		a.OnChange()
	}
}

func (a *API) write(w http.ResponseWriter, r *http.Request, status int, rule Rule) {
	slugs, err := a.Store.ProjectSlugs(r.Context())
	if err != nil {
		httpd.WriteAPIError(w, r, err)
		return
	}
	httpd.WriteJSON(w, status, ToAPI(rule, slugs))
}

func (a *API) list(w http.ResponseWriter, r *http.Request) {
	rules, err := a.Store.Rules(r.Context())
	if err != nil {
		httpd.WriteAPIError(w, r, err)
		return
	}
	slugs, err := a.Store.ProjectSlugs(r.Context())
	if err != nil {
		httpd.WriteAPIError(w, r, err)
		return
	}
	p := principal(r)
	out := api.AlertRuleListResponse{Rules: []api.AlertRule{}}
	for _, rule := range rules {
		if visible(p, rule) {
			out.Rules = append(out.Rules, ToAPI(rule, slugs))
		}
	}
	httpd.WriteJSON(w, http.StatusOK, out)
}

func (a *API) create(w http.ResponseWriter, r *http.Request) {
	var in api.AlertRuleCreate
	if !httpd.ReadJSON(w, r, &in) {
		return
	}
	p := principal(r)
	rule := Rule{
		Name: in.Name, Enabled: in.Enabled, Trigger: in.Trigger, MinLevel: in.MinLevel, Environments: in.Environments,
		SpikeThreshold: in.SpikeThreshold, SpikeWindow: time.Duration(in.SpikeWindowMs) * time.Millisecond,
		Cooldown: time.Duration(in.CooldownMs) * time.Millisecond, WebhookURL: in.WebhookURL, Format: in.Format,
	}
	if in.CooldownMs == 0 {
		rule.Cooldown = DefaultCooldown
	}
	err := Validate(&rule, a.AllowHTTP)
	if err == nil {
		rule.ProjectIDs, err = a.scope(r.Context(), p, in.Projects)
	}
	if err == nil {
		rule, err = a.Store.Create(r.Context(), rule, p.Actor())
	}
	if err != nil {
		httpd.WriteAPIError(w, r, err)
		return
	}
	a.changed()
	a.write(w, r, http.StatusCreated, rule)
}

func ruleID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, invalid("bad rule id")
	}
	return id, nil
}

func notFound(err error) error {
	if errors.Is(err, ErrNotFound) {
		return api.Errorf(api.CodeNotFound, "no such alert rule")
	}
	return err
}

func (a *API) patch(w http.ResponseWriter, r *http.Request) {
	id, err := ruleID(r)
	if err != nil {
		httpd.WriteAPIError(w, r, err)
		return
	}
	var in api.AlertRulePatch
	if !httpd.ReadJSON(w, r, &in) {
		return
	}
	p := principal(r)
	var ids []int64
	if in.Projects != nil {
		if ids, err = a.scope(r.Context(), p, *in.Projects); err != nil {
			httpd.WriteAPIError(w, r, err)
			return
		}
	}
	rule, err := a.Store.Update(r.Context(), id, func(rule *Rule) error {
		if !visible(p, *rule) {
			return ErrNotFound
		}
		ApplyPatch(rule, in)
		if in.Projects != nil {
			rule.ProjectIDs = ids
		}
		return Validate(rule, a.AllowHTTP)
	}, p.Actor())
	if err != nil {
		httpd.WriteAPIError(w, r, notFound(err))
		return
	}
	a.changed()
	a.write(w, r, http.StatusOK, rule)
}

// ApplyPatch copies the given fields of in onto r.
func ApplyPatch(r *Rule, in api.AlertRulePatch) {
	if in.Name != nil {
		r.Name = *in.Name
	}
	if in.Enabled != nil {
		r.Enabled = *in.Enabled
	}
	if in.Trigger != nil {
		r.Trigger = *in.Trigger
	}
	if in.MinLevel != nil {
		r.MinLevel = *in.MinLevel
	}
	if in.Environments != nil {
		r.Environments = *in.Environments
	}
	if in.SpikeThreshold != nil {
		r.SpikeThreshold = *in.SpikeThreshold
	}
	if in.SpikeWindowMs != nil {
		r.SpikeWindow = time.Duration(*in.SpikeWindowMs) * time.Millisecond
	}
	if in.CooldownMs != nil {
		r.Cooldown = time.Duration(*in.CooldownMs) * time.Millisecond
	}
	if in.WebhookURL != nil {
		r.WebhookURL = *in.WebhookURL
	}
	if in.Format != nil {
		r.Format = *in.Format
	}
}

func (a *API) del(w http.ResponseWriter, r *http.Request) {
	id, err := ruleID(r)
	if err == nil {
		var rule Rule
		if rule, err = a.Store.Rule(r.Context(), id); err == nil && !visible(principal(r), rule) {
			err = ErrNotFound
		}
	}
	if err == nil {
		err = a.Store.Delete(r.Context(), id, principal(r).Actor())
	}
	if err != nil {
		httpd.WriteAPIError(w, r, notFound(err))
		return
	}
	a.changed()
	w.WriteHeader(http.StatusNoContent)
}
