package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/karlorz/cpa-expiring-first/internal/live"
	probehost "github.com/karlorz/cpa-expiring-first/internal/probe/host"
	"github.com/karlorz/cpa-expiring-first/internal/router"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

var testNow = time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)

// decodePick runs the plugin's pick entry point and returns the scheduling response.
func decodePick(t *testing.T, req pluginapi.SchedulerPickRequest) pluginapi.SchedulerPickResponse {
	t.Helper()
	raw, errMarshal := json.Marshal(req)
	if errMarshal != nil {
		t.Fatal(errMarshal)
	}
	envelopeRaw, errPick := pick(raw)
	if errPick != nil {
		t.Fatal(errPick)
	}
	var envelope struct {
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
	}
	if errUnmarshal := json.Unmarshal(envelopeRaw, &envelope); errUnmarshal != nil {
		t.Fatal(errUnmarshal)
	}
	if !envelope.OK {
		t.Fatalf("pick envelope not ok: %s", envelopeRaw)
	}
	var resp pluginapi.SchedulerPickResponse
	if errUnmarshal := json.Unmarshal(envelope.Result, &resp); errUnmarshal != nil {
		t.Fatal(errUnmarshal)
	}
	return resp
}

func codexPick(model string, candidates ...pluginapi.SchedulerAuthCandidate) pluginapi.SchedulerPickRequest {
	return pluginapi.SchedulerPickRequest{
		Provider:   "codex",
		Providers:  []string{"codex"},
		Model:      model,
		Candidates: candidates,
	}
}

// TestLiveRequestUsesAllowlistBeforeRanking checks that a Live request is answered from this
// plugin's own allowlist, ahead of the weekly-soonest ranking.
func TestLiveRequestUsesAllowlistBeforeRanking(t *testing.T) {
	liveSelector.Configure(live.Config{AuthIDs: []string{"codex-live.json"}, Strategy: live.DefaultStrategy, FailClosed: true})
	t.Cleanup(func() { liveSelector.Configure(live.Config{}) })

	resp := decodePick(t, codexPick(live.Model,
		pluginapi.SchedulerAuthCandidate{ID: "codex-other.json", Priority: 100},
		pluginapi.SchedulerAuthCandidate{ID: "codex-live.json"},
	))
	if !resp.Handled || resp.AuthID != "codex-live.json" {
		t.Fatalf("pick = %+v, want the allowlisted live credential", resp)
	}
}

// TestLiveRequestWithoutAllowlistUsesAvailableCodex checks that a Live request with no
// live_auth_ids uses available Codex OAuth instead of weekly-soonest ranking.
func TestLiveRequestWithoutAllowlistUsesAvailableCodex(t *testing.T) {
	liveSelector.Configure(live.Config{})
	t.Cleanup(func() { liveSelector.Configure(live.Config{}) })
	now := time.Now()
	memoryQuota.Replace(router.Quota{
		"codex-a.json": {UpdatedAt: now, Windows: []router.QuotaWindow{{Minutes: 10080, UsedPercent: 0, ResetsAt: now.Add(24 * time.Hour)}}},
	})
	t.Cleanup(func() { memoryQuota.Replace(nil) })

	resp := decodePick(t, codexPick(live.Model, pluginapi.SchedulerAuthCandidate{ID: "codex-a.json"}))
	if !resp.Handled || resp.AuthID != "codex-a.json" {
		t.Fatalf("pick = %+v, want available Codex credential", resp)
	}
}

// TestLiveRequestWithoutAllowlistIsUnhandledWhenNoSource checks that a Live request with no
// Codex OAuth is left to the host's built-in scheduler.
func TestLiveRequestWithoutAllowlistIsUnhandledWhenNoSource(t *testing.T) {
	liveSelector.Configure(live.Config{})
	t.Cleanup(func() { liveSelector.Configure(live.Config{}) })

	resp := decodePick(t, codexPick(live.Model, pluginapi.SchedulerAuthCandidate{
		ID: "codex-key.json", Attributes: map[string]string{"auth_kind": "apikey"},
	}))
	if resp.Handled {
		t.Fatalf("pick = %+v, want unhandled so the host decides", resp)
	}
}

// TestNonLiveAntigravityRequestUsesWeeklySoonest checks that an ordinary Antigravity request is
// answered by the weekly-soonest ranking over the probe readings.
func TestNonLiveAntigravityRequestUsesWeeklySoonest(t *testing.T) {
	liveSelector.Configure(live.Config{})
	scheduler.Configure(router.DefaultConfig())
	scheduler.UseQuota(router.NewOverlayQuota(memoryQuota, nil, router.DefaultMaxAge))
	now := time.Now()
	memoryQuota.Replace(router.Quota{
		// sooner.json resets first but its weekly window is exhausted.
		"sooner.json": {UpdatedAt: now, Windows: []router.QuotaWindow{{Minutes: 10080, UsedPercent: 100, ResetsAt: now.Add(12 * time.Hour)}}},
		"later.json":  {UpdatedAt: now, Windows: []router.QuotaWindow{{Minutes: 10080, UsedPercent: 10, ResetsAt: now.Add(72 * time.Hour)}}},
	})
	t.Cleanup(func() {
		memoryQuota.Replace(nil)
		scheduler.UseQuota(nil)
	})

	req := pluginapi.SchedulerPickRequest{
		Provider:  "antigravity",
		Providers: []string{"antigravity"},
		Model:     "gemini-3-pro",
		Candidates: []pluginapi.SchedulerAuthCandidate{
			{ID: "sooner.json", Provider: "antigravity", Priority: 100},
			{ID: "later.json", Provider: "antigravity"},
		},
	}
	resp := decodePick(t, req)
	if !resp.Handled || resp.AuthID != "later.json" {
		t.Fatalf("pick = %+v, want later.json from the weekly-soonest ranking", resp)
	}
}

// TestCodexWebsocketPoolsStayUnhandled keeps the host's websocket preference intact.
func TestCodexWebsocketPoolsStayUnhandled(t *testing.T) {
	scheduler.Configure(router.DefaultConfig())
	scheduler.UseQuota(router.NewOverlayQuota(memoryQuota, nil, router.DefaultMaxAge))
	now := time.Now()
	memoryQuota.Replace(router.Quota{
		"codex-ws.json": {UpdatedAt: now, Windows: []router.QuotaWindow{{Minutes: 10080, UsedPercent: 0, ResetsAt: now.Add(24 * time.Hour)}}},
	})
	t.Cleanup(func() {
		memoryQuota.Replace(nil)
		scheduler.UseQuota(nil)
	})

	req := codexPick("gpt-5-codex", pluginapi.SchedulerAuthCandidate{
		ID:         "codex-ws.json",
		Provider:   "codex",
		Attributes: map[string]string{"websockets": "true"},
	})
	if resp := decodePick(t, req); resp.Handled {
		t.Fatalf("pick = %+v, want unhandled for a websocket-capable Codex pool", resp)
	}
}

func TestPreviewCandidatesPreserveRuntimeEligibility(t *testing.T) {
	files := []pluginapi.HostAuthFileEntry{
		{ID: "ready", Provider: "antigravity", Priority: 42},
		{ID: "disabled", Provider: "antigravity", Disabled: true},
		{ID: "unavailable", Provider: "antigravity", Unavailable: true},
		{ID: "cooldown", Provider: "antigravity", NextRetryAfter: testNow.Add(time.Hour)},
		{ID: "ws", Type: "codex", Websockets: true},
	}
	got := previewCandidates(files)
	if len(got["antigravity"]) != 4 || got["antigravity"][0].ID != "ready" || got["antigravity"][0].Priority != 42 {
		t.Fatalf("eligible antigravity candidates = %+v", got["antigravity"])
	}
	if got["antigravity"][1].Attributes["disabled"] != "true" || got["antigravity"][2].Attributes["unavailable"] != "true" {
		t.Fatal("excluded runtime metadata missing")
	}
	if len(got["codex"]) != 1 || got["codex"][0].Attributes["websockets"] != "true" {
		t.Fatalf("codex candidates = %+v", got["codex"])
	}
}

func TestQuotaOverlayUsesReconfiguredMaxAge(t *testing.T) {
	const authID = "overlay-account"
	now := time.Now()
	path := t.TempDir() + "/quota.json"
	body := fmt.Sprintf(`{"schema":%q,"accounts":[{"auth_id":%q,"updated_at":%q,"windows":[{"window_minutes":10080,"used_percent":20}]}]}`, router.QuotaSchema, authID, now.Add(-10*time.Minute).UTC().Format(time.RFC3339))
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { attachQuotaFile("", router.DefaultMaxAge) })
	attachQuotaFile(path, 5*time.Minute)
	if _, ok := scheduler.QuotaSnapshot()[authID]; ok {
		t.Fatal("overlay included expired reading")
	}
	attachQuotaFile(path, 20*time.Minute)
	if _, ok := scheduler.QuotaSnapshot()[authID]; !ok {
		t.Fatal("reconfigured overlay omitted fresh reading")
	}
}

func TestConfiguredLivePoolRejectsUnavailableCredentials(t *testing.T) {
	cfg, err := router.ParseConfig([]byte("live_auth_ids: [live-a, live-b, live-c]\nfail_closed: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	attachLive(cfg)
	t.Cleanup(func() { liveSelector.Configure(live.Config{}) })
	resp := decodePick(t, codexPick(live.Model, pluginapi.SchedulerAuthCandidate{ID: "ordinary"}))
	if !resp.Handled || !resp.Reject || resp.RejectCode != live.RejectCodeLiveUnavailable {
		t.Fatalf("pick = %+v, want fail-closed rejection", resp)
	}
}

func TestConfigFieldsDeclarePluginDefaults(t *testing.T) {
	cfg, err := router.ParseConfig(nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]pluginapi.ConfigField{}
	for _, field := range configFields() {
		got[field.Name] = field
	}
	for _, name := range []string{
		"providers", "quota_file", "max_age", "reserve_percent", "clear_stale_cooldowns",
		"switch_after", "pins_file", "probe_interval", "preview_models",
		"probe_antigravity_claude_gpt", "write_priorities", "prefer_used", "prefer_unused_codex", "codex_window_start_ping", "codex_window_start_after", "codex_window_start_jitter", "codex_window_start_model", "live_auth_ids", "live_state_file", "live_access_log", "fail_closed", "fill_first_pins", "fill_first_pins_file", "workbuddy_global_expiry_first",
	} {
		field, ok := got[name]
		if !ok || field.Description == "" {
			t.Errorf("config field %s missing from the Plugins form", name)
		}
	}
	if !strings.Contains(got["max_age"].Description, "30m") || !strings.Contains(got["write_priorities"].Description, "Default true") || !strings.Contains(got["prefer_used"].Description, "Default true") || !strings.Contains(got["prefer_unused_codex"].Description, "Default true") || !strings.Contains(got["codex_window_start_ping"].Description, "Default true") || !strings.Contains(got["codex_window_start_after"].Description, "30m") || !strings.Contains(got["codex_window_start_model"].Description, "gpt-6-luna") || !strings.Contains(got["probe_antigravity_claude_gpt"].Description, "Default false") || !strings.Contains(got["live_auth_ids"].Description, "all available Codex") || !strings.Contains(got["live_auth_ids"].Description, "live_oauth_ids") || !strings.Contains(got["live_access_log"].Description, "1h") {
		t.Fatalf("form descriptions missing defaults")
	}
	if cfg.MaxAge() != 30*time.Minute || cfg.ProbeInterval() != 5*time.Minute || !cfg.WritePriorities() || !cfg.PreferUsed() || !cfg.PreferUnusedCodex() || !cfg.CodexWindowStartPing() || cfg.CodexWindowStartAfter() != 30*time.Minute || cfg.ProbeAntigravityClaudeGPT() {
		t.Fatalf("ParseConfig defaults = max_age=%s probe_interval=%s write_priorities=%v prefer_used=%v prefer_unused_codex=%v ping=%v after=%s claude_gpt=%v", cfg.MaxAge(), cfg.ProbeInterval(), cfg.WritePriorities(), cfg.PreferUsed(), cfg.PreferUnusedCodex(), cfg.CodexWindowStartPing(), cfg.CodexWindowStartAfter(), cfg.ProbeAntigravityClaudeGPT())
	}
	if got["workbuddy_global_expiry_first"].Type != pluginapi.ConfigFieldTypeBoolean || !strings.Contains(got["workbuddy_global_expiry_first"].Description, "Default true") || !strings.Contains(got["workbuddy_global_expiry_first"].Description, "Bonus Pack") || !cfg.WorkBuddyGlobalExpiryFirst() {
		t.Fatalf("workbuddy_global_expiry_first field or default mismatch: %+v enabled=%v", got["workbuddy_global_expiry_first"], cfg.WorkBuddyGlobalExpiryFirst())
	}
}

type wbMainHost struct {
	dir       string
	mu        sync.Mutex
	files     []probehost.AuthFile
	auth      map[string]json.RawMessage
	saves     []string
	urls      []string
	bodies    map[string][]byte
	codexBody []byte
}

func (f *wbMainHost) ListAuthFiles(ctx context.Context) ([]probehost.AuthFile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]probehost.AuthFile, len(f.files))
	copy(out, f.files)
	return out, nil
}

func (f *wbMainHost) GetAuth(ctx context.Context, authIndex string) (probehost.AuthDocument, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, okAuth := f.auth[authIndex]
	if !okAuth {
		return probehost.AuthDocument{}, errors.New("missing auth")
	}
	name := authIndex
	for _, file := range f.files {
		if file.AuthIndex == authIndex {
			name = file.ID
			break
		}
	}
	return probehost.AuthDocument{AuthIndex: authIndex, Name: name, Path: filepath.Join(f.dir, name), JSON: append([]byte(nil), raw...)}, nil
}

func (f *wbMainHost) SaveAuth(ctx context.Context, name string, raw json.RawMessage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saves = append(f.saves, name)
	for i, file := range f.files {
		if file.Name != name {
			continue
		}
		if err := os.WriteFile(filepath.Join(f.dir, name), raw, 0o600); err != nil {
			return err
		}
		f.auth[file.AuthIndex] = append([]byte(nil), raw...)
		var object map[string]json.RawMessage
		if err := json.Unmarshal(raw, &object); err != nil {
			return err
		}
		return json.Unmarshal(object["priority"], &f.files[i].Priority)
	}
	return errors.New("unknown auth save name")
}

func (f *wbMainHost) HTTPDo(ctx context.Context, req probehost.HTTPRequest) (probehost.HTTPResponse, error) {
	f.mu.Lock()
	f.urls = append(f.urls, req.URL)
	f.mu.Unlock()
	if strings.Contains(req.URL, "get-user-resource") {
		f.mu.Lock()
		body := f.bodies[req.AuthIndex]
		f.mu.Unlock()
		if body == nil {
			return probehost.HTTPResponse{}, errors.New("no meter body")
		}
		return probehost.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
	}
	if strings.Contains(req.URL, "wham/usage") {
		return probehost.HTTPResponse{StatusCode: http.StatusOK, Body: f.codexBody}, nil
	}
	return probehost.HTTPResponse{}, errors.New("unexpected url")
}

func (f *wbMainHost) meterCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	count := 0
	for _, u := range f.urls {
		if strings.Contains(u, "workbuddy.ai") {
			count++
		}
	}
	return count
}

func (f *wbMainHost) saveNames() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.saves...)
}

func setupWorkBuddyMain(t *testing.T, yaml string) {
	t.Helper()
	t.Cleanup(func() {
		probeWorker.Configure(router.DefaultConfig())
		probeWorker.SetBeforeCodexPriorityWrite(nil)
		memoryQuota.Replace(nil)
		scheduler.Configure(router.DefaultConfig())
		scheduler.UseQuota(router.NewOverlayQuota(memoryQuota, nil, router.DefaultMaxAge))
		liveSelector.Configure(live.Config{})
	})
	cfg, errParse := router.ParseConfig([]byte(yaml))
	if errParse != nil {
		t.Fatal(errParse)
	}
	liveSelector.Configure(live.Config{})
	probeWorker.SetBeforeCodexPriorityWrite(nil)
	scheduler.Configure(cfg)
	scheduler.UseQuota(router.NewOverlayQuota(memoryQuota, nil, cfg.MaxAge()))
	memoryQuota.Replace(nil)
	probeWorker.Configure(cfg)
}

func wbMainMeterBody(t *testing.T, packName string, remain int64, exp time.Time) []byte {
	t.Helper()
	loc := time.FixedZone("CST", 8*3600)
	raw, errMarshal := json.Marshal(map[string]any{
		"code": 0,
		"data": map[string]any{
			"Response": map[string]any{
				"Data": map[string]any{
					"Accounts": []map[string]any{{
						"PackageName":         packName,
						"CapacitySize":        1000,
						"CapacityRemain":      remain,
						"CapacityUsed":        1000 - remain,
						"CycleCapacitySize":   1000,
						"CycleCapacityRemain": remain,
						"CycleEndTime":        exp.In(loc).Format("2006-01-02 15:04:05"),
					}},
				},
			},
		},
	})
	if errMarshal != nil {
		t.Fatal(errMarshal)
	}
	return raw
}

func TestPickWorkBuddyGlobalExpiryEndToEndAndDelegation(t *testing.T) {
	setupWorkBuddyMain(t, "workbuddy_global_expiry_first: true\nwrite_priorities: true\n")
	now := time.Now().UTC().Truncate(time.Second)
	fake := &wbMainHost{
		dir:       t.TempDir(),
		auth:      map[string]json.RawMessage{},
		bodies:    map[string][]byte{},
		codexBody: []byte(`{"plan_type":"plus","rate_limit":{"secondary_window":{"used_percent":25,"reset_at":"` + now.Add(72*time.Hour).Format(time.RFC3339) + `","limit_window_seconds":604800}}}`),
	}
	addFile := func(id, provider string, doc map[string]any) {
		raw, _ := json.Marshal(doc)
		idx := "idx-" + id
		fake.files = append(fake.files, probehost.AuthFile{ID: id, Name: id, AuthIndex: idx, Provider: provider, Type: provider})
		fake.auth[idx] = raw
		if err := os.WriteFile(filepath.Join(fake.dir, id), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	addFile("wb-later.json", "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-later"})
	addFile("wb-soon.json", "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-soon"})
	addFile("wb-cn.json", "freetier", map[string]any{"vendor": "workbuddycn", "access_token": "tok-cn", "domain": "www.workbuddy.cn"})
	addFile("codex-main.json", "codex", map[string]any{"access_token": "codex-tok"})
	fake.bodies["idx-wb-later.json"] = wbMainMeterBody(t, "Free Plan Subscription", 500, now.Add(6*time.Hour))
	fake.bodies["idx-wb-soon.json"] = wbMainMeterBody(t, "Free Plan Subscription", 5, now.Add(2*time.Hour))
	fake.bodies["idx-wb-cn.json"] = wbMainMeterBody(t, "Free Plan Subscription", 500, now.Add(time.Minute))

	probeWorker.Refresh(context.Background(), fake)
	if _, okWB := memoryQuota.Load()["wb-soon.json"]; okWB {
		t.Fatal("WorkBuddy must not be in shared memoryQuota")
	}
	if _, okCodex := memoryQuota.Load()["codex-main.json"]; !okCodex {
		t.Fatal("Codex must still populate shared memoryQuota")
	}
	if _, okQuota := scheduler.QuotaSnapshot()["wb-soon.json"]; okQuota {
		t.Fatal("WorkBuddy must not reach scheduler quota source used by cooldown clearing")
	}
	saved := map[string]bool{}
	for _, name := range fake.saveNames() {
		saved[name] = true
	}
	if !saved["codex-main.json"] || !saved["wb-soon.json"] || !saved["wb-later.json"] {
		t.Fatalf("SaveAuth = %v, want Codex plus WorkBuddy Global fill-first writes", fake.saveNames())
	}
	if saved["wb-cn.json"] {
		t.Fatal("WorkBuddy CN credential was patched")
	}

	candidates := []pluginapi.SchedulerAuthCandidate{
		{ID: "wb-later.json", Provider: "freetier", Priority: 100},
		{ID: "wb-cn.json", Provider: "freetier", Priority: 999},
		{ID: "wb-soon.json", Provider: "freetier", Priority: 1},
	}
	wbReq := pluginapi.SchedulerPickRequest{
		Provider: "freetier", Providers: []string{"freetier"}, Model: "deepseek-v4.1-flash", Candidates: candidates,
	}
	resp := decodePick(t, wbReq)
	if !resp.Handled || resp.AuthID != "wb-soon.json" || resp.Reject {
		t.Fatalf("WorkBuddy direct pick = %+v, want wb-soon.json", resp)
	}
	if globalResp := decodePick(t, pluginapi.SchedulerPickRequest{
		Provider: "workbuddyglobal", Providers: []string{"workbuddyglobal"}, Model: "deepseek-v4.1-flash",
		Candidates: []pluginapi.SchedulerAuthCandidate{
			{ID: "wb-later.json", Provider: "workbuddyglobal", Priority: 100},
			{ID: "wb-soon.json", Provider: "workbuddyglobal", Priority: 1},
		},
	}); !globalResp.Handled || globalResp.AuthID != "wb-soon.json" {
		t.Fatalf("canonical workbuddyglobal pick = %+v", globalResp)
	}
	if emptyProvResp := decodePick(t, pluginapi.SchedulerPickRequest{
		Provider: "", Providers: []string{"freetier"}, Model: "deepseek-v4.1-flash", Candidates: candidates,
	}); !emptyProvResp.Handled || emptyProvResp.AuthID != "wb-soon.json" {
		t.Fatalf("empty Provider with single freetier in Providers = %+v", emptyProvResp)
	}

	for _, req := range []pluginapi.SchedulerPickRequest{
		{Provider: "freetier", Providers: []string{"freetier"}, Candidates: []pluginapi.SchedulerAuthCandidate{{ID: "wb-cn.json", Provider: "freetier"}}},
		{Provider: "freetier", Providers: []string{"freetier", "codex"}, Candidates: candidates},
		{Provider: "freetier", Providers: []string{"codex"}, Candidates: candidates},
		{Provider: "freetier", Providers: []string{"workbuddyglobal"}, Candidates: candidates},
		{Provider: "workbuddycn", Providers: []string{"workbuddycn"}, Candidates: candidates},
	} {
		delegated := decodePick(t, req)
		if delegated.Handled || delegated.Reject || delegated.AuthID != "" {
			t.Fatalf("request %+v must delegate unhandled, got %+v", req, delegated)
		}
	}

	// WorkBuddy picks never create router pins (so pins_file persistence is never triggered).
	for _, pin := range scheduler.Pins() {
		if pin.Provider == "freetier" || pin.Provider == "workbuddyglobal" {
			t.Fatalf("WorkBuddy route pin created: %+v", pin)
		}
	}

	// Codex ordinary weekly-soonest and Live Voice picks are unaffected while flag is on.
	codexResp := decodePick(t, codexPick("gpt-5-codex", pluginapi.SchedulerAuthCandidate{ID: "codex-main.json", Provider: "codex", Priority: 10}))
	if !codexResp.Handled || codexResp.AuthID != "codex-main.json" {
		t.Fatalf("Codex text pick changed: %+v", codexResp)
	}
	liveSelector.Configure(live.Config{AuthIDs: []string{"codex-live-main"}, Strategy: live.DefaultStrategy, FailClosed: true})
	liveResp := decodePick(t, codexPick(live.Model,
		pluginapi.SchedulerAuthCandidate{ID: "codex-other-main", Priority: 100},
		pluginapi.SchedulerAuthCandidate{ID: "codex-live-main"},
	))
	if !liveResp.Handled || liveResp.AuthID != "codex-live-main" {
		t.Fatalf("Live Voice pick changed: %+v", liveResp)
	}
	liveSelector.Configure(live.Config{})

	// Opt-out disables direct picks immediately and prevents new WorkBuddy probe calls.
	beforeCalls := fake.meterCallCount()
	offCfg, errOff := router.ParseConfig([]byte("workbuddy_global_expiry_first: false\n"))
	if errOff != nil {
		t.Fatal(errOff)
	}
	scheduler.Configure(offCfg)
	probeWorker.Configure(offCfg)
	if offResp := decodePick(t, wbReq); offResp.Handled {
		t.Fatalf("opt-out pick must be unhandled: %+v", offResp)
	}
	probeWorker.Refresh(context.Background(), fake)
	if afterCalls := fake.meterCallCount(); afterCalls != beforeCalls {
		t.Fatalf("meter calls after opt-out = %d, want %d (no new probes)", afterCalls, beforeCalls)
	}
}
