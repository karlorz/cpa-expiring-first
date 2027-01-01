package probe

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/karlorz/cpa-expiring-first/internal/probe/host"
	"github.com/karlorz/cpa-expiring-first/internal/router"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func wbAddListedAccount(fake *wbFakeHost, id, provider string, listedPriority int, doc map[string]any) host.AuthFile {
	file, raw := wbCredentialFile(id, provider, doc)
	file.Priority = listedPriority
	fake.files = append(fake.files, file)
	fake.auth[file.AuthIndex] = raw
	return file
}

// wbWriteInitialDisk forces exact physical bytes separate from listed metadata and cache JSON.
func wbWriteInitialDisk(t *testing.T, fake *wbFakeHost, authIndex string, doc map[string]any) []byte {
	t.Helper()
	raw, errMarshal := json.Marshal(doc)
	if errMarshal != nil {
		t.Fatal(errMarshal)
	}
	if errWrite := fake.writeDiskRaw(authIndex, raw); errWrite != nil {
		t.Fatal(errWrite)
	}
	return raw
}

func wbDiskPriorityInt(t *testing.T, fake *wbFakeHost, authIndex string) int {
	t.Helper()
	raw, errRead := fake.diskBytes(authIndex)
	if errRead != nil {
		t.Fatal(errRead)
	}
	var obj map[string]json.RawMessage
	if errUnmarshal := json.Unmarshal(raw, &obj); errUnmarshal != nil || obj == nil {
		t.Fatalf("physical disk is not an object for %s: %q", authIndex, string(raw))
	}
	var pri int
	if errPri := json.Unmarshal(obj["priority"], &pri); errPri != nil {
		t.Fatalf("physical priority not integer for %s: %s", authIndex, string(raw))
	}
	return pri
}

func wbMeterCallCount(fake *wbFakeHost) int {
	count := 0
	for _, req := range fake.callsSnapshot() {
		if strings.Contains(req.URL, "get-user-resource") {
			count++
		}
	}
	return count
}

func wbCaptureLogs(worker *Worker) func() []string {
	var mu sync.Mutex
	var logs []string
	worker.SetLog(func(msg string) {
		mu.Lock()
		logs = append(logs, msg)
		mu.Unlock()
	})
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), logs...)
	}
}

func wbSummaryLog(logs []string) string {
	for _, line := range logs {
		if strings.Contains(line, "WorkBuddy Global priority cycle summary") {
			return line
		}
	}
	return ""
}

func wbTwoBonusBodies(t *testing.T, now time.Time) map[string][]byte {
	return map[string][]byte{
		"idx-wb-a.json": wbMeterBody(t, []map[string]any{wbPack("Bonus Pack", 120, now.Add(2*time.Hour))}),
		"idx-wb-b.json": wbMeterBody(t, []map[string]any{wbPack("Bonus Pack", 120, now.Add(6*time.Hour))}),
	}
}

func wbServeBodies(bodies map[string][]byte) func(req host.HTTPRequest) (host.HTTPResponse, error) {
	return func(req host.HTTPRequest) (host.HTTPResponse, error) {
		if body, ok := bodies[req.AuthIndex]; ok {
			return host.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
		}
		return host.HTTPResponse{StatusCode: http.StatusInternalServerError}, nil
	}
}

func TestWorkBuddyPriorityStaleListedVersusPhysicalDisk(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	cfgYAML := "workbuddy_global_expiry_first: true\nwrite_priorities: true\nprefer_used: true\n"

	t.Run("listed 100/99 disk 99/100 patches exact 2 saves and keeps rank picks cadence", func(t *testing.T) {
		fake := &wbFakeHost{auth: map[string]json.RawMessage{}, serve: wbServeBodies(wbTwoBonusBodies(t, now))}
		// Cache JSON and listed metadata both say 100/99; physical disk says 99/100.
		aFile := wbAddListedAccount(fake, "wb-a.json", "freetier", 100, map[string]any{
			"vendor": "workbuddyglobal", "access_token": "tok-a-secret", "domain": "www.workbuddy.ai", "priority": 100,
		})
		bFile := wbAddListedAccount(fake, "wb-b.json", "freetier", 99, map[string]any{
			"vendor": "workbuddyglobal", "access_token": "tok-b-secret", "domain": "www.workbuddy.ai", "priority": 99,
		})
		wbWriteInitialDisk(t, fake, aFile.AuthIndex, map[string]any{
			"vendor": "workbuddyglobal", "access_token": "tok-a-secret", "domain": "www.workbuddy.ai", "priority": 99,
		})
		wbWriteInitialDisk(t, fake, bFile.AuthIndex, map[string]any{
			"vendor": "workbuddyglobal", "access_token": "tok-b-secret", "domain": "www.workbuddy.ai", "priority": 100,
		})

		worker := NewWorker(router.NewMemoryQuota())
		logsFn := wbCaptureLogs(worker)
		worker.Configure(wbTestConfig(t, cfgYAML))
		worker.Refresh(context.Background(), fake)

		if got := fake.saveCount(); got != 2 {
			t.Fatalf("SaveAuth count = %d, want exactly 2; names=%v", got, fake.savedNames())
		}
		savedCounts := map[string]int{}
		for _, name := range fake.savedNames() {
			savedCounts[name]++
		}
		if savedCounts["wb-a.json"] != 1 || savedCounts["wb-b.json"] != 1 || len(savedCounts) != 2 {
			t.Fatalf("saved names = %v, want one save each for wb-a and wb-b", savedCounts)
		}
		if got := wbDiskPriorityInt(t, fake, aFile.AuthIndex); got != 100 {
			t.Fatalf("physical disk wb-a priority = %d, want 100", got)
		}
		if got := wbDiskPriorityInt(t, fake, bFile.AuthIndex); got != 99 {
			t.Fatalf("physical disk wb-b priority = %d, want 99", got)
		}
		if got := wbMeterCallCount(fake); got != 2 {
			t.Fatalf("meter calls in cycle 1 = %d, want 2 (no extra meter calls from writer)", got)
		}

		// Console rank and direct picks stay on expiry-derived order.
		ranked := RankWorkBuddyObservations(worker.WorkBuddyObservations(), time.Now().UTC(), router.DefaultMaxAge, true)
		if len(ranked) != 2 || ranked[0].Observation.AuthID != "wb-a.json" || ranked[0].FillFirst != 100 ||
			ranked[1].Observation.AuthID != "wb-b.json" || ranked[1].FillFirst != 99 {
			t.Fatalf("rank = %+v, want wb-a 100 then wb-b 99", ranked)
		}
		obs := wbObsByID(t, worker)
		if obs["wb-a.json"].Priority != 100 || obs["wb-b.json"].Priority != 99 {
			t.Fatalf("observation Priority schema/source changed: %+v", obs)
		}
		for _, pool := range [][]pluginapi.SchedulerAuthCandidate{
			{{ID: "wb-b.json", Provider: "freetier", Priority: 99}, {ID: "wb-a.json", Provider: "freetier", Priority: 100}},
			{{ID: "wb-a.json", Provider: "freetier", Priority: 100}, {ID: "wb-b.json", Provider: "freetier", Priority: 99}},
		} {
			if got, ok := worker.PickWorkBuddyGlobal(pluginapi.SchedulerPickRequest{
				Provider: "freetier", Providers: []string{"freetier"}, Model: "m", Candidates: pool,
			}); !ok || got != "wb-a.json" {
				t.Fatalf("direct pick = %q %v, want wb-a.json", got, ok)
			}
		}

		summary := wbSummaryLog(logsFn())
		for _, want := range []string{"time=", "cycle_ms=", "checked=2", "verified_unchanged=0", "patched_verified=2", "failed=0"} {
			if !strings.Contains(summary, want) {
				t.Fatalf("summary %q missing %q", summary, want)
			}
		}
		for _, forbidden := range []string{"wb-a.json", "wb-b.json", "tok-a-secret", "tok-b-secret", fake.diskPath(aFile.AuthIndex)} {
			if forbidden != "" && strings.Contains(summary, forbidden) {
				t.Fatalf("summary %q leaked %q", summary, forbidden)
			}
		}

		// Second ordinary cycle: disk now matches, so 0 new saves and only normal 2 meter calls.
		worker.Refresh(context.Background(), fake)
		if got := fake.saveCount(); got != 2 {
			t.Fatalf("second cycle SaveAuth count = %d, want still 2 (no rewrites)", got)
		}
		if got := wbMeterCallCount(fake); got != 4 {
			t.Fatalf("two cycles meter calls = %d, want 4 (unchanged provider cadence)", got)
		}
	})

	t.Run("inverse listed 99/100 disk 100/99 verifies two noops with zero saves", func(t *testing.T) {
		fake := &wbFakeHost{auth: map[string]json.RawMessage{}, serve: wbServeBodies(wbTwoBonusBodies(t, now))}
		aFile := wbAddListedAccount(fake, "wb-a.json", "freetier", 99, map[string]any{
			"vendor": "workbuddyglobal", "access_token": "tok-a", "domain": "www.workbuddy.ai", "priority": 99,
		})
		bFile := wbAddListedAccount(fake, "wb-b.json", "freetier", 100, map[string]any{
			"vendor": "workbuddyglobal", "access_token": "tok-b", "domain": "www.workbuddy.ai", "priority": 100,
		})
		wbWriteInitialDisk(t, fake, aFile.AuthIndex, map[string]any{
			"vendor": "workbuddyglobal", "access_token": "tok-a", "domain": "www.workbuddy.ai", "priority": 100,
		})
		wbWriteInitialDisk(t, fake, bFile.AuthIndex, map[string]any{
			"vendor": "workbuddyglobal", "access_token": "tok-b", "domain": "www.workbuddy.ai", "priority": 99,
		})

		worker := NewWorker(router.NewMemoryQuota())
		logsFn := wbCaptureLogs(worker)
		worker.Configure(wbTestConfig(t, cfgYAML))
		worker.Refresh(context.Background(), fake)

		if got := fake.saveCount(); got != 0 {
			t.Fatalf("SaveAuth count = %d, want 0 for verified noops; names=%v", got, fake.savedNames())
		}
		if wbDiskPriorityInt(t, fake, aFile.AuthIndex) != 100 || wbDiskPriorityInt(t, fake, bFile.AuthIndex) != 99 {
			t.Fatal("physical disk priorities changed on noop")
		}
		// Listed metadata still 99/100 because SaveAuth was never invoked.
		listedPri := map[string]int{}
		for _, f := range fake.files {
			listedPri[f.ID] = f.Priority
		}
		if listedPri["wb-a.json"] != 99 || listedPri["wb-b.json"] != 100 {
			t.Fatalf("listed metadata changed despite zero saves: %v", listedPri)
		}
		if got := wbMeterCallCount(fake); got != 2 {
			t.Fatalf("meter calls = %d, want 2", got)
		}
		ranked := RankWorkBuddyObservations(worker.WorkBuddyObservations(), time.Now().UTC(), router.DefaultMaxAge, true)
		if len(ranked) != 2 || ranked[0].Observation.AuthID != "wb-a.json" || ranked[0].FillFirst != 100 || ranked[1].FillFirst != 99 {
			t.Fatalf("rank = %+v, want wb-a 100 then wb-b 99", ranked)
		}
		if got, ok := worker.PickWorkBuddyGlobalExpiry([]pluginapi.SchedulerAuthCandidate{
			{ID: "wb-b.json", Provider: "freetier"}, {ID: "wb-a.json", Provider: "freetier"},
		}); !ok || got != "wb-a.json" {
			t.Fatalf("direct pick = %q %v, want wb-a", got, ok)
		}
		summary := wbSummaryLog(logsFn())
		for _, want := range []string{"checked=2", "verified_unchanged=2", "patched_verified=0", "failed=0"} {
			if !strings.Contains(summary, want) {
				t.Fatalf("summary %q missing %q", summary, want)
			}
		}
	})
	t.Run("absent physical priority initializes on valid object via ordinary cycle", func(t *testing.T) {
		fake := &wbFakeHost{auth: map[string]json.RawMessage{}, serve: func(req host.HTTPRequest) (host.HTTPResponse, error) {
			return host.HTTPResponse{StatusCode: http.StatusOK, Body: wbMeterBody(t, []map[string]any{wbPack("Bonus Pack", 80, now.Add(4*time.Hour))})}, nil
		}}
		file := wbAddListedAccount(fake, "wb-init.json", "freetier", 0, map[string]any{
			"vendor": "workbuddyglobal", "access_token": "tok-init", "domain": "www.workbuddy.ai",
		})
		// Materialize first, then write physical JSON without a priority key while list/cache differ.
		_ = fake.diskPath(file.AuthIndex)
		if err := fake.writeDiskRaw(file.AuthIndex, []byte(`{"vendor":"workbuddyglobal","access_token":"tok-init","domain":"www.workbuddy.ai","unrelated":"keep"}`)); err != nil {
			t.Fatal(err)
		}
		worker := NewWorker(router.NewMemoryQuota())
		worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nwrite_priorities: true\n"))
		worker.Refresh(context.Background(), fake)
		if got := fake.saveCount(); got != 1 {
			t.Fatalf("absent physical priority SaveAuth = %d, want 1", got)
		}
		if got := wbDiskPriorityInt(t, fake, file.AuthIndex); got != 100 {
			t.Fatalf("initialized physical priority = %d, want 100", got)
		}
		raw, _ := fake.diskBytes(file.AuthIndex)
		if !strings.Contains(string(raw), `"unrelated":"keep"`) {
			t.Fatalf("unrelated field lost on initialize: %s", string(raw))
		}
	})
}

func TestWorkBuddyPriorityRefreshedTokenAfterListingSurvives(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	id := "wb-a.json"
	idx := "idx-" + id
	var refreshedOnce sync.Once
	fake := &wbFakeHost{auth: map[string]json.RawMessage{}}
	fake.serve = func(req host.HTTPRequest) (host.HTTPResponse, error) {
		if req.AuthIndex == idx {
			refreshedOnce.Do(func() {
				// External token refresh lands on physical disk AFTER listing and BEFORE writer fresh read.
				err := fake.writeDiskDoc(idx, map[string]any{
					"vendor": "workbuddyglobal", "domain": "www.workbuddy.ai",
					"access_token": "tok-refreshed-after-list", "priority": 50,
					"unrelated_after_list": map[string]any{"keep": "yes", "n": 42},
				})
				if err != nil {
					t.Errorf("write refreshed disk: %v", err)
				}
			})
			return host.HTTPResponse{StatusCode: http.StatusOK, Body: wbMeterBody(t, []map[string]any{wbPack("Bonus Pack", 100, now.Add(2*time.Hour))})}, nil
		}
		return host.HTTPResponse{StatusCode: http.StatusInternalServerError}, nil
	}
	wbAddListedAccount(fake, id, "freetier", 50, map[string]any{
		"vendor": "workbuddyglobal", "access_token": "tok-before-list", "domain": "www.workbuddy.ai", "priority": 50,
	})
	// Cache JSON keeps stale token and stale priority; writer must use physical bytes.
	worker := NewWorker(router.NewMemoryQuota())
	worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nwrite_priorities: true\n"))
	worker.Refresh(context.Background(), fake)

	if got := fake.saveCount(); got != 1 {
		t.Fatalf("SaveAuth count = %d, want 1", got)
	}
	raw, errRead := fake.diskBytes(idx)
	if errRead != nil {
		t.Fatal(errRead)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["access_token"] != "tok-refreshed-after-list" {
		t.Fatalf("refreshed token lost by priority save: %v", doc["access_token"])
	}
	if doc["priority"] != float64(100) {
		t.Fatalf("priority = %v, want 100", doc["priority"])
	}
	marker, ok := doc["unrelated_after_list"].(map[string]any)
	if !ok || marker["keep"] != "yes" || marker["n"] != float64(42) {
		t.Fatalf("unrelated field lost: %+v", doc)
	}
}

func TestWorkBuddyPriorityConflictDefersAndConvergesNextOrdinaryCycle(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	id := "wb-a.json"
	idx := "idx-" + id
	fake := &wbFakeHost{auth: map[string]json.RawMessage{}, serve: func(req host.HTTPRequest) (host.HTTPResponse, error) {
		return host.HTTPResponse{StatusCode: http.StatusOK, Body: wbMeterBody(t, []map[string]any{wbPack("Bonus Pack", 100, now.Add(3*time.Hour))})}, nil
	}}
	wbAddListedAccount(fake, id, "freetier", 50, map[string]any{
		"vendor": "workbuddyglobal", "access_token": "tok-initial", "domain": "www.workbuddy.ai", "priority": 50,
	})
	wbWriteInitialDisk(t, fake, idx, map[string]any{
		"vendor": "workbuddyglobal", "access_token": "tok-initial", "domain": "www.workbuddy.ai", "priority": 50,
	})

	var phase atomic.Int32 // 1 = writer stage of cycle 1
	fake.serve = func(req host.HTTPRequest) (host.HTTPResponse, error) {
		phase.Store(1)
		return host.HTTPResponse{StatusCode: http.StatusOK, Body: wbMeterBody(t, []map[string]any{wbPack("Bonus Pack", 100, now.Add(3*time.Hour))})}, nil
	}
	var mu sync.Mutex
	writerGets := 0
	fake.setGetHook(func(authIndex string, doc host.AuthDocument) (host.AuthDocument, error) {
		if authIndex != idx || phase.Load() != 1 {
			return doc, nil
		}
		mu.Lock()
		writerGets++
		n := writerGets
		mu.Unlock()
		if n == 2 {
			// External write lands between writer fresh read (1) and conflict reread (2).
			external := map[string]any{
				"vendor": "workbuddyglobal", "domain": "www.workbuddy.ai",
				"access_token": "tok-refreshed-mid-write", "priority": 50, "external_marker": "fresh",
			}
			if err := fake.writeDiskDoc(idx, external); err != nil {
				t.Errorf("external conflict write: %v", err)
			}
		}
		return doc, nil
	})

	worker := NewWorker(router.NewMemoryQuota())
	logsFn := wbCaptureLogs(worker)
	worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nwrite_priorities: true\n"))
	worker.Refresh(context.Background(), fake)

	if got := fake.saveCount(); got != 0 {
		t.Fatalf("conflicted cycle SaveAuth = %d, want 0 (defer on change, no retry)", got)
	}
	raw, _ := fake.diskBytes(idx)
	if !strings.Contains(string(raw), "tok-refreshed-mid-write") || wbDiskPriorityInt(t, fake, idx) != 50 {
		t.Fatalf("external write clobbered during defer: %s", string(raw))
	}
	if s := wbSummaryLog(logsFn()); !strings.Contains(s, "failed=1") || !strings.Contains(s, "patched_verified=0") {
		t.Fatalf("conflict summary = %q, want failed=1 patched_verified=0", s)
	}

	// Next ordinary cycle converges once and preserves the external token/field.
	phase.Store(2)
	fake.setGetHook(nil)
	worker.Refresh(context.Background(), fake)
	if got := fake.saveCount(); got != 1 {
		t.Fatalf("convergence SaveAuth total = %d, want 1", got)
	}
	if wbDiskPriorityInt(t, fake, idx) != 100 {
		t.Fatalf("converged physical priority = %d, want 100", wbDiskPriorityInt(t, fake, idx))
	}
	raw, _ = fake.diskBytes(idx)
	if !strings.Contains(string(raw), "tok-refreshed-mid-write") || !strings.Contains(string(raw), `"external_marker":"fresh"`) {
		t.Fatalf("external fields lost on convergence save: %s", string(raw))
	}
	if got := wbMeterCallCount(fake); got != 2 {
		t.Fatalf("2 cycles meter calls = %d, want 2 (no extra provider calls)", got)
	}
}

func TestWorkBuddyPriorityExternalOverwriteDetectedNextOrdinaryCycle(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	fake := &wbFakeHost{auth: map[string]json.RawMessage{}, serve: wbServeBodies(wbTwoBonusBodies(t, now))}
	aFile := wbAddListedAccount(fake, "wb-a.json", "freetier", 10, map[string]any{
		"vendor": "workbuddyglobal", "access_token": "tok-a", "domain": "www.workbuddy.ai", "priority": 10,
	})
	bFile := wbAddListedAccount(fake, "wb-b.json", "freetier", 20, map[string]any{
		"vendor": "workbuddyglobal", "access_token": "tok-b", "domain": "www.workbuddy.ai", "priority": 20,
	})

	worker := NewWorker(router.NewMemoryQuota())
	worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nwrite_priorities: true\n"))
	worker.Refresh(context.Background(), fake)
	if got := fake.saveCount(); got != 2 {
		t.Fatalf("cycle 1 saves = %d, want 2", got)
	}
	if wbDiskPriorityInt(t, fake, aFile.AuthIndex) != 100 || wbDiskPriorityInt(t, fake, bFile.AuthIndex) != 99 {
		t.Fatal("cycle 1 physical priorities mismatch")
	}

	// External overwrite on physical disk only; listed metadata and cache still say 100.
	wbWriteInitialDisk(t, fake, aFile.AuthIndex, map[string]any{
		"vendor": "workbuddyglobal", "access_token": "tok-a-external", "domain": "www.workbuddy.ai",
		"priority": 7, "keep_me": "external",
	})

	savesBefore := fake.saveCount()
	meterBefore := wbMeterCallCount(fake)
	worker.Refresh(context.Background(), fake)

	if delta := fake.saveCount() - savesBefore; delta != 1 {
		t.Fatalf("cycle 2 save delta = %d, want exactly 1 (only overwritten A)", delta)
	}
	names := fake.savedNames()
	if names[len(names)-1] != "wb-a.json" {
		t.Fatalf("cycle 2 saved names = %v, want last wb-a.json", names[savesBefore:])
	}
	if wbDiskPriorityInt(t, fake, aFile.AuthIndex) != 100 || wbDiskPriorityInt(t, fake, bFile.AuthIndex) != 99 {
		t.Fatal("cycle 2 physical priorities not corrected/verified")
	}
	raw, _ := fake.diskBytes(aFile.AuthIndex)
	if !strings.Contains(string(raw), "tok-a-external") || !strings.Contains(string(raw), `"keep_me":"external"`) {
		t.Fatalf("external fields not preserved on correction: %s", string(raw))
	}
	if delta := wbMeterCallCount(fake) - meterBefore; delta != 2 {
		t.Fatalf("cycle 2 meter delta = %d, want normal 2 probes and no extra meter calls", delta)
	}

	// Converged third cycle writes nothing.
	worker.Refresh(context.Background(), fake)
	if fake.saveCount() != savesBefore+1 {
		t.Fatalf("converged cycle 3 wrote priorities: %d", fake.saveCount())
	}
}

func TestWorkBuddyPriorityWorkerFailureModesNoRetryOrFallback(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	bonusBody := wbMeterBody(t, []map[string]any{wbPack("Bonus Pack", 100, now.Add(2*time.Hour))})

	newOneAccount := func(t *testing.T, initialDisk map[string]any) (*wbFakeHost, host.AuthFile) {
		t.Helper()
		fake := &wbFakeHost{auth: map[string]json.RawMessage{}, serve: func(req host.HTTPRequest) (host.HTTPResponse, error) {
			return host.HTTPResponse{StatusCode: http.StatusOK, Body: bonusBody}, nil
		}}
		file := wbAddListedAccount(fake, "wb-only.json", "freetier", 5, map[string]any{
			"vendor": "workbuddyglobal", "access_token": "tok-wb-only-secret", "domain": "www.workbuddy.ai", "priority": 5,
		})
		wbWriteInitialDisk(t, fake, file.AuthIndex, initialDisk)
		return fake, file
	}

	t.Run("save nil disk unchanged fails once with no retry", func(t *testing.T) {
		fake, file := newOneAccount(t, map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-wb-only-secret", "priority": 5})
		fake.setSaveHook(func(name string, raw json.RawMessage) error { return nil })
		worker := NewWorker(router.NewMemoryQuota())
		logsFn := wbCaptureLogs(worker)
		worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nwrite_priorities: true\n"))
		worker.Refresh(context.Background(), fake)
		if fake.saveCount() != 1 || wbDiskPriorityInt(t, fake, file.AuthIndex) != 5 {
			t.Fatalf("saves=%d diskPri=%d, want 1 save and unchanged disk 5", fake.saveCount(), wbDiskPriorityInt(t, fake, file.AuthIndex))
		}
		s := wbSummaryLog(logsFn())
		if !strings.Contains(s, "failed=1") || !strings.Contains(s, "patched_verified=0") || !strings.Contains(s, "verified_unchanged=0") {
			t.Fatalf("summary = %q, want failed=1 only", s)
		}
		for _, bad := range []string{"wb-only.json", "tok-wb-only-secret", fake.diskPath(file.AuthIndex)} {
			if strings.Contains(s, bad) {
				t.Fatalf("summary leaked %q: %s", bad, s)
			}
		}
	})

	t.Run("save cache-only fails physical readback once", func(t *testing.T) {
		fake, file := newOneAccount(t, map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-wb-only-secret", "priority": 5})
		fake.setSaveHook(func(name string, raw json.RawMessage) error {
			fake.mu.Lock()
			fake.auth[file.AuthIndex] = append([]byte(nil), raw...)
			fake.files[0].Priority = 100
			fake.mu.Unlock()
			return nil
		})
		worker := NewWorker(router.NewMemoryQuota())
		worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nwrite_priorities: true\n"))
		worker.Refresh(context.Background(), fake)
		if fake.saveCount() != 1 || wbDiskPriorityInt(t, fake, file.AuthIndex) != 5 {
			t.Fatalf("cache-only save: saves=%d diskPri=%d, want 1 and disk still 5", fake.saveCount(), wbDiskPriorityInt(t, fake, file.AuthIndex))
		}
	})

	t.Run("revert before readback fails once", func(t *testing.T) {
		fake, file := newOneAccount(t, map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-wb-only-secret", "priority": 5})
		p := fake.diskPath(file.AuthIndex)
		orig, _ := os.ReadFile(p)
		fake.setSaveHook(func(name string, raw json.RawMessage) error {
			if err := os.WriteFile(p, raw, 0o600); err != nil {
				return err
			}
			return os.WriteFile(p, orig, 0o600)
		})
		worker := NewWorker(router.NewMemoryQuota())
		worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nwrite_priorities: true\n"))
		worker.Refresh(context.Background(), fake)
		if fake.saveCount() != 1 || wbDiskPriorityInt(t, fake, file.AuthIndex) != 5 {
			t.Fatalf("revert: saves=%d diskPri=%d, want 1 save and reverted disk", fake.saveCount(), wbDiskPriorityInt(t, fake, file.AuthIndex))
		}
	})

	t.Run("writer GetAuth read error after listing is sanitized with zero saves", func(t *testing.T) {
		fake, file := newOneAccount(t, map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-wb-only-secret", "priority": 5})
		p := fake.diskPath(file.AuthIndex)
		fake.serve = func(req host.HTTPRequest) (host.HTTPResponse, error) {
			fake.setGetErr(file.AuthIndex, errors.New("permission denied secret-path="+p+" token=tok-wb-only-secret"))
			return host.HTTPResponse{StatusCode: http.StatusOK, Body: bonusBody}, nil
		}
		worker := NewWorker(router.NewMemoryQuota())
		logsFn := wbCaptureLogs(worker)
		worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nwrite_priorities: true\n"))
		worker.Refresh(context.Background(), fake)
		if fake.saveCount() != 0 || wbDiskPriorityInt(t, fake, file.AuthIndex) != 5 {
			t.Fatalf("read error saves=%d, want 0", fake.saveCount())
		}
		s := wbSummaryLog(logsFn())
		if !strings.Contains(s, "failed=1") {
			t.Fatalf("summary = %q, want failed=1", s)
		}
		for _, bad := range []string{"permission denied", p, "tok-wb-only-secret", "wb-only.json"} {
			if strings.Contains(s, bad) {
				t.Fatalf("summary leaked %q: %s", bad, s)
			}
		}
	})

	t.Run("writer mapping missing or changed after listing zero saves", func(t *testing.T) {
		for _, mode := range []string{"empty-path", "missing-file-path", "wrong-index", "non-json-listed-id-with-empty-name"} {
			t.Run(mode, func(t *testing.T) {
				fake, file := newOneAccount(t, map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-wb-only-secret", "priority": 5})
				var phase atomic.Bool
				fake.serve = func(req host.HTTPRequest) (host.HTTPResponse, error) {
					phase.Store(true)
					return host.HTTPResponse{StatusCode: http.StatusOK, Body: bonusBody}, nil
				}
				if mode == "non-json-listed-id-with-empty-name" {
					fake.mu.Lock()
					fake.files[0].Name = ""
					fake.files[0].ID = "id-without-json-ext"
					fake.mu.Unlock()
				}
				fake.setGetHook(func(authIndex string, doc host.AuthDocument) (host.AuthDocument, error) {
					if !phase.Load() {
						return doc, nil
					}
					switch mode {
					case "empty-path":
						doc.Path = ""
					case "missing-file-path":
						doc.Path = fileNameMissingPath(fake, file.AuthIndex)
					case "wrong-index":
						doc.AuthIndex = "idx-not-matching"
					case "non-json-listed-id-with-empty-name":
						doc.Name = ""
					}
					return doc, nil
				})
				worker := NewWorker(router.NewMemoryQuota())
				worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nwrite_priorities: true\n"))
				worker.Refresh(context.Background(), fake)
				if fake.saveCount() != 0 {
					t.Fatalf("mode %s made %d saves, want 0", mode, fake.saveCount())
				}
			})
		}
	})

	t.Run("readback name mapping changed after save fails once without retry", func(t *testing.T) {
		fake, file := newOneAccount(t, map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-wb-only-secret", "priority": 5})
		var phase atomic.Bool
		fake.serve = func(req host.HTTPRequest) (host.HTTPResponse, error) {
			phase.Store(true)
			return host.HTTPResponse{StatusCode: http.StatusOK, Body: bonusBody}, nil
		}
		var mu sync.Mutex
		writerGets := 0
		fake.setGetHook(func(authIndex string, doc host.AuthDocument) (host.AuthDocument, error) {
			if !phase.Load() {
				return doc, nil
			}
			mu.Lock()
			writerGets++
			n := writerGets
			mu.Unlock()
			if n == 3 {
				doc.Name = "other-name.json"
			}
			return doc, nil
		})
		worker := NewWorker(router.NewMemoryQuota())
		worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nwrite_priorities: true\n"))
		worker.Refresh(context.Background(), fake)
		if fake.saveCount() != 1 {
			t.Fatalf("SaveAuth count = %d, want exactly 1 (no retry on readback mapping change)", fake.saveCount())
		}
	})

	t.Run("physical null nonobject and bad priority types after listing fail zero saves no panic", func(t *testing.T) {
		rawDocs := []string{
			`null`, `[]`, `["priority"]`, `"hello"`, `123`, `true`, `{"priority":100,`,
			`{"vendor":"workbuddyglobal","access_token":"tok-wb-only-secret","priority":null}`,
			`{"vendor":"workbuddyglobal","access_token":"tok-wb-only-secret","priority":true}`,
			`{"vendor":"workbuddyglobal","access_token":"tok-wb-only-secret","priority":"100"}`,
			`{"vendor":"workbuddyglobal","access_token":"tok-wb-only-secret","priority":99.5}`,
			`{"vendor":"workbuddyglobal","access_token":"tok-wb-only-secret","priority":1e2}`,
			`{"vendor":"workbuddyglobal","access_token":"tok-wb-only-secret","priority":99999999999999999999999}`,
		}
		for i, rawDoc := range rawDocs {
			fake, file := newOneAccount(t, map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-wb-only-secret", "priority": 5})
			var phase atomic.Bool
			fake.serve = func(req host.HTTPRequest) (host.HTTPResponse, error) {
				// Corrupt physical file only after listing and probe have run (writer stage next).
				if !phase.Swap(true) {
					_ = fake.writeDiskRaw(file.AuthIndex, []byte(rawDoc))
				}
				return host.HTTPResponse{StatusCode: http.StatusOK, Body: bonusBody}, nil
			}
			worker := NewWorker(router.NewMemoryQuota())
			worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nwrite_priorities: true\n"))
			worker.Refresh(context.Background(), fake)
			if fake.saveCount() != 0 {
				t.Fatalf("case %d (%s) SaveAuth = %d, want 0", i, rawDoc, fake.saveCount())
			}
			gotRaw, errRead := fake.diskBytes(file.AuthIndex)
			if errRead != nil || string(gotRaw) != rawDoc {
				t.Fatalf("case %d disk changed: %q err=%v", i, string(gotRaw), errRead)
			}
		}
	})
}

func fileNameMissingPath(fake *wbFakeHost, authIndex string) string {
	p := fake.diskPath(authIndex)
	return strings.TrimSuffix(p, ".json") + "-does-not-exist.json"
}

func TestWorkBuddyPriorityGenerationOptOutAndContextGuardsBeforeSave(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	bonusBody := wbMeterBody(t, []map[string]any{wbPack("Bonus Pack", 100, now.Add(2*time.Hour))})

	for _, gateCfg := range []string{
		"workbuddy_global_expiry_first: false\nwrite_priorities: true\n",
		"workbuddy_global_expiry_first: true\nwrite_priorities: false\n",
	} {
		t.Run("reconfigure mid-writer blocks SaveAuth without deadlock cfg="+strings.TrimSpace(gateCfg), func(t *testing.T) {
			fake := &wbFakeHost{auth: map[string]json.RawMessage{}, serve: func(req host.HTTPRequest) (host.HTTPResponse, error) {
				return host.HTTPResponse{StatusCode: http.StatusOK, Body: bonusBody}, nil
			}}
			file := wbAddListedAccount(fake, "wb-a.json", "freetier", 5, map[string]any{
				"vendor": "workbuddyglobal", "access_token": "tok-a", "domain": "www.workbuddy.ai", "priority": 5,
			})
			var phase atomic.Bool
			fake.serve = func(req host.HTTPRequest) (host.HTTPResponse, error) {
				phase.Store(true)
				return host.HTTPResponse{StatusCode: http.StatusOK, Body: bonusBody}, nil
			}
			worker := NewWorker(router.NewMemoryQuota())
			worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nwrite_priorities: true\n"))

			var mu sync.Mutex
			writerGets := 0
			var reconfigureOnce sync.Once
			gate := wbTestConfig(t, gateCfg)
			fake.setGetHook(func(authIndex string, doc host.AuthDocument) (host.AuthDocument, error) {
				if !phase.Load() {
					return doc, nil
				}
				mu.Lock()
				writerGets++
				n := writerGets
				mu.Unlock()
				// Trigger on writer fresh-read GetAuth: Configure runs concurrently with writer code,
				// before reread/SaveAuth. If writer held w.mu across callbacks this would deadlock.
				if n == 1 {
					reconfigureOnce.Do(func() { worker.Configure(gate) })
				}
				return doc, nil
			})

			done := make(chan struct{})
			go func() {
				defer close(done)
				worker.Refresh(context.Background(), fake)
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("worker.Refresh deadlocked during mid-writer Configure")
			}
			if fake.saveCount() != 0 {
				t.Fatalf("SaveAuth = %d, want 0 after generation/feature/write gate changed", fake.saveCount())
			}
			if wbDiskPriorityInt(t, fake, file.AuthIndex) != 5 {
				t.Fatal("disk priority changed despite inactive gate")
			}
		})
	}

	t.Run("stale generation writePriorities false or canceled ctx passed to writer writes nothing", func(t *testing.T) {
		fake := &wbFakeHost{auth: map[string]json.RawMessage{}, serve: func(req host.HTTPRequest) (host.HTTPResponse, error) {
			return host.HTTPResponse{StatusCode: http.StatusOK, Body: bonusBody}, nil
		}}
		file := wbAddListedAccount(fake, "wb-a.json", "freetier", 5, map[string]any{
			"vendor": "workbuddyglobal", "access_token": "tok-a", "domain": "www.workbuddy.ai", "priority": 5,
		})
		worker := NewWorker(router.NewMemoryQuota())
		offWriteCfg := wbTestConfig(t, "workbuddy_global_expiry_first: true\nwrite_priorities: false\n")
		onCfg := wbTestConfig(t, "workbuddy_global_expiry_first: true\nwrite_priorities: true\n")
		worker.Configure(offWriteCfg)
		worker.Refresh(context.Background(), fake)
		if fake.saveCount() != 0 {
			t.Fatalf("write_priorities false via Refresh saved %d times, want 0", fake.saveCount())
		}

		worker.Configure(onCfg)
		worker.Refresh(context.Background(), fake)
		if fake.saveCount() != 1 {
			t.Fatalf("baseline enabled writer saves = %d, want 1", fake.saveCount())
		}

		// Diverge physical disk again; direct writer calls with disabled gate/stale gen/canceled ctx save nothing.
		wbWriteInitialDisk(t, fake, file.AuthIndex, map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-a", "priority": 5})
		observations := workBuddyThisCycleSuccesses(worker.WorkBuddyObservations())
		filesByID := map[string]host.AuthFile{file.ID: file}
		client := host.NewClient(fake)

		worker.Configure(offWriteCfg)
		worker.mu.Lock()
		genWhileOff := worker.workbuddyGen
		worker.mu.Unlock()
		worker.applyWorkBuddyPriorityWrites(context.Background(), client, genWhileOff, filesByID, observations, onCfg)
		if fake.saveCount() != 1 {
			t.Fatalf("writePriorities false direct writer saved: %d", fake.saveCount())
		}

		worker.Configure(onCfg)
		worker.mu.Lock()
		curGen := worker.workbuddyGen
		worker.mu.Unlock()
		worker.applyWorkBuddyPriorityWrites(context.Background(), client, curGen+999, filesByID, observations, onCfg)
		if fake.saveCount() != 1 {
			t.Fatalf("stale gen direct writer saved: %d", fake.saveCount())
		}

		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()
		worker.applyWorkBuddyPriorityWrites(canceledCtx, client, curGen, filesByID, observations, onCfg)
		if fake.saveCount() != 1 {
			t.Fatalf("canceled ctx writer saved: %d", fake.saveCount())
		}
		if wbDiskPriorityInt(t, fake, file.AuthIndex) != 5 {
			t.Fatal("physical disk modified by gated writer calls")
		}
	})
}

func TestWorkBuddyPriorityFeatureFlagsCNNonWBIsolationAndExhaustedZero(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(2 * time.Hour)

	cnFile, cnRaw := wbCredentialFile("wb-cn.json", "workbuddycn", map[string]any{
		"vendor": "workbuddycn", "type": "workbuddycn", "access_token": "tok-cn-secret",
		"domain": "www.workbuddy.cn", "realm": "cn", "priority": 55,
	})
	cnFile.Priority = 55
	cnFile.BaseURL = "https://www.workbuddy.cn"

	otherFile, otherRaw := wbCredentialFile("other-free.json", "freetier", map[string]any{
		"vendor": "otherfree", "type": "freetier", "access_token": "tok-otherfree-secret",
		"domain": "api.otherfree.invalid", "priority": 66,
	})
	otherFile.Priority = 66

	disFile, disRaw := wbCredentialFile("wb-disabled.json", "freetier", map[string]any{
		"vendor": "workbuddyglobal", "access_token": "tok-disabled-secret", "domain": "www.workbuddy.ai", "priority": 33,
	})
	disFile.Priority = 33
	disFile.Disabled = true

	fake := &wbFakeHost{auth: map[string]json.RawMessage{}}
	fake.files = append(fake.files, cnFile, otherFile, disFile)
	fake.auth[cnFile.AuthIndex] = cnRaw
	fake.auth[otherFile.AuthIndex] = otherRaw
	fake.auth[disFile.AuthIndex] = disRaw

	wbAddListedAccount(fake, "wb-live.json", "freetier", 5, map[string]any{
		"vendor": "workbuddyglobal", "access_token": "tok-live-secret", "domain": "www.workbuddy.ai", "priority": 5,
	})
	wbAddListedAccount(fake, "wb-ex-zero.json", "freetier", 0, map[string]any{
		"vendor": "workbuddyglobal", "access_token": "tok-ex-zero", "domain": "www.workbuddy.ai", "priority": 0,
	})
	wbAddListedAccount(fake, "wb-ex-nonzero.json", "freetier", 7, map[string]any{
		"vendor": "workbuddyglobal", "access_token": "tok-ex-nonzero", "domain": "www.workbuddy.ai", "priority": 7,
	})

	bodies := map[string][]byte{
		"idx-wb-live.json":       wbMeterBody(t, []map[string]any{wbPack("Free Plan Subscription", 100, end)}),
		"idx-wb-ex-zero.json":    wbMeterBody(t, []map[string]any{wbPack("Free Plan Subscription", 0, end), wbPack("Bonus Pack", 0, end)}),
		"idx-wb-ex-nonzero.json": wbMeterBody(t, []map[string]any{wbPack("Free Plan Subscription", 0, end)}),
	}
	probedIndices := map[string]int{}
	var mu sync.Mutex
	fake.serve = func(req host.HTTPRequest) (host.HTTPResponse, error) {
		mu.Lock()
		probedIndices[req.AuthIndex]++
		mu.Unlock()
		if strings.Contains(req.AuthIndex, "cn") || strings.Contains(req.AuthIndex, "other") || strings.Contains(req.AuthIndex, "disabled") {
			t.Errorf("unexpected meter probe for non-target index %s", req.AuthIndex)
			return host.HTTPResponse{StatusCode: http.StatusInternalServerError}, nil
		}
		body, ok := bodies[req.AuthIndex]
		if !ok {
			return host.HTTPResponse{StatusCode: http.StatusInternalServerError}, nil
		}
		return host.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
	}

	// Materialize all physical files, then pin exact initial disk bytes.
	for _, f := range fake.files {
		_ = fake.diskPath(f.AuthIndex)
	}
	cnBefore, errCN := fake.diskBytes(cnFile.AuthIndex)
	if errCN != nil {
		t.Fatal(errCN)
	}
	otherBefore, errOther := fake.diskBytes(otherFile.AuthIndex)
	if errOther != nil {
		t.Fatal(errOther)
	}
	disBefore, errDis := fake.diskBytes(disFile.AuthIndex)
	if errDis != nil {
		t.Fatal(errDis)
	}

	worker := NewWorker(router.NewMemoryQuota())
	worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nwrite_priorities: true\nprefer_used: true\n"))
	worker.Refresh(context.Background(), fake)

	// Only wb-live (5->100) and wb-ex-nonzero (7->0) write; explicit 0 exhausted is a verified noop.
	if got := fake.saveCount(); got != 2 {
		t.Fatalf("total saves = %d, want 2; names=%v", got, fake.savedNames())
	}
	priByName := wbSavedPriorities(t, fake)
	if len(priByName) != 2 || priByName["wb-live.json"] != 100 || priByName["wb-ex-nonzero.json"] != 0 {
		t.Fatalf("saved priorities = %v, want wb-live 100 and wb-ex-nonzero 0", priByName)
	}
	if wbDiskPriorityInt(t, fake, "idx-wb-live.json") != 100 ||
		wbDiskPriorityInt(t, fake, "idx-wb-ex-zero.json") != 0 ||
		wbDiskPriorityInt(t, fake, "idx-wb-ex-nonzero.json") != 0 {
		t.Fatal("physical disk priorities do not match expected 100/0/0")
	}

	cnAfter, _ := fake.diskBytes(cnFile.AuthIndex)
	otherAfter, _ := fake.diskBytes(otherFile.AuthIndex)
	disAfter, _ := fake.diskBytes(disFile.AuthIndex)
	if string(cnAfter) != string(cnBefore) || string(otherAfter) != string(otherBefore) || string(disAfter) != string(disBefore) {
		t.Fatal("CN, non-WB, or disabled physical file bytes were modified")
	}
	if wbDiskPriorityInt(t, fake, disFile.AuthIndex) != 33 {
		t.Fatal("disabled WorkBuddy physical priority modified")
	}
	for _, f := range fake.files {
		switch f.ID {
		case "wb-cn.json":
			if f.Priority != 55 {
				t.Fatalf("CN listed priority changed: %d", f.Priority)
			}
		case "other-free.json":
			if f.Priority != 66 {
				t.Fatalf("non-WB listed priority changed: %d", f.Priority)
			}
		case "wb-disabled.json":
			if f.Priority != 33 {
				t.Fatalf("disabled listed priority changed: %d", f.Priority)
			}
		}
	}
	mu.Lock()
	if probedIndices[cnFile.AuthIndex] != 0 || probedIndices[otherFile.AuthIndex] != 0 || probedIndices[disFile.AuthIndex] != 0 {
		t.Fatalf("CN/non-WB/disabled probed: %v", probedIndices)
	}
	mu.Unlock()

	// Exhausted accounts are never picked directly.
	for _, exID := range []string{"wb-ex-zero.json", "wb-ex-nonzero.json"} {
		if _, ok := worker.PickWorkBuddyGlobalExpiry([]pluginapi.SchedulerAuthCandidate{{ID: exID, Provider: "freetier"}}); ok {
			t.Fatalf("exhausted account %s was pick-eligible", exID)
		}
	}

	// Feature flag false: no probes and zero WorkBuddy saves even with divergent disk.
	worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: false\nwrite_priorities: true\n"))
	wbWriteInitialDisk(t, fake, "idx-wb-live.json", map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-live-secret", "priority": 1})
	beforeSaves := fake.saveCount()
	worker.Refresh(context.Background(), fake)
	if fake.saveCount() != beforeSaves || wbDiskPriorityInt(t, fake, "idx-wb-live.json") != 1 {
		t.Fatal("feature flag false triggered WorkBuddy writes")
	}
}

func TestWorkBuddyPriorityStaleAndErrorAccountsExcludedFromWrites(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(48 * time.Hour)
	statuses := map[string]int{
		"idx-wb-live.json":  http.StatusOK,
		"idx-wb-stale.json": http.StatusOK,
		"idx-wb-401.json":   http.StatusOK,
	}
	fake := &wbFakeHost{auth: map[string]json.RawMessage{}}
	fake.serve = func(req host.HTTPRequest) (host.HTTPResponse, error) {
		code := statuses[req.AuthIndex]
		if code == 0 {
			code = http.StatusOK
		}
		if code != http.StatusOK {
			return host.HTTPResponse{StatusCode: code}, nil
		}
		return host.HTTPResponse{StatusCode: http.StatusOK, Body: wbMeterBody(t, []map[string]any{wbPack("Free Plan Subscription", 50, end)})}, nil
	}
	for _, spec := range []struct {
		id   string
		prio int
	}{{"wb-live.json", 30}, {"wb-stale.json", 20}, {"wb-401.json", 10}} {
		wbAddListedAccount(fake, spec.id, "freetier", spec.prio, map[string]any{
			"vendor": "workbuddyglobal", "access_token": "tok-" + spec.id, "domain": "www.workbuddy.ai", "priority": spec.prio,
		})
	}

	worker := NewWorker(router.NewMemoryQuota())
	worker.Configure(wbTestConfig(t, "workbuddy_global_expiry_first: true\nwrite_priorities: true\n"))
	worker.Refresh(context.Background(), fake)

	// Force all three physical priorities away from target before mixed-failure cycle.
	for _, idx := range []string{"idx-wb-live.json", "idx-wb-stale.json", "idx-wb-401.json"} {
		wbWriteInitialDisk(t, fake, idx, map[string]any{"vendor": "workbuddyglobal", "access_token": "tok-x", "priority": 5})
	}
	savesBefore := fake.saveCount()
	statuses["idx-wb-stale.json"] = http.StatusTooManyRequests
	statuses["idx-wb-401.json"] = http.StatusUnauthorized
	worker.Refresh(context.Background(), fake)

	if delta := fake.saveCount() - savesBefore; delta != 1 {
		t.Fatalf("mixed stale/401 cycle save delta = %d, want 1 (live only); new=%v", delta, fake.savedNames()[savesBefore:])
	}
	if wbDiskPriorityInt(t, fake, "idx-wb-live.json") != 100 {
		t.Fatalf("live physical priority = %d, want 100", wbDiskPriorityInt(t, fake, "idx-wb-live.json"))
	}
	if wbDiskPriorityInt(t, fake, "idx-wb-stale.json") != 5 || wbDiskPriorityInt(t, fake, "idx-wb-401.json") != 5 {
		t.Fatal("stale or 401 account physical priority was written")
	}
	byID := wbObsByID(t, worker)
	if !byID["wb-stale.json"].Stale || byID["wb-401.json"].Stale || byID["wb-401.json"].FetchError == "" {
		t.Fatalf("expected stale overlay and non-stale 401 error row: %+v", byID)
	}
	if got, ok := worker.PickWorkBuddyGlobalExpiry([]pluginapi.SchedulerAuthCandidate{
		{ID: "wb-stale.json", Provider: "freetier"},
		{ID: "wb-401.json", Provider: "freetier"},
	}); ok {
		t.Fatalf("stale/error candidates must not be picked, got %q", got)
	}
}
