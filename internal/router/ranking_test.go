package router

import (
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// TestQuotaSkipsExhaustedShortWindowThenReturnsAfterReset covers the interplay of the short and
// long windows: an account whose weekly window resets sooner loses the pick while its five-hour
// window is used up, and wins again once that window has reset.
func TestQuotaSkipsExhaustedShortWindowThenReturnsAfterReset(t *testing.T) {
	shortReset := t0.Add(time.Hour)
	weeklyReset := t0.Add(24 * time.Hour)
	source := &staticQuota{quota: Quota{
		// a expires first weekly, but has no five-hour quota left until shortReset.
		"a": reading(weekly(10, weeklyReset), session(100, shortReset)),
		// b expires later, but has quota on both windows right now.
		"b": reading(weekly(10, weeklyReset.Add(48*time.Hour)), session(10, t0.Add(4*time.Hour))),
	}}
	s := NewScheduler(DefaultConfig(), nil)
	s.UseQuota(source)

	mustPick(t, s, request("m", candidate("a", 10), candidate("b", 0)), t0, "b")

	// After a's five-hour window resets, its sooner weekly reset wins again.
	afterReset := shortReset.Add(time.Minute)
	source.quota = Quota{
		"a": QuotaAccount{UpdatedAt: afterReset, Windows: []QuotaWindow{weekly(10, weeklyReset), session(0, time.Time{})}},
		"b": QuotaAccount{UpdatedAt: afterReset, Windows: []QuotaWindow{weekly(10, weeklyReset.Add(48*time.Hour)), session(10, t0.Add(4*time.Hour))}},
	}
	mustPick(t, s, request("m", candidate("a", 10), candidate("b", 0)), afterReset, "a")
}

// TestQuotaRanksByModelGroup checks that one Antigravity credential carrying both a gemini and a
// claude_gpt weekly window is ranked on the window that matches the requested model.
func TestQuotaRanksByModelGroup(t *testing.T) {
	geminiReset := t0.Add(24 * time.Hour)
	claudeReset := t0.Add(96 * time.Hour)
	quota := Quota{
		"antigravity": reading(
			QuotaWindow{Minutes: week, UsedPercent: 10, ResetsAt: geminiReset, Models: []string{"gemini"}},
			QuotaWindow{Minutes: week, UsedPercent: 10, ResetsAt: claudeReset, Models: []string{"claude", "gpt", "openai"}},
		),
		"backup": reading(weekly(10, t0.Add(48*time.Hour))),
	}
	candidates := []pluginapi.SchedulerAuthCandidate{
		{ID: "antigravity", Provider: "antigravity", Priority: 10},
		{ID: "backup", Provider: "antigravity", Priority: 0},
	}
	antigravityRequest := func(model string) pluginapi.SchedulerPickRequest {
		return pluginapi.SchedulerPickRequest{
			Provider:   "antigravity",
			Providers:  []string{"antigravity"},
			Model:      model,
			Candidates: candidates,
		}
	}

	// gemini resets first, so the gemini model ranks on the gemini window.
	mustPick(t, quotaScheduler(t, quota), antigravityRequest("gemini-3-pro"), t0, "antigravity")

	// claude_gpt resets later than backup's weekly window, so a Claude model ranks on it.
	mustPick(t, quotaScheduler(t, quota), antigravityRequest("claude-sonnet-5"), t0, "backup")

	// An OpenAI model is part of the claude_gpt group too.
	mustPick(t, quotaScheduler(t, quota), antigravityRequest("gpt-5-codex"), t0, "backup")
}

// TestQuotaOverlayPrefersFreshFileReading covers the file overlay: a file reading younger than
// max_age wins over the probe reading for the same auth ID, and an older one does not.
func TestQuotaOverlayPrefersFreshFileReading(t *testing.T) {
	memory := &staticQuota{quota: Quota{
		"primary": reading(weekly(10, t0.Add(24*time.Hour))),
		"backup":  reading(weekly(10, t0.Add(48*time.Hour))),
	}}
	overlay := NewOverlayQuota(memory, &staticQuota{quota: Quota{
		"primary": reading(weekly(10, t0.Add(72*time.Hour))),
	}}, DefaultMaxAge)
	overlay.now = func() time.Time { return t0 }

	s := NewScheduler(DefaultConfig(), nil)
	s.UseQuota(overlay)
	// The file pushes primary's reset out past backup's, so backup wins.
	mustPick(t, s, request("m", primary, backup), t0, "backup")

	// Once the file reading is older than max_age, the probe reading decides again.
	stale := NewOverlayQuota(memory, &staticQuota{quota: Quota{
		"primary": QuotaAccount{UpdatedAt: t0.Add(-DefaultMaxAge - time.Minute), Windows: []QuotaWindow{weekly(10, t0.Add(72*time.Hour))}},
	}}, DefaultMaxAge)
	stale.now = func() time.Time { return t0 }
	s.UseQuota(stale)
	mustPick(t, s, request("m", primary, backup), t0, "primary")
}

// TestQuotaOverlayEmptyFileUsesMemory covers an empty overlay: the probe readings stay in use.
func TestQuotaOverlayEmptyFileUsesMemory(t *testing.T) {
	memory := &staticQuota{quota: Quota{"a": reading(weekly(10, t0.Add(24*time.Hour)))}}
	overlay := NewOverlayQuota(memory, &staticQuota{}, DefaultMaxAge)
	overlay.now = func() time.Time { return t0 }

	s := NewScheduler(DefaultConfig(), nil)
	s.UseQuota(overlay)
	mustPick(t, s, request("m", primary), t0, "primary")

	quota := overlay.Load()
	if len(quota) != 1 || !quota["a"].UpdatedAt.Equal(t0) {
		t.Fatalf("Load() = %+v, want the memory reading", quota)
	}
}

func TestElapsedFiveHourResetRestoresSoonerWeeklyAccount(t *testing.T) {
	reset := t0.Add(10 * time.Minute)
	quota := Quota{
		"a": reading(weekly(20, t0.Add(24*time.Hour)), session(100, reset)),
		"b": reading(weekly(20, t0.Add(48*time.Hour)), session(20, t0.Add(2*time.Hour))),
	}
	s := quotaScheduler(t, quota)
	req := request("gemini-3.8-flash-high", candidate("a", 0), candidate("b", 0))
	mustPick(t, s, req, t0, "b")
	mustPick(t, s, req, reset.Add(time.Second), "a")
	if !quota["a"].UpdatedAt.Equal(t0) {
		t.Fatal("elapsed reset changed original evidence age")
	}
}

func TestWeeklyRolloverMovesToNextExpiringAccount(t *testing.T) {
	reset := t0.Add(10 * time.Minute)
	s := quotaScheduler(t, Quota{
		"a": reading(weekly(20, reset)),
		"b": reading(weekly(20, t0.Add(48*time.Hour))),
	})
	req := request("gemini-3.8-flash-high", candidate("a", 100), candidate("b", 0))
	mustPick(t, s, req, t0, "a")
	mustPick(t, s, req, reset.Add(time.Second), "b")
}

func TestPreviewMirrorsCodexWebsocketDelegation(t *testing.T) {
	s := quotaScheduler(t, Quota{"ws": reading(weekly(10, t0.Add(time.Hour)))})
	id, ok := s.Preview([]pluginapi.SchedulerAuthCandidate{{ID: "ws", Attributes: map[string]string{"websockets": "true"}}}, "codex", "gpt-5-codex", t0)
	if ok || id != "" {
		t.Fatalf("Preview = %q,%v; want delegated", id, ok)
	}
}

func TestRankCandidatesMatchesPickAndExplainsExclusions(t *testing.T) {
	cfg := DefaultConfig()
	quota := Quota{
		"soon":      reading(weekly(20, t0.Add(time.Hour)), session(10, t0.Add(10*time.Minute))),
		"later":     reading(weekly(10, t0.Add(2*time.Hour))),
		"five-hour": reading(weekly(10, t0.Add(30*time.Minute)), session(100, t0.Add(10*time.Minute))),
		"expired":   {UpdatedAt: t0.Add(-time.Hour), Windows: []QuotaWindow{weekly(10, t0.Add(time.Hour))}},
		"scoped":    reading(QuotaWindow{Minutes: 10080, Models: []string{"imagen"}, ResetsAt: t0.Add(time.Hour)}),
		"disabled":  reading(weekly(10, t0.Add(time.Minute))),
	}
	candidates := []pluginapi.SchedulerAuthCandidate{
		{ID: "later", Priority: 100}, {ID: "soon"}, {ID: "five-hour"}, {ID: "expired"}, {ID: "scoped"}, {ID: "missing"},
		{ID: "disabled", Attributes: map[string]string{"disabled": "true"}},
		{ID: "cooldown", Attributes: map[string]string{"next_retry_after": t0.Add(time.Hour).Format(time.RFC3339Nano)}},
	}
	rows := RankCandidates(candidates, quota, "antigravity", "gemini-3.8-flash-high", t0, cfg)
	if rows[0].AuthID != "soon" || rows[0].Order != 1 || rows[1].AuthID != "later" || rows[1].Order != 2 {
		t.Fatalf("order=%+v", rows)
	}
	choice, ok := rankByQuota(candidates[:6], quota, "gemini-3.8-flash-high", t0, cfg.MaxAge(), cfg.ReservePercent(), unusedRankNone)
	if !ok || rows[0].AuthID != choice.authID {
		t.Fatal("display and pick differ")
	}
	reasons := map[string]string{}
	for _, row := range rows {
		reasons[row.AuthID] = row.Reason
	}
	for id, want := range map[string]string{"five-hour": "Five-hour quota exhausted", "expired": "Quota reading expired", "scoped": "No quota window for this model", "missing": "No quota reading", "disabled": "Account disabled", "cooldown": "Host cooldown"} {
		if reasons[id] != want {
			t.Errorf("%s reason=%q want %q", id, reasons[id], want)
		}
	}
	after := RankCandidates(candidates, quota, "antigravity", "gemini-3.8-flash-high", t0.Add(11*time.Minute), cfg)
	if after[0].AuthID != "five-hour" {
		t.Fatalf("reset order=%+v", after)
	}
}

func TestRankCandidatesDelegatesFreetierToHost(t *testing.T) {
	quota := Quota{"wb": reading(weekly(27, t0.Add(24*time.Hour)))}
	rows := RankCandidates([]pluginapi.SchedulerAuthCandidate{{ID: "wb", Priority: 100}}, quota, "workbuddyglobal", "deepseek-v4.1-flash", t0, DefaultConfig())
	if len(rows) != 1 || rows[0].Reason != "Provider delegated to host" || rows[0].Order != 0 {
		t.Fatalf("rows=%+v, want delegated WorkBuddy", rows)
	}
	if writes := AssignPriorityWrites(rows); len(writes) != 0 {
		t.Fatalf("writes=%+v, want none", writes)
	}
}

func TestPreferUsedDoesNotChangeAntigravityOrder(t *testing.T) {
	quota := Quota{
		"unused-soon": reading(weekly(0, t0.Add(24*time.Hour))),
		"used-later":  reading(weekly(40, t0.Add(72*time.Hour))),
	}
	candidates := []pluginapi.SchedulerAuthCandidate{{ID: "unused-soon"}, {ID: "used-later"}}
	rows := RankCandidates(candidates, quota, "antigravity", "gemini-3-pro", t0, DefaultConfig())
	if rows[0].AuthID != "unused-soon" {
		t.Fatalf("antigravity order=%+v, want weekly-soonest even when unused", rows)
	}
}

func TestAssignPriorityWritesUsesIntegerFillFirstScale(t *testing.T) {
	writes := AssignPriorityWrites([]CandidateRank{
		{AuthID: "first", Order: 1, Priority: 97},
		{AuthID: "second", Order: 2, Priority: 96},
		{AuthID: "exhausted", Order: 0, Priority: 96, Reason: "Five-hour quota exhausted"},
		{AuthID: "failed", Order: 0, Priority: 10, Reason: "No quota reading"},
		{AuthID: "already", Order: 1, Priority: 100},
	})
	got := map[string]PriorityWrite{}
	for _, write := range writes {
		got[write.AuthID] = write
	}
	if got["first"].To != 100 || got["second"].To != 99 || got["exhausted"].To != 0 {
		t.Fatalf("writes = %+v", writes)
	}
	if _, kept := got["failed"]; kept {
		t.Fatal("failed probe wrote priority")
	}
	if _, skip := got["already"]; skip {
		t.Fatal("unchanged integer was rewritten")
	}
}

func TestRankCandidatesTiesAndDelegation(t *testing.T) {
	quota := Quota{"a": reading(weekly(10, t0.Add(time.Hour))), "b": reading(weekly(10, t0.Add(time.Hour))), "later": reading(weekly(10, t0.Add(48*time.Hour)))}
	candidates := []pluginapi.SchedulerAuthCandidate{{ID: "a", Priority: 1}, {ID: "b", Priority: 2}, {ID: "later", Priority: 100}}
	rows := RankCandidates(candidates, quota, "antigravity", "gemini-3.8-flash-high", t0, DefaultConfig())
	if rows[0].AuthID != "b" || rows[1].AuthID != "a" || rows[2].AuthID != "later" {
		t.Fatalf("ties=%+v", rows)
	}
	candidates[0].Attributes = map[string]string{"websockets": "true"}
	rows = RankCandidates(candidates, quota, "codex", "gpt-6.1-sol", t0, DefaultConfig())
	if rows[0].AuthID != "b" || rows[0].Order != 1 {
		t.Fatalf("codex order=%+v, want weekly-soonest despite websocket candidates", rows)
	}
}

func TestPreferUnusedCodexRanksUnusedFirst(t *testing.T) {
	quota := Quota{
		"unused-later": reading(weekly(0, t0.Add(6*24*time.Hour))),
		"used-soon":    reading(weekly(26, t0.Add(2*24*time.Hour))),
		"used-mid":     reading(weekly(87, t0.Add(3*24*time.Hour))),
	}
	candidates := []pluginapi.SchedulerAuthCandidate{
		{ID: "used-soon", Priority: 100},
		{ID: "used-mid", Priority: 99},
		{ID: "unused-later", Priority: 98},
	}
	rows := RankCandidates(candidates, quota, "codex", "gpt-6.1-sol", t0, DefaultConfig())
	if rows[0].AuthID != "unused-later" || !rows[0].Unused || !rows[0].UnusedFirst {
		t.Fatalf("unused first=%+v", rows)
	}
	if rows[1].AuthID != "used-soon" || rows[2].AuthID != "used-mid" {
		t.Fatalf("used order=%+v", rows)
	}
	writes := AssignPriorityWrites(rows)
	got := map[string]int{}
	for _, write := range writes {
		got[write.AuthID] = write.To
	}
	if got["unused-later"] != 100 || got["used-soon"] != 99 || got["used-mid"] != 98 {
		t.Fatalf("priority writes=%+v", writes)
	}

	off, err := ParseConfig([]byte("prefer_unused_codex: false\n"))
	if err != nil {
		t.Fatal(err)
	}
	byExpiry := RankCandidates(candidates, quota, "codex", "gpt-6.1-sol", t0, off)
	if byExpiry[0].AuthID != "used-soon" || byExpiry[2].AuthID != "unused-later" {
		t.Fatalf("prefer_unused_codex false order=%+v, want soonest reset", byExpiry)
	}
}

func TestPickPrefersUnusedCodexAccounts(t *testing.T) {
	s := quotaScheduler(t, Quota{
		"unused-later": reading(weekly(0, t0.Add(6*24*time.Hour))),
		"used-soon":    reading(weekly(26, t0.Add(2*24*time.Hour))),
	})
	req := pluginapi.SchedulerPickRequest{
		Provider:  "codex",
		Providers: []string{"codex"},
		Model:     "gpt-6.1-sol",
		Candidates: []pluginapi.SchedulerAuthCandidate{
			{ID: "unused-later", Provider: "codex", Priority: 97},
			{ID: "used-soon", Provider: "codex", Priority: 100},
		},
	}
	mustPick(t, s, req, t0, "unused-later")
}

func TestCodexWebsocketPoolStillHasWeeklySoonestOrder(t *testing.T) {
	quota := Quota{
		"soon":      reading(weekly(20, t0.Add(24*time.Hour)), session(10, t0.Add(time.Hour))),
		"exhausted": reading(weekly(20, t0.Add(12*time.Hour)), session(100, t0.Add(10*time.Minute))),
		"later":     reading(weekly(20, t0.Add(48*time.Hour))),
	}
	candidates := []pluginapi.SchedulerAuthCandidate{
		{ID: "soon", Attributes: map[string]string{"websockets": "true"}},
		{ID: "exhausted", Attributes: map[string]string{"websockets": "true"}},
		{ID: "later"},
	}
	rows := RankCandidates(candidates, quota, "codex", "gpt-6.1-sol", t0, DefaultConfig())
	if rows[0].AuthID != "soon" || rows[0].Order != 1 || rows[1].AuthID != "later" || rows[1].Order != 2 {
		t.Fatalf("codex order=%+v", rows)
	}
	if rows[2].AuthID != "exhausted" || rows[2].Order != 0 || rows[2].Reason != "Five-hour quota exhausted" {
		t.Fatalf("exhausted=%+v", rows[2])
	}
	writes := AssignPriorityWrites(rows)
	got := map[string]int{}
	for _, write := range writes {
		got[write.AuthID] = write.To
	}
	if got["soon"] != 100 || got["later"] != 99 || got["exhausted"] != 0 {
		t.Fatalf("codex priority writes=%+v", writes)
	}
}

func TestEmptyFillFirstPinsMatchesWeeklySoonestIntegers(t *testing.T) {
	rows := []CandidateRank{
		{AuthID: "soon", Order: 1, Priority: 97},
		{AuthID: "later", Order: 2, Priority: 96},
		{AuthID: "exhausted", Order: 0, Priority: 96, Reason: "Five-hour quota exhausted"},
	}
	before := AssignPriorityWrites(rows)
	after := AssignPriorityWrites(ApplyFillFirstPins(append([]CandidateRank(nil), rows...), nil, nil))
	if len(before) != len(after) {
		t.Fatalf("empty pins writes = %+v, want %+v", after, before)
	}
	for i := range before {
		if before[i] != after[i] {
			t.Fatalf("empty pins writes = %+v, want %+v", after, before)
		}
	}
}

func TestPlanPinExpandsAndAuthPinIsExact(t *testing.T) {
	rows := []CandidateRank{
		{AuthID: "alice.json", Order: 1, Priority: 98},
		{AuthID: "team.json", Order: 2, Priority: 97},
		{AuthID: "karl.json", Order: 3, Priority: 96},
	}
	plans := map[string]string{"team.json": "team", "alice.json": "plus", "karl.json": "plus"}
	planType := func(id string) string { return plans[id] }

	planPinned := ApplyFillFirstPins(append([]CandidateRank(nil), rows...), []FillFirstPin{{Kind: FillFirstPinKindPlan, ID: "team"}}, planType)
	got := map[string]CandidateRank{}
	for _, row := range planPinned {
		got[row.AuthID] = row
	}
	if !got["team.json"].Pinned || got["team.json"].FillFirst != 100 {
		t.Fatalf("plan pin = %+v, want Team at 100", planPinned)
	}
	if got["alice.json"].Pinned || got["alice.json"].FillFirst != 99 {
		t.Fatalf("unpinned after plan = %+v, want Alice auto 99", planPinned)
	}

	authPinned := ApplyFillFirstPins(append([]CandidateRank(nil), rows...), []FillFirstPin{{Kind: FillFirstPinKindAuth, ID: "karl.json"}}, planType)
	got = map[string]CandidateRank{}
	for _, row := range authPinned {
		got[row.AuthID] = row
	}
	if !got["karl.json"].Pinned || got["karl.json"].FillFirst != 100 || got["alice.json"].FillFirst != 99 {
		t.Fatalf("auth pin = %+v, want Karl exact 100 then weekly-soonest", authPinned)
	}
}

func TestMultiPinOrderAndPinnedExhaustedKeepsInteger(t *testing.T) {
	rows := []CandidateRank{
		{AuthID: "soon", Order: 1, Priority: 50},
		{AuthID: "later", Order: 2, Priority: 49},
		{AuthID: "exhausted", Order: 0, Priority: 0, Reason: "Five-hour quota exhausted"},
	}
	pinned := ApplyFillFirstPins(rows, []FillFirstPin{
		{Kind: FillFirstPinKindAuth, ID: "later"},
		{Kind: FillFirstPinKindAuth, ID: "exhausted"},
	}, nil)
	got := map[string]int{}
	var exhausted CandidateRank
	for _, row := range pinned {
		got[row.AuthID] = row.FillFirst
		if row.AuthID == "exhausted" {
			exhausted = row
		}
	}
	if got["later"] != 100 || got["exhausted"] != 99 || got["soon"] != 98 {
		t.Fatalf("multi-pin integers = %+v", pinned)
	}
	if !exhausted.Pinned || exhausted.Reason != "Five-hour quota exhausted" {
		t.Fatalf("pinned exhausted = %+v, want warning kept", exhausted)
	}
	writes := AssignPriorityWrites(pinned)
	written := map[string]int{}
	for _, write := range writes {
		written[write.AuthID] = write.To
	}
	if written["later"] != 100 || written["exhausted"] != 99 || written["soon"] != 98 {
		t.Fatalf("pinned writes = %+v", writes)
	}
}

func TestFillFirstPinsDoNotChangeLiveAllowlistOrder(t *testing.T) {
	cfg, err := ParseConfig([]byte("live_auth_ids: [team.json, karl.json, alice.json]\nfill_first_pins:\n  - {kind: auth, id: alice.json}\n"))
	if err != nil {
		t.Fatal(err)
	}
	ids := cfg.LiveAuthIDs()
	if len(ids) != 3 || ids[0] != "team.json" || ids[1] != "karl.json" || ids[2] != "alice.json" {
		t.Fatalf("LiveAuthIDs() = %v, want allowlist order unchanged by fill_first_pins", ids)
	}
}

func TestUnusedWeeklyTemporarilyPrecedesTextPins(t *testing.T) {
	cfg, err := ParseConfig([]byte("fill_first_pins: [{kind: plan, id: team}]"))
	if err != nil {
		t.Fatal(err)
	}
	candidates := []pluginapi.SchedulerAuthCandidate{{ID: "p", Priority: 100}, {ID: "a", Priority: 99}, {ID: "b", Priority: 98}}
	pin := reading(weekly(57, t0.Add(2*24*time.Hour)))
	pin.PlanType = "team"
	source := &staticQuota{quota: Quota{"p": pin}}
	s := NewScheduler(cfg, nil)
	s.UseQuota(source)
	req := pluginapi.SchedulerPickRequest{Provider: "codex", Providers: []string{"codex"}, Model: "model", Candidates: candidates}
	for _, tc := range []struct {
		a, b  float64
		order [3]string
	}{{0, 0, [3]string{"a", "b", "p"}}, {0.1, 0, [3]string{"b", "p", "a"}}, {0.1, 1, [3]string{"p", "a", "b"}}} {
		source.quota["a"] = reading(weekly(tc.a, t0.Add(6*24*time.Hour)))
		source.quota["b"] = reading(weekly(tc.b, t0.Add(6*24*time.Hour)))
		rows := ApplyFillFirstPins(RankCandidates(candidates, source.quota, "codex", "model", t0, cfg), cfg.FillFirstPins(), func(id string) string { return source.quota[id].PlanType })
		for _, r := range rows {
			if r.Pinned != (r.AuthID == "p") {
				t.Fatalf("pin changed: %+v", r)
			}
			p, _, _ := FillFirstInteger(r)
			if p < 98 || p > 100 || tc.order[100-p] != r.AuthID {
				t.Fatalf("step %+v; priorities %+v", tc, rows)
			}
		}
		mustPick(t, s, req, t0, tc.order[0])
		if id, ok := s.Preview(candidates, "codex", "model", t0); !ok || id != tc.order[0] {
			t.Fatalf("preview %s %v; want %s", id, ok, tc.order[0])
		}
	}
}

func TestUnusedWeeklyExceptionGates(t *testing.T) {
	reset := t0.Add(48 * time.Hour)
	wk := reading(weekly(0, reset))
	pin := []FillFirstPin{{Kind: FillFirstPinKindAuth, ID: "p"}}
	for _, tc := range []struct {
		name, provider, conf string
		quota                QuotaAccount
		attrs                map[string]string
	}{
		{"off", "codex", "prefer_unused_codex: false", wk, nil},
		{"not-codex", "xai", "", wk, nil},
		{"missing", "codex", "", QuotaAccount{}, nil},
		{"stale", "codex", "", QuotaAccount{UpdatedAt: t0.Add(-time.Hour), Windows: wk.Windows}, nil},
		{"future evidence", "codex", "", QuotaAccount{UpdatedAt: t0.Add(time.Hour), Windows: wk.Windows}, nil},
		{"weekly expired", "codex", "", reading(weekly(0, t0.Add(-time.Second))), nil},
		{"short-only", "codex", "", reading(session(0, reset)), nil},
		{"monthly-only", "codex", "", reading(QuotaWindow{Minutes: 43200, UsedPercent: 0, ResetsAt: reset}), nil},
		{"exhausted with no reset", "codex", "", reading(weekly(0, reset), session(100, time.Time{})), nil},
		{"five-hour exhausted", "codex", "", reading(weekly(0, reset), session(100, reset)), nil},
		{"disabled", "codex", "", wk, map[string]string{"disabled": "true"}},
		{"cooldown", "codex", "", wk, map[string]string{"next_retry_after": reset.Format(time.RFC3339Nano)}},
		{"unavailable", "codex", "", wk, map[string]string{"unavailable": "true"}},
		{"model mismatch", "codex", "", reading(QuotaWindow{Minutes: 10080, Models: []string{"other"}, ResetsAt: reset}), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := ParseConfig([]byte(tc.conf))
			if err != nil {
				t.Fatal(err)
			}
			rows := ApplyFillFirstPins(RankCandidates([]pluginapi.SchedulerAuthCandidate{{ID: "p"}, {ID: "u", Attributes: tc.attrs}}, Quota{"p": reading(weekly(20, reset)), "u": tc.quota}, tc.provider, "model", t0, cfg), pin, nil)
			for _, r := range rows {
				if r.AuthID == "p" && r.FillFirst != 100 {
					t.Fatalf("pin displaced: %+v", rows)
				}
			}
		})
	}
}
