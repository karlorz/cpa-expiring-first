package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/karlorz/cpa-expiring-first/internal/live"
	"github.com/karlorz/cpa-expiring-first/internal/probe"
	"github.com/karlorz/cpa-expiring-first/internal/probe/freetier"
	"github.com/karlorz/cpa-expiring-first/internal/router"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

var now = time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)

type fakeSources struct {
	refreshed int
	// pinned lists the routes the fake scheduler has a pin for.
	pinned []router.PinView
	// previewModels is the configured preview route list.
	previewModels []router.PreviewModel
	fillFirstPins []router.FillFirstPin
	// quota is the readings the ranking uses.
	quota router.Quota
	// accounts is the latest probe outcome per credential.
	accounts     []probe.Account
	liveConfig   live.Config
	liveStats    live.Stats
	candidates   map[string][]pluginapi.SchedulerAuthCandidate
	extraConfig  string
	workbuddyObs []probe.WorkBuddyObservation
}

func newFakeSources() *fakeSources {
	return &fakeSources{
		pinned: []router.PinView{{
			Provider:     "antigravity",
			Model:        "gemini-3-pro",
			AuthID:       "antigravity-primary-account.json",
			PinnedAt:     now,
			LastPickedAt: now,
		}},
		previewModels: []router.PreviewModel{
			{Provider: "antigravity", Model: "gemini-3.8-flash-high"},
			{Provider: "codex", Model: "gpt-5-codex"},
		},
		quota: router.Quota{
			"antigravity-primary-account.json": {
				UpdatedAt: now,
				Windows: []router.QuotaWindow{
					{Minutes: 10080, UsedPercent: 40, ResetsAt: now.Add(48 * time.Hour), Models: []string{"gemini"}},
					{Minutes: 300, UsedPercent: 100, ResetsAt: now.Add(time.Hour), Models: []string{"gemini"}},
				},
			},
		},
		accounts: []probe.Account{{
			AuthID:     "antigravity-primary-account.json",
			Provider:   "antigravity",
			Group:      "gemini",
			ObservedAt: now,
		}},
		liveConfig: live.Config{AuthIDs: []string{"codex-live.json"}, Strategy: live.DefaultStrategy, FailClosed: true},
	}
}

func (f *fakeSources) Pins() []router.PinView { return f.pinned }

func (f *fakeSources) Quota() router.Quota { return f.quota }

func (f *fakeSources) Accounts() []probe.Account { return f.accounts }

func (f *fakeSources) PickStats() map[string]router.PickStat {
	return map[string]router.PickStat{"antigravity": {Handled: 7, Ranked: 5}}
}

func (f *fakeSources) Candidates(ctx context.Context) (map[string][]pluginapi.SchedulerAuthCandidate, error) {
	if f.candidates != nil {
		return f.candidates, nil
	}
	return map[string][]pluginapi.SchedulerAuthCandidate{
		"antigravity": {{ID: "antigravity-primary-account.json", Provider: "antigravity"}},
		"claude":      {{ID: "claude-primary-account.json", Provider: "claude"}},
		"codex":       {{ID: "codex-primary-account.json", Provider: "codex"}},
		"xai":         {{ID: "xai-primary-account.json", Provider: "xai"}},
	}, nil
}

func (f *fakeSources) Config() router.Config {
	raw := "preview_models:\n"
	for _, preview := range f.previewModels {
		raw += fmt.Sprintf("  - {provider: %s, model: %s}\n", preview.Provider, preview.Model)
	}
	if len(f.fillFirstPins) > 0 {
		raw += "fill_first_pins:\n"
		for _, pin := range f.fillFirstPins {
			raw += fmt.Sprintf("  - {kind: %s, id: %s}\n", pin.Kind, pin.ID)
		}
	}
	raw += f.extraConfig
	cfg, err := router.ParseConfig([]byte(raw))
	if err != nil {
		panic(err)
	}
	return cfg
}

func (f *fakeSources) SetFillFirstPins(pins []router.FillFirstPin) error {
	f.fillFirstPins = append([]router.FillFirstPin(nil), pins...)
	return nil
}

func (f *fakeSources) Live() live.Config { return f.liveConfig }

func (f *fakeSources) LiveStats() live.Stats { return f.liveStats }

func (f *fakeSources) Refresh(ctx context.Context) error {
	f.refreshed++
	return nil
}

func (f *fakeSources) Enabled() bool { return true }

func (f *fakeSources) Version() string { return "test" }

func (f *fakeSources) ProbeInterval() time.Duration { return 5 * time.Minute }

func (f *fakeSources) LastProbeAt() time.Time { return now }

func (f *fakeSources) WorkBuddyObservations() []probe.WorkBuddyObservation {
	return f.workbuddyObs
}

func newTestHandler() (*Handler, *fakeSources) {
	sources := newFakeSources()
	handler := NewHandler(sources)
	handler.now = func() time.Time { return now }
	return handler, sources
}

func TestStatusPageNamesCredentialsAndEmbedsPayload(t *testing.T) {
	handler, _ := newTestHandler()
	resp, errHandle := handler.Handle(context.Background(), pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/v0/resource/plugins/expiring-first/status",
	})
	if errHandle != nil {
		t.Fatal(errHandle)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	body := string(resp.Body)
	if !strings.Contains(body, "antigravity-primary-account.json") {
		t.Fatalf("page does not carry the CPA credential ID: %s", body)
	}
	if strings.Contains(body, "Auth (redacted)") {
		t.Fatal("page still labels the auth column as redacted")
	}
	if !strings.Contains(body, "'Account'") {
		t.Fatal("page does not label the combined account column")
	}
	if !strings.Contains(body, "combined_accounts") || !strings.Contains(body, "fill_first") {
		t.Fatal("page bootstrap is missing combined-row fields")
	}
	if !strings.Contains(body, "Routing previews") || !strings.Contains(body, "Weekly-soonest") {
		t.Fatal("page does not explain the ranking and the previews")
	}
	if !strings.Contains(body, "Live Voice") || !strings.Contains(body, "not Live minutes remaining") || !strings.Contains(body, "remembered for 1h") {
		t.Fatal("page does not explain Live Voice pool usage and scheduling")
	}
	if !strings.Contains(body, "Host fill-first") || !strings.Contains(body, "Next Live pick") {
		t.Fatal("page does not separate Live next pick from host fill-first")
	}
	if !strings.Contains(body, "In use") || !strings.Contains(body, "Last used") || !strings.Contains(body, "Last skips") {
		t.Fatal("page does not mark the in-use, last-used, and last-skipped Live credentials")
	}
	if !strings.Contains(body, "Recent Live decisions") {
		t.Fatal("page does not show the Live Voice decision audit table")
	}
	if strings.Contains(body, "__EXPIRING_FIRST_BOOTSTRAP_JSON__") {
		t.Fatal("bootstrap placeholder was not replaced")
	}
}

// TestPageKeepsKeyInMemoryOnly checks the page never persists the management key or sends it to
// the public snapshot route.
func TestPageKeepsKeyInMemoryOnly(t *testing.T) {
	for _, forbidden := range []string{
		"localStorage.setItem", "localStorage.removeItem", "sessionStorage.setItem", "sessionStorage.getItem", "sessionStorage[",
		"document.cookie",
	} {
		if strings.Contains(StatusHTML, forbidden) {
			t.Errorf("page persists the management key through %s", forbidden)
		}
	}
	if !strings.Contains(StatusHTML, "localStorage.getItem('cli-proxy-auth')") || !strings.Contains(StatusHTML, "storedManagementKey") {
		t.Fatal("page does not reuse the management center login")
	}
	if !strings.Contains(StatusHTML, "var managementKey = storedManagementKey()") {
		t.Fatal("page does not keep the management key in a memory variable")
	}
	if !strings.Contains(StatusHTML, "DATA_URL") || !strings.Contains(StatusHTML, "REFRESH_URL") {
		t.Fatal("page does not separate the public snapshot route from the management probe route")
	}
	// The public snapshot fetch must not carry the key.
	snapshotFetch := StatusHTML[strings.Index(StatusHTML, "function fetchData"):strings.Index(StatusHTML, "function probeNow")]
	if strings.Contains(snapshotFetch, "managementKey") || strings.Contains(snapshotFetch, "Authorization") {
		t.Fatal("snapshot fetch carries the management key")
	}
	if !strings.Contains(StatusHTML, "POLL_MS = 30000") {
		t.Fatal("page does not poll the cached snapshot every 30 seconds")
	}
}

// TestPageIsResponsive checks the page keeps tables inside a horizontal scroll wrapper and never
// lets a long label widen the document.
func TestPageIsResponsive(t *testing.T) {
	for _, want := range []string{
		"overflow-x: auto",
		".table-wrap { width: 100%; max-width: 100%; overflow-x: auto; -webkit-overflow-scrolling: touch; }",
		"overflow-wrap: anywhere",
		"word-break: break-word",
		"-webkit-line-clamp: 2",
		"data-label",
		"td.pins",
		"function accountNameCell",
		"Text fill-first #",
		"Live order",
		"Waiting for probe",
		"Sort: text fill-first",
		"Sort: Live order",
		"Last used Live",
		"fill_first_assigned",
		"prio ",
		"account-cards",
		"account-card",
		"max-width: 720px",
		"How Live Voice scheduling works",
		"empty.textContent",
		"needed to pin or probe",
		"readManagementKey",
		"Using the management center login",
		"cli-proxy-auth",
		"text fill-first",
	} {
		if !strings.Contains(StatusHTML, want) {
			t.Errorf("page is missing responsive rule %q", want)
		}
	}
	if strings.Contains(StatusHTML, "innerHTML") {
		t.Fatal("page injects data as HTML instead of textContent")
	}
}

func TestPinsRouteNamesAuthFiles(t *testing.T) {
	handler, _ := newTestHandler()
	resp, errHandle := handler.Handle(context.Background(), pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/v0/management/plugins/expiring-first/pins",
	})
	if errHandle != nil {
		t.Fatal(errHandle)
	}
	var pins []PinView
	if errUnmarshal := json.Unmarshal(resp.Body, &pins); errUnmarshal != nil {
		t.Fatal(errUnmarshal)
	}
	if len(pins) != 1 || pins[0].Provider != "antigravity" {
		t.Fatalf("pins = %+v", pins)
	}
	if pins[0].AuthID != "antigravity-primary-account.json" {
		t.Errorf("pin auth = %q, want the CPA credential ID", pins[0].AuthID)
	}
}

func TestQuotaRouteDescribesWindows(t *testing.T) {
	handler, _ := newTestHandler()
	resp, errHandle := handler.Handle(context.Background(), pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/v0/management/plugins/expiring-first/quota",
	})
	if errHandle != nil {
		t.Fatal(errHandle)
	}
	var views []QuotaView
	if errUnmarshal := json.Unmarshal(resp.Body, &views); errUnmarshal != nil {
		t.Fatal(errUnmarshal)
	}
	if len(views) != 1 || len(views[0].Windows) != 2 {
		t.Fatalf("quota = %+v", views)
	}
	if views[0].AuthID != "antigravity-primary-account.json" || views[0].Auth != "antigravity-primary-account.json" {
		t.Errorf("quota auth = %q/%q, want the CPA credential ID", views[0].AuthID, views[0].Auth)
	}
	// Windows are ordered longest first, and the exhausted 5h window is marked.
	if views[0].Windows[0].Name != "weekly" {
		t.Errorf("first window = %q, want weekly", views[0].Windows[0].Name)
	}
	if !views[0].Windows[1].Exhausted {
		t.Errorf("5h window = %+v, want exhausted", views[0].Windows[1])
	}
	if views[0].Provider != "antigravity" || views[0].Group != "gemini" {
		t.Errorf("account = %+v, want the probe outcome merged in", views[0])
	}
}

// TestDataRouteServesCachedSnapshotWithoutProbing covers the public resource route the page
// reloads: it returns the same view as the page and never starts a probe. Every prefix the host
// may dispatch, including the resource-relative form, resolves to the same handler.
func TestDataRouteServesCachedSnapshotWithoutProbing(t *testing.T) {
	for _, path := range []string{
		"/v0/resource/plugins/expiring-first/data",
		"/v0/management/plugins/expiring-first/data",
		"/plugins/expiring-first/data",
		"/data",
	} {
		handler, sources := newTestHandler()
		resp, errHandle := handler.Handle(context.Background(), pluginapi.ManagementRequest{Method: http.MethodGet, Path: path})
		if errHandle != nil {
			t.Fatal(errHandle)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s status = %d, want 200", path, resp.StatusCode)
		}
		if sources.refreshed != 0 {
			t.Fatalf("%s started %d probes, want none", path, sources.refreshed)
		}
		var view StatusView
		if errUnmarshal := json.Unmarshal(resp.Body, &view); errUnmarshal != nil {
			t.Fatal(errUnmarshal)
		}
		if !view.Registered || len(view.Previews) == 0 || len(view.Quota) != 1 {
			t.Fatalf("%s view = %+v", path, view)
		}
		if view.Quota[0].AuthID != "antigravity-primary-account.json" {
			t.Fatalf("%s quota auth = %q, want the CPA credential ID", path, view.Quota[0].AuthID)
		}
	}
}

// TestDataRouteRejectsPost checks the public snapshot route stays read-only.
func TestDataRouteRejectsPost(t *testing.T) {
	handler, sources := newTestHandler()
	resp, errHandle := handler.Handle(context.Background(), pluginapi.ManagementRequest{Method: http.MethodPost, Path: StatusDataPath})
	if errHandle != nil {
		t.Fatal(errHandle)
	}
	if resp.StatusCode != http.StatusNotFound || sources.refreshed != 0 {
		t.Fatalf("status = %d refreshed = %d, want 404 and no probe", resp.StatusCode, sources.refreshed)
	}
}

func TestRefreshRouteTriggersProbe(t *testing.T) {
	handler, sources := newTestHandler()
	resp, errHandle := handler.Handle(context.Background(), pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   "/v0/management/plugins/expiring-first/refresh",
	})
	if errHandle != nil {
		t.Fatal(errHandle)
	}
	if resp.StatusCode != http.StatusOK || sources.refreshed != 1 {
		t.Fatalf("status = %d refreshed = %d, want 200 and one refresh", resp.StatusCode, sources.refreshed)
	}
	var view StatusView
	if errUnmarshal := json.Unmarshal(resp.Body, &view); errUnmarshal != nil {
		t.Fatal(errUnmarshal)
	}
	if view.GeneratedAt != now {
		t.Fatalf("refresh did not return the new snapshot: %+v", view.GeneratedAt)
	}
}

func TestUnknownRouteIsNotFound(t *testing.T) {
	handler, _ := newTestHandler()
	resp, errHandle := handler.Handle(context.Background(), pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/v0/management/plugins/expiring-first/nope",
	})
	if errHandle != nil {
		t.Fatal(errHandle)
	}
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
}

// TestPreviewsComeFromConfigAndPinsOnly checks the page previews the configured routes and the
// routes with observed traffic, and invents nothing else.
func TestPreviewsComeFromConfigAndPinsOnly(t *testing.T) {
	handler, sources := newTestHandler()
	view := handler.statusView(context.Background())

	want := map[string]bool{
		"antigravity|gemini-3.8-flash-high": true,
		"codex|gpt-5-codex":                 true,
		"antigravity|gemini-3-pro":          true, // pinned, so real traffic was observed
	}
	if len(view.Previews) != len(want) {
		t.Fatalf("previews = %+v, want %d routes", view.Previews, len(want))
	}
	for _, preview := range view.Previews {
		key := preview.Provider + "|" + preview.Model
		if !want[key] {
			t.Errorf("preview %+v is not a configured or observed route", preview)
		}
		if preview.Provider != "codex" && len(preview.Accounts) == 0 {
			t.Errorf("preview %+v has no ranking explanations", preview)
		}
		if preview.Provider == "codex" && len(preview.Accounts) != 0 {
			t.Errorf("codex preview %+v still reprints a per-model account table", preview)
		}
	}
	for _, preview := range view.Previews {
		if preview.Provider == "antigravity" && preview.Model == "gemini-3-pro" && !preview.Observed {
			t.Error("a pinned route must be marked as observed traffic")
		}
	}

	// With no configured routes or pins, a provider that already has quota readings still gets
	// a fill-first order table. Websocket Codex pools depend on this after a restart.
	sources.previewModels = nil
	sources.pinned = nil
	view = handler.statusView(context.Background())
	if len(view.Previews) != 1 || view.Previews[0].Provider != "antigravity" || view.Previews[0].Model != "gemini-3.8-flash-high" {
		t.Fatalf("previews = %+v, want auto schedule table for the probed provider", view.Previews)
	}
}

func TestScheduleOutcomeAddsCodexWhenQuotaExistsWithoutPin(t *testing.T) {
	handler, sources := newTestHandler()
	sources.previewModels = []router.PreviewModel{{Provider: "antigravity", Model: "gemini-3.8-flash-high"}}
	sources.pinned = nil
	sources.quota["codex-primary-account.json"] = router.QuotaAccount{
		UpdatedAt: now,
		Windows:   []router.QuotaWindow{{Minutes: 10080, UsedPercent: 0, ResetsAt: now.Add(6 * 24 * time.Hour)}},
	}
	view := handler.statusView(context.Background())
	var sawCodexPreview bool
	for _, preview := range view.Previews {
		if preview.Provider == "codex" && preview.Model == "gpt-6.1-sol" {
			sawCodexPreview = true
			if len(preview.Accounts) != 0 {
				t.Fatal("codex preview still carries a duplicate account table")
			}
		}
	}
	if !sawCodexPreview {
		t.Fatalf("previews = %+v, want codex / gpt-6.1-sol next-pick preview", view.Previews)
	}
	var sawCombined bool
	for _, account := range view.CombinedAccounts {
		if account.AuthID == "codex-primary-account.json" {
			sawCombined = true
			if account.WeeklyWindow == nil {
				t.Fatal("combined Codex row has no weekly window")
			}
		}
	}
	if !sawCombined {
		t.Fatalf("combined = %+v, want the Codex account on the combined list", view.CombinedAccounts)
	}
}

func TestScheduleOutcomeIncludesUsageWindowsForBars(t *testing.T) {
	handler, sources := newTestHandler()
	const authID = "codex-primary-account.json"
	sources.previewModels = []router.PreviewModel{{Provider: "codex", Model: "gpt-6.1-sol"}}
	sources.pinned = nil
	sources.quota[authID] = router.QuotaAccount{
		UpdatedAt: now,
		Windows: []router.QuotaWindow{
			{Minutes: 10080, UsedPercent: 26, ResetsAt: now.Add(48 * time.Hour)},
			{Minutes: 300, UsedPercent: 0, ResetsAt: now.Add(4 * time.Hour)},
		},
	}
	view := handler.statusView(context.Background())
	var row *CombinedAccountView
	for i := range view.CombinedAccounts {
		if view.CombinedAccounts[i].AuthID == authID {
			row = &view.CombinedAccounts[i]
		}
	}
	if row == nil || row.WeeklyWindow == nil || row.FiveHourWindow == nil {
		t.Fatalf("row=%+v, want weekly and five-hour windows for usage bars", row)
	}
	if row.WeeklyWindow.RemainingPct != 74 || row.FiveHourWindow.RemainingPct != 100 {
		t.Fatalf("remaining weekly=%v five-hour=%v", row.WeeklyWindow.RemainingPct, row.FiveHourWindow.RemainingPct)
	}
	if !strings.Contains(StatusHTML, "usageCell(account.weekly_window") {
		t.Fatal("combined table does not render usage bars")
	}
}

// TestPreviewsAreDedupedAndSorted checks a route configured twice, and a route that is both
// configured and pinned, appears once and in provider then model order.
func TestPreviewsAreDedupedAndSorted(t *testing.T) {
	handler, sources := newTestHandler()
	sources.previewModels = []router.PreviewModel{
		{Provider: "codex", Model: "gpt-5-codex"},
		{Provider: "antigravity", Model: "gemini-3-pro"},
		{Provider: "Antigravity", Model: " gemini-3-pro "},
	}
	sources.pinned = []router.PinView{{Provider: "antigravity", Model: "gemini-3-pro", AuthID: "a.json"}}

	view := handler.statusView(context.Background())
	if len(view.Previews) != 2 {
		t.Fatalf("previews = %+v, want two deduped routes", view.Previews)
	}
	if view.Previews[0].Provider != "antigravity" || view.Previews[1].Provider != "codex" {
		t.Fatalf("previews are not sorted: %+v", view.Previews)
	}
	if !view.Previews[0].Observed {
		t.Errorf("the pinned duplicate must stay marked as observed traffic: %+v", view.Previews[0])
	}
}

// TestStatusViewDistinguishesReadingsFromProbeOutcomes covers the counts the page shows: a failed
// probe still reports an outcome, so the two numbers differ, and the successful count excludes
// failed rows.
func TestStatusViewDistinguishesReadingsFromProbeOutcomes(t *testing.T) {
	handler, sources := newTestHandler()
	sources.accounts = []probe.Account{
		{AuthID: "antigravity-primary-account.json", Provider: "antigravity", ObservedAt: now},
		{AuthID: "codex-broken-account.json", Provider: "codex", ObservedAt: now, Error: "codex: HTTP 500"},
		{AuthID: "codex-empty-account.json", Provider: "codex", ObservedAt: now},
	}
	view := handler.statusView(context.Background())

	if view.Readings != 1 {
		t.Errorf("Readings = %d, want 1 (only one account has usable windows)", view.Readings)
	}
	if view.ProbeOutcomes != 3 {
		t.Errorf("ProbeOutcomes = %d, want 3", view.ProbeOutcomes)
	}
	if view.AccountsSucceeded != 2 || view.AccountsFailed != 1 {
		t.Errorf("accounts = %d ok / %d failed, want 2 and 1", view.AccountsSucceeded, view.AccountsFailed)
	}
	// The failed row keeps its error, and a row without readings is not reported as a reading.
	failed := false
	for _, account := range view.Quota {
		if account.AuthID == "codex-broken-account.json" {
			failed = account.Error != ""
		}
	}
	if !failed {
		t.Error("the failed probe row lost its error")
	}
}

// TestStatusViewDoesNotClaimActiveScheduler checks registration is reported as registration and
// serving is reported from the counters only.
func TestStatusViewDoesNotClaimActiveScheduler(t *testing.T) {
	handler, _ := newTestHandler()
	view := handler.statusView(context.Background())
	if !view.Registered {
		t.Error("Registered = false, want true for a loaded plugin")
	}
	if view.PicksHandled != 7 || view.PicksRanked != 5 {
		t.Fatalf("picks = %d/%d, want 7/5", view.PicksHandled, view.PicksRanked)
	}
	if !strings.Contains(StatusHTML, "'registered'") {
		t.Error("the page does not label the plugin as registered")
	}
	if strings.Contains(StatusHTML, "'active'") || strings.Contains(StatusHTML, "scheduler active") {
		t.Error("the page still presents registration as an active scheduler")
	}
	if !strings.Contains(StatusHTML, "No picks observed yet") {
		t.Error("the page does not say when no picks were observed")
	}
}

func TestStatusViewShowsPreviewsAndCounts(t *testing.T) {
	handler, _ := newTestHandler()
	view := handler.statusView(context.Background())
	if len(view.PickCounts) != 1 || view.PickCounts[0].Handled != 7 || view.PickCounts[0].Ranked != 5 {
		t.Fatalf("pick counts = %+v", view.PickCounts)
	}
	if !view.LiveEnabled || view.LivePoolSize != 1 {
		t.Fatalf("live = %+v, want one configured credential", view)
	}
}

func TestStatusViewShowsLiveVoiceSchedule(t *testing.T) {
	handler, sources := newTestHandler()
	sources.liveConfig = live.Config{
		AuthIDs:    []string{"team.json", "karl.json", "alice.json"},
		Strategy:   live.StrategyFillFirst,
		FailClosed: true,
	}
	sources.liveStats = live.Stats{Picks: 3, LastAuthID: "team.json", LastAt: now}
	sources.candidates = map[string][]pluginapi.SchedulerAuthCandidate{
		"codex": {
			{ID: "karl.json", Provider: "codex", Priority: 99, Attributes: map[string]string{"disabled": "true"}},
			{ID: "alice.json", Provider: "codex", Priority: 98, Attributes: map[string]string{"unavailable": "true"}},
			{ID: "team.json", Provider: "codex", Priority: 100},
		},
	}

	view := handler.statusView(context.Background())
	if !view.Live.Enabled || view.Live.PoolSize != 3 || !view.Live.FailClosed {
		t.Fatalf("live = %+v, want a configured three-account fill-first pool", view.Live)
	}
	if view.Live.NextAuthID != "team.json" || view.Live.LastAuthID != "team.json" || view.Live.InUseAuthID != "team.json" || view.Live.Picks != 3 {
		t.Fatalf("live usage = %+v, want Team as in use, next and last pick", view.Live)
	}
	if len(view.Live.Accounts) != 3 {
		t.Fatalf("accounts = %+v, want allowlist order", view.Live.Accounts)
	}
	if view.Live.Accounts[0].AuthID != "team.json" || !view.Live.Accounts[0].NextPick || !view.Live.Accounts[0].LastSelected || !view.Live.Accounts[0].InUse {
		t.Fatalf("first account = %+v, want Team as in use, next and last pick", view.Live.Accounts[0])
	}
	if view.Live.Accounts[1].Eligible || view.Live.Accounts[1].Reason != "Account disabled" {
		t.Fatalf("second account = %+v, want Karl disabled", view.Live.Accounts[1])
	}
	if view.Live.Source != live.PoolSourceAllowlist {
		t.Fatalf("source = %q, want allowlist", view.Live.Source)
	}
}

func TestStatusViewEnablesLiveFromAvailableCodex(t *testing.T) {
	handler, sources := newTestHandler()
	sources.liveConfig = live.Config{Strategy: live.StrategyFillFirst}
	sources.candidates = map[string][]pluginapi.SchedulerAuthCandidate{
		"codex": {
			{ID: "key.json", Provider: "codex", Priority: 100, Attributes: map[string]string{"auth_kind": "apikey"}},
			{ID: "alice.json", Provider: "codex", Priority: 98},
			{ID: "team.json", Provider: "codex", Priority: 99},
		},
	}
	view := handler.statusView(context.Background())
	if !view.LiveEnabled || view.LivePoolSize != 2 || view.Live.Source != live.PoolSourceAvailable {
		t.Fatalf("live = enabled=%v pool=%d source=%q, want available Codex pool of 2", view.LiveEnabled, view.LivePoolSize, view.Live.Source)
	}
	if view.Live.FailClosed {
		t.Fatal("fail_closed should not apply to the default available pool")
	}
	if len(view.Live.Accounts) != 2 || view.Live.Accounts[0].AuthID != "team.json" || !view.Live.Accounts[0].NextPick {
		t.Fatalf("accounts = %+v, want Team then Alice", view.Live.Accounts)
	}
}

func TestStatusViewMarksLiveUsageLimitAndLastUsed(t *testing.T) {
	handler, sources := newTestHandler()
	sources.liveConfig = live.Config{
		AuthIDs:    []string{"team.json", "alice.json"},
		Strategy:   live.StrategyFillFirst,
		FailClosed: true,
	}
	sources.liveStats = live.Stats{Picks: 4, LastAuthID: "team.json", LastAt: now.Add(-time.Hour)}
	sources.candidates = map[string][]pluginapi.SchedulerAuthCandidate{
		"codex": {
			{ID: "team.json", Provider: "codex", Attributes: map[string]string{
				"status_message": `{"error":{"type":"usage_limit_reached","plan_type":"team","resets_at":1794043458}}`,
			}},
			{ID: "alice.json", Provider: "codex", Priority: 99},
		},
	}
	view := handler.statusView(context.Background())
	if view.Live.InUseAuthID != "" || view.Live.LastAuthID != "team.json" || view.Live.NextAuthID != "alice.json" {
		t.Fatalf("live usage = %+v, want Team last used and Alice next", view.Live)
	}
	if !view.Live.Accounts[0].LiveLimit || !view.Live.Accounts[0].LastSelected || view.Live.Accounts[0].InUse || view.Live.Accounts[0].NextPick {
		t.Fatalf("team = %+v, want last used with a Live limit", view.Live.Accounts[0])
	}
	if !view.Live.Accounts[1].NextPick {
		t.Fatalf("alice = %+v, want next Live pick", view.Live.Accounts[1])
	}
}

func TestStatusViewShowsLastLiveSkips(t *testing.T) {
	handler, sources := newTestHandler()
	sources.liveConfig = live.Config{AuthIDs: []string{"team.json", "alice.json"}, Strategy: live.StrategyFillFirst, FailClosed: true}
	sources.liveStats = live.Stats{
		LastAuthID: "alice.json",
		Skips:      []live.Skip{{AuthID: "team.json", Reason: "Live usage limit (team) until 2026-11-07T09:24:18Z"}},
		Decisions: []live.Decision{{
			ID: 1, Outcome: live.OutcomePicked, AuthID: "alice.json", Matching: 2, Ready: 1,
			Skips: []live.Skip{{AuthID: "team.json", Reason: "Live usage limit (team) until 2026-11-07T09:24:18Z"}},
		}},
	}
	view := handler.statusView(context.Background())
	if len(view.Live.Skips) != 1 || view.Live.Skips[0].AuthID != "team.json" {
		t.Fatalf("skips = %+v, want Team skip on the Live view", view.Live.Skips)
	}
	if len(view.Live.Decisions) != 1 || view.Live.Decisions[0].AuthID != "alice.json" {
		t.Fatalf("decisions = %+v, want Alice pick on the Live view", view.Live.Decisions)
	}
}

func TestStatusViewSeparatesLiveNextFromHostFillFirst(t *testing.T) {
	handler, sources := newTestHandler()
	sources.liveConfig = live.Config{
		AuthIDs:    []string{"team.json", "karl.json", "alice.json"},
		Strategy:   live.StrategyFillFirst,
		FailClosed: true,
	}
	sources.candidates = map[string][]pluginapi.SchedulerAuthCandidate{
		"codex": {
			{ID: "team.json", Provider: "codex", Priority: 0},
			{ID: "karl.json", Provider: "codex", Priority: 0},
			{ID: "alice.json", Provider: "codex", Priority: 99},
		},
	}
	view := handler.statusView(context.Background())
	if view.Live.NextAuthID != "team.json" {
		t.Fatalf("next Live = %q, want team.json", view.Live.NextAuthID)
	}
	if view.Live.FillFirstAuthID != "alice.json" {
		t.Fatalf("host fill-first = %q, want alice.json", view.Live.FillFirstAuthID)
	}
}

// TestViewsUseCPACredentialIDs checks the page publishes CPA's own credential identity in every
// view, under the same IDs the management API uses.
func TestViewsUseCPACredentialIDs(t *testing.T) {
	want := map[string]bool{
		"antigravity-primary-account.json": true,
		"antigravity-backup-account.json":  true,
		"codex-primary-account.json":       true,
		"codex-live-account.json":          true,
		"kimi-1787418023841.json":          true,
	}

	handler, sources := newTestHandler()
	sources.pinned = nil
	sources.quota = router.Quota{}
	sources.accounts = nil
	for name := range want {
		sources.pinned = append(sources.pinned, router.PinView{Provider: "codex", Model: "gpt-5-codex", AuthID: name, PinnedAt: now, LastPickedAt: now})
		sources.quota[name] = router.QuotaAccount{UpdatedAt: now, Windows: []router.QuotaWindow{{Minutes: 10080, UsedPercent: 10, ResetsAt: now.Add(time.Hour)}}}
		sources.accounts = append(sources.accounts, probe.Account{AuthID: name, Provider: "codex", ObservedAt: now})
	}

	view := handler.statusView(context.Background())
	if len(view.Pins) != len(want) || len(view.Quota) != len(want) {
		t.Fatalf("view = %d pins, %d quota; want %d each", len(view.Pins), len(view.Quota), len(want))
	}
	for _, pin := range view.Pins {
		if !want[pin.AuthID] {
			t.Errorf("pin auth = %q, want one of the CPA credential IDs", pin.AuthID)
		}
	}
	for _, account := range view.Quota {
		if !want[account.AuthID] || account.Auth != account.AuthID {
			t.Errorf("quota auth = %q/%q, want the CPA credential ID in both fields", account.AuthID, account.Auth)
		}
	}
}

// TestCredentialIDsAreConsistentAcrossViews checks one credential renders under the same ID in
// pins, quota and previews, so the page can be read across sections.
func TestCredentialIDsAreConsistentAcrossViews(t *testing.T) {
	handler, sources := newTestHandler()
	const authID = "antigravity-primary-account.json"
	sources.pinned = []router.PinView{{Provider: "antigravity", Model: "gemini-3-pro", AuthID: authID, PinnedAt: now, LastPickedAt: now}}
	sources.quota = router.Quota{authID: {UpdatedAt: now, Windows: []router.QuotaWindow{{Minutes: 10080, UsedPercent: 10, ResetsAt: now.Add(time.Hour)}}}}
	sources.accounts = []probe.Account{{AuthID: authID, Provider: "antigravity", ObservedAt: now}}

	view := handler.statusView(context.Background())
	if view.Pins[0].AuthID != authID {
		t.Errorf("pin auth = %q, want %q", view.Pins[0].AuthID, authID)
	}
	if view.Quota[0].AuthID != authID || view.Quota[0].Auth != authID {
		t.Errorf("quota auth = %q/%q, want %q", view.Quota[0].AuthID, view.Quota[0].Auth, authID)
	}
	for _, preview := range view.Previews {
		if preview.Provider != "antigravity" {
			continue
		}
		if preview.Auth != authID {
			t.Errorf("preview auth = %q, want %q", preview.Auth, authID)
		}
		for _, account := range preview.Accounts {
			if account.Auth != authID {
				t.Errorf("ranked account auth = %q, want %q", account.Auth, authID)
			}
		}
	}
}

func TestResourcesIncludePageAndData(t *testing.T) {
	byPath := make(map[string]pluginapi.ResourceRoute)
	for _, route := range Resources() {
		byPath[route.Path] = route
	}
	if _, ok := byPath[ResourcePath]; !ok {
		t.Fatalf("resources = %+v, want the page route", byPath)
	}
	if _, ok := byPath[DataResourcePath]; !ok {
		t.Fatalf("resources = %+v, want the data route", byPath)
	}
	if _, ok := byPath[EmbedResourcePath]; !ok {
		t.Fatalf("resources = %+v, want the embed route", byPath)
	}
	if byPath[ResourcePath].Menu == "" {
		t.Error("the page route needs a menu label")
	}
}

func TestRoutesIncludeDataAndRefresh(t *testing.T) {
	methods := make(map[string]string)
	for _, route := range Routes() {
		methods[route.Path] = route.Method
	}
	if methods[StatusDataPath] != http.MethodGet {
		t.Errorf("data route method = %q, want GET", methods[StatusDataPath])
	}
	if methods[RefreshPath] != http.MethodPost {
		t.Errorf("refresh route method = %q, want POST", methods[RefreshPath])
	}
	if methods[FillFirstPinsPath] != http.MethodPost {
		t.Errorf("fill-first-pins route method = %q, want POST", methods[FillFirstPinsPath])
	}
	if RefreshURL != "/v0/management/plugins/expiring-first/refresh" {
		t.Errorf("RefreshURL = %q, want the host's v0 plugin management prefix", RefreshURL)
	}
	if DataURL != "/v0/resource/plugins/expiring-first/data" {
		t.Errorf("DataURL = %q, want the public resource prefix", DataURL)
	}
}

func TestRetainedEvidenceShowsOriginalAgeAndStaleness(t *testing.T) {
	handler, sources := newTestHandler()
	sources.quota = router.Quota{"retained": {UpdatedAt: now.Add(-time.Hour), Windows: []router.QuotaWindow{{Minutes: 10080, UsedPercent: 20}}}}
	sources.accounts = []probe.Account{{AuthID: "retained", Provider: "antigravity", ObservedAt: now, Error: "quota status 403"}}
	view := handler.quotaView(context.Background())
	if len(view) != 1 || !view[0].Stale || !view[0].Retained || !view[0].UpdatedAt.Equal(now.Add(-time.Hour)) {
		t.Fatalf("retained view=%+v", view)
	}
}

func TestAccountOrderIsModelScopedAndReadOnly(t *testing.T) {
	handler, sources := newTestHandler()
	sources.quota["antigravity-primary-account.json"] = router.QuotaAccount{UpdatedAt: now, Windows: []router.QuotaWindow{{Minutes: 10080, ResetsAt: now.Add(time.Hour), Models: []string{"gemini"}}, {Minutes: 300, ResetsAt: now.Add(time.Minute), UsedPercent: 10, Models: []string{"gemini"}}}}
	before := sources.pinned[0]
	view := handler.statusView(context.Background())
	for _, route := range view.Previews {
		if route.Provider != "antigravity" {
			continue
		}
		if len(route.Accounts) != 1 || route.Accounts[0].Order != 1 || !route.Accounts[0].Next || route.Accounts[0].Auth != "antigravity-primary-account.json" {
			t.Fatalf("order=%+v", route.Accounts)
		}
		if route.Model == "gemini-3-pro" && !route.Accounts[0].LastSelected {
			t.Fatal("last selected missing")
		}
	}
	if sources.refreshed != 0 || sources.pinned[0] != before {
		t.Fatal("ranking changed routing state")
	}
	raw, _ := json.Marshal(view)
	if !strings.Contains(string(raw), `"auth":"antigravity-primary-account.json"`) {
		t.Fatal("the account order does not carry the CPA credential ID")
	}
	if !strings.Contains(StatusHTML, "Schedule outcome") {
		t.Fatal("compact schedule outcome heading missing")
	}
	if strings.Contains(StatusHTML, "Account selection order") {
		t.Fatal("old ranking heading still present")
	}
}

func TestQuotaViewOmitsClaudeGPTWindows(t *testing.T) {
	handler, sources := newTestHandler()
	sources.quota["antigravity-primary-account.json"] = router.QuotaAccount{
		UpdatedAt: now,
		Windows: []router.QuotaWindow{
			{Minutes: 10080, UsedPercent: 13, ResetsAt: now.Add(24 * time.Hour), Models: []string{"gemini"}},
			{Minutes: 10080, UsedPercent: 0, ResetsAt: now.Add(48 * time.Hour), Models: []string{"claude", "gpt", "openai"}},
		},
	}
	view := handler.quotaView(context.Background())
	if len(view) != 1 || len(view[0].Windows) != 1 || view[0].Windows[0].Models[0] != "gemini" {
		t.Fatalf("quota view = %+v, want only gemini windows", view)
	}
}

func TestCombinedAccountsUseOperatorLabelsAndFillFirst(t *testing.T) {
	handler, sources := newTestHandler()
	sources.liveConfig = live.Config{AuthIDs: []string{"team.json", "karl.json", "alice.json"}, Strategy: live.StrategyFillFirst, FailClosed: true}
	sources.liveStats = live.Stats{LastAuthID: "team.json", LastAt: now}
	sources.candidates = map[string][]pluginapi.SchedulerAuthCandidate{
		"codex": {
			{ID: "team.json", Provider: "codex", Priority: 100, Attributes: map[string]string{"plan_type": "team"}},
			{ID: "karl.json", Provider: "codex", Priority: 99, Attributes: map[string]string{"plan_type": "plus"}},
			{ID: "alice.json", Provider: "codex", Priority: 98, Attributes: map[string]string{"plan_type": "plus"}},
		},
	}
	sources.quota = router.Quota{
		"team.json":  {UpdatedAt: now, Windows: []router.QuotaWindow{{Minutes: 10080, UsedPercent: 10, ResetsAt: now.Add(48 * time.Hour)}, {Minutes: 300, UsedPercent: 20, ResetsAt: now.Add(time.Hour)}}},
		"karl.json":  {UpdatedAt: now, Windows: []router.QuotaWindow{{Minutes: 10080, UsedPercent: 40, ResetsAt: now.Add(24 * time.Hour)}, {Minutes: 300, UsedPercent: 10, ResetsAt: now.Add(2 * time.Hour)}}},
		"alice.json": {UpdatedAt: now, Windows: []router.QuotaWindow{{Minutes: 10080, UsedPercent: 5, ResetsAt: now.Add(72 * time.Hour)}, {Minutes: 300, UsedPercent: 0, ResetsAt: now.Add(3 * time.Hour)}}},
	}
	view := handler.statusView(context.Background())
	if len(view.CombinedAccounts) != 3 {
		t.Fatalf("combined = %+v, want Team, Karl Plus, Alice Plus", view.CombinedAccounts)
	}
	byLabel := map[string]CombinedAccountView{}
	for _, account := range view.CombinedAccounts {
		byLabel[account.Label] = account
	}
	if byLabel["Team"].Order != 1 || byLabel["Team"].Role != "in use" || !byLabel["Team"].NextLive {
		t.Fatalf("team row = %+v, want Live order 1 in use and next Live", byLabel["Team"])
	}
	if view.CombinedAccounts[0].FillFirstOrder != 1 {
		t.Fatalf("first row = %+v, want text fill-first #1 first", view.CombinedAccounts[0])
	}
	if view.SelectedLabel != "Team" || view.NextLiveLabel != "Team" || view.Idle {
		t.Fatalf("chips selected=%q next=%q idle=%v", view.SelectedLabel, view.NextLiveLabel, view.Idle)
	}
	if view.CombinedAccounts[0].WeeklyWindow == nil || view.CombinedAccounts[0].FiveHourWindow == nil {
		t.Fatal("combined row missing usage bars")
	}
	for _, preview := range view.Previews {
		if preview.Provider == "codex" && len(preview.Accounts) != 0 {
			t.Fatalf("duplicate Codex table on %s/%s", preview.Provider, preview.Model)
		}
	}
}

func TestFillFirstPinsShowOnCombinedRowAndLeaveLiveOrder(t *testing.T) {
	handler, sources := newTestHandler()
	sources.liveConfig = live.Config{AuthIDs: []string{"team.json", "alice.json"}, Strategy: live.StrategyFillFirst, FailClosed: true}
	sources.fillFirstPins = []router.FillFirstPin{{Kind: router.FillFirstPinKindAuth, ID: "alice.json"}}
	sources.candidates = map[string][]pluginapi.SchedulerAuthCandidate{
		"codex": {
			{ID: "team.json", Provider: "codex", Priority: 100, Attributes: map[string]string{"plan_type": "team"}},
			{ID: "alice.json", Provider: "codex", Priority: 50, Attributes: map[string]string{"plan_type": "plus"}},
		},
	}
	sources.quota = router.Quota{
		"team.json":  {UpdatedAt: now, Windows: []router.QuotaWindow{{Minutes: 10080, UsedPercent: 10, ResetsAt: now.Add(24 * time.Hour)}}},
		"alice.json": {UpdatedAt: now, Windows: []router.QuotaWindow{{Minutes: 10080, UsedPercent: 80, ResetsAt: now.Add(72 * time.Hour)}}},
	}
	view := handler.statusView(context.Background())
	if view.Live.NextAuthID != "team.json" {
		t.Fatalf("next Live = %q, want team.json despite fill_first_pins", view.Live.NextAuthID)
	}
	byID := map[string]CombinedAccountView{}
	for _, account := range view.CombinedAccounts {
		byID[account.AuthID] = account
	}
	if !byID["alice.json"].Pinned || byID["alice.json"].FillFirst != 100 || byID["alice.json"].FillFirstOrder != 1 || !byID["alice.json"].FirstPriority {
		t.Fatalf("alice = %+v, want pinned fill-first #1 (100)", byID["alice.json"])
	}
	if byID["team.json"].Pinned || byID["team.json"].FillFirst != 99 {
		t.Fatalf("team = %+v, want auto 99 below the pin", byID["team.json"])
	}
	if view.FirstPriorityLabel != "Alice Plus" {
		t.Fatalf("first priority chip = %q, want Alice Plus", view.FirstPriorityLabel)
	}
}

func TestPinnedExhaustedShowsWarning(t *testing.T) {
	handler, sources := newTestHandler()
	sources.liveConfig = live.Config{Strategy: live.StrategyFillFirst}
	sources.fillFirstPins = []router.FillFirstPin{{Kind: router.FillFirstPinKindAuth, ID: "alice.json"}}
	sources.candidates = map[string][]pluginapi.SchedulerAuthCandidate{
		"codex": {{ID: "alice.json", Provider: "codex", Priority: 0, Attributes: map[string]string{"plan_type": "plus"}}},
	}
	sources.quota = router.Quota{
		"alice.json": {UpdatedAt: now, Windows: []router.QuotaWindow{
			{Minutes: 10080, UsedPercent: 10, ResetsAt: now.Add(48 * time.Hour)},
			{Minutes: 300, UsedPercent: 100, ResetsAt: now.Add(time.Hour)},
		}},
	}
	view := handler.statusView(context.Background())
	if len(view.CombinedAccounts) != 1 {
		t.Fatalf("combined = %+v", view.CombinedAccounts)
	}
	row := view.CombinedAccounts[0]
	if !row.Pinned || row.FillFirst != 100 || !row.FillFirstAssigned || row.Warning != "Pinned; exhausted" {
		t.Fatalf("pinned exhausted = %+v", row)
	}
	if !row.FirstPriority || view.FirstPriorityWarning != "Pinned; exhausted" {
		t.Fatalf("text fill-first #1 must keep the exhausted warning, chip=%q warn=%q", view.FirstPriorityLabel, view.FirstPriorityWarning)
	}
}

func TestCombinedFourRowLiveAndTextScopes(t *testing.T) {
	handler, sources := newTestHandler()
	sources.liveConfig = live.Config{AuthIDs: []string{"team.json", "karl.json", "alice.json"}, Strategy: live.StrategyFillFirst, FailClosed: true}
	sources.liveStats = live.Stats{LastAuthID: "team.json", LastAt: now.Add(-time.Hour)}
	sources.candidates = map[string][]pluginapi.SchedulerAuthCandidate{
		"codex": {
			{ID: "team.json", Provider: "codex", Priority: 50, Attributes: map[string]string{"plan_type": "team", "unavailable": "true"}},
			{ID: "karl.json", Provider: "codex", Priority: 40, Attributes: map[string]string{"plan_type": "plus"}},
			{ID: "alice.json", Provider: "codex", Priority: 30, Attributes: map[string]string{"plan_type": "plus"}},
			{ID: "extra-team.json", Provider: "codex", Priority: 20, Attributes: map[string]string{"plan_type": "team"}},
		},
	}
	sources.quota = router.Quota{
		"team.json":       {UpdatedAt: now, Windows: []router.QuotaWindow{{Minutes: 10080, UsedPercent: 16, ResetsAt: now.Add(6 * 24 * time.Hour)}, {Minutes: 300, UsedPercent: 100, ResetsAt: now.Add(25 * time.Minute)}}},
		"karl.json":       {UpdatedAt: now, Windows: []router.QuotaWindow{{Minutes: 10080, UsedPercent: 16, ResetsAt: now.Add(6 * 24 * time.Hour)}, {Minutes: 300, UsedPercent: 0, ResetsAt: now.Add(4 * time.Hour)}}},
		"alice.json":      {UpdatedAt: now, Windows: []router.QuotaWindow{{Minutes: 10080, UsedPercent: 16, ResetsAt: now.Add(6 * 24 * time.Hour)}, {Minutes: 300, UsedPercent: 0, ResetsAt: now.Add(4 * time.Hour)}}},
		"extra-team.json": {UpdatedAt: now, Windows: []router.QuotaWindow{{Minutes: 10080, UsedPercent: 26, ResetsAt: now.Add(5 * 24 * time.Hour)}, {Minutes: 300, UsedPercent: 61, ResetsAt: now.Add(4 * time.Hour)}}},
	}
	view := handler.statusView(context.Background())
	if len(view.CombinedAccounts) != 4 {
		t.Fatalf("combined n=%d %+v", len(view.CombinedAccounts), view.CombinedAccounts)
	}
	byID := map[string]CombinedAccountView{}
	for _, account := range view.CombinedAccounts {
		byID[account.AuthID] = account
	}
	live1 := byID["team.json"]
	if live1.Order != 1 || !live1.FillFirstAssigned || live1.FillFirst != 0 || live1.FillFirstOrder != 0 || live1.Scope != "Live" || live1.HostState != "unavailable" || !live1.Selected {
		t.Fatalf("live #1 = %+v, want unavailable text priority 0", live1)
	}
	live2 := byID["karl.json"]
	if live2.Order != 2 || !live2.NextLive || live2.Scope != "Live" {
		t.Fatalf("live #2 = %+v, want Next Live", live2)
	}
	extra := byID["extra-team.json"]
	if extra.Order != 0 || extra.Scope != "Text only" || extra.HostState != "Text only" || extra.FillFirst != 100 || extra.FillFirstOrder != 1 || !extra.FirstPriority {
		t.Fatalf("extra Team = %+v, want text #1 prio 100", extra)
	}
	if live1.IdentitySuffix == "" || extra.IdentitySuffix == "" || live1.IdentitySuffix == extra.IdentitySuffix {
		t.Fatalf("duplicate Team suffixes live=%q extra=%q", live1.IdentitySuffix, extra.IdentitySuffix)
	}
	if !strings.Contains(view.SelectedLabel, live1.IdentitySuffix) {
		t.Fatalf("last used Live chip = %q, want live Team suffix", view.SelectedLabel)
	}
	if !strings.Contains(view.FirstPriorityLabel, extra.IdentitySuffix) {
		t.Fatalf("text fill-first #1 chip = %q, want extra Team suffix", view.FirstPriorityLabel)
	}
	if view.NextLiveLabel != "Karl Plus" {
		t.Fatalf("Next Live chip = %q, want Karl Plus", view.NextLiveLabel)
	}
	if view.Live.NextAuthID != "karl.json" {
		t.Fatalf("Live selection = %q, want karl.json", view.Live.NextAuthID)
	}
	if view.CombinedAccounts[0].AuthID != "extra-team.json" || view.CombinedAccounts[0].FillFirstOrder != 1 {
		t.Fatalf("row 0 = %+v, want text fill-first #1 extra Team first", view.CombinedAccounts[0])
	}
}

func TestNoEligibleLiveAccount(t *testing.T) {
	handler, sources := newTestHandler()
	sources.liveConfig = live.Config{AuthIDs: []string{"team.json"}, Strategy: live.StrategyFillFirst, FailClosed: true}
	sources.candidates = map[string][]pluginapi.SchedulerAuthCandidate{
		"codex": {{ID: "team.json", Provider: "codex", Priority: 50, Attributes: map[string]string{"plan_type": "team", "unavailable": "true"}}},
	}
	sources.quota = router.Quota{
		"team.json": {UpdatedAt: now, Windows: []router.QuotaWindow{{Minutes: 10080, UsedPercent: 10, ResetsAt: now.Add(24 * time.Hour)}, {Minutes: 300, UsedPercent: 100, ResetsAt: now.Add(time.Hour)}}},
	}
	view := handler.statusView(context.Background())
	if view.NextLiveLabel != "" {
		t.Fatalf("Next Live = %q, want empty when none eligible", view.NextLiveLabel)
	}
	if !view.FailClosed || !view.Live.FailClosed {
		t.Fatal("fail closed must stay set")
	}
	if len(view.CombinedAccounts) != 1 || view.CombinedAccounts[0].NextLive {
		t.Fatalf("combined = %+v", view.CombinedAccounts)
	}
}

func TestEmbedHidesProbeChrome(t *testing.T) {
	handler, _ := newTestHandler()
	resp, errHandle := handler.Handle(context.Background(), pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/v0/resource/plugins/expiring-first/embed",
	})
	if errHandle != nil {
		t.Fatal(errHandle)
	}
	body := string(resp.Body)
	if !strings.Contains(body, `class="embed"`) {
		t.Fatal("embed page is missing the embed body class")
	}
	if !strings.Contains(StatusHTML, "body.embed .details") || !strings.Contains(StatusHTML, "body.embed .mgmt") {
		t.Fatal("embed CSS does not hide details and the management-key toolbar")
	}
	query, errQuery := handler.Handle(context.Background(), pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/v0/resource/plugins/expiring-first/status",
		Query:  map[string][]string{"embed": {"1"}},
	})
	if errQuery != nil {
		t.Fatal(errQuery)
	}
	if !strings.Contains(string(query.Body), `class="embed"`) {
		t.Fatal("?embed=1 did not mark the page as embed")
	}
}

func TestFillFirstPinsRouteSavesList(t *testing.T) {
	handler, sources := newTestHandler()
	resp, errHandle := handler.Handle(context.Background(), pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   "/v0/management/plugins/expiring-first/fill-first-pins",
		Body:   []byte(`{"fill_first_pins":[{"kind":"plan","id":"team"},{"kind":"auth","id":"alice.json"}]}`),
	})
	if errHandle != nil {
		t.Fatal(errHandle)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if len(sources.fillFirstPins) != 2 || sources.fillFirstPins[0].Kind != router.FillFirstPinKindPlan || sources.fillFirstPins[1].ID != "alice.json" {
		t.Fatalf("saved pins = %+v", sources.fillFirstPins)
	}
	if sources.refreshed != 0 {
		t.Fatal("saving pins started a probe")
	}
	var view StatusView
	if errUnmarshal := json.Unmarshal(resp.Body, &view); errUnmarshal != nil {
		t.Fatal(errUnmarshal)
	}
	if len(view.FillFirstPins) != 2 {
		t.Fatalf("response pins = %+v", view.FillFirstPins)
	}
}

func TestPageDoesNotReprintCodexUnderEveryPreviewModel(t *testing.T) {
	if !strings.Contains(StatusHTML, "route.provider === 'codex'") {
		t.Fatal("page still renders Codex rows under every preview model")
	}
}

func TestCombinedInboxUnusedWeekReleasesPriorityToSavedPin(t *testing.T) {
	h, s := newTestHandler()
	s.fillFirstPins = []router.FillFirstPin{{Kind: router.FillFirstPinKindAuth, ID: "p"}}
	s.liveConfig = live.Config{AuthIDs: []string{"p", "a", "b"}, Strategy: live.StrategyFillFirst, FailClosed: true}
	s.candidates = map[string][]pluginapi.SchedulerAuthCandidate{"codex": {{ID: "p", Provider: "codex", Priority: 100}, {ID: "a", Provider: "codex", Priority: 99}, {ID: "b", Provider: "codex", Priority: 98}}}
	for _, tc := range []struct {
		a, b  float64
		first string
	}{{0, 0, "a"}, {0.1, 0, "b"}, {0.1, 1, "p"}} {
		s.quota = router.Quota{}
		for id, used := range map[string]float64{"p": 57, "a": tc.a, "b": tc.b} {
			s.quota[id] = router.QuotaAccount{UpdatedAt: now, Windows: []router.QuotaWindow{{Minutes: 10080, UsedPercent: used, ResetsAt: now.Add(time.Hour)}}}
		}
		view := h.statusView(context.Background())
		if view.Live.NextAuthID != "p" {
			t.Fatalf("changed live: %s", view.Live.NextAuthID)
		}
		found := false
		for _, r := range view.CombinedAccounts {
			if r.Pinned != (r.AuthID == "p") {
				t.Fatalf("lost manual pin: %+v", r)
			}
			if r.FirstPriority {
				found = true
				if r.AuthID != tc.first || r.FillFirst != 100 || r.FillFirstOrder != 1 {
					t.Fatalf("UI #1: %+v, want %s", r, tc.first)
				}
			}
		}
		if !found {
			t.Fatal("missing first row")
		}
	}
}

func TestCombinedAccountsTextAndAutomaticLiveUseIndependentOrders(t *testing.T) {
	h, s := newTestHandler()
	s.fillFirstPins = []router.FillFirstPin{{Kind: router.FillFirstPinKindAuth, ID: "p"}}
	s.liveConfig = live.Config{Strategy: live.StrategyFillFirst}
	s.candidates = map[string][]pluginapi.SchedulerAuthCandidate{"codex": {{ID: "p", Provider: "codex", Priority: 100}, {ID: "a", Provider: "codex", Priority: 99}, {ID: "b", Provider: "codex", Priority: 98}}}
	store := &live.FallbackOrder{}
	if _, err := store.SetPath(filepath.Join(t.TempDir(), live.FallbackOrderFileName)); err != nil {
		t.Fatal(err)
	}
	order, err := store.Observe(s.candidates["codex"])
	if err != nil {
		t.Fatal(err)
	}
	s.liveConfig.FallbackOrder = order
	s.liveConfig.FallbackReady = true
	for _, tc := range []struct {
		a, b  float64
		first string
	}{{0, 0, "a"}, {0.1, 0, "b"}, {0.1, 1, "p"}} {
		s.quota = router.Quota{}
		for id, used := range map[string]float64{"p": 57, "a": tc.a, "b": tc.b} {
			s.quota[id] = router.QuotaAccount{UpdatedAt: now, Windows: []router.QuotaWindow{{Minutes: 10080, UsedPercent: used, ResetsAt: now.Add(time.Hour)}}}
		}
		// Emulate the backend integer writes before the management view reads.
		cfg := s.Config()
		rows := router.ApplyFillFirstPins(router.RankCandidates(s.candidates["codex"], s.quota, "codex", "gpt-5-codex", now, cfg), cfg.FillFirstPins(), nil)
		for _, r := range rows {
			prio, _, _ := router.FillFirstInteger(r)
			for i := range s.candidates["codex"] {
				if s.candidates["codex"][i].ID == r.AuthID {
					s.candidates["codex"][i].Priority = prio
				}
			}
		}
		view := h.statusView(context.Background())
		if !view.Live.FallbackReady || view.Live.NextAuthID != "p" || view.Live.FillFirstAuthID != tc.first {
			t.Fatalf("independent route view: %+v, text=%s", view.Live, tc.first)
		}
		for _, r := range view.CombinedAccounts {
			if r.FirstPriority != (r.AuthID == tc.first) || r.Pinned != (r.AuthID == "p") {
				t.Fatalf("row mismatch %+v", r)
			}
		}
	}
}

func TestStatusViewWorkBuddyGlobalMixedEligibleAndExhausted(t *testing.T) {
	handler, sources := newTestHandler()
	sources.workbuddyObs = []probe.WorkBuddyObservation{
		{
			AuthID: "workbuddyglobal-later.json", ObservedAt: now, PackageName: "Check-in Bonus Credits",
			Remain: 10, Total: 100, ExpiresAt: now.Add(72 * time.Hour), Eligible: true,
		},
		{
			AuthID: "workbuddyglobal-8ff2abcd.json", ObservedAt: now, PackageName: "Free Plan Subscription",
			Remain: 0, Total: 500, ExpiresAt: now.Add(48 * time.Hour), Eligible: false,
		},
		{
			AuthID: "workbuddyglobal-206c1234.json", ObservedAt: now, PackageName: "Free Plan Subscription",
			Remain: 395, Total: 500, ExpiresAt: now.Add(48 * time.Hour), Eligible: true,
		},
	}
	view := handler.statusView(context.Background())
	wb := view.WorkBuddyGlobal
	if !wb.Enabled {
		t.Fatal("WorkBuddy Global card disabled while workbuddy_global_expiry_first defaults on")
	}
	if wb.Eligible != 2 || wb.Observed != 3 || wb.Exhausted != 1 {
		t.Fatalf("counts eligible=%d observed=%d exhausted=%d", wb.Eligible, wb.Observed, wb.Exhausted)
	}
	if wb.NextPick == nil || wb.NextPick.AuthID != "workbuddyglobal-206c1234.json" || !wb.NextPick.Next {
		t.Fatalf("next pick = %+v, want earliest remaining expiry", wb.NextPick)
	}
	if wb.PackageName != "Free Plan" || wb.PackageFull != "Free Plan Subscription" {
		t.Fatalf("package tiles = %q / %q", wb.PackageName, wb.PackageFull)
	}
	if len(wb.Accounts) != 3 {
		t.Fatalf("accounts = %+v", wb.Accounts)
	}
	if wb.Accounts[0].AuthID != "workbuddyglobal-206c1234.json" || wb.Accounts[0].State != "eligible" || !wb.Accounts[0].Next {
		t.Fatalf("row 1 = %+v", wb.Accounts[0])
	}
	if !wb.Accounts[0].FillFirstAssigned || wb.Accounts[0].FillFirst != 100 || wb.Accounts[0].FillFirstOrder != 1 {
		t.Fatalf("row 1 fill-first = %+v, want #1 prio 100", wb.Accounts[0])
	}
	if wb.Accounts[0].Label != "workbuddyglobal-206c••••.json" || wb.Accounts[0].ShortLabel != "wb-206c" {
		t.Fatalf("redaction = label %q short %q", wb.Accounts[0].Label, wb.Accounts[0].ShortLabel)
	}
	if wb.Accounts[0].RemainingPct != 79 {
		t.Fatalf("remaining percent = %v, want 79", wb.Accounts[0].RemainingPct)
	}
	if wb.Accounts[1].AuthID != "workbuddyglobal-later.json" || wb.Accounts[1].State != "eligible" || wb.Accounts[1].Next {
		t.Fatalf("row 2 = %+v", wb.Accounts[1])
	}
	if wb.Accounts[1].FillFirst != 99 || wb.Accounts[1].FillFirstOrder != 2 {
		t.Fatalf("row 2 fill-first = %+v, want #2 prio 99", wb.Accounts[1])
	}
	if wb.Accounts[2].AuthID != "workbuddyglobal-8ff2abcd.json" || wb.Accounts[2].State != "exhausted" || wb.Accounts[2].Eligible {
		t.Fatalf("exhausted row = %+v", wb.Accounts[2])
	}
	if wb.Accounts[2].FillFirst != 0 || wb.Accounts[2].FillFirstOrder != 0 || !wb.Accounts[2].FillFirstAssigned {
		t.Fatalf("exhausted fill-first = %+v, want prio 0", wb.Accounts[2])
	}
	for _, row := range view.CombinedAccounts {
		if strings.Contains(strings.ToLower(row.AuthID), "workbuddy") || row.Provider == "freetier" || row.Provider == "workbuddyglobal" {
			t.Fatalf("WorkBuddy leaked into combined_accounts: %+v", row)
		}
	}
	if !strings.Contains(StatusHTML, "WorkBuddy Global") || !strings.Contains(StatusHTML, `id="workbuddy-global"`) {
		t.Fatal("page is missing the WorkBuddy Global card")
	}
	if strings.Contains(StatusHTML, "this page makes no WorkBuddy priority writes") || strings.Contains(StatusHTML, "Expiry #") {
		t.Fatal("page still uses expiry-only copy")
	}
	if !strings.Contains(StatusHTML, "write_priorities applies 100, 99, 98 to WorkBuddy Global credentials") {
		t.Fatal("page is missing the WorkBuddy Global footer")
	}
	if !strings.Contains(StatusHTML, "Text fill-first #") || !strings.Contains(StatusHTML, "fill_first_order") || !strings.Contains(StatusHTML, "prio ") {
		t.Fatal("page first column is missing Codex-style fill-first rendering")
	}
	if !strings.Contains(StatusHTML, "if (!wb.enabled)") {
		t.Fatal("page does not hide the WorkBuddy Global card when the setting is off")
	}
	if !strings.Contains(StatusHTML, "is a separate group below") {
		t.Fatal("Accounts card does not say WorkBuddy stays out of the Codex table")
	}

	resp, errHandle := handler.Handle(context.Background(), pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/v0/resource/plugins/expiring-first/data",
	})
	if errHandle != nil {
		t.Fatal(errHandle)
	}
	if !strings.Contains(string(resp.Body), `"workbuddy_global"`) || !strings.Contains(string(resp.Body), `"workbuddyglobal-206c1234.json"`) {
		t.Fatalf("/data missing workbuddy_global payload: %s", resp.Body)
	}
	if !strings.Contains(string(resp.Body), `"fill_first"`) || !strings.Contains(string(resp.Body), `"fill_first_order"`) {
		t.Fatalf("/data missing fill_first fields: %s", resp.Body)
	}
}

func TestStatusViewWorkBuddyGlobalUsedFPSBeforeUnusedCheckin(t *testing.T) {
	handler, sources := newTestHandler()
	expiry := now.Add(48 * time.Hour)
	sources.workbuddyObs = []probe.WorkBuddyObservation{
		{
			AuthID: "unused-checkin.json", ObservedAt: now, PackageName: "Check-in Bonus Credits",
			Remain: 100, Total: 100, ExpiresAt: expiry, Eligible: true,
		},
		{
			AuthID: "used-fps.json", ObservedAt: now, PackageName: "Free Plan Subscription",
			Remain: 40, Total: 100, ExpiresAt: expiry, Eligible: true,
		},
	}
	wb := handler.statusView(context.Background()).WorkBuddyGlobal
	if wb.NextPick == nil || wb.NextPick.AuthID != "used-fps.json" {
		t.Fatalf("next pick = %+v, want used FPS", wb.NextPick)
	}
	if len(wb.Accounts) != 2 || wb.Accounts[0].AuthID != "used-fps.json" || wb.Accounts[0].FillFirst != 100 {
		t.Fatalf("accounts = %+v, want used FPS #1 prio 100", wb.Accounts)
	}
	if wb.Accounts[1].AuthID != "unused-checkin.json" || wb.Accounts[1].FillFirst != 99 {
		t.Fatalf("second = %+v, want unused Check-in prio 99", wb.Accounts[1])
	}
}

func TestStatusViewWorkBuddyRemainingBarsIncludeBonusPack(t *testing.T) {
	handler, sources := newTestHandler()
	expiry := now.Add(48 * time.Hour)
	sources.workbuddyObs = []probe.WorkBuddyObservation{
		{
			AuthID: "used-fps.json", ObservedAt: now, PackageName: "Free Plan Subscription",
			Remain: 40, Total: 100, ExpiresAt: expiry, Eligible: true,
			Packages: []freetier.PackageCredit{
				wbCap("Free Plan Subscription", 40, 100, 40, 100, expiry),
				wbCap("Bonus Pack", 80, 100, 80, 100, expiry),
			},
		},
		{
			AuthID: "bonus-heavy.json", ObservedAt: now, PackageName: "Check-in Bonus Credits",
			Remain: 100, Total: 100, ExpiresAt: expiry, Eligible: true,
			Packages: []freetier.PackageCredit{
				wbCap("Check-in Bonus Credits", 100, 100, 100, 100, expiry),
				wbCap("Bonus Pack", 9999, 9999, 9999, 9999, expiry),
			},
		},
	}
	view := handler.statusView(context.Background())
	wb := view.WorkBuddyGlobal
	if wb.NextPick == nil || wb.NextPick.AuthID != "used-fps.json" {
		t.Fatalf("next pick = %+v, want used FPS despite huge Bonus Pack", wb.NextPick)
	}
	if len(wb.Accounts) != 2 || wb.Accounts[0].AuthID != "used-fps.json" || wb.Accounts[0].Package != "Free Plan Subscription" {
		t.Fatalf("package column = %+v, want ranking FPS", wb.Accounts)
	}
	if wb.Accounts[0].Remain != 40 || wb.Accounts[0].RemainingPct != 40 {
		t.Fatalf("ranking remain fields = %+v, want FPS 40", wb.Accounts[0])
	}
	assertRemainingBars(t, wb.Accounts[0].Packages, 40, 0, 80)
	assertRemainingBars(t, wb.Accounts[1].Packages, 0, 100, 9999)
	if wb.Accounts[0].Packages[2].RemainingPct != 80 || wb.Accounts[0].Packages[2].Total != 100 {
		t.Fatalf("Bonus Pack bar = %+v, want remain 80 total 100", wb.Accounts[0].Packages[2])
	}
	if wb.Accounts[0].Packages[2].DisplayOnly || wb.Accounts[0].Packages[0].DisplayOnly {
		t.Fatalf("display_only = FPS %+v Bonus %+v", wb.Accounts[0].Packages[0], wb.Accounts[0].Packages[2])
	}
	if !wb.Accounts[0].Packages[0].Present || !wb.Accounts[0].Packages[2].Present || wb.Accounts[0].Packages[1].Present {
		t.Fatalf("present flags = %+v", wb.Accounts[0].Packages)
	}

	resp, errHandle := handler.Handle(context.Background(), pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/v0/resource/plugins/expiring-first/data",
	})
	if errHandle != nil {
		t.Fatal(errHandle)
	}
	body := string(resp.Body)
	if !strings.Contains(body, `"packages"`) || !strings.Contains(body, `"Bonus Pack"`) || !strings.Contains(body, `"remain":80`) {
		t.Fatalf("/data missing remaining bars: %s", resp.Body)
	}
	if !strings.Contains(body, `"display_only":false`) || !strings.Contains(body, `"present":false`) {
		t.Fatalf("/data missing present/display_only: %s", resp.Body)
	}

	fn := workBuddyRemainingCellJS()
	if !strings.Contains(fn, "workBuddyBarNames") || !strings.Contains(fn, "['Free Plan Subscription', 'Check-in Bonus Credits', 'Bonus Pack']") {
		t.Fatal("HTML remaining cell does not render three stacked bars")
	}
	if strings.Contains(fn, "account.remaining_percent") {
		t.Fatal("remaining cell still uses a single ranking remaining_percent bar")
	}
	if !strings.Contains(fn, "Not supplied") || !strings.Contains(fn, "display only") || !strings.Contains(fn, "' / '") {
		t.Fatal("HTML remaining cell missing remain/size, display-only chip, or missing copy")
	}
	if !strings.Contains(fn, "left <= 15") {
		t.Fatal("HTML remaining cell does not warn ranked packages at 15 percent left")
	}
	if !strings.Contains(StatusHTML, "Remaining is that account's OAuth") || !strings.Contains(StatusHTML, "function workBuddyAccountCard") {
		t.Fatal("page missing Capacity source note or stacked WorkBuddy account cards")
	}
	if !strings.Contains(StatusHTML, "#workbuddy-accounts .table-wrap { display: none; }") {
		t.Fatal("narrow WorkBuddy table is not replaced by stacked cards")
	}
	if !strings.Contains(StatusHTML, "wb-remain-stack") || !strings.Contains(StatusHTML, "#workbuddy-global .wb-remain-label { flex-direction: column;") {
		t.Fatal("narrow Remaining is not stacked so remain/size can clip")
	}
}

func TestStatusViewWorkBuddyAbsentBonusPackIsNotZeroPercent(t *testing.T) {
	handler, sources := newTestHandler()
	expiry := now.Add(48 * time.Hour)
	sources.workbuddyObs = []probe.WorkBuddyObservation{{
		AuthID: "fps-only.json", ObservedAt: now, PackageName: "Free Plan Subscription",
		Remain: 395, Total: 500, ExpiresAt: expiry, Eligible: true,
		Packages: []freetier.PackageCredit{
			wbCap("Free Plan Subscription", 395, 500, 395, 500, expiry),
		},
	}}
	wb := handler.statusView(context.Background()).WorkBuddyGlobal
	if len(wb.Accounts) != 1 {
		t.Fatalf("accounts = %+v", wb.Accounts)
	}
	assertRemainingBars(t, wb.Accounts[0].Packages, 395, 0, 0)
	bonus := wb.Accounts[0].Packages[2]
	if bonus.Name != "Bonus Pack" || bonus.Present || bonus.Total != 0 || bonus.RemainingPct != 0 || bonus.DisplayOnly {
		t.Fatalf("absent Bonus Pack bar = %+v, want present=false without invented total", bonus)
	}
	if wb.Accounts[0].Packages[1].Present {
		t.Fatalf("absent Check-in marked present: %+v", wb.Accounts[0].Packages[1])
	}
	if wb.Accounts[0].RemainingPct != 79 {
		t.Fatalf("ranking remaining percent = %v, want 79", wb.Accounts[0].RemainingPct)
	}
	fn := workBuddyRemainingCellJS()
	if !strings.Contains(fn, "Not supplied") {
		t.Fatal("missing package UI still renders as 0%")
	}
}

func TestStatusViewWorkBuddyPerAccountRemainingBars(t *testing.T) {
	handler, sources := newTestHandler()
	expiry := now.Add(48 * time.Hour)
	sources.workbuddyObs = []probe.WorkBuddyObservation{
		{
			AuthID: "used-fps.json", ObservedAt: now, PackageName: "Free Plan Subscription",
			Remain: 79, Total: 100, ExpiresAt: expiry, Eligible: true,
			Packages: []freetier.PackageCredit{
				wbCap("Free Plan Subscription", 79, 100, 79, 100, expiry),
			},
		},
		{
			AuthID: "empty-fps.json", ObservedAt: now, PackageName: "Check-in Bonus Credits",
			Remain: 25, Total: 25, ExpiresAt: expiry, Eligible: true,
			Packages: []freetier.PackageCredit{
				wbCap("Free Plan Subscription", 25, 25, 0, 100, expiry),
				wbCap("Check-in Bonus Credits", 25, 25, 25, 25, expiry),
			},
		},
	}
	wb := handler.statusView(context.Background()).WorkBuddyGlobal
	if len(wb.Accounts) != 2 || wb.Accounts[0].AuthID != "used-fps.json" || wb.Accounts[0].FillFirst != 100 {
		t.Fatalf("accounts = %+v, want used FPS fill-first 100", wb.Accounts)
	}
	if wb.Accounts[1].AuthID != "empty-fps.json" || wb.Accounts[1].FillFirst != 99 {
		t.Fatalf("second = %+v, want unused Check-in fill-first 99", wb.Accounts[1])
	}
	if wb.Accounts[0].Packages[0].Remain != 79 || wb.Accounts[0].Packages[0].Total != 100 || !wb.Accounts[0].Packages[0].Present {
		t.Fatalf("used Remaining = %+v, want ranking 79/100", wb.Accounts[0].Packages[0])
	}
	if wb.Accounts[1].Packages[0].Remain != 25 || wb.Accounts[1].Packages[0].Total != 25 || !wb.Accounts[1].Packages[0].Present {
		t.Fatalf("empty Remaining = %+v, want ranking 25/25 present", wb.Accounts[1].Packages[0])
	}
}

func TestStatusViewWorkBuddyIdenticalPackageListsKeepIdenticalRemaining(t *testing.T) {
	handler, sources := newTestHandler()
	expiry := now.Add(48 * time.Hour)
	sameBars := []freetier.PackageCredit{
		wbCap("Free Plan Subscription", 100, 100, 100, 100, expiry),
		wbCap("Check-in Bonus Credits", 0, 75, 0, 75, expiry),
		wbCap("Bonus Pack", 30, 30, 30, 30, expiry),
	}
	sources.workbuddyObs = []probe.WorkBuddyObservation{
		{
			AuthID: "used.json", ObservedAt: now, PackageName: "Free Plan Subscription",
			Remain: 100, Total: 100, ExpiresAt: expiry, Eligible: true, Packages: sameBars,
		},
		{
			AuthID: "other.json", ObservedAt: now, PackageName: "Free Plan Subscription",
			Remain: 100, Total: 100, ExpiresAt: expiry.Add(time.Hour), Eligible: true, Packages: sameBars,
		},
	}
	wb := handler.statusView(context.Background()).WorkBuddyGlobal
	if wb.Accounts[0].FillFirst != 100 || wb.Accounts[1].FillFirst != 99 {
		t.Fatalf("ranking = %+v, want fill-first 100 then 99", wb.Accounts)
	}
	first, second := wb.Accounts[0].Packages, wb.Accounts[1].Packages
	if first[0].Remain != 100 || first[0].Total != 100 || first[1].Remain != 0 || first[1].Total != 75 || first[2].Remain != 30 || first[2].Total != 30 {
		t.Fatalf("Remaining = %+v, want 100/100 0/75 30/30", first)
	}
	if second[0].Remain != first[0].Remain || second[0].Total != first[0].Total ||
		second[1].Remain != first[1].Remain || second[1].Total != first[1].Total ||
		second[2].Remain != first[2].Remain || second[2].Total != first[2].Total {
		t.Fatalf("identical package lists produced different Remaining: %+v vs %+v", first, second)
	}
}

func TestStatusViewWorkBuddyOmittedCapacityRemainIsNotSupplied(t *testing.T) {
	handler, sources := newTestHandler()
	expiry := now.Add(48 * time.Hour)
	sources.workbuddyObs = []probe.WorkBuddyObservation{
		{
			AuthID: "omitted.json", ObservedAt: now, PackageName: "Free Plan Subscription",
			Remain: 10, Total: 25, ExpiresAt: expiry, Eligible: true,
			Packages: []freetier.PackageCredit{
				{Name: "Free Plan Subscription", Remain: 10, Total: 25, ExpiresAt: expiry},
			},
		},
		{
			AuthID: "empty.json", ObservedAt: now, PackageName: "Free Plan Subscription",
			Remain: 0, Total: 25, ExpiresAt: expiry, Eligible: false,
			Packages: []freetier.PackageCredit{
				wbCap("Free Plan Subscription", 0, 25, 0, 100, expiry),
			},
		},
	}
	wb := handler.statusView(context.Background()).WorkBuddyGlobal
	if len(wb.Accounts) != 2 {
		t.Fatalf("accounts = %+v", wb.Accounts)
	}
	var omitted, empty WorkBuddyAccountView
	for _, row := range wb.Accounts {
		switch row.AuthID {
		case "omitted.json":
			omitted = row
		case "empty.json":
			empty = row
		}
	}
	if omitted.Packages[0].Present || omitted.Packages[0].Remain != 0 || omitted.Packages[0].Total != 0 {
		t.Fatalf("incomplete display remain bar = %+v, want Not supplied", omitted.Packages[0])
	}
	if omitted.Packages[1].Present || omitted.Packages[1].Name != "Check-in Bonus Credits" {
		t.Fatalf("absent Check-in = %+v, want Not supplied", omitted.Packages[1])
	}
	if omitted.Remain != 10 || omitted.Total != 25 || omitted.FillFirst != 100 {
		t.Fatalf("omitted ranking = %+v, want cycle 10/25 fill-first 100", omitted)
	}
	if !empty.Packages[0].Present || empty.Packages[0].Remain != 0 || empty.Packages[0].Total != 25 {
		t.Fatalf("explicit Cycle 0/25 bar = %+v, want present verified empty ranking remain", empty.Packages[0])
	}
	if empty.Eligible || empty.FillFirst != 0 {
		t.Fatalf("explicit empty ranking = %+v, want cycle-exhausted fill-first 0", empty)
	}
	body := string(mustWorkBuddyData(t, handler))
	if !strings.Contains(body, `"present":false`) {
		t.Fatalf("/data missing present=false for omitted remain: %s", body)
	}
	fn := workBuddyRemainingCellJS()
	if !strings.Contains(fn, "Not supplied") {
		t.Fatal("omitted remain UI missing Not supplied")
	}
}

func TestStatusViewWorkBuddyMixedIncompleteSameNameIsNotSupplied(t *testing.T) {
	handler, sources := newTestHandler()
	soon := now.Add(time.Hour)
	later := now.Add(48 * time.Hour)
	sources.workbuddyObs = []probe.WorkBuddyObservation{
		{
			AuthID: "mixed.json", ObservedAt: now, PackageName: "Check-in Bonus Credits",
			Remain: 40, Total: 400, ExpiresAt: later, Eligible: true,
			Packages: []freetier.PackageCredit{
				wbCap("Check-in Bonus Credits", 40, 400, 40, 400, later),
				{Name: "Check-in Bonus Credits", Remain: 0, Total: 25, ExpiresAt: soon},
			},
		},
		{
			AuthID: "bonus-size-only.json", ObservedAt: now, PackageName: "Bonus Pack",
			Remain: 0, Total: 100, ExpiresAt: later, Eligible: false,
			Packages: []freetier.PackageCredit{
				{Name: "Bonus Pack", Remain: 0, Total: 100, CapacityTotal: 100},
			},
		},
	}
	wb := handler.statusView(context.Background()).WorkBuddyGlobal
	if wb.NextPick == nil || wb.NextPick.AuthID != "mixed.json" || wb.Accounts[0].FillFirst != 100 {
		t.Fatalf("next pick = %+v, want complete Check-in fill-first 100", wb.NextPick)
	}
	if wb.Accounts[0].Packages[1].Present || wb.Accounts[0].Packages[1].Remain != 0 || wb.Accounts[0].Packages[1].Total != 0 {
		t.Fatalf("mixed Check-in Remaining = %+v, want Not supplied", wb.Accounts[0].Packages[1])
	}
	if wb.Accounts[0].Remain != 40 || wb.Accounts[0].Total != 400 {
		t.Fatalf("mixed ranking = %+v, want complete cycle 40/400", wb.Accounts[0])
	}
	var bonus WorkBuddyAccountView
	for _, row := range wb.Accounts {
		if row.AuthID == "bonus-size-only.json" {
			bonus = row
		}
	}
	if bonus.Packages[2].Present || bonus.Packages[2].Remain != 0 || bonus.Packages[2].Total != 0 {
		t.Fatalf("Repro A Remaining = %+v, want Not supplied not 0/100", bonus.Packages[2])
	}
}

func TestStatusViewWorkBuddyDisplaySourceSelection(t *testing.T) {
	handler, sources := newTestHandler()
	expiry := now.Add(48 * time.Hour)
	sources.workbuddyObs = []probe.WorkBuddyObservation{
		{
			AuthID: "cycle-zero-cap.json", ObservedAt: now, PackageName: "Free Plan Subscription",
			Remain: 79, Total: 100, ExpiresAt: expiry, Eligible: true, Priority: 10,
			Packages: []freetier.PackageCredit{
				wbCap("Free Plan Subscription", 79, 100, 79, 100, expiry),
				wbCap("Bonus Pack", 450, 480, 450, 480, expiry),
			},
		},
		{
			AuthID: "cycle-size-only-cap.json", ObservedAt: now, PackageName: "Free Plan Subscription",
			Remain: 0, Total: 25, ExpiresAt: expiry, Eligible: false,
			Packages: []freetier.PackageCredit{
				{
					Name: "Free Plan Subscription", Remain: 0, Total: 25, ExpiresAt: expiry,
					CapacityRemain: 79, CapacityTotal: 100, CapacityPresent: true,
				},
			},
		},
		{
			AuthID: "cycle-used-adjust.json", ObservedAt: now, PackageName: "Free Plan Subscription",
			Remain: 60, Total: 100, ExpiresAt: expiry, Eligible: true, Priority: 1,
			Packages: []freetier.PackageCredit{
				wbCap("Free Plan Subscription", 60, 100, 60, 100, expiry),
			},
		},
	}
	wb := handler.statusView(context.Background()).WorkBuddyGlobal
	byID := map[string]WorkBuddyAccountView{}
	for _, row := range wb.Accounts {
		byID[row.AuthID] = row
	}
	case1 := byID["cycle-zero-cap.json"]
	if !case1.Packages[0].Present || case1.Packages[0].Remain != 79 || case1.Packages[0].Total != 100 {
		t.Fatalf("case 1 Remaining = %+v, want 79/100 present", case1.Packages[0])
	}
	if case1.Remain != 79 || case1.Total != 100 || case1.FillFirst != 100 {
		t.Fatalf("case 1 ranking = %+v, want 79/100 fill-first 100", case1)
	}
	if !case1.Packages[2].Present || case1.Packages[2].Remain != 450 || case1.Packages[2].Total != 480 || case1.Packages[2].DisplayOnly {
		t.Fatalf("Bonus Pack Remaining = %+v, want ranking-eligible Bonus Pack 450/480", case1.Packages[2])
	}
	case2 := byID["cycle-size-only-cap.json"]
	if case2.Packages[0].Present || case2.Packages[0].Remain != 0 || case2.Packages[0].Total != 0 {
		t.Fatalf("case 2 Remaining = %+v, want Not supplied", case2.Packages[0])
	}
	if case2.Remain != 0 || case2.Total != 25 || case2.Eligible || case2.FillFirst != 0 {
		t.Fatalf("case 2 ranking = %+v, want 0/25 exhausted fill-first 0", case2)
	}
	case3 := byID["cycle-used-adjust.json"]
	if !case3.Packages[0].Present || case3.Packages[0].Remain != 60 || case3.Packages[0].Total != 100 {
		t.Fatalf("case 3 Remaining = %+v, want 60/100 present", case3.Packages[0])
	}
	if case3.Remain != 60 || case3.Total != 100 || case3.FillFirst != 99 {
		t.Fatalf("case 3 ranking = %+v, want 60/100 fill-first 99", case3)
	}
}

func TestStatusViewWorkBuddySumsSameNameRemain(t *testing.T) {
	handler, sources := newTestHandler()
	soon := now.Add(time.Hour)
	later := now.Add(48 * time.Hour)
	sources.workbuddyObs = []probe.WorkBuddyObservation{
		{
			AuthID: "used-fps.json", ObservedAt: now, PackageName: "Free Plan Subscription",
			Remain: 0, Total: 25, ExpiresAt: later, Eligible: false,
			Packages: []freetier.PackageCredit{
				wbCap("Free Plan Subscription", 0, 25, 79, 100, later),
				wbCap("Check-in Bonus Credits", 0, 25, 45, 425, later),
				wbCap("Bonus Pack", 30, 30, 30, 30, later),
				wbCap("Bonus Pack", 420, 450, 420, 450, later),
			},
		},
		{
			AuthID: "used-checkin.json", ObservedAt: now, PackageName: "Check-in Bonus Credits",
			Remain: 5, Total: 25, ExpiresAt: soon, Eligible: true,
			Packages: []freetier.PackageCredit{
				wbCap("Check-in Bonus Credits", 5, 25, 5, 25, soon),
				wbCap("Check-in Bonus Credits", 40, 400, 55, 425, later),
				wbCap("Bonus Pack", 30, 30, 30, 30, later),
				wbCap("Bonus Pack", 420, 450, 420, 450, later),
			},
		},
	}
	wb := handler.statusView(context.Background()).WorkBuddyGlobal
	if wb.NextPick == nil || wb.NextPick.AuthID != "used-checkin.json" || wb.Accounts[0].FillFirst != 100 {
		t.Fatalf("next pick = %+v, want cycle-remaining Check-in fill-first 100", wb.NextPick)
	}
	if wb.Accounts[1].AuthID != "used-fps.json" || !wb.Accounts[1].Eligible || wb.Accounts[1].FillFirst != 99 || wb.Accounts[1].Package != "Bonus Pack" {
		t.Fatalf("second = %+v, want remaining Bonus Pack fill-first 99", wb.Accounts[1])
	}
	if wb.Accounts[1].Packages[0].Remain != 0 || wb.Accounts[1].Packages[0].Total != 25 || !wb.Accounts[1].Packages[0].Present {
		t.Fatalf("exhausted FPS Remaining = %+v, want ranking 0/25 present", wb.Accounts[1].Packages[0])
	}
	if wb.Accounts[1].Packages[2].Remain != 450 || wb.Accounts[1].Packages[2].Total != 480 || !wb.Accounts[1].Packages[2].Present {
		t.Fatalf("exhausted Bonus Pack Remaining = %+v, want SUM 450/480", wb.Accounts[1].Packages[2])
	}
	if wb.Accounts[0].Remain != 5 || wb.Accounts[0].Total != 25 {
		t.Fatalf("ranking remain = %v/%v, want sooner cycle 5/25", wb.Accounts[0].Remain, wb.Accounts[0].Total)
	}
	if wb.Accounts[0].Packages[1].Remain != 45 || wb.Accounts[0].Packages[1].Total != 425 {
		t.Fatalf("duplicate Check-in bar = %+v, want SUM 45/425", wb.Accounts[0].Packages[1])
	}
	if wb.Accounts[0].Packages[2].Remain != 450 || wb.Accounts[0].Packages[2].Total != 480 {
		t.Fatalf("Check-in Bonus Pack bar = %+v, want SUM 450/480", wb.Accounts[0].Packages[2])
	}
	body := string(mustWorkBuddyData(t, handler))
	if !strings.Contains(body, `"remain":45`) || !strings.Contains(body, `"total":425`) {
		t.Fatalf("/data missing summed remaining JSON: %s", body)
	}
}

func wbCap(name string, remain, total, capRemain, capTotal float64, exp time.Time) freetier.PackageCredit {
	return freetier.PackageCredit{
		Name:            name,
		Remain:          remain,
		Total:           total,
		ExpiresAt:       exp,
		CapacityRemain:  capRemain,
		CapacityTotal:   capTotal,
		CapacityPresent: capTotal > 0,
		DisplayRemain:   remain,
		DisplayTotal:    total,
		DisplayPresent:  true,
	}
}

func mustWorkBuddyData(t *testing.T, handler *Handler) []byte {
	t.Helper()
	resp, errHandle := handler.Handle(context.Background(), pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/v0/resource/plugins/expiring-first/data",
	})
	if errHandle != nil {
		t.Fatal(errHandle)
	}
	return resp.Body
}

func workBuddyRemainingCellJS() string {
	start := strings.Index(StatusHTML, "var workBuddyBarNames")
	if start < 0 {
		return ""
	}
	endRel := strings.Index(StatusHTML[start:], "function workBuddyAccountCell")
	if endRel < 0 {
		return StatusHTML[start:]
	}
	return StatusHTML[start : start+endRel]
}

func assertRemainingBars(t *testing.T, bars []WorkBuddyPackageView, fpsRemain, checkinRemain, bonusRemain float64) {
	t.Helper()
	if len(bars) != 3 {
		t.Fatalf("packages = %+v, want 3 remaining bars", bars)
	}
	want := []struct {
		name   string
		remain float64
	}{
		{"Free Plan Subscription", fpsRemain},
		{"Check-in Bonus Credits", checkinRemain},
		{"Bonus Pack", bonusRemain},
	}
	for i, row := range want {
		if bars[i].Name != row.name || bars[i].Remain != row.remain {
			t.Fatalf("packages[%d] = %+v, want name %q remain %v", i, bars[i], row.name, row.remain)
		}
		if row.remain == 0 && bars[i].Total != 0 {
			t.Fatalf("packages[%d] invented total %+v", i, bars[i])
		}
		if row.remain > 0 && !bars[i].Present {
			t.Fatalf("packages[%d] remain %v marked missing: %+v", i, row.remain, bars[i])
		}
		if row.remain == 0 && bars[i].Total == 0 && bars[i].Present {
			t.Fatalf("packages[%d] missing row marked present: %+v", i, bars[i])
		}
	}
}

func TestStatusViewHidesWorkBuddyGlobalWhenDisabled(t *testing.T) {
	handler, sources := newTestHandler()
	sources.extraConfig = "workbuddy_global_expiry_first: false\n"
	sources.workbuddyObs = []probe.WorkBuddyObservation{{
		AuthID: "workbuddyglobal-206c1234.json", ObservedAt: now, PackageName: "Free Plan Subscription",
		Remain: 10, Total: 100, ExpiresAt: now.Add(time.Hour), Eligible: true,
	}}
	view := handler.statusView(context.Background())
	if view.WorkBuddyGlobal.Enabled || len(view.WorkBuddyGlobal.Accounts) != 0 || view.WorkBuddyGlobal.NextPick != nil {
		t.Fatalf("disabled WorkBuddy view = %+v", view.WorkBuddyGlobal)
	}
}

func TestCombinedAccountsUnchangedWithWorkBuddyObservations(t *testing.T) {
	handler, sources := newTestHandler()
	before := handler.statusView(context.Background())
	sources.workbuddyObs = []probe.WorkBuddyObservation{{
		AuthID: "workbuddyglobal-206c1234.json", ObservedAt: now, PackageName: "Free Plan Subscription",
		Remain: 10, Total: 100, ExpiresAt: now.Add(time.Hour), Eligible: true,
	}}
	after := handler.statusView(context.Background())
	if len(before.CombinedAccounts) != len(after.CombinedAccounts) {
		t.Fatalf("combined_accounts length changed: %d -> %d", len(before.CombinedAccounts), len(after.CombinedAccounts))
	}
	for i := range before.CombinedAccounts {
		if before.CombinedAccounts[i].AuthID != after.CombinedAccounts[i].AuthID ||
			before.CombinedAccounts[i].FillFirst != after.CombinedAccounts[i].FillFirst ||
			before.CombinedAccounts[i].Order != after.CombinedAccounts[i].Order {
			t.Fatalf("combined_accounts[%d] changed: %+v -> %+v", i, before.CombinedAccounts[i], after.CombinedAccounts[i])
		}
	}
	if !after.WorkBuddyGlobal.Enabled || len(after.WorkBuddyGlobal.Accounts) != 1 {
		t.Fatalf("expected WorkBuddy JSON alongside unchanged Codex rows: %+v", after.WorkBuddyGlobal)
	}
}

func TestStatusViewWorkBuddyStaleErrorKPIAndPills(t *testing.T) {
	handler, sources := newTestHandler()
	expiry := now.Add(48 * time.Hour)
	sources.workbuddyObs = []probe.WorkBuddyObservation{
		{
			AuthID: "live-a.json", ObservedAt: now, PackageName: "Free Plan Subscription",
			Remain: 40, Total: 100, ExpiresAt: expiry, Eligible: true,
			Packages: []freetier.PackageCredit{wbCap("Free Plan Subscription", 40, 100, 40, 100, expiry)},
		},
		{
			AuthID: "live-b.json", ObservedAt: now, PackageName: "Free Plan Subscription",
			Remain: 30, Total: 100, ExpiresAt: expiry, Eligible: true,
			Packages: []freetier.PackageCredit{wbCap("Free Plan Subscription", 30, 100, 30, 100, expiry)},
		},
		{
			AuthID: "live-c.json", ObservedAt: now, PackageName: "Check-in Bonus Credits",
			Remain: 20, Total: 100, ExpiresAt: expiry, Eligible: true,
			Packages: []freetier.PackageCredit{wbCap("Check-in Bonus Credits", 20, 100, 20, 100, expiry)},
		},
		{
			AuthID: "stale-a.json", ObservedAt: now, PackageName: "Free Plan Subscription",
			Remain: 40, Total: 100, ExpiresAt: expiry, Eligible: false, Stale: true,
			StaleReason: "billing status 429", FetchError: "billing status 429",
			Packages: []freetier.PackageCredit{wbCap("Free Plan Subscription", 40, 100, 40, 100, expiry)},
		},
		{
			AuthID: "stale-b.json", ObservedAt: now, PackageName: "Free Plan Subscription",
			Remain: 40, Total: 100, ExpiresAt: expiry, Eligible: false, Stale: true,
			StaleReason: "billing status 500", FetchError: "billing status 500",
			Packages: []freetier.PackageCredit{wbCap("Free Plan Subscription", 40, 100, 40, 100, expiry)},
		},
		{
			AuthID: "error-a.json", FetchError: "billing status 401", Eligible: false,
		},
	}
	wb := handler.statusView(context.Background()).WorkBuddyGlobal
	if wb.Observed != 6 || wb.Eligible != 3 || wb.Stale != 2 || wb.Errors != 1 {
		t.Fatalf("KPI counts observed=%d eligible=%d stale=%d errors=%d exhausted=%d", wb.Observed, wb.Eligible, wb.Stale, wb.Errors, wb.Exhausted)
	}
	if fmt.Sprintf("%d of %d", wb.Eligible, wb.Observed) == "3 of 3" {
		t.Fatal("KPI must not report 3 of 3 for 6 listed / 3 live")
	}
	if wb.NextPick == nil || wb.NextPick.State != "eligible" {
		t.Fatalf("next pick = %+v, want a live eligible row", wb.NextPick)
	}
	byID := map[string]WorkBuddyAccountView{}
	for _, row := range wb.Accounts {
		byID[row.AuthID] = row
		if strings.Contains(strings.ToLower(row.AuthID), "workbuddy") {
			continue
		}
	}
	if byID["stale-a.json"].State != "stale" || !byID["stale-a.json"].Stale || byID["stale-a.json"].Eligible || byID["stale-a.json"].Next {
		t.Fatalf("stale row looks live: %+v", byID["stale-a.json"])
	}
	if byID["stale-a.json"].Remain != 40 || !byID["stale-a.json"].Packages[0].Present {
		t.Fatalf("stale remaining missing: %+v", byID["stale-a.json"])
	}
	if byID["error-a.json"].State != "error" || byID["error-a.json"].Eligible || byID["error-a.json"].Packages[0].Present {
		t.Fatalf("error row = %+v, want Not supplied", byID["error-a.json"])
	}
	if !strings.Contains(StatusHTML, "pill warn', 'stale'") {
		t.Fatal("page missing stale pill")
	}
	if !strings.Contains(StatusHTML, "pill bad', 'error'") {
		t.Fatal("page missing error pill")
	}
	if !strings.Contains(StatusHTML, "eligibleNoteParts") || !strings.Contains(StatusHTML, "listed auths") {
		t.Fatal("page KPI note does not mention stale/error counts")
	}
	for _, row := range handler.statusView(context.Background()).CombinedAccounts {
		if strings.Contains(strings.ToLower(row.AuthID), "stale") || row.Provider == "workbuddyglobal" {
			t.Fatalf("WorkBuddy leaked into combined_accounts: %+v", row)
		}
	}
}

func TestStatusViewWorkBuddyBonusExpiryLeadsByDefault(t *testing.T) {
	handler, sources := newTestHandler()
	early := now.Add(time.Hour)
	later := now.Add(48 * time.Hour)
	sources.workbuddyObs = []probe.WorkBuddyObservation{
		{AuthID: "used-fps.json", ObservedAt: now, PackageName: "Free Plan Subscription", Remain: 10, Total: 100, ExpiresAt: later, Eligible: true, Packages: []freetier.PackageCredit{wbCap("Free Plan Subscription", 10, 100, 10, 100, later)}},
		{AuthID: "bonus.json", ObservedAt: now, PackageName: "Free Plan Subscription", Remain: 100, Total: 100, ExpiresAt: later, Eligible: true, Packages: []freetier.PackageCredit{wbCap("Free Plan Subscription", 100, 100, 100, 100, later), wbCap("Bonus Pack", 30, 30, 30, 30, early)}},
	}
	wb := handler.statusView(context.Background()).WorkBuddyGlobal
	if !wb.Enabled || wb.NextPick == nil || wb.NextPick.AuthID != "bonus.json" || wb.NextPick.Package != "Bonus Pack" || wb.NextPick.FillFirst != 100 || wb.NextPick.ExpiresAt == nil || !wb.NextPick.ExpiresAt.Equal(early) {
		t.Fatalf("default Bonus Pack next pick = %+v", wb)
	}
	if wb.NextPick.Packages[2].DisplayOnly || !wb.NextPick.Packages[2].Present {
		t.Fatalf("Bonus Pack bar must participate in ranking: %+v", wb.NextPick.Packages[2])
	}
	if strings.Contains(StatusHTML, "name.toLowerCase() === 'bonus pack'") || strings.Contains(StatusHTML, "Bonus Pack</strong> (display only)") {
		t.Fatal("console still forces Bonus Pack to display only")
	}
}

func TestStatusViewWorkBuddyEqualExpiryPermutations(t *testing.T) {
	expiry := now.Add(time.Hour)
	for _, mixed := range []bool{false, true} {
		for _, preferUsed := range []bool{true, false} {
			for _, reverse := range []bool{false, true} {
				handler, sources := newTestHandler()
				sources.extraConfig = fmt.Sprintf("prefer_used: %v\n", preferUsed)
				name := "Bonus Pack"
				if mixed {
					name = "Free Plan Subscription"
				}
				rows := []freetier.PackageCredit{wbCap(name, 100, 100, 100, 100, expiry), wbCap("Bonus Pack", 10, 100, 10, 100, expiry)}
				if reverse {
					rows[0], rows[1] = rows[1], rows[0]
				}
				sources.workbuddyObs = []probe.WorkBuddyObservation{
					{AuthID: "a.json", Priority: 100, ObservedAt: now, Packages: rows},
					{AuthID: "b.json", Priority: 50, ObservedAt: now, Packages: []freetier.PackageCredit{wbCap("Bonus Pack", 50, 100, 50, 100, expiry)}},
				}
				wb := handler.statusView(context.Background()).WorkBuddyGlobal
				wantName, wantRemain := "Bonus Pack", float64(10)
				if mixed && !preferUsed {
					wantName, wantRemain = "Free Plan Subscription", 100
				}
				if wb.NextPick == nil || wb.NextPick.AuthID != "a.json" || wb.NextPick.Package != wantName || wb.NextPick.Remain != wantRemain || wb.NextPick.FillFirst != 100 || len(wb.Accounts) != 2 || wb.Accounts[1].FillFirst != 99 {
					t.Fatalf("mixed=%v prefer_used=%v reverse=%v view=%+v", mixed, preferUsed, reverse, wb)
				}
				bonusRemain, bonusTotal := float64(110), float64(200)
				if mixed {
					bonusRemain, bonusTotal = 10, 100
				}
				if bar := wb.NextPick.Packages[2]; !bar.Present || bar.Remain != bonusRemain || bar.Total != bonusTotal {
					t.Fatalf("Bonus display sum changed: %+v", bar)
				}
			}
		}
	}
}
