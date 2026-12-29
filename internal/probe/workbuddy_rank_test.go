package probe

import (
	"testing"
	"time"

	"github.com/karlorz/cpa-expiring-first/internal/probe/freetier"
	"github.com/karlorz/cpa-expiring-first/internal/router"
)

func TestRankWorkBuddyObservationsUsedFPSBeforeUnusedCheckin(t *testing.T) {
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	expiry := now.Add(48 * time.Hour)
	obs := []WorkBuddyObservation{
		{
			AuthID: "unused-checkin.json", ObservedAt: now, PackageName: "Check-in Bonus Credits",
			Remain: 100, Total: 100, ExpiresAt: expiry, Eligible: true,
		},
		{
			AuthID: "used-fps.json", ObservedAt: now, PackageName: "Free Plan Subscription",
			Remain: 40, Total: 100, ExpiresAt: expiry, Eligible: true,
		},
		{
			AuthID: "exhausted.json", ObservedAt: now, PackageName: "Free Plan Subscription",
			Remain: 0, Total: 500, ExpiresAt: expiry, Eligible: false,
		},
	}
	ranked := RankWorkBuddyObservations(obs, now, router.DefaultMaxAge, true)
	if len(ranked) != 3 {
		t.Fatalf("ranked = %+v", ranked)
	}
	if ranked[0].Observation.AuthID != "used-fps.json" || ranked[0].FillFirst != 100 || ranked[0].FillFirstOrder != 1 || !ranked[0].Eligible {
		t.Fatalf("row 1 = %+v, want used FPS fill-first 100", ranked[0])
	}
	if ranked[1].Observation.AuthID != "unused-checkin.json" || ranked[1].FillFirst != 99 || ranked[1].FillFirstOrder != 2 {
		t.Fatalf("row 2 = %+v, want unused Check-in fill-first 99", ranked[1])
	}
	if ranked[2].Observation.AuthID != "exhausted.json" || ranked[2].FillFirst != 0 || ranked[2].FillFirstOrder != 0 || ranked[2].Eligible {
		t.Fatalf("exhausted = %+v, want prio 0 last", ranked[2])
	}
}

func TestWorkBuddyFillFirstIntegersOnEligibleList(t *testing.T) {
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	obs := []WorkBuddyObservation{
		{AuthID: "c.json", ObservedAt: now, PackageName: "Free Plan Subscription", Remain: 10, Total: 100, ExpiresAt: now.Add(3 * time.Hour), Eligible: true},
		{AuthID: "a.json", ObservedAt: now, PackageName: "Free Plan Subscription", Remain: 10, Total: 100, ExpiresAt: now.Add(time.Hour), Eligible: true},
		{AuthID: "b.json", ObservedAt: now, PackageName: "Free Plan Subscription", Remain: 10, Total: 100, ExpiresAt: now.Add(2 * time.Hour), Eligible: true},
	}
	ranked := RankWorkBuddyObservations(obs, now, router.DefaultMaxAge, true)
	if ranked[0].Observation.AuthID != "a.json" || ranked[0].FillFirst != router.FillFirstPriorityBase {
		t.Fatalf("first = %+v", ranked[0])
	}
	if ranked[1].FillFirst != 99 || ranked[2].FillFirst != 98 {
		t.Fatalf("integers = %d %d, want 99 98", ranked[1].FillFirst, ranked[2].FillFirst)
	}
}

func TestWorkBuddyRankPackagePrefersFPSOverEarlierCheckin(t *testing.T) {
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	pkg, ok := workBuddyRankPackage([]freetier.PackageCredit{
		{Name: "Check-in Bonus Credits", Remain: 10, Total: 100, ExpiresAt: now.Add(time.Hour)},
		{Name: "Free Plan Subscription", Remain: 50, Total: 100, ExpiresAt: now.Add(5 * time.Hour)},
	}, now)
	if !ok || pkg.Name != "Free Plan Subscription" {
		t.Fatalf("rank package = %+v %v, want FPS", pkg, ok)
	}
}
