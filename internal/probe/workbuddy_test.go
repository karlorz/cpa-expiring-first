package probe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/karlorz/cpa-expiring-first/internal/probe/freetier"
	"github.com/karlorz/cpa-expiring-first/internal/probe/host"
	"github.com/karlorz/cpa-expiring-first/internal/router"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

var wbTestCST = time.FixedZone("CST", 8*3600)

type wbFakeHost struct {
	mu        sync.Mutex
	files     []host.AuthFile
	auth      map[string]json.RawMessage
	listErr   error
	getErr    map[string]error
	saves     []string
	savedJSON map[string]json.RawMessage
	httpCalls []host.HTTPRequest
	serve     func(req host.HTTPRequest) (host.HTTPResponse, error)
}

func (f *wbFakeHost) ListAuthFiles(ctx context.Context) ([]host.AuthFile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := make([]host.AuthFile, len(f.files))
	copy(out, f.files)
	return out, nil
}

func (f *wbFakeHost) GetAuth(ctx context.Context, authIndex string) (host.AuthDocument, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if errGet := f.getErr[authIndex]; errGet != nil {
		return host.AuthDocument{}, errGet
	}
	raw, okAuth := f.auth[authIndex]
	if !okAuth {
		return host.AuthDocument{}, errors.New("no auth")
	}
	name := authIndex + ".json"
	for _, file := range f.files {
		if file.AuthIndex == authIndex {
			name = file.ID
			break
		}
	}
	dup := make([]byte, len(raw))
	copy(dup, raw)
	return host.AuthDocument{AuthIndex: authIndex, Name: name, JSON: dup}, nil
}

func (f *wbFakeHost) SaveAuth(ctx context.Context, name string, raw json.RawMessage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saves = append(f.saves, name)
	if f.savedJSON == nil {
		f.savedJSON = make(map[string]json.RawMessage)
	}
	f.savedJSON[name] = append([]byte(nil), raw...)
	var doc map[string]json.RawMessage
	if json.Unmarshal(raw, &doc) == nil {
		if encoded, ok := doc["priority"]; ok {
			var priority int
			if json.Unmarshal(encoded, &priority) == nil {
				for i, file := range f.files {
					if file.ID == name || file.Name == name {
						f.files[i].Priority = priority
						if existing, okAuth := f.auth[file.AuthIndex]; okAuth {
							patched, errPatch := host.SetPriorityJSON(existing, priority)
							if errPatch == nil {
								f.auth[file.AuthIndex] = patched
							}
						}
					}
				}
			}
		}
	}
	return nil
}

func (f *wbFakeHost) HTTPDo(ctx context.Context, req host.HTTPRequest) (host.HTTPResponse, error) {
	f.mu.Lock()
	f.httpCalls = append(f.httpCalls, req)
	serve := f.serve
	f.mu.Unlock()
	if serve != nil {
		return serve(req)
	}
	return host.HTTPResponse{StatusCode: http.StatusInternalServerError}, nil
}

func (f *wbFakeHost) saveCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.saves)
}

func (f *wbFakeHost) savedNames() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.saves...)
}

func (f *wbFakeHost) callsSnapshot() []host.HTTPRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]host.HTTPRequest, len(f.httpCalls))
	copy(out, f.httpCalls)
	return out
}

func (f *wbFakeHost) setListErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listErr = err
}

func (f *wbFakeHost) setServe(serve func(req host.HTTPRequest) (host.HTTPResponse, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.serve = serve
}

func wbHeader(h host.Header, key string) string {
	values := h[key]
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

func wbPack(name string, remain int64, exp time.Time) map[string]any {
	m := map[string]any{
		"PackageName":         name,
		"CapacitySize":        int64(1000),
		"CapacityRemain":      remain,
		"CapacityUsed":        1000 - remain,
		"CycleCapacitySize":   int64(1000),
		"CycleCapacityRemain": remain,
		"CycleCapacityUsed":   1000 - remain,
	}
	if !exp.IsZero() {
		m["CycleEndTime"] = exp.In(wbTestCST).Format("2006-01-02 15:04:05")
	}
	return m
}

func wbMeterBody(t *testing.T, accounts []map[string]any) []byte {
	t.Helper()
	if accounts == nil {
		accounts = []map[string]any{}
	}
	raw, errMarshal := json.Marshal(map[string]any{
		"code": 0,
		"data": map[string]any{
			"Response": map[string]any{
				"Data": map[string]any{"Accounts": accounts},
			},
		},
	})
	if errMarshal != nil {
		t.Fatal(errMarshal)
	}
	return raw
}

func wbTestConfig(t *testing.T, yaml string) router.Config {
	t.Helper()
	cfg, errParse := router.ParseConfig([]byte(yaml))
	if errParse != nil {
		t.Fatal(errParse)
	}
	return cfg
}

func wbCredentialFile(id, provider string, doc map[string]any) (host.AuthFile, json.RawMessage) {
	raw, _ := json.Marshal(doc)
	return host.AuthFile{ID: id, Name: id, AuthIndex: "idx-" + id, Provider: provider, Type: provider}, raw
}

func wbObsByID(t *testing.T, worker *Worker) map[string]WorkBuddyObservation {
	t.Helper()
	byID := map[string]WorkBuddyObservation{}
	for _, row := range worker.WorkBuddyObservations() {
		byID[row.AuthID] = row
	}
	return byID
}

func TestWorkBuddyVendorIdentityAndSafeEndpointRouting(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(48 * time.Hour)
	meterBody := wbMeterBody(t, []map[string]any{wbPack("Free Plan Subscription", 100, end)})
	codexReset := now.Add(72 * time.Hour).Format(time.RFC3339)

	fake := &wbFakeHost{auth: map[string]json.RawMessage{}, savedJSON: map[string]json.RawMessage{}}
	add := func(id, provider string, doc map[string]any) {
		file, raw := wbCredentialFile(id, provider, doc)
		fake.files = append(fake.files, file)
		fake.auth[file.AuthIndex] = raw
	}

	// Positively identified WorkBuddy Global accounts that must be probed.
	add("ft-account-a.json", "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-global-1", "domain": "www.workbuddy.ai", "realm": "global"})
	add("workbuddyglobal-fileonly.json", "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-global-2", "domain": "www.workbuddy.ai"})
	add("explicit-wb.json", "workbuddyglobal", map[string]any{"access_token": "tok-global-3", "auth": map[string]any{"vendor": "workbuddyglobal", "domain": "www.workbuddy.ai", "realm": "global"}})

	// Rejected accounts: none of their tokens may reach any provider endpoint.
	rejectedTokens := map[string]bool{}
	addRejected := func(id, provider string, doc map[string]any, token string) {
		add(id, provider, doc)
		rejectedTokens[token] = true
	}
	addRejected("workbuddyglobal-cnvendor.json", "freetier", map[string]any{"vendor": "workbuddycn", "access_token": "tok-cn-vendor", "domain": "www.codebuddy.cn"}, "tok-cn-vendor")
	addRejected("workbuddyglobal-other.json", "freetier", map[string]any{"vendor": "other-vendor", "access_token": "tok-other-vendor"}, "tok-other-vendor")
	addRejected("codebuddy-vendor.json", "freetier", map[string]any{"vendor": "codebuddy", "access_token": "tok-codebuddy"}, "tok-codebuddy")
	addRejected("freetier-unknown.json", "freetier", map[string]any{"access_token": "tok-unknown", "domain": "www.workbuddy.ai"}, "tok-unknown")
	addRejected("realm-cn.json", "freetier", map[string]any{"vendor": "workbuddyglobal", "realm": "cn", "access_token": "tok-realm-cn"}, "tok-realm-cn")
	addRejected("nested-realm.json", "freetier", map[string]any{"vendor": "workbuddyglobal", "auth": map[string]any{"access_token": "tok-nrealm", "realm": "domestic", "domain": "www.workbuddy.ai"}}, "tok-nrealm")
	addRejected("nested-domain-cn.json", "freetier", map[string]any{"vendor": "workbuddyglobal", "domain": "www.workbuddy.ai", "auth": map[string]any{"access_token": "tok-ndomain", "domain": "www.workbuddy.cn"}}, "tok-ndomain")
	addRejected("cn-domain.json", "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-cndomain", "domain": "https://api.codebuddy.cn/api"}, "tok-cndomain")
	addRejected("workbuddyglobal-other-domain.json", "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-other-domain", "domain": "api.otherfree.invalid"}, "tok-other-domain")
	addRejected("workbuddyglobal-no-vendor.json", "freetier", map[string]any{"access_token": "tok-no-vendor", "domain": "www.workbuddy.ai"}, "tok-no-vendor")
	addRejected("workbuddyglobal-wrong-type.json", "freetier", map[string]any{"vendor": "workbuddyglobal", "type": "codex", "access_token": "tok-wrong-type"}, "tok-wrong-type")
	addRejected("workbuddyglobal-nested-realm.json", "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-nested-realm-case", "auth": map[string]any{"Realm": "cn"}}, "tok-nested-realm-case")
	addRejected("explicit-wb-cn-vendor.json", "workbuddyglobal", map[string]any{"vendor": "workbuddycn", "access_token": "tok-ewb-cn"}, "tok-ewb-cn")
	addRejected("cn-host-prov.json", "workbuddycn", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-cnhprov"}, "tok-cnhprov")
	addRejected("codebuddy-host.json", "codebuddy", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-cbhprov"}, "tok-cbhprov")
	addRejected("no-token.json", "freetier", map[string]any{"vendor": "workbuddyglobal", "domain": "www.workbuddy.ai"}, "tok-absent-token")

	// Filename hint must not pull an explicit Codex credential into WorkBuddy probes.
	codexFile, codexRaw := wbCredentialFile("workbuddyglobal-codex.json", "codex", map[string]any{"access_token": "codex-secret-token"})
	codexFile.Priority = 0
	fake.files = append(fake.files, codexFile)
	fake.auth[codexFile.AuthIndex] = codexRaw

	fake.setServe(func(req host.HTTPRequest) (host.HTTPResponse, error) {
		token := strings.TrimPrefix(wbHeader(req.Headers, "Authorization"), "Bearer ")
		if rejectedTokens[token] || (token == "codex-secret-token" && strings.Contains(req.URL, "workbuddy")) {
			t.Errorf("rejected or wrong-provider token sent: %s", token)
		}
		if strings.Contains(req.URL, "workbuddy.ai") {
			return host.HTTPResponse{StatusCode: http.StatusOK, Body: meterBody}, nil
		}
		if strings.Contains(req.URL, "wham/usage") {
			return host.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"plan_type":"plus","rate_limit":{"secondary_window":{"used_percent":20,"reset_at":"` + codexReset + `","limit_window_seconds":604800}}}`)}, nil
		}
		return host.HTTPResponse{}, errors.New("unexpected url " + req.URL)
	})

	worker := NewWorker(router.NewMemoryQuota())
	worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nwrite_priorities: false\n"))
	snapshot := worker.Refresh(context.Background(), fake)

	globalTokens := map[string]int{}
	codexProbed := false
	for _, call := range fake.callsSnapshot() {
		token := strings.TrimPrefix(wbHeader(call.Headers, "Authorization"), "Bearer ")
		if strings.HasPrefix(call.URL, "https://www.workbuddy.ai/") {
			if strings.Contains(call.URL, ".cn") || strings.Contains(call.URL, "enterprise") {
				t.Errorf("unexpected WorkBuddy URL %s", call.URL)
			}
			if wbHeader(call.Headers, "X-Product-Code") != "workbuddy" {
				t.Errorf("X-Product-Code = %v", call.Headers["X-Product-Code"])
			}
			globalTokens[token]++
		} else if strings.Contains(call.URL, "wham/usage") && token == "codex-secret-token" {
			codexProbed = true
		} else if strings.HasPrefix(token, "tok-") {
			t.Errorf("WorkBuddy token %s sent to non-WorkBuddy URL %s", token, call.URL)
		}
	}
	if globalTokens["tok-global-1"] != 1 || globalTokens["tok-global-2"] != 1 || globalTokens["tok-global-3"] != 1 || len(globalTokens) != 3 {
		t.Fatalf("WorkBuddy global token calls = %v, want exactly the 3 identified global tokens", globalTokens)
	}
	if !codexProbed {
		t.Fatal("Codex credential must still be probed on Codex")
	}
	for _, saved := range fake.savedNames() {
		if saved != codexFile.Name {
			t.Fatalf("priority write for non-Codex or WorkBuddy credential: %s", saved)
		}
	}
	if len(snapshot.Accounts) != 1 || snapshot.Accounts[0].Provider != "codex" {
		t.Fatalf("shared snapshot must contain only the Codex account: %+v", snapshot.Accounts)
	}
	quota := worker.memory.Load()
	if _, okCodex := quota["workbuddyglobal-codex.json"]; !okCodex {
		t.Fatal("Codex shared quota missing")
	}
	for id := range quota {
		if id == "ft-account-a.json" || id == "workbuddyglobal-fileonly.json" || id == "explicit-wb.json" {
			t.Fatalf("WorkBuddy ID leaked into shared memoryQuota: %s", id)
		}
	}
	if got, okPick := worker.PickWorkBuddyGlobal(pluginapi.SchedulerPickRequest{
		Provider: "freetier", Providers: []string{"freetier"},
		Candidates: []pluginapi.SchedulerAuthCandidate{{ID: "ft-account-a.json", Provider: "freetier"}},
	}); !okPick || got != "ft-account-a.json" {
		t.Fatalf("positive WorkBuddy Global candidate not picked: %q %v", got, okPick)
	}
}

func TestWorkBuddyProbeUIDFromNestedAuthUID(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(48 * time.Hour)
	file, raw := wbCredentialFile("wb-nested-uid.json", "freetier", map[string]any{
		"vendor": "workbuddyglobal",
		"auth":   map[string]any{"accessToken": "tok-nested", "uid": "auth-uid", "domain": "www.workbuddy.ai"},
	})
	material, ok := workBuddyGlobalMaterial(file, raw)
	if !ok || material.UID != "auth-uid" {
		t.Fatalf("WorkBuddy UID = %+v %v, want auth-uid", material, ok)
	}
	if material.UserID != "" {
		t.Fatalf("UserID = %q, want empty matching v0.3.41 xAI parser", material.UserID)
	}
	fake := &wbFakeHost{auth: map[string]json.RawMessage{file.AuthIndex: raw}, files: []host.AuthFile{file}}
	var gotUID string
	fake.setServe(func(req host.HTTPRequest) (host.HTTPResponse, error) {
		gotUID = wbHeader(req.Headers, "X-User-Id")
		return host.HTTPResponse{StatusCode: http.StatusOK, Body: wbMeterBody(t, []map[string]any{wbPack("Free Plan Subscription", 10, end)})}, nil
	})
	worker := NewWorker(router.NewMemoryQuota())
	worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nwrite_priorities: false\n"))
	worker.Refresh(context.Background(), fake)
	if gotUID != "auth-uid" {
		t.Fatalf("WorkBuddy probe X-User-Id = %q, want auth-uid from nested auth.uid", gotUID)
	}
}

func TestWorkBuddyCandidateAndMaterialEdgeCases(t *testing.T) {
	globalDoc := map[string]any{"vendor": "workbuddyglobal", "access_token": "tok", "domain": "www.workbuddy.ai"}
	file, raw := wbCredentialFile("freetier-1.json", "freetier", globalDoc)
	if !workBuddyCandidateFile(file) {
		t.Fatal("generic freetier file must be a candidate for JSON inspection")
	}
	if _, ok := workBuddyGlobalMaterial(file, raw); !ok {
		t.Fatal("explicit vendor workbuddyglobal with global domain must pass")
	}
	urlFile, urlRaw := wbCredentialFile("freetier-url.json", "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok", "domain": "https://www.workbuddy.ai:443/v1"})
	if material, ok := workBuddyGlobalMaterial(urlFile, urlRaw); !ok || material.Domain != "www.workbuddy.ai" {
		t.Fatalf("global URL domain was not normalized: %+v %v", material, ok)
	}
	for _, alias := range []string{"WorkBuddyGlobal", " workbuddy-global ", "workbuddy_global"} {
		doc := map[string]any{"vendor": alias, "access_token": "tok", "realm": "GLOBAL"}
		f, r := wbCredentialFile("freetier-alias.json", "freetier", doc)
		if _, ok := workBuddyGlobalMaterial(f, r); !ok {
			t.Fatalf("vendor alias %q must be accepted", alias)
		}
	}
	for _, badVendor := range []string{"workbuddy", "workbuddyglobal-foo.json", "workbuddyglobal-foo", "foo", "WORKBUDDYCNS"} {
		doc := map[string]any{"vendor": badVendor, "access_token": "tok"}
		f, r := wbCredentialFile("workbuddyglobal-name.json", "freetier", doc)
		if _, ok := workBuddyGlobalMaterial(f, r); ok {
			t.Fatalf("non-exact vendor %q must be rejected even with global filename", badVendor)
		}
	}
	for _, badDomain := range []string{"api.workbuddy.cn", "https://user@x.example.com.cn:8443/p", "api.otherfree.invalid", "workbuddy.ai.other.invalid", "https://other.invalid/workbuddy.ai"} {
		if !nonGlobalWorkBuddyDomain(badDomain) {
			t.Fatalf("expected non-global domain: %s", badDomain)
		}
	}
	if nonGlobalWorkBuddyDomain("https://www.workbuddy.ai:443/v1") || nonGlobalWorkBuddyDomain("www.workbuddy.ai") || nonGlobalWorkBuddyDomain("") {
		t.Fatal("global domains must not be flagged non-global")
	}

	// Candidate file hints: explicit non-freetier providers are never overridden by filename.
	if workBuddyCandidateFile(host.AuthFile{ID: "workbuddyglobal-x.json", AuthIndex: "i", Provider: "codex"}) {
		t.Fatal("codex provider must not be treated as WorkBuddy candidate from filename")
	}
	if workBuddyCandidateFile(host.AuthFile{ID: "x.json", AuthIndex: "i", Provider: "freetier", Type: "workbuddycn"}) {
		t.Fatal("CN Type must reject candidate")
	}
	if workBuddyCandidateFile(host.AuthFile{ID: "workbuddyglobal-x.json", AuthIndex: "i", Provider: "codex", Type: "freetier"}) ||
		workBuddyCandidateFile(host.AuthFile{ID: "workbuddyglobal-x.json", AuthIndex: "i", Provider: "freetier", Type: "codex"}) {
		t.Fatal("conflicting explicit provider or type must reject candidate")
	}
	if !workBuddyCandidateFile(host.AuthFile{ID: "workbuddyglobal-x.json", AuthIndex: "i"}) {
		t.Fatal("filename hint allowed when host provider/type empty")
	}
	if workBuddyCandidateFile(host.AuthFile{ID: "workbuddyglobal-x.json", AuthIndex: "i", Disabled: true}) {
		t.Fatal("disabled file must not be probed")
	}
	if workBuddyCandidateFile(host.AuthFile{ID: "workbuddyglobal-x.json", Provider: "freetier"}) {
		t.Fatal("missing auth_index must not be probed")
	}
}

func TestWorkBuddyTargetExpiryRules(t *testing.T) {
	now := time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)
	if len(workBuddyTargetExpiries(nil, now)) != 0 {
		t.Fatal("nil packages must not qualify")
	}
	pkgs := []freetier.PackageCredit{
		{Name: "Bonus Pack", Remain: 999, ExpiresAt: now.Add(time.Minute)},
		{Name: "Free Plan Subscription Pack", Remain: 50, ExpiresAt: now.Add(time.Minute)},
		{Name: "Free  Plan Subscription", Remain: 50, ExpiresAt: now.Add(time.Minute)},
		{Name: "Checkin Bonus Credits", Remain: 50, ExpiresAt: now.Add(time.Minute)},
		{Name: "Free Plan Subscription", Remain: 0, ExpiresAt: now.Add(2 * time.Minute)},
		{Name: "Free Plan Subscription", Remain: -3, ExpiresAt: now.Add(2 * time.Minute)},
		{Name: "Free Plan Subscription", Remain: math.NaN(), ExpiresAt: now.Add(2 * time.Minute)},
		{Name: "Check-in Bonus Credits", Remain: 20, ExpiresAt: time.Time{}},
		{Name: "Check-in Bonus Credits", Remain: 20, ExpiresAt: now}, // equal to now is not future
		{Name: "Check-in Bonus Credits", Remain: 20, ExpiresAt: now.Add(-time.Second)},
	}
	if got := workBuddyTargetExpiries(pkgs, now); len(got) != 0 {
		t.Fatalf("non-qualifying packages returned %v", got)
	}
	pkgs = append(pkgs,
		freetier.PackageCredit{Name: " FREE PLAN SUBSCRIPTION ", Remain: 10, ExpiresAt: now.Add(10 * time.Hour)},
		freetier.PackageCredit{Name: "check-in bonus credits", Remain: 5, ExpiresAt: now.Add(3 * time.Hour)},
	)
	expiries := workBuddyTargetExpiries(pkgs, now)
	if got := earliestWorkBuddyExpiry(expiries, now); !got.Equal(now.Add(3 * time.Hour)) {
		t.Fatalf("minimum future expiry among named packs = %s; want %s", got, now.Add(3*time.Hour))
	}
	if got := earliestWorkBuddyExpiry(expiries, now.Add(4*time.Hour)); !got.Equal(now.Add(10 * time.Hour)) {
		t.Fatalf("expiry after the first pack ends = %s; want %s", got, now.Add(10*time.Hour))
	}
	if got := earliestWorkBuddyExpiry(expiries, now.Add(10*time.Hour)); !got.IsZero() {
		t.Fatalf("all packs expired, got %s", got)
	}
}

func TestWorkBuddyObservationKeepsBonusPackForConsole(t *testing.T) {
	now := time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)
	obs := workBuddyObservationFromPackages("wb.json", now, []freetier.PackageCredit{
		{Name: "Bonus Pack", Remain: 80, Total: 100, ExpiresAt: now.Add(time.Hour)},
		{Name: "Other Pack", Remain: 9, Total: 9, ExpiresAt: now.Add(time.Hour)},
		{Name: "Free Plan Subscription", Remain: 10, Total: 500, ExpiresAt: now.Add(2 * time.Hour)},
	}, 1)
	if workBuddyTargetPackage("Bonus Pack") {
		t.Fatal("Bonus Pack must not be a ranking target")
	}
	if !workBuddyConsolePackage(" Bonus Pack ") || !workBuddyConsolePackage("bonus pack") {
		t.Fatal("Bonus Pack must be a console package")
	}
	if obs.PackageName != "Free Plan Subscription" || !obs.Eligible || obs.Remain != 10 {
		t.Fatalf("ranking package = %+v, want used FPS", obs)
	}
	byName := map[string]freetier.PackageCredit{}
	for _, pkg := range obs.Packages {
		byName[strings.ToLower(strings.TrimSpace(pkg.Name))] = pkg
	}
	if _, ok := byName["other pack"]; ok {
		t.Fatalf("non-console packages stored: %+v", obs.Packages)
	}
	bonus, okBonus := byName["bonus pack"]
	if !okBonus || bonus.Remain != 80 || bonus.Total != 100 {
		t.Fatalf("Bonus Pack missing from observation packages: %+v", obs.Packages)
	}
	if _, okFPS := byName["free plan subscription"]; !okFPS {
		t.Fatalf("FPS missing from observation packages: %+v", obs.Packages)
	}
}

func TestWorkBuddyDirectPickRankingAndTies(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	bodies := map[string][]byte{}
	candidatesByID := map[string]pluginapi.SchedulerAuthCandidate{}
	fake := &wbFakeHost{auth: map[string]json.RawMessage{}}
	addAccount := func(id string, priority int, packs []map[string]any) {
		file, raw := wbCredentialFile(id, "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-" + id, "domain": "www.workbuddy.ai"})
		file.Priority = priority
		fake.files = append(fake.files, file)
		fake.auth[file.AuthIndex] = raw
		candidatesByID[id] = pluginapi.SchedulerAuthCandidate{ID: id, Provider: "freetier", Priority: priority}
		key := file.AuthIndex
		bodies[key] = wbMeterBody(t, packs)
	}
	fake.setServe(func(req host.HTTPRequest) (host.HTTPResponse, error) {
		return host.HTTPResponse{StatusCode: http.StatusOK, Body: bodies[req.AuthIndex]}, nil
	})

	// Earliest expiry beats higher host priority, Bonus Pack and unused-account preference.
	addAccount("z-late.json", 999, []map[string]any{
		wbPack("Bonus Pack", 9999, now.Add(time.Hour)),
		wbPack("Free Plan Subscription", 100, now.Add(20*time.Hour)),
	})
	addAccount("a-soon.json", 1, []map[string]any{
		wbPack("Free Plan Subscription", 0, now.Add(30*time.Minute)), // zero remain ignored
		wbPack("Free Plan Subscription", 10, now.Add(10*time.Hour)),
	})
	// Same expiry tie -> priority desc, then ID asc.
	addAccount("tie-b.json", 50, []map[string]any{wbPack("Free Plan Subscription", 10, now.Add(5*time.Hour))})
	addAccount("tie-a.json", 50, []map[string]any{wbPack("Free Plan Subscription", 10, now.Add(5*time.Hour))})
	addAccount("tie-highp.json", 80, []map[string]any{wbPack("Free Plan Subscription", 10, now.Add(5*time.Hour))})

	worker := NewWorker(router.NewMemoryQuota())
	worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nprefer_used: true\nwrite_priorities: false\nfill_first_pins: [{kind: auth, id: z-late.json}]\n"))
	worker.Refresh(context.Background(), fake)

	all := []pluginapi.SchedulerAuthCandidate{
		candidatesByID["z-late.json"], candidatesByID["a-soon.json"],
		candidatesByID["tie-b.json"], candidatesByID["tie-a.json"], candidatesByID["tie-highp.json"],
	}
	if got, ok := worker.PickWorkBuddyGlobalExpiry(all); !ok || got != "tie-highp.json" {
		t.Fatalf("soonest expiry tie-highp (+5h, prio 80) must beat others: got %q %v", got, ok)
	}

	// Without tie-highp: priority 50 tie between tie-a and tie-b resolves to stable ID asc,
	// independent of candidate slice order and even when host priority is smaller than late account.
	sub := []pluginapi.SchedulerAuthCandidate{candidatesByID["tie-b.json"], candidatesByID["z-late.json"], candidatesByID["tie-a.json"]}
	for i := 0; i < 5; i++ {
		if got, ok := worker.PickWorkBuddyGlobalExpiry(sub); !ok || got != "tie-a.json" {
			t.Fatalf("stable ID tie-break = %q %v, want tie-a.json", got, ok)
		}
		sub[0], sub[2] = sub[2], sub[0]
	}

	// Earliest expiry beats priority 999 when expiry differs.
	two := []pluginapi.SchedulerAuthCandidate{candidatesByID["z-late.json"], candidatesByID["a-soon.json"]}
	if got, ok := worker.PickWorkBuddyGlobalExpiry(two); !ok || got != "a-soon.json" {
		t.Fatalf("earliest expiry must win over host priority: got %q %v", got, ok)
	}

	// Selected ID must come from candidates; tie-a is absent from this pool.
	onlyLate := []pluginapi.SchedulerAuthCandidate{candidatesByID["z-late.json"]}
	if got, ok := worker.PickWorkBuddyGlobalExpiry(onlyLate); !ok || got != "z-late.json" {
		t.Fatalf("pool-restricted pick = %q %v, want z-late.json", got, ok)
	}

	// write_priorities: false still picks directly, and no credential writes happened at all.
	if fake.saveCount() != 0 {
		t.Fatalf("SaveAuth calls = %d, want 0", fake.saveCount())
	}

	// Candidate runtime availability and non-WorkBuddy candidate providers are skipped.
	unavail := candidatesByID["a-soon.json"]
	unavail.Attributes = map[string]string{"unavailable": "true"}
	if got, ok := worker.PickWorkBuddyGlobalExpiry([]pluginapi.SchedulerAuthCandidate{unavail}); ok || got != "" {
		t.Fatalf("unavailable candidate must not be picked: %q %v", got, ok)
	}
	wrongProv := candidatesByID["a-soon.json"]
	wrongProv.Provider = "codex"
	if got, ok := worker.PickWorkBuddyGlobalExpiry([]pluginapi.SchedulerAuthCandidate{wrongProv}); ok {
		t.Fatalf("codex provider candidate must not be picked: %q", got)
	}
	otherVendorAttr := candidatesByID["a-soon.json"]
	otherVendorAttr.Attributes = map[string]string{"vendor": "workbuddycn"}
	if got, ok := worker.PickWorkBuddyGlobalExpiry([]pluginapi.SchedulerAuthCandidate{otherVendorAttr}); ok {
		t.Fatalf("candidate attribute vendor workbuddycn must not be picked: %q", got)
	}
	disabledStatus := candidatesByID["a-soon.json"]
	disabledStatus.Status = "disabled"
	if got, ok := worker.PickWorkBuddyGlobalExpiry([]pluginapi.SchedulerAuthCandidate{disabledStatus}); ok {
		t.Fatalf("disabled candidate must not be picked: %q", got)
	}
	for _, attrs := range []map[string]string{{"realm": "cn"}, {"domain": "api.otherfree.invalid"}, {"base_url": "https://api.otherfree.invalid"}, {"type": "workbuddycn"}} {
		conflicting := candidatesByID["a-soon.json"]
		conflicting.Attributes = attrs
		if got, ok := worker.PickWorkBuddyGlobalExpiry([]pluginapi.SchedulerAuthCandidate{conflicting}); ok {
			t.Fatalf("candidate with conflicting identity attributes must not be picked: %q", got)
		}
	}
}

func TestWorkBuddyPickIgnoresHugeBonusPackForUsedFPS(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	bodies := map[string][]byte{}
	fake := &wbFakeHost{auth: map[string]json.RawMessage{}}
	addAccount := func(id string, packs []map[string]any) {
		file, raw := wbCredentialFile(id, "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-" + id, "domain": "www.workbuddy.ai"})
		fake.files = append(fake.files, file)
		fake.auth[file.AuthIndex] = raw
		bodies[file.AuthIndex] = wbMeterBody(t, packs)
	}
	fake.setServe(func(req host.HTTPRequest) (host.HTTPResponse, error) {
		return host.HTTPResponse{StatusCode: http.StatusOK, Body: bodies[req.AuthIndex]}, nil
	})
	addAccount("bonus-heavy.json", []map[string]any{
		{
			"PackageName": "Bonus Pack", "CapacitySize": int64(99999),
			"CapacityRemain": int64(99999), "CapacityUsed": int64(0),
			"CycleCapacitySize": int64(99999), "CycleCapacityRemain": int64(99999), "CycleCapacityUsed": int64(0),
			"CycleEndTime": now.Add(time.Minute).In(wbTestCST).Format("2006-01-02 15:04:05"),
		},
		wbPack("Check-in Bonus Credits", 1000, now.Add(48*time.Hour)),
	})
	addAccount("used-fps.json", []map[string]any{
		wbPack("Free Plan Subscription", 40, now.Add(48*time.Hour)),
		wbPack("Bonus Pack", 1, now.Add(48*time.Hour)),
	})
	worker := NewWorker(router.NewMemoryQuota())
	worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nprefer_used: true\nwrite_priorities: true\n"))
	worker.Refresh(context.Background(), fake)
	cands := []pluginapi.SchedulerAuthCandidate{
		{ID: "bonus-heavy.json", Provider: "freetier"},
		{ID: "used-fps.json", Provider: "freetier"},
	}
	if got, ok := worker.PickWorkBuddyGlobalExpiry(cands); !ok || got != "used-fps.json" {
		t.Fatalf("pick = %q %v, want used FPS first despite huge Bonus Pack", got, ok)
	}
	obs := worker.WorkBuddyObservations()
	byID := map[string]WorkBuddyObservation{}
	for _, row := range obs {
		byID[row.AuthID] = row
	}
	heavy := byID["bonus-heavy.json"]
	foundBonus := false
	for _, pkg := range heavy.Packages {
		if strings.EqualFold(strings.TrimSpace(pkg.Name), "Bonus Pack") {
			foundBonus = true
			if pkg.Remain != 99999 || pkg.Total != 99999 {
				t.Fatalf("Bonus Pack remain/total = %v/%v, want 99999", pkg.Remain, pkg.Total)
			}
		}
	}
	if !foundBonus {
		t.Fatalf("Bonus Pack missing from bonus-heavy packages: %+v", heavy.Packages)
	}
	ranked := RankWorkBuddyObservations(obs, now, router.DefaultMaxAge, true)
	if ranked[0].Observation.AuthID != "used-fps.json" || ranked[0].FillFirst != 100 {
		t.Fatalf("rank = %+v, want used FPS fill-first 100", ranked[0])
	}
	if ranked[1].Observation.AuthID != "bonus-heavy.json" || ranked[1].FillFirst != 99 {
		t.Fatalf("second = %+v, want unused Check-in fill-first 99", ranked[1])
	}
	saved := map[string]int{}
	for _, name := range fake.savedNames() {
		raw := fake.savedJSON[name]
		var doc map[string]json.RawMessage
		if errUnmarshal := json.Unmarshal(raw, &doc); errUnmarshal != nil {
			t.Fatalf("saved %s: %v", name, errUnmarshal)
		}
		var priority int
		if errPri := json.Unmarshal(doc["priority"], &priority); errPri != nil {
			t.Fatalf("priority in %s: %v", name, errPri)
		}
		saved[name] = priority
	}
	if saved["used-fps.json"] != 100 || saved["bonus-heavy.json"] != 99 {
		t.Fatalf("priority writes = %+v, want used FPS 100 then Check-in 99", saved)
	}
}

func TestWorkBuddyCycleExhaustedFPSIneligibleForPicksCapacityBarShows79of100(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(48 * time.Hour).In(wbTestCST).Format("2006-01-02 15:04:05")
	bodies := map[string][]byte{}
	fake := &wbFakeHost{auth: map[string]json.RawMessage{}}
	addAccount := func(id string, packs []map[string]any) {
		file, raw := wbCredentialFile(id, "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-" + id, "domain": "www.workbuddy.ai"})
		fake.files = append(fake.files, file)
		fake.auth[file.AuthIndex] = raw
		bodies[file.AuthIndex] = wbMeterBody(t, packs)
	}
	fake.setServe(func(req host.HTTPRequest) (host.HTTPResponse, error) {
		return host.HTTPResponse{StatusCode: http.StatusOK, Body: bodies[req.AuthIndex]}, nil
	})
	addAccount("fps.json", []map[string]any{
		{
			"PackageName": "Free Plan Subscription", "CycleEndTime": end,
			"CycleCapacitySize": 25, "CycleCapacityRemain": 0, "CycleCapacityUsed": 25,
			"CapacitySize": 100, "CapacityRemain": 79,
		},
		{
			"PackageName": "Bonus Pack", "CycleEndTime": end,
			"CapacitySize": 480, "CapacityRemain": 450,
		},
	})
	addAccount("checkin.json", []map[string]any{
		{
			"PackageName": "Check-in Bonus Credits", "CycleEndTime": end,
			"CycleCapacitySize": 25, "CycleCapacityRemain": 5, "CycleCapacityUsed": 20,
			"CapacitySize": 425, "CapacityRemain": 55,
		},
	})
	addAccount("missing-bonus.json", []map[string]any{
		{
			"PackageName": "Free Plan Subscription", "CycleEndTime": end,
			"CycleCapacitySize": 100, "CycleCapacityRemain": 40, "CycleCapacityUsed": 60,
			"CapacitySize": 100, "CapacityRemain": 40,
		},
	})
	worker := NewWorker(router.NewMemoryQuota())
	worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nprefer_used: true\nwrite_priorities: true\n"))
	worker.Refresh(context.Background(), fake)
	obs := worker.WorkBuddyObservations()
	byID := map[string]WorkBuddyObservation{}
	for _, row := range obs {
		byID[row.AuthID] = row
	}
	fpsBars := WorkBuddyConsolePackages(byID["fps.json"])
	if fpsBars[0].Remain != 0 || fpsBars[0].Total != 25 || !fpsBars[0].CapacityPresent {
		t.Fatalf("FPS Remaining bar = %+v, want ranking Cycle 0/25 present", fpsBars[0])
	}
	if fpsBars[2].Remain != 450 || fpsBars[2].Total != 480 || !fpsBars[2].CapacityPresent {
		t.Fatalf("Bonus Pack bar = %+v, want ranking Capacity 450/480 display-only", fpsBars[2])
	}
	missing := WorkBuddyConsolePackages(byID["missing-bonus.json"])
	if missing[2].CapacityPresent || missing[2].Remain != 0 || missing[2].Total != 0 {
		t.Fatalf("absent Bonus Pack = %+v, want present=false not 0 percent", missing[2])
	}
	ranked := RankWorkBuddyObservations(obs, now, router.DefaultMaxAge, true)
	if ranked[0].Observation.AuthID != "missing-bonus.json" || ranked[0].FillFirst != 100 || !ranked[0].Eligible {
		t.Fatalf("row 1 = %+v, want used cycle FPS 40/100 fill-first 100", ranked[0])
	}
	byRank := map[string]WorkBuddyRankedAccount{}
	for _, row := range ranked {
		byRank[row.Observation.AuthID] = row
	}
	exhausted := byRank["fps.json"]
	if exhausted.Eligible || exhausted.FillFirst != 0 {
		t.Fatalf("cycle-exhausted FPS = %+v, want ineligible fill-first 0", exhausted)
	}
	if got, ok := worker.PickWorkBuddyGlobalExpiry([]pluginapi.SchedulerAuthCandidate{
		{ID: "fps.json", Provider: "freetier"},
		{ID: "checkin.json", Provider: "freetier"},
		{ID: "missing-bonus.json", Provider: "freetier"},
	}); !ok || got == "fps.json" {
		t.Fatalf("pick = %q %v, want not cycle-exhausted fps.json", got, ok)
	}
	if got, ok := worker.PickWorkBuddyGlobalExpiry([]pluginapi.SchedulerAuthCandidate{
		{ID: "fps.json", Provider: "freetier"},
	}); ok || got != "" {
		t.Fatalf("pick exhausted-only = %q %v, want ineligible", got, ok)
	}
}

func TestWorkBuddyDuplicateCheckinKeepsSoonerCycleForRanking(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	soon := now.Add(time.Hour).In(wbTestCST).Format("2006-01-02 15:04:05")
	later := now.Add(48 * time.Hour).In(wbTestCST).Format("2006-01-02 15:04:05")
	fake := &wbFakeHost{auth: map[string]json.RawMessage{}}
	file, raw := wbCredentialFile("dup.json", "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-dup", "domain": "www.workbuddy.ai"})
	fake.files = append(fake.files, file)
	fake.auth[file.AuthIndex] = raw
	fake.setServe(func(req host.HTTPRequest) (host.HTTPResponse, error) {
		return host.HTTPResponse{StatusCode: http.StatusOK, Body: wbMeterBody(t, []map[string]any{
			{
				"PackageName": "Check-in Bonus Credits", "CycleEndTime": soon,
				"CycleCapacitySize": 25, "CycleCapacityRemain": 5, "CycleCapacityUsed": 20,
				"CapacitySize": 25, "CapacityRemain": 5,
			},
			{
				"PackageName": "Check-in Bonus Credits", "CycleEndTime": later,
				"CycleCapacitySize": 400, "CycleCapacityRemain": 40, "CycleCapacityUsed": 360,
				"CapacitySize": 425, "CapacityRemain": 55,
			},
			{
				"PackageName": "Bonus Pack", "CycleEndTime": later,
				"CapacitySize": 30, "CapacityRemain": 30,
			},
			{
				"PackageName": "Bonus Pack", "CycleEndTime": later,
				"CapacitySize": 450, "CapacityRemain": 420,
			},
		})}, nil
	})
	worker := NewWorker(router.NewMemoryQuota())
	worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nprefer_used: true\nwrite_priorities: false\n"))
	worker.Refresh(context.Background(), fake)
	obs := worker.WorkBuddyObservations()
	if len(obs) != 1 {
		t.Fatalf("obs = %+v", obs)
	}
	pkg, ok := workBuddyRankPackage(obs[0].Packages, now)
	if !ok || pkg.Name != "Check-in Bonus Credits" || pkg.Remain != 5 || pkg.Total != 25 {
		t.Fatalf("rank package = %+v %v, want sooner cycle 5/25", pkg, ok)
	}
	if got := workBuddyQualifyingPackages(obs[0].Packages, now); len(got) != 2 {
		t.Fatalf("qualifying = %+v, want both Check-in rows with Remain>0", got)
	}
	bars := WorkBuddyConsolePackages(obs[0])
	if bars[1].Remain != 45 || bars[1].Total != 425 || !bars[1].CapacityPresent {
		t.Fatalf("Check-in bar = %+v, want SUM 5/25+40/400 = 45/425", bars[1])
	}
	if bars[2].Remain != 450 || bars[2].Total != 480 || !bars[2].CapacityPresent {
		t.Fatalf("Bonus Pack bar = %+v, want SUM 30/30+420/450 = 450/480", bars[2])
	}
	if got, pickOK := worker.PickWorkBuddyGlobalExpiry([]pluginapi.SchedulerAuthCandidate{
		{ID: "dup.json", Provider: "freetier"},
	}); !pickOK || got != "dup.json" {
		t.Fatalf("pick = %q %v, want dup.json still eligible from cycle 5/25", got, pickOK)
	}
}

func TestWorkBuddyOmittedCapacityRemainIsNotSuppliedExplicitZeroIsPresent(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(48 * time.Hour).In(wbTestCST).Format("2006-01-02 15:04:05")
	bodies := map[string][]byte{}
	fake := &wbFakeHost{auth: map[string]json.RawMessage{}}
	addAccount := func(id string, packs []map[string]any) {
		file, raw := wbCredentialFile(id, "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-" + id, "domain": "www.workbuddy.ai"})
		fake.files = append(fake.files, file)
		fake.auth[file.AuthIndex] = raw
		bodies[file.AuthIndex] = wbMeterBody(t, packs)
	}
	fake.setServe(func(req host.HTTPRequest) (host.HTTPResponse, error) {
		return host.HTTPResponse{StatusCode: http.StatusOK, Body: bodies[req.AuthIndex]}, nil
	})
	addAccount("omitted.json", []map[string]any{
		{
			"PackageName": "Free Plan Subscription", "CycleEndTime": end,
			"CycleCapacitySize": 25, "CycleCapacityRemain": 10, "CycleCapacityUsed": 15,
			"CapacitySize": 100,
		},
	})
	addAccount("empty.json", []map[string]any{
		{
			"PackageName": "Free Plan Subscription", "CycleEndTime": end,
			"CycleCapacitySize": 25, "CycleCapacityRemain": 0, "CycleCapacityUsed": 25,
			"CapacitySize": 100, "CapacityRemain": 0,
		},
	})
	addAccount("null-remain.json", []map[string]any{
		{
			"PackageName": "Free Plan Subscription", "CycleEndTime": end,
			"CycleCapacitySize": 25, "CycleCapacityRemain": 8, "CycleCapacityUsed": 17,
			"CapacitySize": 100, "CapacityRemain": nil,
		},
	})
	worker := NewWorker(router.NewMemoryQuota())
	worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nprefer_used: true\nwrite_priorities: false\n"))
	worker.Refresh(context.Background(), fake)
	byID := map[string]WorkBuddyObservation{}
	for _, row := range worker.WorkBuddyObservations() {
		byID[row.AuthID] = row
	}
	omitted := WorkBuddyConsolePackages(byID["omitted.json"])
	if !omitted[0].CapacityPresent || omitted[0].Remain != 10 || omitted[0].Total != 25 {
		t.Fatalf("omitted CapacityRemain bar = %+v, want ranking SUM 10/25 present", omitted[0])
	}
	if omitted[1].CapacityPresent || omitted[1].Name != "Check-in Bonus Credits" {
		t.Fatalf("absent Check-in = %+v, want Not supplied", omitted[1])
	}
	if got, ok := worker.PickWorkBuddyGlobalExpiry([]pluginapi.SchedulerAuthCandidate{
		{ID: "omitted.json", Provider: "freetier"},
	}); !ok || got != "omitted.json" {
		t.Fatalf("pick omitted = %q %v, want cycle 10/25 still eligible", got, ok)
	}
	empty := WorkBuddyConsolePackages(byID["empty.json"])
	if !empty[0].CapacityPresent || empty[0].Remain != 0 || empty[0].Total != 25 {
		t.Fatalf("explicit Cycle 0/25 bar = %+v, want present verified empty ranking remain", empty[0])
	}
	if got, ok := worker.PickWorkBuddyGlobalExpiry([]pluginapi.SchedulerAuthCandidate{
		{ID: "empty.json", Provider: "freetier"},
	}); ok || got != "" {
		t.Fatalf("pick explicit empty = %q %v, want cycle-exhausted ineligible", got, ok)
	}
	nullRemain := WorkBuddyConsolePackages(byID["null-remain.json"])
	if !nullRemain[0].CapacityPresent || nullRemain[0].Remain != 8 || nullRemain[0].Total != 25 {
		t.Fatalf("null CapacityRemain bar = %+v, want ranking SUM 8/25 present", nullRemain[0])
	}
}

func TestWorkBuddyIncompleteDisplayRemainIsNotSupplied(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(48 * time.Hour).In(wbTestCST).Format("2006-01-02 15:04:05")
	soon := now.Add(time.Hour).In(wbTestCST).Format("2006-01-02 15:04:05")
	bodies := map[string][]byte{}
	fake := &wbFakeHost{auth: map[string]json.RawMessage{}}
	addAccount := func(id string, packs []map[string]any) {
		file, raw := wbCredentialFile(id, "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-" + id, "domain": "www.workbuddy.ai"})
		fake.files = append(fake.files, file)
		fake.auth[file.AuthIndex] = raw
		bodies[file.AuthIndex] = wbMeterBody(t, packs)
	}
	fake.setServe(func(req host.HTTPRequest) (host.HTTPResponse, error) {
		return host.HTTPResponse{StatusCode: http.StatusOK, Body: bodies[req.AuthIndex]}, nil
	})
	addAccount("bonus-size-only.json", []map[string]any{
		{"PackageName": "Bonus Pack", "CapacitySize": 100},
	})
	addAccount("bonus-null-remain.json", []map[string]any{
		{"PackageName": "Bonus Pack", "CapacitySize": 100, "CapacityRemain": nil},
	})
	addAccount("fps-cycle-size-only.json", []map[string]any{
		{"PackageName": "Free Plan Subscription", "CycleEndTime": end, "CycleCapacitySize": 25},
	})
	addAccount("fps-cap-zero.json", []map[string]any{
		{"PackageName": "Free Plan Subscription", "CapacitySize": 100, "CapacityRemain": 0},
	})
	addAccount("fps-cycle-zero.json", []map[string]any{
		{"PackageName": "Free Plan Subscription", "CycleEndTime": end, "CycleCapacitySize": 25, "CycleCapacityRemain": 0, "CycleCapacityUsed": 25},
	})
	addAccount("mixed-checkin.json", []map[string]any{
		{
			"PackageName": "Check-in Bonus Credits", "CycleEndTime": end,
			"CycleCapacitySize": 400, "CycleCapacityRemain": 40, "CycleCapacityUsed": 360,
		},
		{
			"PackageName": "Check-in Bonus Credits", "CycleEndTime": soon,
			"CycleCapacitySize": 25,
		},
	})
	addAccount("complete-checkin.json", []map[string]any{
		{
			"PackageName": "Check-in Bonus Credits", "CycleEndTime": soon,
			"CycleCapacitySize": 25, "CycleCapacityRemain": 5, "CycleCapacityUsed": 20,
		},
		{
			"PackageName": "Check-in Bonus Credits", "CycleEndTime": end,
			"CycleCapacitySize": 400, "CycleCapacityRemain": 40, "CycleCapacityUsed": 360,
		},
	})
	worker := NewWorker(router.NewMemoryQuota())
	worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nprefer_used: true\nwrite_priorities: true\n"))
	worker.Refresh(context.Background(), fake)
	byID := map[string]WorkBuddyObservation{}
	for _, row := range worker.WorkBuddyObservations() {
		byID[row.AuthID] = row
	}

	reproA := WorkBuddyConsolePackages(byID["bonus-size-only.json"])
	if reproA[2].CapacityPresent || reproA[2].Remain != 0 || reproA[2].Total != 0 {
		t.Fatalf("Repro A Remaining = %+v, want Not supplied not 0/100", reproA[2])
	}
	reproANull := WorkBuddyConsolePackages(byID["bonus-null-remain.json"])
	if reproANull[2].CapacityPresent || reproANull[2].Remain != 0 || reproANull[2].Total != 0 {
		t.Fatalf("Repro A null CapacityRemain Remaining = %+v, want Not supplied", reproANull[2])
	}

	reproB := WorkBuddyConsolePackages(byID["fps-cycle-size-only.json"])
	if reproB[0].CapacityPresent || reproB[0].Remain != 0 || reproB[0].Total != 0 {
		t.Fatalf("Repro B Remaining = %+v, want Not supplied not 0/25", reproB[0])
	}
	if byID["fps-cycle-size-only.json"].Remain != 0 || byID["fps-cycle-size-only.json"].Total != 25 {
		t.Fatalf("Repro B ranking = %+v, want 0/25", byID["fps-cycle-size-only.json"])
	}
	if got, ok := worker.PickWorkBuddyGlobalExpiry([]pluginapi.SchedulerAuthCandidate{
		{ID: "fps-cycle-size-only.json", Provider: "freetier"},
	}); ok || got != "" {
		t.Fatalf("Repro B pick = %q %v, want ineligible ranking 0/25", got, ok)
	}

	capZero := WorkBuddyConsolePackages(byID["fps-cap-zero.json"])
	if !capZero[0].CapacityPresent || capZero[0].Remain != 0 || capZero[0].Total != 100 {
		t.Fatalf("explicit Capacity 0/100 Remaining = %+v, want present 0/100", capZero[0])
	}

	cycleZero := WorkBuddyConsolePackages(byID["fps-cycle-zero.json"])
	if !cycleZero[0].CapacityPresent || cycleZero[0].Remain != 0 || cycleZero[0].Total != 25 {
		t.Fatalf("explicit Cycle 0/25 Remaining = %+v, want present 0/25", cycleZero[0])
	}
	if got, ok := worker.PickWorkBuddyGlobalExpiry([]pluginapi.SchedulerAuthCandidate{
		{ID: "fps-cycle-zero.json", Provider: "freetier"},
	}); ok || got != "" {
		t.Fatalf("explicit Cycle 0/25 pick = %q %v, want ranking exhausted", got, ok)
	}

	mixed := WorkBuddyConsolePackages(byID["mixed-checkin.json"])
	if mixed[1].CapacityPresent || mixed[1].Remain != 0 || mixed[1].Total != 0 {
		t.Fatalf("mixed Check-in Remaining = %+v, want Not supplied not a partial SUM", mixed[1])
	}
	pkg, ok := workBuddyRankPackage(byID["mixed-checkin.json"].Packages, now)
	if !ok || pkg.Remain != 40 || pkg.Total != 400 {
		t.Fatalf("mixed rank package = %+v %v, want complete cycle 40/400", pkg, ok)
	}
	if got, pickOK := worker.PickWorkBuddyGlobalExpiry([]pluginapi.SchedulerAuthCandidate{
		{ID: "mixed-checkin.json", Provider: "freetier"},
		{ID: "fps-cycle-zero.json", Provider: "freetier"},
	}); !pickOK || got != "mixed-checkin.json" {
		t.Fatalf("mixed pick = %q %v, want complete Check-in still eligible", got, pickOK)
	}

	complete := WorkBuddyConsolePackages(byID["complete-checkin.json"])
	if complete[1].Remain != 45 || complete[1].Total != 425 || !complete[1].CapacityPresent {
		t.Fatalf("complete Check-in Remaining = %+v, want SUM 45/425", complete[1])
	}
	rankedPkg, rankedOK := workBuddyRankPackage(byID["complete-checkin.json"].Packages, now)
	if !rankedOK || rankedPkg.Remain != 5 || rankedPkg.Total != 25 {
		t.Fatalf("complete rank package = %+v %v, want sooner cycle 5/25", rankedPkg, rankedOK)
	}

	ranked := RankWorkBuddyObservations(worker.WorkBuddyObservations(), now, router.DefaultMaxAge, true)
	byRank := map[string]WorkBuddyRankedAccount{}
	for _, row := range ranked {
		byRank[row.Observation.AuthID] = row
	}
	if byRank["complete-checkin.json"].FillFirst != 100 || !byRank["complete-checkin.json"].Eligible {
		t.Fatalf("complete fill-first = %+v, want 100", byRank["complete-checkin.json"])
	}
	if byRank["mixed-checkin.json"].FillFirst != 99 || !byRank["mixed-checkin.json"].Eligible {
		t.Fatalf("mixed fill-first = %+v, want 99 still eligible", byRank["mixed-checkin.json"])
	}
	if byRank["fps-cycle-zero.json"].Eligible || byRank["fps-cycle-zero.json"].FillFirst != 0 {
		t.Fatalf("cycle-zero fill-first = %+v, want exhausted 0", byRank["fps-cycle-zero.json"])
	}
}

func TestWorkBuddyDisplaySourceSelectionParserThroughConsole(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(48 * time.Hour).In(wbTestCST).Format("2006-01-02 15:04:05")
	soon := now.Add(time.Hour).In(wbTestCST).Format("2006-01-02 15:04:05")
	bodies := map[string][]byte{}
	fake := &wbFakeHost{auth: map[string]json.RawMessage{}}
	addAccount := func(id string, packs []map[string]any) {
		file, raw := wbCredentialFile(id, "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-" + id, "domain": "www.workbuddy.ai"})
		fake.files = append(fake.files, file)
		fake.auth[file.AuthIndex] = raw
		bodies[file.AuthIndex] = wbMeterBody(t, packs)
	}
	fake.setServe(func(req host.HTTPRequest) (host.HTTPResponse, error) {
		return host.HTTPResponse{StatusCode: http.StatusOK, Body: bodies[req.AuthIndex]}, nil
	})
	addAccount("cycle-zero-cap.json", []map[string]any{
		{
			"PackageName": "Free Plan Subscription", "CycleEndTime": end,
			"CycleCapacitySize": 0, "CycleCapacityRemain": 0,
			"CapacitySize": 100, "CapacityRemain": 79,
		},
		{"PackageName": "Bonus Pack", "CapacitySize": 480, "CapacityRemain": 450},
	})
	addAccount("cycle-size-only-cap.json", []map[string]any{
		{
			"PackageName": "Free Plan Subscription", "CycleEndTime": end,
			"CycleCapacitySize": 25,
			"CapacitySize":      100, "CapacityRemain": 79,
		},
	})
	addAccount("cycle-used-adjust.json", []map[string]any{
		{
			"PackageName": "Free Plan Subscription", "CycleEndTime": end,
			"CycleCapacitySize": 100, "CycleCapacityRemain": 90, "CycleCapacityUsed": 40,
		},
	})
	addAccount("mixed-checkin.json", []map[string]any{
		{
			"PackageName": "Check-in Bonus Credits", "CycleEndTime": end,
			"CycleCapacitySize": 400, "CycleCapacityRemain": 40, "CycleCapacityUsed": 360,
		},
		{
			"PackageName": "Check-in Bonus Credits", "CycleEndTime": soon,
			"CycleCapacitySize": 25,
		},
	})
	addAccount("complete-checkin.json", []map[string]any{
		{
			"PackageName": "Check-in Bonus Credits", "CycleEndTime": soon,
			"CycleCapacitySize": 25, "CycleCapacityRemain": 5, "CycleCapacityUsed": 20,
		},
		{
			"PackageName": "Check-in Bonus Credits", "CycleEndTime": end,
			"CycleCapacitySize": 400, "CycleCapacityRemain": 40, "CycleCapacityUsed": 360,
		},
	})
	worker := NewWorker(router.NewMemoryQuota())
	worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nprefer_used: true\nwrite_priorities: true\n"))
	worker.Refresh(context.Background(), fake)
	byID := map[string]WorkBuddyObservation{}
	for _, row := range worker.WorkBuddyObservations() {
		byID[row.AuthID] = row
	}

	case1 := WorkBuddyConsolePackages(byID["cycle-zero-cap.json"])
	if !case1[0].CapacityPresent || case1[0].Remain != 79 || case1[0].Total != 100 {
		t.Fatalf("case 1 Remaining = %+v, want 79/100 present", case1[0])
	}
	if byID["cycle-zero-cap.json"].Remain != 79 || byID["cycle-zero-cap.json"].Total != 100 {
		t.Fatalf("case 1 ranking = %+v, want Remain/Total 79/100", byID["cycle-zero-cap.json"])
	}
	if !case1[2].CapacityPresent || case1[2].Remain != 450 || case1[2].Total != 480 {
		t.Fatalf("Bonus Pack Remaining = %+v, want display-only 450/480", case1[2])
	}

	case2 := WorkBuddyConsolePackages(byID["cycle-size-only-cap.json"])
	if case2[0].CapacityPresent || case2[0].Remain != 0 || case2[0].Total != 0 {
		t.Fatalf("case 2 Remaining = %+v, want Not supplied", case2[0])
	}
	if byID["cycle-size-only-cap.json"].Remain != 0 || byID["cycle-size-only-cap.json"].Total != 25 {
		t.Fatalf("case 2 ranking = %+v, want 0/25 exhausted", byID["cycle-size-only-cap.json"])
	}

	case3 := WorkBuddyConsolePackages(byID["cycle-used-adjust.json"])
	if !case3[0].CapacityPresent || case3[0].Remain != 60 || case3[0].Total != 100 {
		t.Fatalf("case 3 Remaining = %+v, want 60/100 present", case3[0])
	}
	if byID["cycle-used-adjust.json"].Remain != 60 || byID["cycle-used-adjust.json"].Total != 100 {
		t.Fatalf("case 3 ranking = %+v, want 60/100", byID["cycle-used-adjust.json"])
	}

	mixed := WorkBuddyConsolePackages(byID["mixed-checkin.json"])
	if mixed[1].CapacityPresent || mixed[1].Remain != 0 || mixed[1].Total != 0 {
		t.Fatalf("mixed Check-in Remaining = %+v, want Not supplied", mixed[1])
	}
	complete := WorkBuddyConsolePackages(byID["complete-checkin.json"])
	if complete[1].Remain != 45 || complete[1].Total != 425 || !complete[1].CapacityPresent {
		t.Fatalf("complete Check-in Remaining = %+v, want SUM 45/425", complete[1])
	}

	ranked := RankWorkBuddyObservations(worker.WorkBuddyObservations(), now, router.DefaultMaxAge, true)
	byRank := map[string]WorkBuddyRankedAccount{}
	for _, row := range ranked {
		byRank[row.Observation.AuthID] = row
	}
	if !byRank["cycle-zero-cap.json"].Eligible || byRank["cycle-zero-cap.json"].FillFirst == 0 {
		t.Fatalf("case 1 fill-first = %+v, want eligible from Capacity 79/100", byRank["cycle-zero-cap.json"])
	}
	if !byRank["cycle-used-adjust.json"].Eligible || byRank["cycle-used-adjust.json"].FillFirst == 0 {
		t.Fatalf("case 3 fill-first = %+v, want eligible from used 60/100", byRank["cycle-used-adjust.json"])
	}
	if byRank["cycle-size-only-cap.json"].Eligible || byRank["cycle-size-only-cap.json"].FillFirst != 0 {
		t.Fatalf("case 2 fill-first = %+v, want ranking 0/25 exhausted 0", byRank["cycle-size-only-cap.json"])
	}
	if got, ok := worker.PickWorkBuddyGlobalExpiry([]pluginapi.SchedulerAuthCandidate{
		{ID: "cycle-size-only-cap.json", Provider: "freetier"},
		{ID: "cycle-zero-cap.json", Provider: "freetier"},
	}); !ok || got != "cycle-zero-cap.json" {
		t.Fatalf("pick = %q %v, want case 1 eligible over case 2 exhausted", got, ok)
	}
}

func TestWorkBuddyPerAccountCapacityBarsAfterRankAndProbe(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(48 * time.Hour).In(wbTestCST).Format("2006-01-02 15:04:05")
	bodies := map[string][]byte{}
	uids := map[string]string{}
	fake := &wbFakeHost{auth: map[string]json.RawMessage{}}
	addAccount := func(id, uid string, packs []map[string]any) {
		file, raw := wbCredentialFile(id, "freetier", map[string]any{
			"vendor": "workbuddyglobal", "access_token": "tok-" + id, "uid": uid, "domain": "www.workbuddy.ai",
		})
		fake.files = append(fake.files, file)
		fake.auth[file.AuthIndex] = raw
		bodies[file.AuthIndex] = wbMeterBody(t, packs)
		uids[file.AuthIndex] = uid
	}
	fake.setServe(func(req host.HTTPRequest) (host.HTTPResponse, error) {
		token := strings.TrimPrefix(wbHeader(req.Headers, "Authorization"), "Bearer ")
		if token == "" || req.AuthIndex == "" {
			t.Errorf("probe missing AuthIndex or Bearer: authIndex=%q token=%q", req.AuthIndex, token)
		}
		if got := wbHeader(req.Headers, "X-User-Id"); got != uids[req.AuthIndex] {
			t.Errorf("X-User-Id = %q, want %q for %s", got, uids[req.AuthIndex], req.AuthIndex)
		}
		return host.HTTPResponse{StatusCode: http.StatusOK, Body: bodies[req.AuthIndex]}, nil
	})
	addAccount("used-fps.json", "uid-used", []map[string]any{
		{
			"PackageName": "Free Plan Subscription", "CycleEndTime": end,
			"CycleCapacitySize": 100, "CycleCapacityRemain": 79, "CycleCapacityUsed": 21,
			"CapacitySize": 100, "CapacityRemain": 79,
		},
	})
	addAccount("empty-fps.json", "uid-empty", []map[string]any{
		{
			"PackageName": "Free Plan Subscription", "CycleEndTime": end,
			"CycleCapacitySize": 25, "CycleCapacityRemain": 25, "CycleCapacityUsed": 0,
			"CapacitySize": 100, "CapacityRemain": 0,
		},
		{
			"PackageName": "Check-in Bonus Credits", "CycleEndTime": end,
			"CycleCapacitySize": 25, "CycleCapacityRemain": 25, "CycleCapacityUsed": 0,
			"CapacitySize": 25, "CapacityRemain": 25,
		},
	})
	worker := NewWorker(router.NewMemoryQuota())
	worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nprefer_used: true\nwrite_priorities: false\n"))
	worker.Refresh(context.Background(), fake)
	obs := worker.WorkBuddyObservations()
	if len(obs) != 2 {
		t.Fatalf("obs = %+v", obs)
	}
	if len(obs[0].Packages) > 0 && len(obs[1].Packages) > 0 && &obs[0].Packages[0] == &obs[1].Packages[0] {
		t.Fatal("WorkBuddyObservations used one cloned Packages array for every account")
	}
	ranked := RankWorkBuddyObservations(obs, now, router.DefaultMaxAge, true)
	if ranked[0].Observation.AuthID != "used-fps.json" || ranked[0].FillFirst != 100 {
		t.Fatalf("row 1 = %+v, want used FPS fill-first 100", ranked[0])
	}
	if ranked[1].Observation.AuthID != "empty-fps.json" || ranked[1].FillFirst != 99 {
		t.Fatalf("row 2 = %+v, want unused Check-in fill-first 99", ranked[1])
	}
	usedBars := WorkBuddyConsolePackages(ranked[0].Observation)
	emptyBars := WorkBuddyConsolePackages(ranked[1].Observation)
	if usedBars[0].Remain != 79 || usedBars[0].Total != 100 || !usedBars[0].CapacityPresent {
		t.Fatalf("used Remaining = %+v, want ranking 79/100", usedBars[0])
	}
	if emptyBars[0].Remain != 25 || emptyBars[0].Total != 25 || !emptyBars[0].CapacityPresent {
		t.Fatalf("empty Remaining = %+v, want ranking 25/25 present", emptyBars[0])
	}
}

func TestWorkBuddyMatchingMeterPackagesKeepIdenticalRemaining(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(48 * time.Hour).In(wbTestCST).Format("2006-01-02 15:04:05")
	bodies := map[string][]byte{}
	fake := &wbFakeHost{auth: map[string]json.RawMessage{}}
	addAccount := func(id string) {
		file, raw := wbCredentialFile(id, "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-" + id, "domain": "www.workbuddy.ai"})
		fake.files = append(fake.files, file)
		fake.auth[file.AuthIndex] = raw
		bodies[file.AuthIndex] = wbMeterBody(t, []map[string]any{
			{
				"PackageName": "Free Plan Subscription", "CycleEndTime": end,
				"CycleCapacitySize": 100, "CycleCapacityRemain": 100, "CycleCapacityUsed": 0,
				"CapacitySize": 100, "CapacityRemain": 100,
			},
			{
				"PackageName": "Check-in Bonus Credits", "CycleEndTime": end,
				"CycleCapacitySize": 25, "CycleCapacityRemain": 0, "CycleCapacityUsed": 25,
				"CapacitySize": 75, "CapacityRemain": 0,
			},
			{
				"PackageName": "Bonus Pack", "CycleEndTime": end,
				"CycleCapacitySize": 30, "CycleCapacityRemain": 30, "CycleCapacityUsed": 0,
				"CapacitySize": 30, "CapacityRemain": 30,
			},
		})
	}
	fake.setServe(func(req host.HTTPRequest) (host.HTTPResponse, error) {
		return host.HTTPResponse{StatusCode: http.StatusOK, Body: bodies[req.AuthIndex]}, nil
	})
	addAccount("used.json")
	addAccount("other.json")
	worker := NewWorker(router.NewMemoryQuota())
	worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nprefer_used: true\nwrite_priorities: false\n"))
	worker.Refresh(context.Background(), fake)
	obs := worker.WorkBuddyObservations()
	ranked := RankWorkBuddyObservations(obs, now, router.DefaultMaxAge, true)
	if len(ranked) != 2 || ranked[0].FillFirst != 100 || ranked[1].FillFirst != 99 {
		t.Fatalf("ranking = %+v, want fill-first 100 then 99", ranked)
	}
	first := WorkBuddyConsolePackages(ranked[0].Observation)
	second := WorkBuddyConsolePackages(ranked[1].Observation)
	if first[0].Remain != 100 || first[0].Total != 100 || first[1].Remain != 0 || first[1].Total != 25 || first[2].Remain != 30 || first[2].Total != 30 {
		t.Fatalf("Remaining = %+v, want ranking 100/100 0/25 30/30", first)
	}
	if second[0].Remain != first[0].Remain || second[0].Total != first[0].Total ||
		second[1].Remain != first[1].Remain || second[1].Total != first[1].Total ||
		second[2].Remain != first[2].Remain || second[2].Total != first[2].Total {
		t.Fatalf("identical package lists produced different Remaining: %+v vs %+v", first, second)
	}
}

func TestWorkBuddyPickAdvancesAfterPackageExpiry(t *testing.T) {
	now := time.Now().UTC()
	worker := NewWorker(router.NewMemoryQuota())
	worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nmax_age: 30m\n"))
	worker.mu.Lock()
	worker.workbuddySnapshot = map[string]workBuddyGlobalEntry{
		"a": {observedAt: now, packages: []freetier.PackageCredit{
			{Name: "Free Plan Subscription", Remain: 10, Total: 100, ExpiresAt: now.Add(time.Minute)},
			{Name: "Free Plan Subscription", Remain: 10, Total: 100, ExpiresAt: now.Add(20 * time.Minute)},
		}},
		"b": {observedAt: now, packages: []freetier.PackageCredit{
			{Name: "Free Plan Subscription", Remain: 10, Total: 100, ExpiresAt: now.Add(10 * time.Minute)},
		}},
	}
	worker.mu.Unlock()
	candidates := []pluginapi.SchedulerAuthCandidate{{ID: "a", Provider: "freetier"}, {ID: "b", Provider: "freetier"}}
	if got, ok := worker.selectWorkBuddyGlobalExpiry(candidates, now); !ok || got != "a" {
		t.Fatalf("initial pick = %q %v, want a", got, ok)
	}
	if got, ok := worker.selectWorkBuddyGlobalExpiry(candidates, now.Add(2*time.Minute)); !ok || got != "b" {
		t.Fatalf("pick after first expiry = %q %v, want b", got, ok)
	}
	if got, ok := worker.selectWorkBuddyGlobalExpiry(candidates, now.Add(11*time.Minute)); !ok || got != "a" {
		t.Fatalf("pick after second expiry = %q %v, want a", got, ok)
	}
}

func TestWorkBuddyStaleEmptyErrorAndListingFailureSemantics(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	mode := map[string]string{"idx-wba.json": "ok", "idx-wbb.json": "ok"}
	bodies := map[string][]byte{
		"ok":        wbMeterBody(t, []map[string]any{wbPack("Free Plan Subscription", 10, now.Add(48*time.Hour))}),
		"empty":     wbMeterBody(t, []map[string]any{}),
		"malformed": []byte(`{}`),
	}
	fake := &wbFakeHost{auth: map[string]json.RawMessage{}, serve: func(req host.HTTPRequest) (host.HTTPResponse, error) {
		switch mode[req.AuthIndex] {
		case "http-error":
			return host.HTTPResponse{StatusCode: http.StatusInternalServerError}, nil
		default:
			return host.HTTPResponse{StatusCode: http.StatusOK, Body: bodies[mode[req.AuthIndex]]}, nil
		}
	}}
	for _, id := range []string{"wba.json", "wbb.json"} {
		file, raw := wbCredentialFile(id, "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-" + id})
		fake.files = append(fake.files, file)
		fake.auth[file.AuthIndex] = raw
	}
	memory := router.NewMemoryQuota()
	worker := NewWorker(memory)
	worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nmax_age: 5m\n"))
	worker.Refresh(context.Background(), fake)

	cands := []pluginapi.SchedulerAuthCandidate{{ID: "wba.json", Provider: "freetier"}, {ID: "wbb.json", Provider: "freetier"}}
	if _, ok := worker.PickWorkBuddyGlobalExpiry(cands); !ok {
		t.Fatal("initial cycle must be eligible")
	}
	worker.mu.Lock()
	observedA := worker.workbuddySnapshot["wba.json"].observedAt
	worker.mu.Unlock()
	if observedA.IsZero() {
		t.Fatal("missing observation timestamp")
	}
	firstCandidate := cands[:1]
	if _, ok := worker.selectWorkBuddyGlobalExpiry(firstCandidate, observedA.Add(5*time.Minute)); !ok {
		t.Fatal("max_age boundary itself must still be fresh")
	}
	if _, ok := worker.selectWorkBuddyGlobalExpiry(firstCandidate, observedA.Add(5*time.Minute+time.Second)); ok {
		t.Fatal("older than max_age must be stale and unhandled")
	}

	// Successful empty package list is a valid noneligible observation and removes old eligibility;
	// malformed {} removes eligibility too rather than retaining old or acting as empty success.
	mode["idx-wba.json"] = "empty"
	mode["idx-wbb.json"] = "malformed"
	worker.Refresh(context.Background(), fake)
	if got, ok := worker.PickWorkBuddyGlobalExpiry(cands); ok || got != "" {
		t.Fatalf("empty/malformed refresh must clear eligibility: %q %v", got, ok)
	}

	// HTTP failure also removes previous eligibility immediately.
	mode["idx-wba.json"] = "ok"
	mode["idx-wbb.json"] = "ok"
	worker.Refresh(context.Background(), fake)
	if _, ok := worker.PickWorkBuddyGlobalExpiry(cands); !ok {
		t.Fatal("cycle 3 must requalify")
	}
	mode["idx-wba.json"] = "http-error"
	worker.Refresh(context.Background(), fake)
	if got, ok := worker.PickWorkBuddyGlobalExpiry([]pluginapi.SchedulerAuthCandidate{{ID: "wba.json", Provider: "freetier"}}); ok || got != "" {
		t.Fatalf("HTTP failure must remove eligibility: %q %v", got, ok)
	}
	if _, ok := worker.PickWorkBuddyGlobalExpiry([]pluginapi.SchedulerAuthCandidate{{ID: "wbb.json", Provider: "freetier"}}); !ok {
		t.Fatal("unrelated account success must stay eligible")
	}
	byID := wbObsByID(t, worker)
	if !byID["wba.json"].Stale || byID["wba.json"].Remain != 10 {
		t.Fatalf("HTTP failure catalog = %+v, want stale overlay with last remain", byID["wba.json"])
	}

	// A failed listing keeps last catalog and pick snapshot; picks stay fail-closed via max_age.
	fake.setListErr(errors.New("host list down"))
	worker.Refresh(context.Background(), fake)
	fake.setListErr(nil)
	if _, ok := worker.PickWorkBuddyGlobalExpiry([]pluginapi.SchedulerAuthCandidate{{ID: "wbb.json", Provider: "freetier"}}); !ok {
		t.Fatal("failed listing must keep last pick snapshot until max_age")
	}
	obs := worker.WorkBuddyObservations()
	if len(obs) != 2 {
		t.Fatalf("catalog after list error = %+v, want 2", obs)
	}
	for _, row := range obs {
		if !row.Stale || !strings.Contains(row.FetchError, "host list down") {
			t.Fatalf("list error row = %+v, want stale overlay", row)
		}
	}
}

func TestWorkBuddyPickWorkBuddyGlobalRoutingKeysAndDelegation(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	fake := &wbFakeHost{auth: map[string]json.RawMessage{}, serve: func(req host.HTTPRequest) (host.HTTPResponse, error) {
		return host.HTTPResponse{StatusCode: http.StatusOK, Body: wbMeterBody(t, []map[string]any{wbPack("Check-in Bonus Credits", 50, now.Add(12*time.Hour))})}, nil
	}}
	for _, id := range []string{"wb-one.json", "wb-two.json"} {
		file, raw := wbCredentialFile(id, "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-" + id})
		fake.files = append(fake.files, file)
		fake.auth[file.AuthIndex] = raw
	}
	// Other FreeTier vendor candidate never probed.
	otherFile, otherRaw := wbCredentialFile("other-vendor.json", "freetier", map[string]any{"vendor": "someone-else", "access_token": "tok-other"})
	fake.files = append(fake.files, otherFile)
	fake.auth[otherFile.AuthIndex] = otherRaw

	worker := NewWorker(router.NewMemoryQuota())
	onCfg := wbTestConfig(t, "workbuddy_global_expiry_first: true\n")
	worker.Configure(onCfg)
	worker.Refresh(context.Background(), fake)

	cands := []pluginapi.SchedulerAuthCandidate{
		{ID: "other-vendor.json", Provider: "freetier", Priority: 999},
		{ID: "wb-two.json", Provider: "freetier", Priority: 1},
	}
	for _, req := range []pluginapi.SchedulerPickRequest{
		{Provider: "freetier", Providers: []string{"freetier"}, Candidates: cands},
		{Provider: "freetier", Providers: nil, Candidates: cands},
		{Provider: "", Providers: []string{"freetier"}, Candidates: cands},
		{Provider: "freetier", Providers: []string{" FREETIER "}, Candidates: cands},
	} {
		if got, ok := worker.PickWorkBuddyGlobal(req); !ok || got != "wb-two.json" {
			t.Fatalf("expected wb-two.json for %+v, got %q %v", req, got, ok)
		}
	}
	// Canonical WorkBuddy Global provider key works with matching candidate provider.
	wbCands := []pluginapi.SchedulerAuthCandidate{{ID: "wb-two.json", Provider: "workbuddyglobal"}}
	if got, ok := worker.PickWorkBuddyGlobal(pluginapi.SchedulerPickRequest{Provider: "workbuddyglobal", Providers: []string{"workbuddyglobal"}, Candidates: wbCands}); !ok || got != "wb-two.json" {
		t.Fatalf("workbuddyglobal route = %q %v", got, ok)
	}

	for _, req := range []pluginapi.SchedulerPickRequest{
		{Provider: "codex", Providers: []string{"codex"}, Candidates: cands},
		{Provider: "workbuddycn", Providers: []string{"workbuddycn"}, Candidates: cands},
		{Provider: "freetier2api", Providers: []string{"freetier2api"}, Candidates: cands},
		{Provider: "mixed", Providers: []string{"freetier"}, Candidates: cands},
		{Provider: "freetier", Providers: []string{"freetier", "codex"}, Candidates: cands},
		{Provider: "freetier", Providers: []string{"freetier", "workbuddyglobal"}, Candidates: cands},
		{Provider: "freetier", Providers: []string{"codex"}, Candidates: cands},
		{Provider: "freetier", Providers: []string{"workbuddyglobal"}, Candidates: cands},
		{Provider: "", Providers: nil, Candidates: cands},
		{Provider: "", Providers: []string{"freetier", "codex"}, Candidates: cands},
		{Provider: "freetier", Providers: []string{"freetier"}}, // no candidates
		{Provider: "freetier", Providers: []string{"freetier"}, Candidates: []pluginapi.SchedulerAuthCandidate{{ID: "other-vendor.json", Provider: "freetier"}}},
	} {
		if got, ok := worker.PickWorkBuddyGlobal(req); ok || got != "" {
			t.Fatalf("expected unhandled for %+v, got %q %v", req, got, ok)
		}
	}

	// Reconfiguration off disables picks immediately and wipes snapshot even if turned back on
	// before any new probe cycle runs.
	worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: false\n"))
	if got, ok := worker.PickWorkBuddyGlobal(pluginapi.SchedulerPickRequest{Provider: "freetier", Candidates: cands}); ok || got != "" {
		t.Fatal("opt-out must disable picks immediately")
	}
	worker.Configure(onCfg)
	if got, ok := worker.PickWorkBuddyGlobal(pluginapi.SchedulerPickRequest{Provider: "freetier", Candidates: cands}); ok || got != "" {
		t.Fatal("opt-out wiped snapshot: turning back on must require a fresh probe cycle")
	}
	worker.Refresh(context.Background(), fake)
	if got, ok := worker.PickWorkBuddyGlobal(pluginapi.SchedulerPickRequest{Provider: "freetier", Candidates: cands}); !ok || got != "wb-two.json" {
		t.Fatalf("fresh cycle after opt-in must qualify again: %q %v", got, ok)
	}
}

func TestWorkBuddyNoSharedCooldownOrQuotaContamination(t *testing.T) {
	now := time.Now().UTC()
	wbExp := now.Add(2 * time.Hour)
	codexReset := now.Add(48 * time.Hour).Format(time.RFC3339)
	fake := &wbFakeHost{auth: map[string]json.RawMessage{}, serve: func(req host.HTTPRequest) (host.HTTPResponse, error) {
		if strings.Contains(req.URL, "wham/usage") {
			return host.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"plan_type":"plus","rate_limit":{"secondary_window":{"used_percent":10,"reset_at":"` + codexReset + `","limit_window_seconds":604800}}}`)}, nil
		}
		if strings.Contains(req.URL, "get-user-resource") {
			return host.HTTPResponse{StatusCode: http.StatusOK, Body: wbMeterBody(t, []map[string]any{wbPack("Free Plan Subscription", 500, wbExp)})}, nil
		}
		return host.HTTPResponse{}, errors.New("unexpected url")
	}}
	codexFile, codexRaw := wbCredentialFile("codex-ok.json", "codex", map[string]any{"access_token": "codex-tok"})
	wbFile, wbRaw := wbCredentialFile("wb-exp.json", "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "wb-tok"})
	fake.files = []host.AuthFile{codexFile, wbFile}
	fake.auth[codexFile.AuthIndex] = codexRaw
	fake.auth[wbFile.AuthIndex] = wbRaw

	memory := router.NewMemoryQuota()
	worker := NewWorker(memory)
	cfg := wbTestConfig(t, "workbuddy_global_expiry_first: true\nclear_stale_cooldowns: true\n")
	worker.Configure(cfg)
	worker.Refresh(context.Background(), fake)

	quota := memory.Load()
	if _, okWB := quota[wbFile.ID]; okWB {
		t.Fatal("WorkBuddy observation must never enter shared memoryQuota")
	}
	if _, okCodex := quota[codexFile.ID]; !okCodex {
		t.Fatal("Codex reading must still be in shared memoryQuota")
	}
	s := router.NewScheduler(cfg, nil)
	s.UseQuota(router.NewOverlayQuota(memory, nil, cfg.MaxAge()))
	states := map[string]router.AuthState{
		wbFile.ID:    {AuthIndex: wbFile.AuthIndex, NextRetryAfter: now.Add(2 * time.Hour)},
		codexFile.ID: {AuthIndex: codexFile.AuthIndex, NextRetryAfter: now.Add(2 * time.Hour)},
	}
	// Positive control: Codex is in shared quota with a reading after firstSeen, so its stale
	// cooldown is eligible to clear. WorkBuddy never appears in shared quota and stays excluded.
	s.StaleCooldowns(states, now)
	stale := s.StaleCooldowns(states, now.Add(time.Minute))
	if len(stale) != 1 || stale[0].AuthID != codexFile.ID {
		t.Fatalf("stale cooldowns = %+v, want only Codex from shared quota (never WorkBuddy)", stale)
	}
	if got, ok := worker.PickWorkBuddyGlobal(pluginapi.SchedulerPickRequest{
		Provider: "freetier", Candidates: []pluginapi.SchedulerAuthCandidate{{ID: wbFile.ID, Provider: "freetier"}},
	}); !ok || got != wbFile.ID {
		t.Fatalf("separate WorkBuddy snapshot must still pick WorkBuddy: %q %v", got, ok)
	}
}

func withWorkBuddyPacing(t *testing.T, gap time.Duration, sleep func(context.Context, <-chan struct{}, time.Duration) error) {
	t.Helper()
	origGap := workBuddyAccountGap
	origSleep := workBuddySleep
	workBuddyAccountGap = gap
	if sleep != nil {
		workBuddySleep = sleep
	}
	t.Cleanup(func() {
		workBuddyAccountGap = origGap
		workBuddySleep = origSleep
	})
}

func TestWorkBuddyFlagToggleInFlightPreventsProbesAndPublish(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	body := wbMeterBody(t, []map[string]any{wbPack("Free Plan Subscription", 100, now.Add(12*time.Hour))})
	buildFake := func(n int) (*wbFakeHost, *[]pluginapi.SchedulerAuthCandidate) {
		fake := &wbFakeHost{auth: map[string]json.RawMessage{}}
		cands := make([]pluginapi.SchedulerAuthCandidate, 0, n)
		for i := 0; i < n; i++ {
			id := fmt.Sprintf("wb-acc-%02d.json", i)
			file, raw := wbCredentialFile(id, "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-" + id})
			fake.files = append(fake.files, file)
			fake.auth[file.AuthIndex] = raw
			cands = append(cands, pluginapi.SchedulerAuthCandidate{ID: id, Provider: "freetier"})
		}
		return fake, &cands
	}
	ctx := context.Background()

	t.Run("opt-out mid-flight blocks publish and new probes", func(t *testing.T) {
		fake, candsPtr := buildFake(6)
		cands := *candsPtr
		var meterCalls atomic.Int32
		started := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		defer releaseOnce.Do(func() { close(release) })
		fake.setServe(func(req host.HTTPRequest) (host.HTTPResponse, error) {
			if !strings.Contains(req.URL, "get-user-resource") {
				return host.HTTPResponse{}, errors.New("unexpected non-meter request")
			}
			if meterCalls.Add(1) == 1 {
				close(started)
			}
			<-release
			return host.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
		})

		worker := NewWorker(router.NewMemoryQuota())
		worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nwrite_priorities: true\n"))
		done := make(chan struct{})
		go func() {
			defer close(done)
			worker.Refresh(ctx, fake)
		}()

		select {
		case <-started:
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for the in-flight meter call")
		}
		worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: false\nwrite_priorities: true\n"))
		if got, ok := worker.PickWorkBuddyGlobalExpiry(cands); ok || got != "" {
			t.Fatalf("pick while opted out = %q %v, want false", got, ok)
		}
		releaseOnce.Do(func() { close(release) })
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("Refresh did not finish after opt-out")
		}
		if gotCalls := meterCalls.Load(); gotCalls != 1 {
			t.Fatalf("meter HTTP calls = %d, want 1 (no new probes after opt-out)", gotCalls)
		}
		if got, ok := worker.PickWorkBuddyGlobalExpiry(cands); ok || got != "" {
			t.Fatalf("in-flight cycle published after opt-out: %q %v", got, ok)
		}
		worker.mu.Lock()
		leftover := len(worker.workbuddySnapshot)
		leftoverObs := len(worker.workbuddyObservations)
		leftoverLast := len(worker.workbuddyLastSuccess)
		worker.mu.Unlock()
		if leftover != 0 {
			t.Fatalf("workbuddySnapshot has %d entries after opt-out", leftover)
		}
		if leftoverObs != 0 {
			t.Fatalf("workbuddyObservations has %d entries after opt-out", leftoverObs)
		}
		if leftoverLast != 0 {
			t.Fatalf("workbuddyLastSuccess has %d entries after opt-out", leftoverLast)
		}
		if fake.saveCount() != 0 {
			t.Fatalf("SaveAuth called %d times for WorkBuddy", fake.saveCount())
		}
	})

	t.Run("opt-out then opt-in during in-flight still discards old cycle", func(t *testing.T) {
		fake, candsPtr := buildFake(3)
		cands := *candsPtr
		var meterCalls atomic.Int32
		started := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		defer releaseOnce.Do(func() { close(release) })
		var block atomic.Bool
		block.Store(true)
		fake.setServe(func(req host.HTTPRequest) (host.HTTPResponse, error) {
			if meterCalls.Add(1) == 1 {
				close(started)
			}
			if block.Load() {
				<-release
			}
			return host.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
		})

		worker := NewWorker(router.NewMemoryQuota())
		onCfg := wbTestConfig(t, "workbuddy_global_expiry_first: true\n")
		offCfg := wbTestConfig(t, "workbuddy_global_expiry_first: false\n")
		worker.Configure(onCfg)
		done := make(chan struct{})
		go func() {
			defer close(done)
			worker.Refresh(ctx, fake)
		}()
		select {
		case <-started:
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for in-flight probes")
		}
		worker.Configure(offCfg)
		worker.Configure(onCfg) // re-enable before the old in-flight cycle finishes
		releaseOnce.Do(func() { close(release) })
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("Refresh did not finish")
		}
		if got, ok := worker.PickWorkBuddyGlobalExpiry(cands); ok || got != "" {
			t.Fatalf("pre-opt-out cycle must not publish after toggle off->on: %q %v", got, ok)
		}

		// A subsequent clean cycle under enabled config publishes normally.
		block.Store(false)
		worker.Refresh(ctx, fake)
		if _, ok := worker.PickWorkBuddyGlobalExpiry(cands); !ok {
			t.Fatal("clean enabled cycle after toggle must publish")
		}
	})
}

func TestWorkBuddyGlobalUsageFetchesAreSerialWithGap(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	body := wbMeterBody(t, []map[string]any{wbPack("Free Plan Subscription", 100, now.Add(12*time.Hour))})
	var mu sync.Mutex
	var events []string
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	withWorkBuddyPacing(t, 600*time.Millisecond, func(ctx context.Context, abort <-chan struct{}, d time.Duration) error {
		mu.Lock()
		events = append(events, "gap:"+d.String())
		mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if abort != nil {
			select {
			case <-abort:
				return errWorkBuddyCycleInactive
			default:
			}
		}
		return nil
	})

	fake := &wbFakeHost{auth: map[string]json.RawMessage{}}
	cands := make([]pluginapi.SchedulerAuthCandidate, 0, 3)
	for i := 0; i < 3; i++ {
		id := fmt.Sprintf("wb-pace-%d.json", i)
		file, raw := wbCredentialFile(id, "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-" + id})
		fake.files = append(fake.files, file)
		fake.auth[file.AuthIndex] = raw
		cands = append(cands, pluginapi.SchedulerAuthCandidate{ID: id, Provider: "freetier"})
	}
	fake.setServe(func(req host.HTTPRequest) (host.HTTPResponse, error) {
		if !strings.Contains(req.URL, "get-user-resource") {
			return host.HTTPResponse{}, errors.New("unexpected non-meter request")
		}
		n := inFlight.Add(1)
		for {
			old := maxInFlight.Load()
			if n <= old || maxInFlight.CompareAndSwap(old, n) {
				break
			}
		}
		mu.Lock()
		events = append(events, "meter:"+req.AuthIndex)
		mu.Unlock()
		time.Sleep(5 * time.Millisecond)
		inFlight.Add(-1)
		return host.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
	})

	worker := NewWorker(router.NewMemoryQuota())
	worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nwrite_priorities: false\n"))
	worker.Refresh(context.Background(), fake)
	if got := maxInFlight.Load(); got != 1 {
		t.Fatalf("overlapping WorkBuddy meter HTTPDo = %d, want peak 1", got)
	}
	mu.Lock()
	gotEvents := append([]string(nil), events...)
	mu.Unlock()
	want := []string{
		"meter:idx-wb-pace-0.json",
		"gap:600ms",
		"meter:idx-wb-pace-1.json",
		"gap:600ms",
		"meter:idx-wb-pace-2.json",
	}
	if len(gotEvents) != len(want) {
		t.Fatalf("pace events = %v, want %v", gotEvents, want)
	}
	for i := range want {
		if gotEvents[i] != want[i] {
			t.Fatalf("pace events = %v, want %v", gotEvents, want)
		}
	}
	if _, ok := worker.PickWorkBuddyGlobalExpiry(cands); !ok {
		t.Fatal("paced cycle must still publish")
	}
}

func TestWorkBuddyCancelAndOptOutDuringGapOrFirstCall(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	body := wbMeterBody(t, []map[string]any{wbPack("Free Plan Subscription", 100, now.Add(12*time.Hour))})
	build := func() *wbFakeHost {
		fake := &wbFakeHost{auth: map[string]json.RawMessage{}}
		for i := 0; i < 3; i++ {
			id := fmt.Sprintf("wb-stop-%d.json", i)
			file, raw := wbCredentialFile(id, "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-" + id})
			fake.files = append(fake.files, file)
			fake.auth[file.AuthIndex] = raw
		}
		return fake
	}
	cands := []pluginapi.SchedulerAuthCandidate{
		{ID: "wb-stop-0.json", Provider: "freetier"},
		{ID: "wb-stop-1.json", Provider: "freetier"},
		{ID: "wb-stop-2.json", Provider: "freetier"},
	}

	t.Run("cancel during gap", func(t *testing.T) {
		fake := build()
		var meterCalls atomic.Int32
		gapStarted := make(chan struct{})
		withWorkBuddyPacing(t, 600*time.Millisecond, func(ctx context.Context, abort <-chan struct{}, d time.Duration) error {
			close(gapStarted)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-abort:
				return errWorkBuddyCycleInactive
			}
		})
		fake.setServe(func(req host.HTTPRequest) (host.HTTPResponse, error) {
			meterCalls.Add(1)
			return host.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
		})
		worker := NewWorker(router.NewMemoryQuota())
		worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nwrite_priorities: false\n"))
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			worker.Refresh(ctx, fake)
		}()
		select {
		case <-gapStarted:
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for gap after first meter call")
		}
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("Refresh did not finish after cancel during gap")
		}
		if got := meterCalls.Load(); got != 1 {
			t.Fatalf("meter HTTP calls = %d, want 1", got)
		}
		if got, ok := worker.PickWorkBuddyGlobalExpiry(cands); ok || got != "" {
			t.Fatalf("snapshot published after cancel during gap: %q %v", got, ok)
		}
	})

	t.Run("opt-out during gap", func(t *testing.T) {
		fake := build()
		var meterCalls atomic.Int32
		gapStarted := make(chan struct{})
		withWorkBuddyPacing(t, 600*time.Millisecond, func(ctx context.Context, abort <-chan struct{}, d time.Duration) error {
			close(gapStarted)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-abort:
				return errWorkBuddyCycleInactive
			}
		})
		fake.setServe(func(req host.HTTPRequest) (host.HTTPResponse, error) {
			meterCalls.Add(1)
			return host.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
		})
		worker := NewWorker(router.NewMemoryQuota())
		worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nwrite_priorities: false\n"))
		done := make(chan struct{})
		go func() {
			defer close(done)
			worker.Refresh(context.Background(), fake)
		}()
		select {
		case <-gapStarted:
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for gap after first meter call")
		}
		worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: false\n"))
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("Refresh did not finish after opt-out during gap")
		}
		if got := meterCalls.Load(); got != 1 {
			t.Fatalf("meter HTTP calls = %d, want 1", got)
		}
		if got, ok := worker.PickWorkBuddyGlobalExpiry(cands); ok || got != "" {
			t.Fatalf("snapshot published after opt-out during gap: %q %v", got, ok)
		}
	})

	t.Run("cancel during first call", func(t *testing.T) {
		fake := build()
		var meterCalls atomic.Int32
		var gapCalled atomic.Bool
		started := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		defer releaseOnce.Do(func() { close(release) })
		withWorkBuddyPacing(t, 600*time.Millisecond, func(ctx context.Context, abort <-chan struct{}, d time.Duration) error {
			gapCalled.Store(true)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errWorkBuddyCycleInactive
		})
		fake.setServe(func(req host.HTTPRequest) (host.HTTPResponse, error) {
			if meterCalls.Add(1) == 1 {
				close(started)
			}
			<-release
			return host.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
		})
		worker := NewWorker(router.NewMemoryQuota())
		worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nwrite_priorities: false\n"))
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			worker.Refresh(ctx, fake)
		}()
		select {
		case <-started:
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for first meter call")
		}
		cancel()
		releaseOnce.Do(func() { close(release) })
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("Refresh did not finish after cancel during first call")
		}
		if got := meterCalls.Load(); got != 1 {
			t.Fatalf("meter HTTP calls = %d, want 1", got)
		}
		if gapCalled.Load() {
			t.Fatal("gap sleep ran after cancel during the first call")
		}
		if got, ok := worker.PickWorkBuddyGlobalExpiry(cands); ok || got != "" {
			t.Fatalf("snapshot published after cancel during first call: %q %v", got, ok)
		}
	})
}

func TestWorkBuddyConcurrentPicksAndConfigureRaceFree(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	fake := &wbFakeHost{auth: map[string]json.RawMessage{}, serve: func(req host.HTTPRequest) (host.HTTPResponse, error) {
		return host.HTTPResponse{StatusCode: http.StatusOK, Body: wbMeterBody(t, []map[string]any{wbPack("Free Plan Subscription", 50, now.Add(12*time.Hour))})}, nil
	}}
	for _, id := range []string{"wb-r1.json", "wb-r2.json"} {
		file, raw := wbCredentialFile(id, "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-" + id})
		fake.files = append(fake.files, file)
		fake.auth[file.AuthIndex] = raw
	}
	worker := NewWorker(router.NewMemoryQuota())
	onCfg := wbTestConfig(t, "workbuddy_global_expiry_first: true\n")
	offCfg := wbTestConfig(t, "workbuddy_global_expiry_first: false\n")
	worker.Configure(onCfg)
	worker.Refresh(context.Background(), fake)

	req := pluginapi.SchedulerPickRequest{Provider: "freetier", Providers: []string{"freetier"}, Candidates: []pluginapi.SchedulerAuthCandidate{
		{ID: "wb-r1.json", Provider: "freetier"}, {ID: "wb-r2.json", Provider: "freetier"},
	}}
	cands := req.Candidates
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 60; i++ {
				if id, ok := worker.PickWorkBuddyGlobal(req); ok && id != "wb-r1.json" && id != "wb-r2.json" {
					t.Errorf("goroutine %d got invalid id %q", g, id)
					return
				}
				if id, ok := worker.PickWorkBuddyGlobalExpiry(cands); ok && id != "wb-r1.json" && id != "wb-r2.json" {
					t.Errorf("goroutine %d got invalid candidates id %q", g, id)
					return
				}
			}
		}(g)
	}
	for i := 0; i < 20; i++ {
		if i%2 == 0 {
			worker.Configure(offCfg)
		} else {
			worker.Configure(onCfg)
			worker.Refresh(context.Background(), fake)
		}
	}
	wg.Wait()
}

func TestWorkBuddyObservationsIncludeExhaustedWithoutQualifyingPicks(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	remain := map[string]int64{
		"idx-wb-soon.json":  100,
		"idx-wb-empty.json": 0,
	}
	fake := &wbFakeHost{auth: map[string]json.RawMessage{}, serve: func(req host.HTTPRequest) (host.HTTPResponse, error) {
		return host.HTTPResponse{StatusCode: http.StatusOK, Body: wbMeterBody(t, []map[string]any{wbPack("Free Plan Subscription", remain[req.AuthIndex], now.Add(48*time.Hour))})}, nil
	}}
	for _, id := range []string{"wb-soon.json", "wb-empty.json"} {
		file, raw := wbCredentialFile(id, "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-" + id})
		fake.files = append(fake.files, file)
		fake.auth[file.AuthIndex] = raw
	}
	memory := router.NewMemoryQuota()
	worker := NewWorker(memory)
	worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\n"))
	worker.Refresh(context.Background(), fake)
	if len(memory.Load()) != 0 {
		t.Fatalf("WorkBuddy leaked into shared quota: %+v", memory.Load())
	}
	cands := []pluginapi.SchedulerAuthCandidate{
		{ID: "wb-soon.json", Provider: "freetier"},
		{ID: "wb-empty.json", Provider: "freetier"},
	}
	if got, ok := worker.PickWorkBuddyGlobalExpiry(cands); !ok || got != "wb-soon.json" {
		t.Fatalf("pick = %q %v, want wb-soon.json", got, ok)
	}
	worker.mu.Lock()
	_, exhaustedInPick := worker.workbuddySnapshot["wb-empty.json"]
	worker.mu.Unlock()
	if exhaustedInPick {
		t.Fatal("exhausted ID must stay out of the pick snapshot")
	}
	obs := worker.WorkBuddyObservations()
	if len(obs) != 2 {
		t.Fatalf("observations = %+v, want 2", obs)
	}
	byID := map[string]WorkBuddyObservation{}
	for _, row := range obs {
		byID[row.AuthID] = row
	}
	if !byID["wb-soon.json"].Eligible || byID["wb-soon.json"].Remain != 100 || byID["wb-soon.json"].Total != 1000 {
		t.Fatalf("eligible observation = %+v", byID["wb-soon.json"])
	}
	if byID["wb-empty.json"].Eligible || byID["wb-empty.json"].Remain != 0 {
		t.Fatalf("exhausted observation = %+v", byID["wb-empty.json"])
	}
}

func TestWorkBuddyPriorityWritesGlobalOnlySkipsUnchangedAndCN(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	fake := &wbFakeHost{auth: map[string]json.RawMessage{}}
	add := func(id, vendor string, remain int64, exp time.Duration, priority int) {
		file, raw := wbCredentialFile(id, "freetier", map[string]any{"vendor": vendor, "access_token": "tok-" + id, "priority": priority})
		file.Priority = priority
		fake.files = append(fake.files, file)
		fake.auth[file.AuthIndex] = raw
		if fake.savedJSON == nil {
			fake.savedJSON = map[string]json.RawMessage{}
		}
	}
	add("wb-first.json", "workbuddyglobal", 40, time.Hour, 0)
	add("wb-second.json", "workbuddyglobal", 40, 2*time.Hour, 0)
	add("wb-already.json", "workbuddyglobal", 40, 3*time.Hour, 98)
	add("wb-cn.json", "workbuddycn", 5, time.Minute, 7)
	bodies := map[string][]byte{
		"idx-wb-first.json":   wbMeterBody(t, []map[string]any{wbPack("Free Plan Subscription", 40, now.Add(time.Hour))}),
		"idx-wb-second.json":  wbMeterBody(t, []map[string]any{wbPack("Free Plan Subscription", 40, now.Add(2*time.Hour))}),
		"idx-wb-already.json": wbMeterBody(t, []map[string]any{wbPack("Free Plan Subscription", 40, now.Add(3*time.Hour))}),
	}
	fake.setServe(func(req host.HTTPRequest) (host.HTTPResponse, error) {
		body, ok := bodies[req.AuthIndex]
		if !ok {
			t.Errorf("unexpected WorkBuddy probe of %s", req.AuthIndex)
			return host.HTTPResponse{StatusCode: http.StatusInternalServerError}, nil
		}
		return host.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
	})
	worker := NewWorker(router.NewMemoryQuota())
	worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nwrite_priorities: true\nprefer_used: true\n"))
	worker.Refresh(context.Background(), fake)

	cands := []pluginapi.SchedulerAuthCandidate{
		{ID: "wb-second.json", Provider: "freetier", Priority: 0},
		{ID: "wb-already.json", Provider: "freetier", Priority: 98},
		{ID: "wb-first.json", Provider: "freetier", Priority: 0},
	}
	if got, ok := worker.PickWorkBuddyGlobalExpiry(cands); !ok || got != "wb-first.json" {
		t.Fatalf("pick = %q %v, want earliest remaining FPS", got, ok)
	}
	saved := map[string]int{}
	for _, name := range fake.savedNames() {
		raw := fake.savedJSON[name]
		var doc map[string]json.RawMessage
		if errUnmarshal := json.Unmarshal(raw, &doc); errUnmarshal != nil {
			t.Fatalf("saved %s: %v", name, errUnmarshal)
		}
		var priority int
		if errPri := json.Unmarshal(doc["priority"], &priority); errPri != nil {
			t.Fatalf("priority in %s: %v", name, errPri)
		}
		saved[name] = priority
	}
	if saved["wb-first.json"] != 100 || saved["wb-second.json"] != 99 {
		t.Fatalf("WorkBuddy writes = %+v, want 100 then 99", saved)
	}
	if _, wroteAlready := saved["wb-already.json"]; wroteAlready {
		t.Fatalf("unchanged priority 98 was rewritten: %+v", saved)
	}
	if _, wroteCN := saved["wb-cn.json"]; wroteCN {
		t.Fatal("WorkBuddy CN credential was patched")
	}
	second := fake.saveCount()
	worker.Refresh(context.Background(), fake)
	if fake.saveCount() != second {
		t.Fatalf("second cycle rewrote unchanged integers: before=%d after=%d names=%v", second, fake.saveCount(), fake.savedNames())
	}
}

func TestWorkBuddyWritePrioritiesFalseDisplaysWithoutPatch(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	fake := &wbFakeHost{auth: map[string]json.RawMessage{}, serve: func(req host.HTTPRequest) (host.HTTPResponse, error) {
		return host.HTTPResponse{StatusCode: http.StatusOK, Body: wbMeterBody(t, []map[string]any{wbPack("Free Plan Subscription", 10, now.Add(24*time.Hour))})}, nil
	}}
	file, raw := wbCredentialFile("wb-display.json", "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok"})
	fake.files = append(fake.files, file)
	fake.auth[file.AuthIndex] = raw
	worker := NewWorker(router.NewMemoryQuota())
	worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nwrite_priorities: false\n"))
	worker.Refresh(context.Background(), fake)
	if fake.saveCount() != 0 {
		t.Fatalf("SaveAuth = %d, want 0 when write_priorities is false", fake.saveCount())
	}
	obs := worker.WorkBuddyObservations()
	ranked := RankWorkBuddyObservations(obs, now, router.DefaultMaxAge, true)
	if len(ranked) != 1 || ranked[0].FillFirst != 100 || !ranked[0].Eligible {
		t.Fatalf("display integers = %+v, want fill-first 100", ranked)
	}
}

func TestWorkBuddyDefinitiveFailureClassification(t *testing.T) {
	if !workBuddyDefinitiveFailure(errors.New("billing status 401")) {
		t.Fatal("401 must be definitive")
	}
	if !workBuddyDefinitiveFailure(errors.New("billing status 403")) {
		t.Fatal("403 must be definitive")
	}
	if !workBuddyDefinitiveFailure(errors.New("unauthorized")) {
		t.Fatal("unauthorized must be definitive")
	}
	if !workBuddyDefinitiveFailure(errors.New("invalid token")) {
		t.Fatal("invalid token must be definitive")
	}
	for _, msg := range []string{"billing status 429", "billing status 500", "host http do failed", "context canceled"} {
		if workBuddyDefinitiveFailure(errors.New(msg)) {
			t.Fatalf("%q must be transient", msg)
		}
	}
}

func TestWorkBuddyCatalogKeepsStaleAndErrorRows(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	okBody := wbMeterBody(t, []map[string]any{wbPack("Free Plan Subscription", 40, now.Add(48*time.Hour))})
	statusByIndex := map[string]int{}
	ids := []string{"wb0.json", "wb1.json", "wb2.json", "wb3.json", "wb4.json", "wb5.json"}
	fake := &wbFakeHost{auth: map[string]json.RawMessage{}}
	for _, id := range ids {
		file, raw := wbCredentialFile(id, "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-" + id})
		fake.files = append(fake.files, file)
		fake.auth[file.AuthIndex] = raw
		statusByIndex[file.AuthIndex] = http.StatusOK
	}
	fake.setServe(func(req host.HTTPRequest) (host.HTTPResponse, error) {
		fake.mu.Lock()
		code := statusByIndex[req.AuthIndex]
		fake.mu.Unlock()
		if code == 0 {
			code = http.StatusOK
		}
		if code != http.StatusOK {
			return host.HTTPResponse{StatusCode: code}, nil
		}
		return host.HTTPResponse{StatusCode: http.StatusOK, Body: okBody}, nil
	})
	worker := NewWorker(router.NewMemoryQuota())
	worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nmax_age: 30m\nwrite_priorities: true\nprefer_used: true\n"))

	setStatus := func(code int, which ...string) {
		want := map[string]struct{}{}
		for _, id := range which {
			want["idx-"+id] = struct{}{}
		}
		fake.mu.Lock()
		for index := range statusByIndex {
			if len(want) == 0 {
				statusByIndex[index] = code
				continue
			}
			if _, ok := want[index]; ok {
				statusByIndex[index] = code
			} else {
				statusByIndex[index] = http.StatusOK
			}
		}
		fake.mu.Unlock()
	}

	cands := make([]pluginapi.SchedulerAuthCandidate, 0, len(ids))
	for _, id := range ids {
		cands = append(cands, pluginapi.SchedulerAuthCandidate{ID: id, Provider: "freetier"})
	}

	t.Run("fetch fail with previous success overlays stale without mutating cache", func(t *testing.T) {
		setStatus(http.StatusOK)
		worker.Refresh(context.Background(), fake)
		byID := wbObsByID(t, worker)
		if len(byID) != 6 {
			t.Fatalf("catalog = %d, want 6", len(byID))
		}
		worker.mu.Lock()
		cached := cloneWorkBuddyObservation(worker.workbuddyLastSuccess["wb0.json"])
		worker.mu.Unlock()
		if cached.Remain != 40 || cached.Stale || cached.FetchError != "" {
			t.Fatalf("last success = %+v", cached)
		}
		setStatus(http.StatusTooManyRequests, "wb0.json")
		worker.Refresh(context.Background(), fake)
		row := wbObsByID(t, worker)["wb0.json"]
		if !row.Stale || row.Remain != 40 || row.FetchError == "" || !strings.Contains(row.FetchError, "429") {
			t.Fatalf("stale overlay = %+v", row)
		}
		if row.Qualifies(now, router.DefaultMaxAge) {
			t.Fatal("stale overlay must not qualify")
		}
		if len(row.Packages) == 0 {
			t.Fatal("stale overlay dropped packages")
		}
		worker.mu.Lock()
		for i, observation := range worker.workbuddyObservations {
			if observation.AuthID == "wb0.json" && len(observation.Packages) > 0 {
				worker.workbuddyObservations[i].Packages[0].Remain = -1
			}
		}
		after := worker.workbuddyLastSuccess["wb0.json"]
		worker.mu.Unlock()
		if after.Remain != 40 || after.Stale || after.FetchError != "" {
			t.Fatalf("last-success cache mutated: %+v", after)
		}
		if len(after.Packages) == 0 || after.Packages[0].Remain != 40 {
			t.Fatalf("last-success packages mutated: %+v", after.Packages)
		}
		if got, ok := worker.PickWorkBuddyGlobalExpiry([]pluginapi.SchedulerAuthCandidate{{ID: "wb0.json", Provider: "freetier"}}); ok || got != "" {
			t.Fatalf("stale row entered pick snapshot: %q %v", got, ok)
		}
	})

	t.Run("fetch fail with no previous is an error stub", func(t *testing.T) {
		fresh := NewWorker(router.NewMemoryQuota())
		fresh.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nwrite_priorities: false\n"))
		one := &wbFakeHost{auth: map[string]json.RawMessage{}, serve: func(req host.HTTPRequest) (host.HTTPResponse, error) {
			return host.HTTPResponse{StatusCode: http.StatusInternalServerError}, nil
		}}
		file, raw := wbCredentialFile("never.json", "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-never"})
		one.files = append(one.files, file)
		one.auth[file.AuthIndex] = raw
		fresh.Refresh(context.Background(), one)
		obs := fresh.WorkBuddyObservations()
		if len(obs) != 1 {
			t.Fatalf("catalog omitted the account: %+v", obs)
		}
		row := obs[0]
		if row.Stale || row.FetchError == "" || row.Eligible || len(row.Packages) != 0 {
			t.Fatalf("error stub = %+v", row)
		}
		bars := WorkBuddyConsolePackages(row)
		if bars[0].CapacityPresent || bars[1].CapacityPresent || bars[2].CapacityPresent {
			t.Fatalf("error remaining invented numbers: %+v", bars)
		}
		if row.Qualifies(now, router.DefaultMaxAge) {
			t.Fatal("error stub must not qualify")
		}
		fresh.mu.Lock()
		_, inPick := fresh.workbuddySnapshot["never.json"]
		fresh.mu.Unlock()
		if inPick {
			t.Fatal("error stub entered pick snapshot")
		}
	})

	t.Run("401 is error not stale overlay; 429 is stale", func(t *testing.T) {
		setStatus(http.StatusOK)
		worker.Refresh(context.Background(), fake)
		setStatus(http.StatusUnauthorized, "wb0.json")
		fake.mu.Lock()
		statusByIndex["idx-wb1.json"] = http.StatusTooManyRequests
		fake.mu.Unlock()
		worker.Refresh(context.Background(), fake)
		byID := wbObsByID(t, worker)
		if byID["wb0.json"].Stale || byID["wb0.json"].FetchError == "" || !strings.Contains(byID["wb0.json"].FetchError, "401") {
			t.Fatalf("401 row = %+v, want error stub", byID["wb0.json"])
		}
		if len(byID["wb0.json"].Packages) != 0 {
			t.Fatalf("401 overlayed last remain: %+v", byID["wb0.json"])
		}
		if !byID["wb1.json"].Stale || byID["wb1.json"].Remain != 40 || !strings.Contains(byID["wb1.json"].FetchError, "429") {
			t.Fatalf("429 row = %+v, want stale overlay", byID["wb1.json"])
		}
	})

	t.Run("partial cycle keeps six console rows and ranks three successes", func(t *testing.T) {
		setStatus(http.StatusOK)
		worker.Refresh(context.Background(), fake)
		firstSaves := fake.saveCount()
		setStatus(http.StatusInternalServerError, "wb3.json", "wb4.json", "wb5.json")
		worker.Refresh(context.Background(), fake)
		obs := worker.WorkBuddyObservations()
		if len(obs) != 6 {
			t.Fatalf("catalog = %d, want 6", len(obs))
		}
		stale := 0
		live := 0
		for _, row := range obs {
			if row.Stale {
				stale++
				continue
			}
			if workBuddyThisCycleSuccess(row) {
				live++
			}
		}
		if live != 3 || stale != 3 {
			t.Fatalf("live=%d stale=%d, want 3 and 3", live, stale)
		}
		worker.mu.Lock()
		pickSize := len(worker.workbuddySnapshot)
		worker.mu.Unlock()
		if pickSize != 3 {
			t.Fatalf("pick snapshot = %d, want 3", pickSize)
		}
		ranked := RankWorkBuddyObservations(workBuddyThisCycleSuccesses(obs), now, router.DefaultMaxAge, true)
		if len(ranked) != 3 {
			t.Fatalf("rank input = %d, want 3 successes", len(ranked))
		}
		for _, row := range ranked {
			if row.FillFirst < 98 || !row.Eligible {
				t.Fatalf("partial rank = %+v, want 100/99/98 among successes", row)
			}
		}
		secondNames := fake.savedNames()[firstSaves:]
		for _, name := range secondNames {
			switch name {
			case "wb3.json", "wb4.json", "wb5.json":
				t.Fatalf("failed account %s was rewritten: %v", name, secondNames)
			}
		}
	})

	t.Run("all-fail after five successes plus sixth listed", func(t *testing.T) {
		five := NewWorker(router.NewMemoryQuota())
		five.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nwrite_priorities: true\n"))
		hostFive := &wbFakeHost{auth: map[string]json.RawMessage{}}
		failAll := false
		for i := 0; i < 5; i++ {
			id := fmt.Sprintf("keep%d.json", i)
			file, raw := wbCredentialFile(id, "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-" + id})
			hostFive.files = append(hostFive.files, file)
			hostFive.auth[file.AuthIndex] = raw
		}
		hostFive.setServe(func(req host.HTTPRequest) (host.HTTPResponse, error) {
			if failAll {
				return host.HTTPResponse{StatusCode: http.StatusBadGateway}, nil
			}
			return host.HTTPResponse{StatusCode: http.StatusOK, Body: okBody}, nil
		})
		five.Refresh(context.Background(), hostFive)
		if len(five.WorkBuddyObservations()) != 5 {
			t.Fatalf("first catalog = %d, want 5", len(five.WorkBuddyObservations()))
		}
		savesAfterFive := hostFive.saveCount()
		file6, raw6 := wbCredentialFile("keep5.json", "freetier", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-keep5"})
		hostFive.mu.Lock()
		hostFive.files = append(hostFive.files, file6)
		hostFive.auth[file6.AuthIndex] = raw6
		hostFive.mu.Unlock()
		failAll = true
		five.Refresh(context.Background(), hostFive)
		obs := five.WorkBuddyObservations()
		if len(obs) != 6 {
			t.Fatalf("all-fail catalog = %d, want 6", len(obs))
		}
		stale, errors := 0, 0
		for _, row := range obs {
			if row.Stale {
				stale++
			}
			if !row.Stale && row.FetchError != "" {
				errors++
			}
		}
		if stale != 5 || errors != 1 {
			t.Fatalf("all-fail stale=%d errors=%d, want 5 and 1", stale, errors)
		}
		five.mu.Lock()
		pickSize := len(five.workbuddySnapshot)
		five.mu.Unlock()
		if pickSize != 0 {
			t.Fatalf("all-fail pick snapshot = %d, want empty", pickSize)
		}
		if hostFive.saveCount() != savesAfterFive {
			t.Fatalf("all-fail wrote priorities: before=%d after=%d", savesAfterFive, hostFive.saveCount())
		}
		if _, ok := five.PickWorkBuddyGlobalExpiry(cands); ok {
			t.Fatal("all-fail pick must be fail-closed")
		}
	})

	t.Run("success after stale updates cache", func(t *testing.T) {
		setStatus(http.StatusOK)
		worker.Refresh(context.Background(), fake)
		setStatus(http.StatusInternalServerError, "wb2.json")
		worker.Refresh(context.Background(), fake)
		if !wbObsByID(t, worker)["wb2.json"].Stale {
			t.Fatal("expected stale before recovery")
		}
		okBody2 := wbMeterBody(t, []map[string]any{wbPack("Free Plan Subscription", 12, now.Add(24*time.Hour))})
		fake.setServe(func(req host.HTTPRequest) (host.HTTPResponse, error) {
			code := statusByIndex[req.AuthIndex]
			if code != http.StatusOK {
				return host.HTTPResponse{StatusCode: code}, nil
			}
			if req.AuthIndex == "idx-wb2.json" {
				return host.HTTPResponse{StatusCode: http.StatusOK, Body: okBody2}, nil
			}
			return host.HTTPResponse{StatusCode: http.StatusOK, Body: okBody}, nil
		})
		setStatus(http.StatusOK)
		worker.Refresh(context.Background(), fake)
		row := wbObsByID(t, worker)["wb2.json"]
		if row.Stale || row.FetchError != "" || row.Remain != 12 {
			t.Fatalf("recovered row = %+v, want fresh remain 12", row)
		}
		worker.mu.Lock()
		cached := worker.workbuddyLastSuccess["wb2.json"]
		worker.mu.Unlock()
		if cached.Stale || cached.Remain != 12 {
			t.Fatalf("recovered cache = %+v", cached)
		}
	})

	t.Run("removed auth is dropped from catalog and last success", func(t *testing.T) {
		setStatus(http.StatusOK)
		fake.setServe(func(req host.HTTPRequest) (host.HTTPResponse, error) {
			return host.HTTPResponse{StatusCode: http.StatusOK, Body: okBody}, nil
		})
		worker.Refresh(context.Background(), fake)
		fake.mu.Lock()
		kept := fake.files[:5]
		fake.files = kept
		fake.mu.Unlock()
		worker.Refresh(context.Background(), fake)
		byID := wbObsByID(t, worker)
		if len(byID) != 5 {
			t.Fatalf("catalog after removal = %d, want 5", len(byID))
		}
		if _, ok := byID["wb5.json"]; ok {
			t.Fatal("removed auth stayed in catalog")
		}
		worker.mu.Lock()
		_, cached := worker.workbuddyLastSuccess["wb5.json"]
		_, inPick := worker.workbuddySnapshot["wb5.json"]
		worker.mu.Unlock()
		if cached {
			t.Fatal("removed auth stayed in last-success cache")
		}
		if inPick {
			t.Fatal("removed auth stayed in pick snapshot")
		}
	})
}
