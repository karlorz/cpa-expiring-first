package live

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/karlorz/cpa-expiring-first/internal/router"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestIndependentLiveOrderSurvivesTextPriorityWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), FallbackOrderFileName)
	storage := &FallbackOrder{}
	if _, err := storage.SetPath(path); err != nil {
		t.Fatal(err)
	}
	candidates := []pluginapi.SchedulerAuthCandidate{{ID: "p", Provider: "codex", Priority: 100}, {ID: "a", Provider: "codex", Priority: 99}, {ID: "b", Provider: "codex", Priority: 98}}
	baseline, err := storage.Observe(candidates)
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0600 {
		t.Fatal("fallback persistence must be private", err)
	}
	s := NewSelector()
	s.SetFallbackOrder(baseline)
	cfg, err := router.ParseConfig([]byte("fill_first_pins: [{kind: auth, id: p}]"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, tc := range []struct {
		a, b      float64
		textFirst string
	}{{0, 0, "a"}, {0.2, 0, "b"}, {0.2, 2, "p"}} {
		q := router.Quota{}
		for id, used := range map[string]float64{"p": 57, "a": tc.a, "b": tc.b} {
			q[id] = router.QuotaAccount{UpdatedAt: now, Windows: []router.QuotaWindow{{Minutes: 10080, UsedPercent: used, ResetsAt: now.Add(72 * time.Hour)}}}
		}
		rows := router.ApplyFillFirstPins(router.RankCandidates(candidates, q, "codex", "text", now, cfg), cfg.FillFirstPins(), nil)
		for _, row := range rows {
			priority, _, _ := router.FillFirstInteger(row)
			if priority == 100 && row.AuthID != tc.textFirst {
				t.Fatalf("Text first: %+v", row)
			}
			for i := range candidates {
				if candidates[i].ID == row.AuthID {
					candidates[i].Priority = priority
				}
			}
		}
		observed, err := storage.Observe(candidates)
		if err != nil || !reflect.DeepEqual(observed, baseline) {
			t.Fatalf("Text rewrote Live order: %v %v", observed, err)
		}
		s.SetFallbackOrder(observed)
		result, handled := s.Pick(codexRequest(Model, candidates...))
		if !handled || result.AuthID != "p" {
			t.Fatalf("Live moved: %+v", result)
		}
		if got := PoolAuthIDs(s.Config(), candidates); !reflect.DeepEqual(got, []string{"p", "a", "b"}) {
			t.Fatalf("Live pool moved: %v", got)
		}
	}
	reloaded := &FallbackOrder{}
	ids, err := reloaded.SetPath(path)
	if err != nil || !reflect.DeepEqual(ids, baseline) {
		t.Fatalf("reload: %v %v", ids, err)
	}
	restored := NewSelector()
	restored.SetFallbackOrder(ids)
	// Eligibility remains request-specific: a blocked original #1 never wins.
	candidates[0].Attributes = map[string]string{"disabled": "true"}
	result, handled := restored.Pick(codexRequest(Model, candidates...))
	if !handled || result.AuthID != "a" {
		t.Fatalf("Live failed over incorrectly: %+v", result)
	}
	candidates = append(candidates, pluginapi.SchedulerAuthCandidate{ID: "new", Provider: "codex", Priority: 100})
	ids, err = reloaded.Observe(candidates)
	if err != nil {
		t.Fatal(err)
	}
	restored.SetFallbackOrder(ids)
	if got := PoolAuthIDs(restored.Config(), candidates); !reflect.DeepEqual(got, []string{"p", "a", "b", "new"}) {
		t.Fatalf("new row moved baseline: %v", got)
	}
	restored.Configure(Config{AuthIDs: []string{"new", "b"}, Strategy: StrategyFillFirst, FailClosed: true})
	result, handled = restored.Pick(codexRequest(Model, candidates...))
	if !handled || result.AuthID != "new" {
		t.Fatalf("explicit allowlist lost precedence: %+v", result)
	}
}

func TestFallbackOrderRejectsInvalidPersistenceAndEmptyListing(t *testing.T) {
	path := filepath.Join(t.TempDir(), FallbackOrderFileName)
	f := &FallbackOrder{}
	if _, err := f.SetPath(path); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Observe(nil); err == nil {
		t.Fatal("empty listing must hold priority writes")
	}
	if err := os.WriteFile(path, []byte(`{"version":999,"order":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	g := &FallbackOrder{}
	if _, err := g.SetPath(path); err == nil {
		t.Fatal("bad version was accepted")
	}
	if _, err := g.Observe([]pluginapi.SchedulerAuthCandidate{{ID: "p", Provider: "codex", Priority: 100}}); err == nil {
		t.Fatal("bad state silently reseeded")
	}
}

func TestFallbackOrderMissingDirectoryDoesNotAcceptPriorityWrites(t *testing.T) {
	f := &FallbackOrder{}
	if _, err := f.SetPath(filepath.Join(t.TempDir(), "missing", FallbackOrderFileName)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Observe([]pluginapi.SchedulerAuthCandidate{{ID: "p", Provider: "codex", Priority: 100}}); err == nil {
		t.Fatal("unpersistable order accepted")
	}
}
