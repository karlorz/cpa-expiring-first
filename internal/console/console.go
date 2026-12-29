// Package console serves the plugin's read-only status page, the cached snapshot the page
// reloads, and the management routes.
//
// The page is a static resource, reachable in a browser at
// /v0/resource/plugins/expiring-first/status. It reloads its snapshot from the public resource
// /v0/resource/plugins/expiring-first/data; both are GETs that only read state and never start a
// probe. The JSON routes under /v0/management/plugins/expiring-first are guarded by the host's
// management key, and the probe trigger there is the only route that writes anything.
// Configuration stays in CLIProxyAPI's plugin config fields.
package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/karlorz/cpa-expiring-first/internal/live"
	"github.com/karlorz/cpa-expiring-first/internal/probe"
	"github.com/karlorz/cpa-expiring-first/internal/router"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// Route paths. Management and resource requests are both normalized to the plugin-relative
// form before matching, so one set of paths serves every prefix the host uses.
const (
	// PinsPath lists the current pins.
	PinsPath = "/plugins/expiring-first/pins"
	// QuotaPath lists the readings the ranking currently uses, keyed by CPA's credential ID.
	QuotaPath = "/plugins/expiring-first/quota"
	// RefreshPath triggers one probe cycle. The host exposes it on the authenticated
	// management prefix; the public resource prefix is GET-only, so it cannot be reached there.
	RefreshPath = "/plugins/expiring-first/refresh"
	// StatusPath is the plugin-relative path of the browser resource page.
	StatusPath = "/plugins/expiring-first/status"
	// StatusDataPath is the plugin-relative path of the cached snapshot as JSON. It is registered
	// both as a public resource and as a management route.
	StatusDataPath = "/plugins/expiring-first/data"
	// EmbedPath is the plugin-relative embed page, the same combined form without probe chrome.
	EmbedPath = "/plugins/expiring-first/embed"
	// FillFirstPinsPath saves fill_first_pins through the management-key POST.
	FillFirstPinsPath = "/plugins/expiring-first/fill-first-pins"
	// ResourcePath is the host-relative resource route the host resolves to the page.
	ResourcePath = "/status"
	// DataResourcePath is the host-relative resource route the host resolves to the snapshot.
	DataResourcePath = "/data"
	// EmbedResourcePath is the host-relative embed page for a chat-room iframe.
	EmbedResourcePath = "/embed"
	// ResourceURL is the absolute path the page is reachable at in a browser.
	ResourceURL = "/v0/resource/plugins/expiring-first/status"
	// DataURL is the absolute path the page reloads its snapshot from. It is same-origin with
	// the page and needs no management key.
	DataURL = "/v0/resource/plugins/expiring-first/data"
	// EmbedURL is the absolute embed page path.
	EmbedURL = "/v0/resource/plugins/expiring-first/embed"
	// RefreshURL is the absolute management path the page posts to for an on-demand probe. It
	// requires the host's management key. The host mounts plugin management routes under
	// /v0/management only; it does not dispatch plugin-owned routes under /v8/management.
	RefreshURL = "/v0/management/plugins/expiring-first/refresh"
	// FillFirstPinsURL is the absolute management path that saves fill_first_pins.
	FillFirstPinsURL = "/v0/management/plugins/expiring-first/fill-first-pins"
)

// Sources is the read-only view the console renders. main.go implements it over the scheduler,
// the probe worker and the host callbacks. Nothing here writes configuration or starts a probe:
// only Refresh does, and only the management route calls it.
type Sources interface {
	Pins() []router.PinView
	// Quota returns the readings the ranking uses.
	Quota() router.Quota
	// Accounts returns the latest probe outcome per credential.
	Accounts() []probe.Account
	// PickStats returns the per-provider pick counters.
	PickStats() map[string]router.PickStat
	// Candidates returns the credentials the host currently offers, keyed by provider. One call
	// covers every provider, so the page costs the host a single listing.
	Candidates(ctx context.Context) (map[string][]pluginapi.SchedulerAuthCandidate, error)
	// Config describes the active configuration.
	Config() router.Config
	// Live describes the active Live Voice configuration.
	Live() live.Config
	// LiveStats returns Live Voice pick usage recorded by this plugin.
	LiveStats() live.Stats
	// Refresh runs one probe cycle.
	Refresh(ctx context.Context) error
	// SetFillFirstPins replaces fill_first_pins, saves them to fill_first_pins_file, and
	// applies integers on the next probe. It does not change live_auth_ids.
	SetFillFirstPins(pins []router.FillFirstPin) error
	// Enabled reports that the plugin is loaded and its routes are registered. It is not proof
	// that the host routed traffic here, so the page must not present it as active serving.
	Enabled() bool
	// Version is the plugin version.
	Version() string
	// ProbeInterval is the configured probe interval.
	ProbeInterval() time.Duration
	// LastProbeAt is when the last probe cycle published its readings.
	LastProbeAt() time.Time
	// WorkBuddyObservations returns the separate in-memory WorkBuddy Global meter list,
	// including exhausted accounts. It is never shared router quota.
	WorkBuddyObservations() []probe.WorkBuddyObservation
}

// Handler serves the console routes.
type Handler struct {
	sources Sources
	now     func() time.Time
	// refreshMu keeps a manual refresh from overlapping the background cycle.
	refreshMu sync.Mutex
}

// NewHandler returns a handler over sources.
func NewHandler(sources Sources) *Handler {
	return &Handler{sources: sources, now: time.Now}
}

// Routes returns the management routes to register with the host.
func Routes() []pluginapi.ManagementRoute {
	return []pluginapi.ManagementRoute{
		{Method: http.MethodGet, Path: PinsPath, Description: "Current pins: the credential each provider and model route is routed to."},
		{Method: http.MethodGet, Path: QuotaPath, Description: "Quota readings used by the ranking, keyed by CPA's credential ID."},
		{Method: http.MethodGet, Path: StatusDataPath, Description: "Cached console snapshot as JSON. Reads state only and never starts a probe."},
		{Method: http.MethodPost, Path: RefreshPath, Description: "Run one quota probe cycle now. Requires the host management key."},
		{Method: http.MethodPost, Path: FillFirstPinsPath, Description: "Save fill_first_pins. Requires the host management key. Does not change live_auth_ids."},
	}
}

// Resources returns the browser-navigable resource routes to register with the host. Paths are
// relative to /v0/resource/plugins/expiring-first/, so the page is reachable at ResourceURL and
// the snapshot at DataURL. Resource requests are GET-only and unauthenticated, so the snapshot
// route exposes the same view as the page and never triggers a probe.
func Resources() []pluginapi.ResourceRoute {
	return []pluginapi.ResourceRoute{
		{
			Path:        ResourcePath,
			Menu:        "Expiring First",
			Description: "Live Voice pool, weekly-soonest quota windows, routing previews and pick counts for the expiring-first scheduler.",
		},
		{
			Path:        DataResourcePath,
			Description: "Cached expiring-first snapshot as JSON, reloaded by the status page. Never starts a probe.",
		},
		{
			Path:        EmbedResourcePath,
			Description: "Compact combined account form for a chat-room iframe. Hides probe chrome and folded details.",
		},
	}
}

// Handle processes one management or resource request.
func (h *Handler) Handle(ctx context.Context, req pluginapi.ManagementRequest) (pluginapi.ManagementResponse, error) {
	path := normalizePath(req.Path)
	method := strings.ToUpper(strings.TrimSpace(req.Method))
	if method == "" {
		method = http.MethodGet
	}

	switch {
	case path == StatusPath && method == http.MethodGet:
		return h.statusPage(ctx, queryFlag(req, "embed")), nil
	case path == EmbedPath && method == http.MethodGet:
		return h.statusPage(ctx, true), nil
	case path == StatusDataPath && method == http.MethodGet:
		return jsonResponse(http.StatusOK, h.statusView(ctx)), nil
	case path == PinsPath && method == http.MethodGet:
		return jsonResponse(http.StatusOK, h.pinsView()), nil
	case path == QuotaPath && method == http.MethodGet:
		return jsonResponse(http.StatusOK, h.quotaView(ctx)), nil
	case path == RefreshPath && method == http.MethodPost:
		return h.refresh(ctx), nil
	case path == FillFirstPinsPath && method == http.MethodPost:
		return h.saveFillFirstPins(ctx, req.Body), nil
	default:
		return jsonResponse(http.StatusNotFound, map[string]string{"error": "route not found"}), nil
	}
}

// normalizePath maps the host's absolute route back to the plugin-relative path this handler
// switches on, so the management prefix, the resource prefix and the legacy prefix all work. A
// host that dispatches the resource-relative form ("/data", "/status") is handled too.
func normalizePath(path string) string {
	path = strings.TrimSpace(path)
	for _, prefix := range []string{"/v0/management", "/v0/resource"} {
		if strings.HasPrefix(path, prefix) {
			return strings.TrimPrefix(path, prefix)
		}
	}
	switch path {
	case ResourcePath:
		return StatusPath
	case DataResourcePath:
		return StatusDataPath
	case EmbedResourcePath:
		return EmbedPath
	}
	return path
}

func queryFlag(req pluginapi.ManagementRequest, name string) bool {
	for _, value := range req.Query[name] {
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "1", "true", "yes":
			return true
		}
	}
	return false
}

// PinView is the JSON shape of one pin.
type PinView struct {
	Provider     string     `json:"provider"`
	Model        string     `json:"model"`
	AuthID       string     `json:"auth_id"`
	PinnedAt     time.Time  `json:"pinned_at"`
	LastPickedAt time.Time  `json:"last_picked_at"`
	MissingSince *time.Time `json:"missing_since,omitempty"`
}

// QuotaView is the JSON shape of one credential's readings.
type QuotaView struct {
	AuthID    string            `json:"auth_id"`
	Auth      string            `json:"auth"`
	Provider  string            `json:"provider"`
	Group     string            `json:"antigravity_group,omitempty"`
	UpdatedAt time.Time         `json:"updated_at"`
	ProbeAge  string            `json:"probe_age"`
	Windows   []QuotaWindowView `json:"windows"`
	Error     string            `json:"error,omitempty"`
	Stale     bool              `json:"stale"`
	Retained  bool              `json:"retained"`
}

// QuotaWindowView is the JSON shape of one usage window.
type QuotaWindowView struct {
	Name          string     `json:"name"`
	WindowMinutes float64    `json:"window_minutes"`
	UsedPercent   float64    `json:"used_percent"`
	RemainingPct  float64    `json:"remaining_percent"`
	ResetsAt      *time.Time `json:"resets_at,omitempty"`
	ResetIn       string     `json:"reset_in,omitempty"`
	Models        []string   `json:"models,omitempty"`
	Exhausted     bool       `json:"exhausted"`
}

// PreviewView is one routing preview row: what the ranking would pick for a provider and model
// route right now. A preview is not a served request. Routes come from the configured
// preview_models list and from pins, which only exist for traffic the plugin actually routed.
type PreviewView struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	AuthID   string `json:"auth_id"`
	Auth     string `json:"auth"`
	// Ranked reports that fresh quota readings decided this preview, rather than the sticky pin.
	Ranked bool `json:"ranked"`
	// Observed reports that a pin exists for this route, so the plugin routed real traffic here.
	Observed bool          `json:"observed_traffic"`
	Accounts []RankingView `json:"accounts"`
}

// RankingView explains one account's position for a model route.
type RankingView struct {
	Order          int              `json:"order"`
	Auth           string           `json:"auth"`
	Priority       int              `json:"account_priority"`
	ResetAt        *time.Time       `json:"ranking_reset_at,omitempty"`
	ResetIn        string           `json:"ranking_reset_in"`
	FiveHour       string           `json:"five_hour"`
	Weekly         string           `json:"weekly"`
	WeeklyWindow   *QuotaWindowView `json:"weekly_window,omitempty"`
	FiveHourWindow *QuotaWindowView `json:"five_hour_window,omitempty"`
	Reason         string           `json:"reason"`
	Next           bool             `json:"next_pick"`
	LastSelected   bool             `json:"last_selected"`
}

// CombinedAccountView is one row of the compact Codex/Live account list.
type CombinedAccountView struct {
	Order             int              `json:"order"`
	Label             string           `json:"label"`
	AuthID            string           `json:"auth_id"`
	Provider          string           `json:"provider"`
	Role              string           `json:"role"`
	FillFirst         int              `json:"fill_first"`
	FillFirstAssigned bool             `json:"fill_first_assigned"`
	FillFirstOrder    int              `json:"fill_first_order"`
	FirstPriority     bool             `json:"first_priority"`
	Pinned            bool             `json:"pinned"`
	Scope             string           `json:"scope,omitempty"`
	IdentitySuffix    string           `json:"identity_suffix,omitempty"`
	HostState         string           `json:"host_state"`
	Warning           string           `json:"warning,omitempty"`
	PlanType          string           `json:"plan_type,omitempty"`
	WeeklyWindow      *QuotaWindowView `json:"weekly_window,omitempty"`
	FiveHourWindow    *QuotaWindowView `json:"five_hour_window,omitempty"`
	NextLive          bool             `json:"next_live"`
	InUse             bool             `json:"in_use"`
	Selected          bool             `json:"selected"`
	Eligible          bool             `json:"eligible"`
}

// PickCountView is the JSON shape of one provider's pick counters.
type PickCountView struct {
	Provider string `json:"provider"`
	Handled  int64  `json:"handled"`
	Ranked   int64  `json:"ranked"`
}

// StatusView is the JSON payload embedded into the page and returned by the JSON routes.
type StatusView struct {
	Version string `json:"version"`
	// Registered reports that the plugin loaded and registered its routes. It is not evidence
	// that the host routed traffic here; PickCounts is the serving evidence.
	Registered    bool            `json:"registered"`
	Providers     []string        `json:"providers,omitempty"`
	ProbeInterval string          `json:"probe_interval"`
	LastProbeAt   time.Time       `json:"last_probe_at"`
	LiveEnabled   bool            `json:"live_enabled"`
	LivePoolSize  int             `json:"live_pool_size"`
	LiveStrategy  string          `json:"live_strategy"`
	Live          LiveView        `json:"live"`
	Pins          []PinView       `json:"pins"`
	Quota         []QuotaView     `json:"quota"`
	Previews      []PreviewView   `json:"previews"`
	PickCounts    []PickCountView `json:"pick_counts"`
	// Readings counts the accounts with at least one usable window; ProbeOutcomes counts the
	// accounts with a latest probe outcome, which can be higher because a failed probe still
	// reports an outcome.
	Readings      int `json:"readings"`
	ProbeOutcomes int `json:"probe_outcomes"`
	// AccountsSucceeded counts probe outcomes without an error; AccountsFailed counts the rest.
	AccountsSucceeded int `json:"accounts_succeeded"`
	AccountsFailed    int `json:"accounts_failed"`
	// PicksHandled and PicksRanked are totals over PickCounts.
	PicksHandled int64     `json:"picks_handled"`
	PicksRanked  int64     `json:"picks_ranked"`
	GeneratedAt  time.Time `json:"generated_at"`
	// Compact combined-form chips and the single Codex/Live account list.
	SelectedLabel        string                `json:"selected_label,omitempty"`
	FirstPriorityLabel   string                `json:"first_priority_label,omitempty"`
	FirstPriorityWarning string                `json:"first_priority_warning,omitempty"`
	NextLiveLabel        string                `json:"next_live_label,omitempty"`
	Idle                 bool                  `json:"idle"`
	FailClosed           bool                  `json:"fail_closed"`
	CombinedAccounts     []CombinedAccountView `json:"combined_accounts"`
	FillFirstPins        []router.FillFirstPin `json:"fill_first_pins,omitempty"`
	// WorkBuddyGlobal is the separate WorkBuddy Global expiry-first card. Codex combined_accounts
	// never include these rows. Omitted from JSON only when the struct is empty; enabled=false
	// hides the card without extra probing.
	WorkBuddyGlobal WorkBuddyGlobalView `json:"workbuddy_global"`
}

// WorkBuddyGlobalView is the JSON shape of the WorkBuddy Global status card.
type WorkBuddyGlobalView struct {
	Enabled         bool                   `json:"enabled"`
	Eligible        int                    `json:"eligible"`
	Observed        int                    `json:"observed"`
	Exhausted       int                    `json:"exhausted"`
	Stale           int                    `json:"stale"`
	Errors          int                    `json:"errors"`
	PackageName     string                 `json:"package_name,omitempty"`
	PackageFull     string                 `json:"package_full,omitempty"`
	WritePriorities bool                   `json:"write_priorities"`
	NextPick        *WorkBuddyAccountView  `json:"next_pick,omitempty"`
	Accounts        []WorkBuddyAccountView `json:"accounts,omitempty"`
}

// WorkBuddyAccountView is one WorkBuddy Global row on the status page.
type WorkBuddyAccountView struct {
	Order             int                    `json:"order"`
	FillFirst         int                    `json:"fill_first"`
	FillFirstAssigned bool                   `json:"fill_first_assigned"`
	FillFirstOrder    int                    `json:"fill_first_order"`
	AuthID            string                 `json:"auth_id"`
	Label             string                 `json:"label"`
	ShortLabel        string                 `json:"short_label,omitempty"`
	Package           string                 `json:"package"`
	Remain            float64                `json:"remain"`
	Total             float64                `json:"total"`
	RemainingPct      float64                `json:"remaining_percent"`
	ExpiresAt         *time.Time             `json:"expires_at,omitempty"`
	ExpiresIn         string                 `json:"expires_in,omitempty"`
	Packages          []WorkBuddyPackageView `json:"packages"`
	Eligible          bool                   `json:"eligible"`
	Next              bool                   `json:"next_pick"`
	State             string                 `json:"state"`
	Stale             bool                   `json:"stale"`
	StaleReason       string                 `json:"stale_reason,omitempty"`
	FetchError        string                 `json:"fetch_error,omitempty"`
}

// WorkBuddyPackageView is one Remaining-column bar. Remain/Total are the SUM of
// display remain/total for that name in this observation. Display numbers reuse
// packageRemainUsed after the selected pair is complete: Cycle when explicit
// CycleCapacitySize > 0 and CycleCapacityRemain is present, else Capacity when
// CycleCapacitySize is missing or <= 0. Present is false when the name is
// missing, any same-name row is incomplete (including cycle size > 0 with
// missing remain), or none are display-present; missing is distinct from a
// verified empty remain of 0. Bonus Pack is display-only and never a ranking
// target. The ranking package is still remain / remaining_percent on
// WorkBuddyAccountView.
type WorkBuddyPackageView struct {
	Name         string     `json:"name"`
	Remain       float64    `json:"remain"`
	Total        float64    `json:"total"`
	RemainingPct float64    `json:"remaining_percent"`
	Present      bool       `json:"present"`
	DisplayOnly  bool       `json:"display_only"`
	ExpiresAt    *time.Time `json:"expires_at,omitempty"`
}

// LiveView is Codex Live/Realtime pool usage and fill-first scheduling. Weekly and five-hour
// text quota is not Live remaining and is not included here.
type LiveView struct {
	Enabled         bool            `json:"enabled"`
	Source          string          `json:"source,omitempty"`
	FallbackReady   bool            `json:"fallback_order_ready"`
	Strategy        string          `json:"strategy"`
	FailClosed      bool            `json:"fail_closed"`
	PoolSize        int             `json:"pool_size"`
	Picks           int64           `json:"picks"`
	Rejects         int64           `json:"rejects"`
	LastAuthID      string          `json:"last_auth_id,omitempty"`
	LastAt          *time.Time      `json:"last_picked_at,omitempty"`
	InUseAuthID     string          `json:"in_use_auth_id,omitempty"`
	NextAuthID      string          `json:"next_auth_id,omitempty"`
	FillFirstAuthID string          `json:"fill_first_auth_id,omitempty"`
	Skips           []live.Skip     `json:"skips,omitempty"`
	Decisions       []live.Decision `json:"decisions,omitempty"`
	Accounts        []live.PoolRow  `json:"accounts"`
}

func (h *Handler) pinsView() []PinView {
	pins := h.sources.Pins()
	views := make([]PinView, 0, len(pins))
	for _, pin := range pins {
		view := PinView{
			Provider:     pin.Provider,
			Model:        pin.Model,
			AuthID:       pin.AuthID,
			PinnedAt:     pin.PinnedAt.UTC(),
			LastPickedAt: pin.LastPickedAt.UTC(),
		}
		if !pin.MissingSince.IsZero() {
			missingSince := pin.MissingSince.UTC()
			view.MissingSince = &missingSince
		}
		views = append(views, view)
	}
	return views
}

// quotaView merges the readings in use with the latest probe outcomes, so the page shows both
// the numbers the ranking used and any probe error for the same credential.
func (h *Handler) quotaView(ctx context.Context) []QuotaView {
	now := h.now().UTC()
	quota := h.sources.Quota()
	accounts := h.sources.Accounts()

	views := make(map[string]*QuotaView, len(quota)+len(accounts))
	order := make([]string, 0, len(quota)+len(accounts))
	ensure := func(authID string) *QuotaView {
		if view, okView := views[authID]; okView {
			return view
		}
		view := &QuotaView{AuthID: authID, Auth: authID}
		views[authID] = view
		order = append(order, authID)
		return view
	}

	for authID, account := range quota {
		view := ensure(authID)
		view.UpdatedAt = account.UpdatedAt.UTC()
		view.ProbeAge = ageString(now, account.UpdatedAt)
		view.Stale = account.UpdatedAt.IsZero() || now.Sub(account.UpdatedAt) > h.sources.Config().MaxAge()
		for _, window := range account.Windows {
			if router.ClaudeGPTWindow(window.Models) {
				continue
			}
			view.Windows = append(view.Windows, windowView(now, window))
		}
	}
	for _, account := range accounts {
		view := ensure(account.AuthID)
		if view.Provider == "" {
			view.Provider = account.Provider
		}
		if view.Group == "" {
			view.Group = account.Group
		}
		if account.Error != "" {
			view.Error = account.Error
			view.Retained = len(view.Windows) > 0
		}
		if view.UpdatedAt.IsZero() {
			view.UpdatedAt = account.ObservedAt.UTC()
			view.ProbeAge = ageString(now, account.ObservedAt)
		}
	}

	out := make([]QuotaView, 0, len(order))
	for _, authID := range order {
		view := views[authID]
		sort.SliceStable(view.Windows, func(i, j int) bool {
			return view.Windows[i].WindowMinutes > view.Windows[j].WindowMinutes
		})
		out = append(out, *view)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Provider != out[j].Provider {
			return out[i].Provider < out[j].Provider
		}
		return out[i].AuthID < out[j].AuthID
	})
	return out
}

func windowView(now time.Time, window router.QuotaWindow) QuotaWindowView {
	view := QuotaWindowView{
		Name:          windowName(window.Minutes),
		WindowMinutes: window.Minutes,
		UsedPercent:   window.UsedPercent,
		RemainingPct:  100 - window.UsedPercent,
		Models:        window.Models,
		Exhausted:     window.UsedPercent >= 100 && window.ResetsAt.After(now),
	}
	if !window.ResetsAt.IsZero() {
		resetsAt := window.ResetsAt.UTC()
		view.ResetsAt = &resetsAt
		view.ResetIn = ageString(now, window.ResetsAt)
	}
	return view
}

func windowName(minutes float64) string {
	switch {
	case minutes >= 28*24*60:
		return "monthly"
	case minutes >= 6*24*60:
		return "weekly"
	case minutes >= 20*60:
		return "daily"
	default:
		return "5h"
	}
}

// previewRoutes builds the routing previews from the configured preview_models plus the pins.
// Pins exist only for routes the plugin routed real traffic for. Providers that already have
// quota readings also get a fill-first order table, so Codex websocket pools still show
// account priority after a restart with no pin.
func (h *Handler) previewRoutes(byProvider map[string][]pluginapi.SchedulerAuthCandidate) []PreviewView {
	now := h.now().UTC()

	routes := make(map[string]*PreviewView)
	for _, preview := range h.sources.Config().PreviewModels() {
		provider, model := previewProvider(preview.Provider), strings.TrimSpace(preview.Model)
		if provider == "" || model == "" || router.ExcludeFromScheduler(provider) {
			continue
		}
		routes[previewKey(provider, model)] = &PreviewView{Provider: provider, Model: model}
	}
	for _, pin := range h.sources.Pins() {
		provider, model := previewProvider(pin.Provider), strings.TrimSpace(pin.Model)
		if provider == "" || model == "" || router.ExcludeFromScheduler(provider) {
			continue
		}
		key := previewKey(provider, model)
		if view, okView := routes[key]; okView {
			view.Observed = true
			continue
		}
		routes[key] = &PreviewView{Provider: provider, Model: model, Observed: true}
	}
	covered := make(map[string]struct{})
	for _, view := range routes {
		covered[view.Provider] = struct{}{}
	}
	quota := h.sources.Quota()
	for provider, candidates := range byProvider {
		provider = previewProvider(provider)
		if provider == "" || router.ExcludeFromScheduler(provider) {
			continue
		}
		if _, ok := covered[provider]; ok {
			continue
		}
		if !providerHasQuota(candidates, quota) {
			continue
		}
		model := defaultPreviewModel(provider)
		routes[previewKey(provider, model)] = &PreviewView{Provider: provider, Model: model}
		covered[provider] = struct{}{}
	}

	views := make([]PreviewView, 0, len(routes))
	for _, view := range routes {
		views = append(views, *view)
	}
	sort.SliceStable(views, func(i, j int) bool {
		if views[i].Provider != views[j].Provider {
			return views[i].Provider < views[j].Provider
		}
		return views[i].Model < views[j].Model
	})

	pins := h.sources.Pins()
	cfg := h.sources.Config()
	probeErrors := make(map[string]string)
	for _, account := range h.sources.Accounts() {
		probeErrors[account.AuthID] = account.Error
	}
	for index := range views {
		rows := router.RankCandidates(byProvider[views[index].Provider], quota, views[index].Provider, views[index].Model, now, cfg)
		for _, row := range rows {
			reason := row.Reason
			if row.Order == 0 && probeErrors[row.AuthID] != "" {
				reason += "; latest probe: " + probeErrors[row.AuthID]
			}
			if reason == "" {
				switch {
				case row.Unused && row.UnusedFirst:
					reason = "Unused weekly window, ranked first to start the timer"
				case row.Unused:
					reason = "Unused quota, ranked after accounts with usage"
				case row.Order == 1:
					reason = "First by reset, priority, then auth ID"
				default:
					reason = "Ordered by reset, priority, then auth ID"
				}
			}
			if views[index].Provider == "codex" {
				continue
			}
			weekly, fiveHour, weeklyWindow, fiveHourWindow := quotaSummary(quota[row.AuthID], views[index].Model, now)
			entry := RankingView{Order: row.Order, Auth: row.AuthID, Priority: row.Priority, FiveHour: fiveHour, Weekly: weekly, WeeklyWindow: weeklyWindow, FiveHourWindow: fiveHourWindow, Reason: reason, Next: row.Order == 1, ResetIn: "Window reset / not started"}
			if !row.ResetsAt.IsZero() {
				reset := row.ResetsAt.UTC()
				entry.ResetAt = &reset
				entry.ResetIn = ageString(now, reset)
			}
			for _, pin := range pins {
				if previewKey(pin.Provider, pin.Model) == previewKey(views[index].Provider, views[index].Model) && pin.AuthID == row.AuthID {
					entry.LastSelected = true
				}
			}
			views[index].Accounts = append(views[index].Accounts, entry)
		}
		if len(rows) > 0 && rows[0].Order == 1 {
			views[index].AuthID, views[index].Auth, views[index].Ranked = rows[0].AuthID, rows[0].AuthID, true
		}
	}
	return views
}

// previewKey dedups a route. A thinking suffix such as "(high)" shares one route with its base
// model, matching how the scheduler keys pins.
func previewKey(provider, model string) string {
	model = strings.ToLower(strings.TrimSpace(model))
	if open := strings.LastIndex(model, "("); open > 0 && strings.HasSuffix(model, ")") {
		model = strings.TrimSpace(model[:open])
	}
	return provider + "\x00" + model
}

func previewProvider(provider string) string {
	return strings.ToLower(strings.TrimSpace(provider))
}

func providerHasQuota(candidates []pluginapi.SchedulerAuthCandidate, quota router.Quota) bool {
	for _, candidate := range candidates {
		account, ok := quota[candidate.ID]
		if ok && len(account.Windows) > 0 {
			return true
		}
	}
	return false
}

func defaultPreviewModel(provider string) string {
	switch previewProvider(provider) {
	case "antigravity":
		return "gemini-3.8-flash-high"
	case "codex":
		return "gpt-6.1-sol"
	default:
		return "model"
	}
}

func (h *Handler) pickCounts() []PickCountView {
	stats := h.sources.PickStats()
	providers := make([]string, 0, len(stats))
	for provider := range stats {
		providers = append(providers, provider)
	}
	sort.Strings(providers)
	views := make([]PickCountView, 0, len(providers))
	for _, provider := range providers {
		views = append(views, PickCountView{Provider: provider, Handled: stats[provider].Handled, Ranked: stats[provider].Ranked})
	}
	return views
}

func (h *Handler) statusView(ctx context.Context) StatusView {
	liveConfig := h.sources.Live()
	quota := h.quotaView(ctx)
	byProvider, errCandidates := h.sources.Candidates(ctx)
	if errCandidates != nil {
		byProvider = nil
	}
	previews := h.previewRoutes(byProvider)
	counts := h.pickCounts()
	readings, outcomes, succeeded, failed := h.probeCounts()
	liveView := h.liveView(liveConfig, byProvider)
	combined := h.combinedAccounts(byProvider, liveView)

	view := StatusView{
		Version:            h.sources.Version(),
		Registered:         h.sources.Enabled(),
		Providers:          h.sources.Config().Providers(),
		ProbeInterval:      h.sources.ProbeInterval().String(),
		LastProbeAt:        h.sources.LastProbeAt().UTC(),
		LiveEnabled:        liveView.Enabled,
		LivePoolSize:       liveView.PoolSize,
		LiveStrategy:       liveConfig.Strategy,
		Live:               liveView,
		Pins:               h.pinsView(),
		Quota:              quota,
		Previews:           previews,
		PickCounts:         counts,
		Readings:           readings,
		ProbeOutcomes:      outcomes,
		AccountsSucceeded:  succeeded,
		AccountsFailed:     failed,
		GeneratedAt:        h.now().UTC(),
		Idle:               liveView.InUseAuthID == "",
		FailClosed:         liveView.FailClosed,
		CombinedAccounts:   combined,
		FillFirstPins:      h.sources.Config().FillFirstPins(),
		WorkBuddyGlobal:    h.workBuddyGlobalView(),
		SelectedLabel:      chipLabel(combined, func(row CombinedAccountView) bool { return row.InUse || row.Selected }),
		FirstPriorityLabel: chipLabel(combined, func(row CombinedAccountView) bool { return row.FirstPriority }),
		NextLiveLabel:      chipLabel(combined, func(row CombinedAccountView) bool { return row.NextLive }),
	}
	for _, row := range combined {
		if row.FirstPriority {
			view.FirstPriorityWarning = row.Warning
			break
		}
	}
	for _, count := range counts {
		view.PicksHandled += count.Handled
		view.PicksRanked += count.Ranked
	}
	return view
}

func (h *Handler) workBuddyGlobalView() WorkBuddyGlobalView {
	cfg := h.sources.Config()
	if !cfg.WorkBuddyGlobalExpiryFirst() {
		return WorkBuddyGlobalView{}
	}
	now := h.now().UTC()
	catalog := h.sources.WorkBuddyObservations()
	var live, staleRows, errorRows []probe.WorkBuddyObservation
	for _, observation := range catalog {
		switch {
		case strings.TrimSpace(observation.FetchError) != "" && !observation.Stale:
			errorRows = append(errorRows, observation)
		case observation.Stale:
			staleRows = append(staleRows, observation)
		default:
			live = append(live, observation)
		}
	}
	ranked := probe.RankWorkBuddyObservations(live, now, cfg.MaxAge(), cfg.PreferUsed())
	accounts := make([]WorkBuddyAccountView, 0, len(catalog))
	for _, row := range ranked {
		accounts = append(accounts, workBuddyAccountView(row.Observation, now, row, "live"))
	}
	for _, observation := range staleRows {
		accounts = append(accounts, workBuddyAccountView(observation, now, probe.WorkBuddyRankedAccount{}, "stale"))
	}
	for _, observation := range errorRows {
		accounts = append(accounts, workBuddyAccountView(observation, now, probe.WorkBuddyRankedAccount{}, "error"))
	}
	eligible := 0
	var next *WorkBuddyAccountView
	for i := range accounts {
		accounts[i].Order = i + 1
		if accounts[i].Eligible {
			eligible++
			if next == nil {
				accounts[i].Next = true
				copyRow := accounts[i]
				next = &copyRow
			}
		}
	}
	view := WorkBuddyGlobalView{
		Enabled:         true,
		WritePriorities: cfg.WritePriorities(),
		Eligible:        eligible,
		Observed:        len(catalog),
		Exhausted:       len(live) - eligible,
		Stale:           len(staleRows),
		Errors:          len(errorRows),
		Accounts:        accounts,
		NextPick:        next,
	}
	if next != nil {
		view.PackageFull = next.Package
		view.PackageName = workBuddyPackageShort(next.Package)
	}
	return view
}

func workBuddyAccountView(obs probe.WorkBuddyObservation, now time.Time, row probe.WorkBuddyRankedAccount, kind string) WorkBuddyAccountView {
	view := WorkBuddyAccountView{
		FillFirst:         row.FillFirst,
		FillFirstAssigned: row.FillFirstAssigned,
		FillFirstOrder:    row.FillFirstOrder,
		AuthID:            obs.AuthID,
		Label:             redactCredentialID(obs.AuthID),
		ShortLabel:        workBuddyShortLabel(obs.AuthID),
		Package:           strings.TrimSpace(obs.PackageName),
		Remain:            obs.Remain,
		Total:             obs.Total,
		RemainingPct:      obs.RemainingPercent(),
		Packages:          workBuddyPackageViews(obs),
		Eligible:          row.Eligible,
		Stale:             obs.Stale,
		StaleReason:       strings.TrimSpace(obs.StaleReason),
		FetchError:        strings.TrimSpace(obs.FetchError),
	}
	if !obs.ExpiresAt.IsZero() {
		expiresAt := obs.ExpiresAt.UTC()
		view.ExpiresAt = &expiresAt
		view.ExpiresIn = ageString(now, expiresAt)
	}
	switch kind {
	case "stale":
		view.Eligible = false
		view.FillFirstAssigned = false
		view.FillFirst = 0
		view.FillFirstOrder = 0
		view.State = "stale"
		view.Stale = true
	case "error":
		view.Eligible = false
		view.FillFirstAssigned = false
		view.FillFirst = 0
		view.FillFirstOrder = 0
		view.State = "error"
		view.Remain = 0
		view.Total = 0
		view.RemainingPct = 0
	default:
		if view.Eligible {
			view.State = "eligible"
		} else {
			view.State = "exhausted"
		}
	}
	return view
}

func workBuddyPackageViews(obs probe.WorkBuddyObservation) []WorkBuddyPackageView {
	packages := probe.WorkBuddyConsolePackages(obs)
	out := make([]WorkBuddyPackageView, 0, len(packages))
	for _, pkg := range packages {
		view := WorkBuddyPackageView{
			Name:        pkg.Name,
			Remain:      pkg.Remain,
			Total:       pkg.Total,
			Present:     pkg.CapacityPresent,
			DisplayOnly: workBuddyPackageDisplayOnly(pkg.Name),
		}
		if pkg.CapacityPresent {
			view.RemainingPct = probe.WorkBuddyRemainingPercent(pkg.Remain, pkg.Total)
		}
		if !pkg.ExpiresAt.IsZero() {
			expiresAt := pkg.ExpiresAt.UTC()
			view.ExpiresAt = &expiresAt
		}
		out = append(out, view)
	}
	return out
}

func workBuddyPackageDisplayOnly(name string) bool {
	return strings.EqualFold(strings.TrimSpace(name), "Bonus Pack")
}

func workBuddyPackageShort(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "free plan subscription":
		return "Free Plan"
	case "check-in bonus credits":
		return "Check-in Bonus"
	case "bonus pack":
		return "Bonus Pack"
	default:
		return strings.TrimSpace(name)
	}
}

func chipLabel(rows []CombinedAccountView, match func(CombinedAccountView) bool) string {
	for _, row := range rows {
		if match(row) {
			return row.Label
		}
	}
	return ""
}

func (h *Handler) combinedAccounts(byProvider map[string][]pluginapi.SchedulerAuthCandidate, liveView LiveView) []CombinedAccountView {
	cfg := h.sources.Config()
	now := h.now().UTC()
	quota := h.sources.Quota()
	planByID := make(map[string]string)
	for _, account := range h.sources.Accounts() {
		if account.PlanType != "" {
			planByID[account.AuthID] = string(account.PlanType)
		}
	}
	var candidates []pluginapi.SchedulerAuthCandidate
	if byProvider != nil {
		candidates = byProvider["codex"]
	}
	for _, candidate := range candidates {
		if planByID[candidate.ID] == "" && candidate.Attributes != nil {
			planByID[candidate.ID] = strings.TrimSpace(candidate.Attributes["plan_type"])
		}
	}
	model := firstCodexPreviewModel(cfg)
	rows := router.RankCandidates(candidates, quota, "codex", model, now, cfg)
	rows = router.ApplyFillFirstPins(rows, cfg.FillFirstPins(), func(authID string) string {
		return planByID[authID]
	})
	rankByID := make(map[string]router.CandidateRank, len(rows))
	for _, row := range rows {
		rankByID[row.AuthID] = row
	}

	seen := make(map[string]struct{})
	out := make([]CombinedAccountView, 0, len(liveView.Accounts)+len(rows))
	for _, liveRow := range liveView.Accounts {
		view := combinedRow(liveRow.AuthID, "codex", planByID[liveRow.AuthID], rankByID[liveRow.AuthID], quota[liveRow.AuthID], model, now)
		view.Order = liveRow.Order
		view.InUse = liveRow.InUse
		view.Selected = liveRow.LastSelected && !liveRow.InUse
		view.NextLive = liveRow.NextPick
		view.Eligible = liveRow.Eligible
		view.HostState = liveHostState(liveRow)
		view.Scope = "Live"
		view.Role = combinedRole(view)
		if view.Warning == "" {
			view.Warning = combinedWarning(view.Pinned, liveRow.Reason, rankByID[liveRow.AuthID].Reason)
		}
		out = append(out, view)
		seen[liveRow.AuthID] = struct{}{}
	}
	for _, row := range rows {
		if _, ok := seen[row.AuthID]; ok {
			continue
		}
		view := combinedRow(row.AuthID, "codex", planByID[row.AuthID], row, quota[row.AuthID], model, now)
		view.Scope = "Text only"
		view.HostState = "Text only"
		view.Role = combinedRole(view)
		out = append(out, view)
	}
	markFirstPriority(out)
	applyIdentitySuffixes(out)
	sortCombinedByTextFillFirst(out)
	return out
}

func sortCombinedByTextFillFirst(rows []CombinedAccountView) {
	sort.SliceStable(rows, func(i, j int) bool {
		return textFillFirstSortKey(rows[i]) < textFillFirstSortKey(rows[j])
	})
}

func textFillFirstSortKey(row CombinedAccountView) int {
	if row.FillFirstAssigned && row.FillFirstOrder > 0 {
		return row.FillFirstOrder
	}
	if row.FillFirstAssigned {
		return 1000 - row.FillFirst
	}
	if row.Order > 0 {
		return 2000 + row.Order
	}
	return 3000
}

func firstCodexPreviewModel(cfg router.Config) string {
	for _, preview := range cfg.PreviewModels() {
		if strings.EqualFold(preview.Provider, "codex") && strings.TrimSpace(preview.Model) != "" {
			return preview.Model
		}
	}
	return "gpt-6.1-sol"
}

func combinedRow(authID, provider, planType string, rank router.CandidateRank, account router.QuotaAccount, model string, now time.Time) CombinedAccountView {
	_, _, weeklyWindow, fiveHourWindow := quotaSummary(account, model, now)
	fillFirst, _, assigned := router.FillFirstInteger(rank)
	if !assigned && fiveHourWindow != nil && fiveHourWindow.UsedPercent >= 100 {
		fillFirst, assigned = 0, true
	}
	view := CombinedAccountView{
		Label:             credentialLabel(authID, planType),
		AuthID:            authID,
		Provider:          provider,
		FillFirst:         fillFirst,
		FillFirstAssigned: assigned,
		FillFirstOrder:    fillFirstRank(fillFirst),
		Pinned:            rank.Pinned,
		PlanType:          strings.ToLower(strings.TrimSpace(planType)),
		WeeklyWindow:      weeklyWindow,
		FiveHourWindow:    fiveHourWindow,
		HostState:         rank.Reason,
		Eligible:          rank.Order > 0,
	}
	if inferred := inferPlanType(authID, planType); view.PlanType == "" {
		view.PlanType = inferred
	}
	view.Warning = combinedWarning(view.Pinned, rank.Reason, "")
	return view
}

func inferPlanType(authID, planType string) string {
	if plan := strings.ToLower(strings.TrimSpace(planType)); plan != "" && plan != "unknown" {
		return plan
	}
	stem := credentialStem(authID)
	for _, plan := range []string{"team", "plus", "pro"} {
		if planMatches(stem, "", plan) {
			return plan
		}
	}
	if strings.Contains(stem, "karl") || strings.Contains(stem, "alice") {
		return "plus"
	}
	return ""
}

func liveHostState(row live.PoolRow) string {
	switch {
	case !row.Present:
		return "missing"
	case row.Disabled:
		return "disabled"
	case row.Unavailable:
		return "unavailable"
	case row.LiveLimit:
		return "live limit"
	case row.Cooling:
		return "cooldown"
	case row.FillFirstNext:
		return "fill-first"
	case row.NextPick:
		return "live next"
	case row.Eligible:
		return "eligible"
	default:
		if row.Reason != "" {
			return row.Reason
		}
		return "unknown"
	}
}

func fillFirstRank(fillFirst int) int {
	if fillFirst <= 0 {
		return 0
	}
	return router.FillFirstPriorityBase - fillFirst + 1
}

func combinedRole(row CombinedAccountView) string {
	switch {
	case row.InUse:
		return "in use"
	case row.Selected:
		return "selected"
	case row.NextLive:
		return "next Live"
	case row.Order == 0:
		return "Text only"
	default:
		return ""
	}
}

func combinedWarning(pinned bool, reasons ...string) string {
	if !pinned {
		return ""
	}
	joined := strings.ToLower(strings.Join(reasons, " "))
	switch {
	case strings.Contains(joined, "exhaust"):
		return "Pinned; exhausted"
	case strings.Contains(joined, "cooldown") || strings.Contains(joined, "cooling"):
		return "Pinned; cooldown"
	default:
		return "Pinned"
	}
}

func markFirstPriority(rows []CombinedAccountView) {
	best := -1
	bestValue := -1
	for i, row := range rows {
		if row.FillFirst > bestValue {
			bestValue = row.FillFirst
			best = i
		}
	}
	if best >= 0 && bestValue > 0 {
		rows[best].FirstPriority = true
	}
}

func (h *Handler) liveView(config live.Config, byProvider map[string][]pluginapi.SchedulerAuthCandidate) LiveView {
	stats := h.sources.LiveStats()
	var candidates []pluginapi.SchedulerAuthCandidate
	if byProvider != nil {
		candidates = byProvider[live.Provider]
	}
	pool := live.ResolvePool(candidates, config)
	strategy := config.Strategy
	if strategy == "" {
		strategy = live.DefaultStrategy
	}
	view := LiveView{
		Enabled:       len(pool.IDs) > 0,
		Source:        pool.Source,
		FallbackReady: config.FallbackReady,
		Strategy:      strategy,
		FailClosed:    config.AllowlistConfigured() && config.FailClosed,
		PoolSize:      len(pool.IDs),
		Picks:         stats.Picks,
		Rejects:       stats.Rejects,
		LastAuthID:    stats.LastAuthID,
		Skips:         stats.Skips,
		Decisions:     stats.Decisions,
	}
	if !stats.LastAt.IsZero() {
		pickedAt := stats.LastAt.UTC()
		view.LastAt = &pickedAt
	}
	now := h.now()
	view.Accounts = live.DescribeIDs(pool.IDs, candidates, stats.LastAuthID, stats.LastAt, stats.Limits, now)
	for _, account := range view.Accounts {
		if account.NextPick && view.NextAuthID == "" {
			view.NextAuthID = account.AuthID
		}
		if account.FillFirstNext && view.FillFirstAuthID == "" {
			view.FillFirstAuthID = account.AuthID
		}
		if account.InUse && view.InUseAuthID == "" {
			view.InUseAuthID = account.AuthID
		}
	}
	return view
}

// probeCounts separates what the ranking can use from what the probes reported. A reading is an
// account with at least one usable window; a probe outcome is an account the last probe cycle
// reported, which can be more because a failed probe still reports an outcome. The successful
// count excludes failed rows, so it never includes an account whose probe errored.
func (h *Handler) probeCounts() (readings, outcomes, succeeded, failed int) {
	for _, account := range h.sources.Quota() {
		if len(account.Windows) > 0 {
			readings++
		}
	}
	for _, account := range h.sources.Accounts() {
		outcomes++
		if account.Error != "" {
			failed++
			continue
		}
		succeeded++
	}
	return readings, outcomes, succeeded, failed
}

func (h *Handler) statusPage(ctx context.Context, embed bool) pluginapi.ManagementResponse {
	payload, errMarshal := json.Marshal(h.statusView(ctx))
	if errMarshal != nil {
		payload = []byte(`null`)
	}
	html := strings.Replace(StatusHTML, "__EXPIRING_FIRST_BOOTSTRAP_JSON__", string(payload), 1)
	if embed {
		html = strings.Replace(html, "<body>", `<body class="embed">`, 1)
	}
	return pluginapi.ManagementResponse{
		StatusCode: http.StatusOK,
		Headers:    http.Header{"Content-Type": []string{"text/html; charset=utf-8"}, "Cache-Control": []string{"no-store"}},
		Body:       []byte(html),
	}
}

func (h *Handler) saveFillFirstPins(ctx context.Context, body []byte) pluginapi.ManagementResponse {
	var payload struct {
		Pins []router.FillFirstPin `json:"fill_first_pins"`
	}
	if len(bytesTrimSpace(body)) > 0 {
		if errUnmarshal := json.Unmarshal(body, &payload); errUnmarshal != nil {
			return jsonResponse(http.StatusBadRequest, map[string]string{"error": "invalid fill_first_pins"})
		}
	}
	pins, errPins := router.ParseFillFirstPins(payload.Pins)
	if errPins != nil {
		return jsonResponse(http.StatusBadRequest, map[string]string{"error": errPins.Error()})
	}
	if errSave := h.sources.SetFillFirstPins(pins); errSave != nil {
		return jsonResponse(http.StatusBadGateway, map[string]string{"error": errSave.Error()})
	}
	return jsonResponse(http.StatusOK, h.statusView(ctx))
}

func bytesTrimSpace(raw []byte) []byte {
	return []byte(strings.TrimSpace(string(raw)))
}

func (h *Handler) refresh(ctx context.Context) pluginapi.ManagementResponse {
	h.refreshMu.Lock()
	defer h.refreshMu.Unlock()
	if errRefresh := h.sources.Refresh(ctx); errRefresh != nil {
		return jsonResponse(http.StatusBadGateway, map[string]string{"error": errRefresh.Error()})
	}
	return jsonResponse(http.StatusOK, h.statusView(ctx))
}

func jsonResponse(status int, body any) pluginapi.ManagementResponse {
	raw, errMarshal := json.Marshal(body)
	if errMarshal != nil {
		status, raw = http.StatusInternalServerError, []byte(`{"error":"encode response"}`)
	}
	return pluginapi.ManagementResponse{
		StatusCode: status,
		Headers:    http.Header{"Content-Type": []string{"application/json; charset=utf-8"}, "Cache-Control": []string{"no-store"}},
		Body:       raw,
	}
}

// ageString renders how long ago or how far ahead a moment is, in a compact form.
func ageString(now, moment time.Time) string {
	if moment.IsZero() {
		return ""
	}
	delta := now.Sub(moment)
	suffix := "ago"
	if delta < 0 {
		delta, suffix = -delta, "left"
	}
	switch {
	case delta < time.Minute:
		return fmt.Sprintf("%ds %s", int(delta.Seconds()), suffix)
	case delta < time.Hour:
		return fmt.Sprintf("%dm %s", int(delta.Minutes()), suffix)
	case delta < 48*time.Hour:
		return fmt.Sprintf("%dh %s", int(delta.Hours()), suffix)
	default:
		return fmt.Sprintf("%dd %s", int(delta.Hours()/24), suffix)
	}
}

func quotaSummary(account router.QuotaAccount, model string, now time.Time) (weekly, fiveHour string, weeklyWindow, fiveHourWindow *QuotaWindowView) {
	weekly, fiveHour = "—", "—"
	model = strings.ToLower(model)
	for _, window := range account.Windows {
		if router.ClaudeGPTWindow(window.Models) {
			continue
		}
		if len(window.Models) > 0 {
			applies := false
			for _, pattern := range window.Models {
				if strings.Contains(model, pattern) {
					applies = true
					break
				}
			}
			if !applies {
				continue
			}
		}
		view := windowView(now, window)
		left := view.RemainingPct
		reset := "not started"
		if view.ResetIn != "" {
			reset = view.ResetIn
		}
		text := fmt.Sprintf("%.0f%% left · %s", left, reset)
		copyView := view
		if window.Minutes >= 24*60 {
			weekly = text
			weeklyWindow = &copyView
			continue
		}
		fiveHour = text
		fiveHourWindow = &copyView
	}
	return weekly, fiveHour, weeklyWindow, fiveHourWindow
}
