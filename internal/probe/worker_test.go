package probe

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/karlorz/cpa-expiring-first/internal/probe/host"
	"github.com/karlorz/cpa-expiring-first/internal/probe/reading"
	"github.com/karlorz/cpa-expiring-first/internal/router"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type fakeHost struct {
	files   []host.AuthFile
	auth    map[string]json.RawMessage
	httpDo  func(req host.HTTPRequest) (host.HTTPResponse, error)
	listErr error
}

func (f *fakeHost) ListAuthFiles(ctx context.Context) ([]host.AuthFile, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.files, nil
}

func (f *fakeHost) GetAuth(ctx context.Context, authIndex string) (host.AuthDocument, error) {
	raw, okAuth := f.auth[authIndex]
	if !okAuth {
		return host.AuthDocument{}, errors.New("no auth")
	}
	return host.AuthDocument{AuthIndex: authIndex, Name: authIndex + ".json", JSON: raw}, nil
}

func (f *fakeHost) SaveAuth(ctx context.Context, name string, raw json.RawMessage) error {
	if f.auth == nil {
		f.auth = map[string]json.RawMessage{}
	}
	f.auth[name] = raw
	for index, body := range f.auth {
		if strings.TrimSuffix(name, ".json") == index || name == index+".json" {
			f.auth[index] = raw
		}
		_ = body
	}
	return nil
}

func (f *fakeHost) HTTPDo(ctx context.Context, req host.HTTPRequest) (host.HTTPResponse, error) {
	if f.httpDo == nil {
		return host.HTTPResponse{}, errors.New("no http")
	}
	return f.httpDo(req)
}

// TestRefreshMapsProbesIntoRouterWindows runs one full cycle against a fake host and checks that
// the published snapshot both carries the account detail and converts into router readings.
func TestRefreshMapsProbesIntoRouterWindows(t *testing.T) {
	now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	weeklyReset := now.Add(72 * time.Hour)
	fake := &fakeHost{
		files: []host.AuthFile{
			{ID: "claude-a.json", AuthIndex: "idx-claude", Provider: "claude"},
			{ID: "codex-a.json", AuthIndex: "idx-codex", Provider: "codex"},
		},
		auth: map[string]json.RawMessage{
			"idx-claude": json.RawMessage(`{"access_token":"claude-token"}`),
			"idx-codex":  json.RawMessage(`{"access_token":"codex-token","account_id":"acct"}`),
		},
		httpDo: func(req host.HTTPRequest) (host.HTTPResponse, error) {
			switch {
			case strings.Contains(req.URL, "anthropic"):
				return host.HTTPResponse{
					StatusCode: http.StatusOK,
					Headers: host.Header{
						"anthropic-ratelimit-unified-7d-utilization": []string{"0.5"},
						"anthropic-ratelimit-unified-7d-reset":       []string{weeklyReset.Format(time.RFC3339)},
					},
				}, nil
			case strings.Contains(req.URL, "wham/usage"):
				return host.HTTPResponse{
					StatusCode: http.StatusOK,
					Body: []byte(`{"plan_type":"plus","rate_limit":{"secondary_window":{"used_percent":20,"reset_at":"` +
						weeklyReset.Format(time.RFC3339) + `","limit_window_seconds":604800}}}`),
				}, nil
			default:
				return host.HTTPResponse{}, errors.New("unexpected url")
			}
		},
	}

	memory := router.NewMemoryQuota()
	worker := NewWorker(memory)
	snapshot := worker.Refresh(context.Background(), fake)
	if len(snapshot.Accounts) != 2 {
		t.Fatalf("accounts = %+v, want claude and codex", snapshot.Accounts)
	}

	quota := memory.Load()
	if len(quota) != 2 {
		t.Fatalf("quota = %+v, want both accounts", quota)
	}
	claudeAccount, okClaude := quota["claude-a.json"]
	if !okClaude {
		t.Fatalf("quota has no claude-a.json: %+v", quota)
	}
	if len(claudeAccount.Windows) != 1 || claudeAccount.Windows[0].UsedPercent != 50 {
		t.Fatalf("claude windows = %+v, want one weekly window at 50%% used", claudeAccount.Windows)
	}
	if len(claudeAccount.Windows[0].Models) != 0 {
		t.Errorf("claude models = %v, want empty (applies to every model)", claudeAccount.Windows[0].Models)
	}
	codexAccount, okCodex := quota["codex-a.json"]
	if !okCodex {
		t.Fatalf("quota has no codex-a.json: %+v", quota)
	}
	if len(codexAccount.Windows) != 1 || codexAccount.Windows[0].UsedPercent != 20 {
		t.Fatalf("codex windows = %+v, want one weekly window at 20%% used", codexAccount.Windows)
	}
	if claudeAccount.UpdatedAt.IsZero() {
		t.Errorf("updated_at = %v, want a probe timestamp", claudeAccount.UpdatedAt)
	}
}

func antigravityQuotaHost(t *testing.T, urls *[]string) *fakeHost {
	t.Helper()
	return &fakeHost{
		files: []host.AuthFile{{ID: "antigravity.json", AuthIndex: "idx-ag", Provider: "antigravity"}},
		auth:  map[string]json.RawMessage{"idx-ag": json.RawMessage(`{"access_token":"ag-token","project_id":"proj"}`)},
		httpDo: func(req host.HTTPRequest) (host.HTTPResponse, error) {
			*urls = append(*urls, req.URL)
			return host.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"groups":[
				{"displayName":"Gemini Models","buckets":[{"window":"weekly","remainingFraction":0.5,"resetTime":"2026-10-12T12:00:00Z"}]},
				{"displayName":"Claude and GPT Models","buckets":[{"window":"weekly","remainingFraction":0.1,"resetTime":"2026-10-16T12:00:00Z"}]}
			]}`)}, nil
		},
	}
}

// TestAntigravityDefaultProbesGeminiOnly leaves Claude/GPT/OpenAI quota unprobed.
func TestProbeWritesWeeklySoonestFillFirstPriority(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	fake := &fakeHost{
		files: []host.AuthFile{
			{ID: "soon.json", AuthIndex: "soon", Name: "soon.json", Provider: "antigravity", Priority: 97},
			{ID: "later.json", AuthIndex: "later", Name: "later.json", Provider: "antigravity", Priority: 96},
		},
		auth: map[string]json.RawMessage{
			"soon":  json.RawMessage(`{"access_token":"t","project_id":"p","priority":97}`),
			"later": json.RawMessage(`{"access_token":"t","project_id":"p","priority":96}`),
		},
		httpDo: func(req host.HTTPRequest) (host.HTTPResponse, error) {
			reset := "2026-10-26T12:00:00Z"
			if req.AuthIndex == "soon" {
				reset = "2026-10-24T04:25:56Z"
			}
			return host.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"groups":[{"displayName":"Gemini Models","buckets":[{"window":"weekly","remainingFraction":0.8,"resetTime":"` + reset + `"},{"window":"5h","remainingFraction":1,"resetTime":"2026-10-19T16:00:00Z"}]}]}`)}, nil
		},
	}
	worker := NewWorker(router.NewMemoryQuota())
	worker.Configure(router.DefaultConfig())
	worker.Refresh(context.Background(), fake)
	var soon, later struct {
		Priority int `json:"priority"`
	}
	if err := json.Unmarshal(fake.auth["soon.json"], &soon); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(fake.auth["later.json"], &later); err != nil {
		t.Fatal(err)
	}
	if soon.Priority != 100 || later.Priority != 99 {
		t.Fatalf("priorities soon=%d later=%d, want 100 then 99", soon.Priority, later.Priority)
	}
	_ = now
}

func TestAntigravityDefaultProbesGeminiOnly(t *testing.T) {
	var urls []string
	memory := router.NewMemoryQuota()
	worker := NewWorker(memory)
	worker.Refresh(context.Background(), antigravityQuotaHost(t, &urls))
	if len(urls) != 1 {
		t.Fatalf("probe URLs = %v, want one Gemini request", urls)
	}
	account, okAccount := memory.Load()["antigravity.json"]
	if !okAccount || len(account.Windows) != 1 || strings.Join(account.Windows[0].Models, ",") != "gemini" {
		t.Fatalf("windows = %+v, want only gemini", account.Windows)
	}
}

// TestAntigravityClaudeGPTProbeOptIn probes both groups when enabled.
func TestAntigravityClaudeGPTProbeOptIn(t *testing.T) {
	var urls []string
	memory := router.NewMemoryQuota()
	worker := NewWorker(memory)
	cfg, err := router.ParseConfig([]byte("probe_antigravity_claude_gpt: true\nwrite_priorities: false\n"))
	if err != nil {
		t.Fatal(err)
	}
	worker.Configure(cfg)
	worker.Refresh(context.Background(), antigravityQuotaHost(t, &urls))
	if len(urls) < 2 {
		t.Fatalf("probe URLs = %v, want one request per model group", urls)
	}
	account, okAccount := memory.Load()["antigravity.json"]
	if !okAccount {
		t.Fatal("missing antigravity account")
	}
	seen := map[string]bool{}
	for _, window := range account.Windows {
		seen[strings.Join(window.Models, ",")] = true
	}
	if !seen["gemini"] || !seen["claude,gpt,openai"] {
		t.Fatalf("windows = %+v, want gemini and claude_gpt", account.Windows)
	}
}

// TestRefreshKeepsReadingsWhenListingFails checks that a failed host listing does not wipe the
// good readings, which would send every route back to sticky order.
func TestRefreshKeepsReadingsWhenListingFails(t *testing.T) {
	fake := &fakeHost{
		files: []host.AuthFile{{ID: "codex-a.json", AuthIndex: "idx-codex", Provider: "codex"}},
		auth:  map[string]json.RawMessage{"idx-codex": json.RawMessage(`{"access_token":"t"}`)},
		httpDo: func(req host.HTTPRequest) (host.HTTPResponse, error) {
			return host.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"plan_type":"plus","rate_limit":{"secondary_window":{"used_percent":20,"reset_at":"2026-10-14T12:00:00Z","limit_window_seconds":604800}}}`)}, nil
		},
	}
	memory := router.NewMemoryQuota()
	worker := NewWorker(memory)
	worker.Refresh(context.Background(), fake)
	if len(memory.Load()) != 1 {
		t.Fatalf("quota after first cycle = %+v, want one account", memory.Load())
	}

	fake.listErr = errors.New("host unavailable")
	worker.Refresh(context.Background(), fake)
	if len(memory.Load()) != 1 {
		t.Fatalf("quota after a failed listing = %+v, want the readings kept", memory.Load())
	}
}

// TestSnapshotQuotaSkipsAccountsWithoutWindows keeps a failed probe out of the ranking.
func TestSnapshotQuotaSkipsAccountsWithoutWindows(t *testing.T) {
	snapshot := Snapshot{At: time.Now(), Accounts: []Account{
		{AuthID: "good", ObservedAt: time.Now(), Windows: []reading.Window{{Minutes: 10080, UsedPercent: 10, ResetsAt: time.Now().Add(time.Hour)}}},
		{AuthID: "failed", Error: "probe failed"},
	}}
	quota := snapshot.Quota()
	if len(quota) != 1 {
		t.Fatalf("quota = %+v, want only the account with windows", quota)
	}
	if _, okGood := quota["good"]; !okGood {
		t.Fatalf("quota = %+v, want the good account", quota)
	}
}

func TestFailedProbeRetainsOriginalAgeAndExpires(t *testing.T) {
	now := time.Now().UTC()
	previous := []Account{{AuthID: "a", ObservedAt: now.Add(-29 * time.Minute), Windows: []reading.Window{{Minutes: 10080, UsedPercent: 20, ResetsAt: now.Add(time.Hour)}}}}
	current := retainEvidence(previous, []Account{{AuthID: "a", ObservedAt: now, Error: "quota status 403"}})
	if len(current[0].Windows) != 1 || !current[0].ObservedAt.Equal(previous[0].ObservedAt) || current[0].Error == "" {
		t.Fatalf("retention=%+v", current)
	}
	s := router.NewScheduler(router.DefaultConfig(), nil)
	memory := router.NewMemoryQuota()
	memory.Replace(Snapshot{Accounts: current}.Quota())
	s.UseQuota(memory)
	candidates := []pluginapi.SchedulerAuthCandidate{{ID: "a"}}
	if _, ok := s.Preview(candidates, "antigravity", "gemini-3.8-flash-high", now); !ok {
		t.Fatal("retained fresh evidence missing")
	}
	if _, ok := s.Preview(candidates, "antigravity", "gemini-3.8-flash-high", now.Add(2*time.Minute)); ok {
		t.Fatal("retained evidence age was renewed")
	}
}
func TestDisabledAndDeletedCredentialsLoseProbeEvidence(t *testing.T) {
	fake := &fakeHost{files: []host.AuthFile{{ID: "disabled", AuthIndex: "idx", Provider: "codex", Disabled: true}}}
	memory := router.NewMemoryQuota()
	worker := NewWorker(memory)
	worker.publish(Snapshot{Accounts: []Account{{AuthID: "deleted", ObservedAt: time.Now(), Windows: []reading.Window{{Minutes: 10080}}}}})
	snapshot := worker.Refresh(context.Background(), fake)
	if len(snapshot.Accounts) != 0 || len(memory.Load()) != 0 {
		t.Fatalf("removed credentials remain: %+v", snapshot)
	}
}
func TestRuntimeProjectOverridesPhysicalProject(t *testing.T) {
	fake := &fakeHost{files: []host.AuthFile{{ID: "a", AuthIndex: "idx", Provider: "antigravity", ProjectID: "runtime-project"}}, auth: map[string]json.RawMessage{"idx": json.RawMessage(`{"access_token":"token","project_id":"old-project"}`)}}
	credentials, err := listCredentials(context.Background(), host.NewClient(fake))
	if err != nil || len(credentials) != 1 || credentials[0].material.ProjectID != "runtime-project" {
		t.Fatalf("credentials=%+v err=%v", credentials, err)
	}
	material := parseAuthMaterial(json.RawMessage(`{"token":{"access_token":"token"},"metadata":{"projectId":"nested-project"}}`))
	if material.AccessToken != "token" || material.ProjectID != "nested-project" {
		t.Fatal("nested credential fields missing")
	}
}

func TestPartialGroupFailureRetainsBothOriginalWindows(t *testing.T) {
	old := time.Date(2026, 10, 19, 11, 0, 0, 0, time.UTC)
	prior := []Account{{AuthID: "a", ObservedAt: old, Windows: []reading.Window{
		{Minutes: 10080, Models: []string{"gemini"}}, {Minutes: 300, Models: []string{"gemini"}},
	}}}
	fresh := []Account{{AuthID: "a", ObservedAt: old.Add(time.Minute), Error: "gemini failed", Windows: []reading.Window{{Minutes: 10080, Models: []string{"claude", "gpt", "openai"}}}}}
	result := retainEvidence(prior, fresh)
	if len(result[0].Windows) != 3 || !result[0].ObservedAt.Equal(old) {
		t.Fatalf("partial retention=%+v", result)
	}
}

func TestRefreshFailureRetainsEvidenceInPublishedMemory(t *testing.T) {
	fake := &fakeHost{files: []host.AuthFile{{ID: "a", AuthIndex: "idx", Provider: "codex"}}, auth: map[string]json.RawMessage{"idx": json.RawMessage(`{"access_token":"token"}`)}, httpDo: func(host.HTTPRequest) (host.HTTPResponse, error) {
		return host.HTTPResponse{StatusCode: 200, Body: []byte(`{"plan_type":"plus","rate_limit":{"secondary_window":{"used_percent":20,"reset_at":"2026-10-24T04:25:56Z","limit_window_seconds":604800}}}`)}, nil
	}}
	memory := router.NewMemoryQuota()
	worker := NewWorker(memory)
	first := worker.Refresh(context.Background(), fake)
	fake.httpDo = func(host.HTTPRequest) (host.HTTPResponse, error) { return host.HTTPResponse{}, errors.New("offline") }
	second := worker.Refresh(context.Background(), fake)
	if len(second.Accounts) != 1 || second.Accounts[0].Error == "" || !second.Accounts[0].ObservedAt.Equal(first.Accounts[0].ObservedAt) {
		t.Fatalf("failed refresh=%+v", second)
	}
	if len(memory.Load()["a"].Windows) != 1 || !memory.Load()["a"].UpdatedAt.Equal(first.Accounts[0].ObservedAt) {
		t.Fatal("published evidence missing or re-aged")
	}
}

func TestRefreshSkipsFreetierWorkBuddy(t *testing.T) {
	var httpCalls atomic.Int32
	fake := &fakeHost{
		files: []host.AuthFile{
			{ID: "workbuddyglobal-a.json", AuthIndex: "idx-wb", Provider: "workbuddyglobal"},
			{ID: "ft-b.json", AuthIndex: "idx-ft", Provider: "freetier"},
		},
		auth: map[string]json.RawMessage{
			"idx-wb": json.RawMessage(`{"vendor":"workbuddyglobal","auth":{"accessToken":"tok","domain":"www.workbuddy.ai"},"account":{"uid":"u-1"}}`),
			"idx-ft": json.RawMessage(`{"vendor":"workbuddyglobal","access_token":"tok2","domain":"www.workbuddy.ai"}`),
		},
		httpDo: func(req host.HTTPRequest) (host.HTTPResponse, error) {
			httpCalls.Add(1)
			if !strings.Contains(req.URL, "get-user-resource") {
				return host.HTTPResponse{}, errors.New("unexpected url")
			}
			return host.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"code":0,"data":{"Response":{"Data":{"Accounts":[{"PackageName":"基础套餐","CycleCapacitySize":350,"CycleCapacityRemain":235,"CycleCapacityUsed":115,"CycleEndTime":"2026-11-20 12:00:00"}]}}}}`)}, nil
		},
	}
	memory := router.NewMemoryQuota()
	worker := NewWorker(memory)
	worker.Configure(router.DefaultConfig())
	snapshot := worker.Refresh(context.Background(), fake)
	if len(snapshot.Accounts) != 0 {
		t.Fatalf("FreeTier WorkBuddy must not be probed = %+v", snapshot.Accounts)
	}
	if _, okAccount := memory.Load()["workbuddyglobal-a.json"]; okAccount {
		t.Fatal("WorkBuddy quota must not be published")
	}
	if httpCalls.Load() == 0 {
		t.Fatal("default-on WorkBuddy Global must probe the personal meter")
	}
	if id, okPick := worker.PickWorkBuddyGlobal(pluginapi.SchedulerPickRequest{
		Provider: "freetier", Providers: []string{"freetier"},
		Candidates: []pluginapi.SchedulerAuthCandidate{{ID: "workbuddyglobal-a.json", Provider: "freetier"}},
	}); okPick || id != "" {
		t.Fatalf("non-qualifying package pick = %q %v, want unhandled", id, okPick)
	}
	offCfg, errOff := router.ParseConfig([]byte("workbuddy_global_expiry_first: false\n"))
	if errOff != nil {
		t.Fatal(errOff)
	}
	httpCalls.Store(0)
	worker.Configure(offCfg)
	worker.Refresh(context.Background(), fake)
	if httpCalls.Load() != 0 {
		t.Fatalf("explicit false made %d HTTP requests, want 0", httpCalls.Load())
	}
	if id, okPick := worker.PickWorkBuddyGlobal(pluginapi.SchedulerPickRequest{
		Provider: "freetier", Providers: []string{"freetier"},
		Candidates: []pluginapi.SchedulerAuthCandidate{{ID: "workbuddyglobal-a.json", Provider: "freetier"}},
	}); okPick || id != "" {
		t.Fatalf("explicit-false pick = %q %v, want unhandled", id, okPick)
	}
}

func TestProbePersistsWeeklyExceptionAndRestoresSavedPlanPin(t *testing.T) {
	now := time.Now().UTC()
	cfg, err := router.ParseConfig([]byte("fill_first_pins: [{kind: plan, id: team}]"))
	if err != nil {
		t.Fatal(err)
	}
	w := NewWorker(router.NewMemoryQuota())
	w.Configure(cfg)
	fake := &fakeHost{auth: map[string]json.RawMessage{}}
	for _, id := range []string{"a", "b", "p", "cooling"} {
		f := host.AuthFile{ID: id + ".json", AuthIndex: id, Name: id + ".json", Provider: "codex"}
		if id == "cooling" {
			f.NextRetryAfter = now.Add(time.Hour)
		}
		fake.files = append(fake.files, f)
		fake.auth[id] = json.RawMessage(`{"priority":0}`)
	}
	client := host.NewClient(fake)
	for _, tc := range []struct {
		a, b float64
		want map[string]int
	}{
		{0, 0, map[string]int{"a": 100, "b": 99, "p": 98, "cooling": 0}},
		{0.2, 0, map[string]int{"b": 100, "p": 99, "a": 98, "cooling": 0}},
		{0.2, 1, map[string]int{"p": 100, "b": 99, "a": 98, "cooling": 0}},
	} {
		s := Snapshot{At: now}
		for i, f := range fake.files {
			var d struct{ Priority int }
			if err := json.Unmarshal(fake.auth[f.AuthIndex], &d); err != nil {
				t.Fatal(err)
			}
			fake.files[i].Priority = d.Priority
			used := map[string]float64{"p": 57, "a": tc.a, "b": tc.b}[f.AuthIndex]
			plan := reading.PlanTypePlus
			if f.AuthIndex == "p" {
				plan = reading.PlanTypeTeam
			}
			s.Accounts = append(s.Accounts, Account{AuthID: f.ID, Provider: "codex", ObservedAt: now, PlanType: plan, Windows: []reading.Window{{Minutes: 10080, UsedPercent: used, ResetsAt: now.Add(time.Hour)}}})
		}
		w.applyPriorityWrites(context.Background(), client, s)
		for id, want := range tc.want {
			var d struct{ Priority int }
			if err := json.Unmarshal(fake.auth[id], &d); err != nil {
				t.Fatal(err)
			}
			if d.Priority != want {
				t.Fatalf("a=%g b=%g %s stored=%d want=%d", tc.a, tc.b, id, d.Priority, want)
			}
		}
	}
}

func TestCodexPriorityWriteHeldWhenLiveBaselineUnpersistable(t *testing.T) {
	now := time.Now().UTC()
	f := &fakeHost{files: []host.AuthFile{{ID: "codex.json", AuthIndex: "codex", Name: "codex.json", Provider: "codex", Priority: 99}, {ID: "other.json", AuthIndex: "other", Name: "other.json", Provider: "antigravity", Priority: 0}}, auth: map[string]json.RawMessage{"codex": json.RawMessage(`{"priority":99}`), "other": json.RawMessage(`{"priority":0}`)}}
	w := NewWorker(router.NewMemoryQuota())
	w.Configure(router.DefaultConfig())
	called := false
	w.SetBeforeCodexPriorityWrite(func(files []host.AuthFile) bool { called = true; return false })
	s := Snapshot{At: now, Accounts: []Account{{AuthID: "codex.json", Provider: "codex", ObservedAt: now, Windows: []reading.Window{{Minutes: 10080, UsedPercent: 0, ResetsAt: now.Add(time.Hour)}}}, {AuthID: "other.json", Provider: "antigravity", ObservedAt: now, Windows: []reading.Window{{Minutes: 10080, UsedPercent: 1, ResetsAt: now.Add(time.Hour)}}}}}
	w.applyPriorityWrites(context.Background(), host.NewClient(f), s)
	if !called {
		t.Fatal("no fallback barrier")
	}
	if string(f.auth["codex"]) != `{"priority":99}` {
		t.Fatal("Codex priority was written despite barrier")
	}
	var other struct{ Priority int }
	if err := json.Unmarshal(f.auth["other"], &other); err != nil || other.Priority != 100 {
		t.Fatal("unrelated provider priority was held", other, err)
	}
}
