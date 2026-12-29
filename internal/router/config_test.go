package router

import (
	"testing"
	"time"
)

func TestParseConfig(t *testing.T) {
	raw := "enabled: true\npriority: 1\nproviders: [' Claude ', codex, '']\nswitch_after: 90s\n" +
		"pins_file: /var/lib/cpa//pins.json\nquota_file: /var/lib/usage/quota.json\nmax_age: 20m\nreserve_percent: 2.5\n"
	cfg, err := ParseConfig([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SwitchAfter() != 90*time.Second {
		t.Errorf("SwitchAfter() = %s, want 90s", cfg.SwitchAfter())
	}
	if cfg.PinsFile() != "/var/lib/cpa/pins.json" {
		t.Errorf("PinsFile() = %q, want /var/lib/cpa/pins.json", cfg.PinsFile())
	}
	if cfg.QuotaFile() != "/var/lib/usage/quota.json" || cfg.MaxAge() != 20*time.Minute || cfg.ReservePercent() != 2.5 {
		t.Errorf("quota settings = %q, %s, %v", cfg.QuotaFile(), cfg.MaxAge(), cfg.ReservePercent())
	}
	for provider, want := range map[string]bool{"claude": true, "CODEX": true, "gemini": false} {
		if got := cfg.Applies(provider); got != want {
			t.Errorf("Applies(%q) = %v, want %v", provider, got, want)
		}
	}
}

func TestParseConfigLiveOAuthIDsAlias(t *testing.T) {
	cfg, err := ParseConfig([]byte("live_oauth_ids: [team.json, alice.json]\n"))
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.LiveAuthIDs()
	if len(got) != 2 || got[0] != "team.json" || got[1] != "alice.json" {
		t.Fatalf("LiveAuthIDs() = %v, want live_oauth_ids order", got)
	}
}

func TestParseConfigMergesLiveAuthAndOAuthIDs(t *testing.T) {
	cfg, err := ParseConfig([]byte("live_auth_ids: [team.json]\nlive_oauth_ids: [team.json, alice.json]\n"))
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.LiveAuthIDs()
	if len(got) != 2 || got[0] != "team.json" || got[1] != "alice.json" {
		t.Fatalf("LiveAuthIDs() = %v, want auth_ids first then new oauth ids", got)
	}
}

func TestParseConfigLiveStateAndAccessLog(t *testing.T) {
	raw := "live_state_file: /var/lib/cpa/expiring-first-live.json\nlive_access_log: /CLIProxyAPI/logs/main.log\n"
	cfg, err := ParseConfig([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LiveStateFile() != "/var/lib/cpa/expiring-first-live.json" || cfg.LiveAccessLog() != "/CLIProxyAPI/logs/main.log" {
		t.Fatalf("live files = %q %q", cfg.LiveStateFile(), cfg.LiveAccessLog())
	}
}

func TestParseConfigDefaults(t *testing.T) {
	cfg, err := ParseConfig([]byte("enabled: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SwitchAfter() != DefaultSwitchAfter {
		t.Errorf("SwitchAfter() = %s, want %s", cfg.SwitchAfter(), DefaultSwitchAfter)
	}
	if cfg.PinsFile() != "" || cfg.QuotaFile() != "" {
		t.Errorf("files = %q, %q; want none by default", cfg.PinsFile(), cfg.QuotaFile())
	}
	if cfg.MaxAge() != DefaultMaxAge || cfg.ReservePercent() != 0 {
		t.Errorf("MaxAge() = %s, ReservePercent() = %v", cfg.MaxAge(), cfg.ReservePercent())
	}
	if !cfg.Applies("anything") {
		t.Error("empty providers must apply to every provider")
	}
	if cfg.Applies("freetier") || cfg.Applies("workbuddyglobal") {
		t.Fatal("FreeTier providers must stay unhandled by default")
	}
	if !cfg.Applies("codex") {
		t.Fatal("codex must still apply")
	}
}

func TestParseConfigRejectsInvalidValues(t *testing.T) {
	for _, raw := range []string{
		"switch_after: soon\n",
		"switch_after: -1m\n",
		"providers: claude\n",
		"pins_file: pins.json\n",
		"quota_file: quota.json\n",
		"live_state_file: live.json\n",
		"live_access_log: main.log\n",
		"max_age: 30s\n",
		"reserve_percent: -1\n",
		"reserve_percent: 100\n",
		"preview_models: antigravity\n",
		"preview_models:\n  - {provider: antigravity}\n",
		"preview_models:\n  - {model: gemini-3.8-flash-high}\n",
		"preview_models:\n  - {provider: '  ', model: x}\n",
	} {
		if _, err := ParseConfig([]byte(raw)); err == nil {
			t.Errorf("ParseConfig(%q) succeeded, want error", raw)
		}
	}
}

func TestParseConfigPreviewModels(t *testing.T) {
	raw := "preview_models:\n" +
		"  - {provider: ' Antigravity ', model: ' gemini-3.8-flash-high '}\n" +
		"  - {provider: antigravity, model: gemini-3.8-flash-high}\n" +
		"  - {provider: codex, model: gpt-5-codex}\n"
	cfg, err := ParseConfig([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.PreviewModels()
	want := []PreviewModel{
		{Provider: "antigravity", Model: "gemini-3.8-flash-high"},
		{Provider: "codex", Model: "gpt-5-codex"},
	}
	if len(got) != len(want) {
		t.Fatalf("PreviewModels() = %+v, want %+v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Errorf("PreviewModels()[%d] = %+v, want %+v", index, got[index], want[index])
		}
	}

	// The getter hands out a copy, so a caller cannot change the active configuration.
	got[0].Model = "mutated"
	if cfg.PreviewModels()[0].Model != "gemini-3.8-flash-high" {
		t.Error("PreviewModels() exposed the internal slice")
	}
}

func TestDefaultConfigHasNoPinnedExamples(t *testing.T) {
	if models := DefaultConfig().PreviewModels(); len(models) != 0 {
		t.Fatalf("DefaultConfig().PreviewModels() = %+v, want none", models)
	}
	cfg, err := ParseConfig([]byte("enabled: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	if models := cfg.PreviewModels(); len(models) != 0 {
		t.Fatalf("ParseConfig without preview_models = %+v, want none", models)
	}
	if cfg.ProbeAntigravityClaudeGPT() {
		t.Fatal("ProbeAntigravityClaudeGPT defaults on")
	}
	if !cfg.WritePriorities() {
		t.Fatal("WritePriorities defaults off")
	}
	if !cfg.PreferUsed() {
		t.Fatal("PreferUsed defaults off")
	}
	if !cfg.PreferUnusedCodex() {
		t.Fatal("PreferUnusedCodex defaults off")
	}
	if !cfg.CodexWindowStartPing() {
		t.Fatal("CodexWindowStartPing defaults off")
	}
	if cfg.CodexWindowStartAfter() != DefaultCodexWindowStartAfter || cfg.CodexWindowStartJitter() != DefaultCodexWindowStartJitter {
		t.Fatalf("window start delays = %s %s", cfg.CodexWindowStartAfter(), cfg.CodexWindowStartJitter())
	}
}

func TestParseConfigCodexWindowStart(t *testing.T) {
	cfg, err := ParseConfig([]byte("prefer_unused_codex: false\ncodex_window_start_ping: false\ncodex_window_start_after: 0s\ncodex_window_start_jitter: 45s\ncodex_window_start_model: gpt-5.5\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PreferUnusedCodex() || cfg.CodexWindowStartPing() {
		t.Fatal("expected unused ranking and ping off")
	}
	if cfg.CodexWindowStartAfter() != 0 || cfg.CodexWindowStartJitter() != 45*time.Second || cfg.CodexWindowStartModel() != "gpt-5.5" {
		t.Fatalf("window start = after=%s jitter=%s model=%q", cfg.CodexWindowStartAfter(), cfg.CodexWindowStartJitter(), cfg.CodexWindowStartModel())
	}
}

func TestParseConfigFillFirstPins(t *testing.T) {
	raw := "fill_first_pins:\n" +
		"  - {kind: plan, id: Team}\n" +
		"  - {kind: auth, id: alice.json}\n" +
		"  - {kind: PLAN, id: team}\n" +
		"  - {kind: auth, id: alice.json}\n"
	cfg, err := ParseConfig([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.FillFirstPins()
	if len(got) != 2 || got[0] != (FillFirstPin{Kind: FillFirstPinKindPlan, ID: "team"}) || got[1].ID != "alice.json" {
		t.Fatalf("FillFirstPins() = %+v, want plan team then auth alice.json", got)
	}
	got[0].ID = "mutated"
	if cfg.FillFirstPins()[0].ID != "team" {
		t.Fatal("FillFirstPins() exposed the internal slice")
	}
	updated := cfg.WithFillFirstPins([]FillFirstPin{{Kind: FillFirstPinKindAuth, ID: "team.json"}})
	if len(cfg.FillFirstPins()) != 2 {
		t.Fatal("WithFillFirstPins mutated the original config")
	}
	if len(updated.FillFirstPins()) != 1 || updated.FillFirstPins()[0].ID != "team.json" {
		t.Fatalf("WithFillFirstPins = %+v", updated.FillFirstPins())
	}

	empty, errEmpty := ParseConfig([]byte("enabled: true\n"))
	if errEmpty != nil {
		t.Fatal(errEmpty)
	}
	if pins := empty.FillFirstPins(); pins != nil {
		t.Fatalf("empty fill_first_pins = %+v, want nil", pins)
	}
}

func TestParseConfigRejectsInvalidFillFirstPins(t *testing.T) {
	for _, raw := range []string{
		"fill_first_pins:\n  - {kind: route, id: team}\n",
		"fill_first_pins:\n  - {kind: plan}\n",
		"fill_first_pins:\n  - {kind: auth, id: '  '}\n",
	} {
		if _, err := ParseConfig([]byte(raw)); err == nil {
			t.Errorf("ParseConfig(%q) succeeded, want error", raw)
		}
	}
}

func TestParseConfigProbeAntigravityClaudeGPT(t *testing.T) {
	cfg, err := ParseConfig([]byte("probe_antigravity_claude_gpt: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.ProbeAntigravityClaudeGPT() {
		t.Fatal("ProbeAntigravityClaudeGPT() = false, want true")
	}
}

func TestParseConfigWorkBuddyGlobalExpiryFirst(t *testing.T) {
	if !DefaultConfig().WorkBuddyGlobalExpiryFirst() {
		t.Fatal("DefaultConfig().WorkBuddyGlobalExpiryFirst() = false, want true")
	}
	for _, raw := range []string{"", "enabled: true\n"} {
		cfg, err := ParseConfig([]byte(raw))
		if err != nil {
			t.Fatalf("ParseConfig(%q): %v", raw, err)
		}
		if !cfg.WorkBuddyGlobalExpiryFirst() {
			t.Fatalf("ParseConfig(%q).WorkBuddyGlobalExpiryFirst() = false, want true", raw)
		}
	}
	cfgFalse, errFalse := ParseConfig([]byte("workbuddy_global_expiry_first: false\n"))
	if errFalse != nil {
		t.Fatal(errFalse)
	}
	if cfgFalse.WorkBuddyGlobalExpiryFirst() {
		t.Fatal("WorkBuddyGlobalExpiryFirst() = true, want false when explicitly disabled")
	}
	cfg, err := ParseConfig([]byte("workbuddy_global_expiry_first: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.WorkBuddyGlobalExpiryFirst() {
		t.Fatal("WorkBuddyGlobalExpiryFirst() = false, want true when set")
	}
	if cfg.Applies("freetier") || cfg.Applies("workbuddyglobal") || !ExcludeFromScheduler("freetier") || !ExcludeFromScheduler("workbuddyglobal") {
		t.Fatal("host scheduler exclusion and priority-write exclusion must stay unchanged")
	}
	if _, errInvalid := ParseConfig([]byte("workbuddy_global_expiry_first: not-a-bool\n")); errInvalid == nil {
		t.Fatal("non-boolean workbuddy_global_expiry_first must fail ParseConfig")
	}
}
