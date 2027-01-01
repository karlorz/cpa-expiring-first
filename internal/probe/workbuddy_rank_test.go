package probe

import (
	"math"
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

func TestWorkBuddyRankPackagePicksEarliestExpiryThenNamePref(t *testing.T) {
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	pkg, ok := workBuddyRankPackage([]freetier.PackageCredit{
		{Name: "Check-in Bonus Credits", Remain: 10, Total: 100, ExpiresAt: now.Add(time.Hour)},
		{Name: "Free Plan Subscription", Remain: 50, Total: 100, ExpiresAt: now.Add(5 * time.Hour)},
	}, now, true)
	if !ok || pkg.Name != "Check-in Bonus Credits" || pkg.Remain != 10 || pkg.Total != 100 {
		t.Fatalf("rank package = %+v %v, want earlier Check-in over later FPS", pkg, ok)
	}

	pkg, ok = workBuddyRankPackage([]freetier.PackageCredit{
		{Name: "Free Plan Subscription", Remain: 50, Total: 100, ExpiresAt: now.Add(5 * time.Hour)},
		{Name: "Check-in Bonus Credits", Remain: 10, Total: 100, ExpiresAt: now.Add(time.Hour)},
		{Name: " bonus pack ", Remain: 7, Total: 20, ExpiresAt: now.Add(30 * time.Minute)},
	}, now, true)
	if !ok || pkg.Name != "Bonus Pack" || pkg.Remain != 7 || pkg.Total != 20 {
		t.Fatalf("rank package = %+v %v, want earliest canonical Bonus Pack row", pkg, ok)
	}

	// Package-name preference applies only at equal expiry: FPS, then Check-in, then Bonus Pack.
	same := now.Add(2 * time.Hour)
	pkg, ok = workBuddyRankPackage([]freetier.PackageCredit{
		{Name: "Bonus Pack", Remain: 30, Total: 100, ExpiresAt: same},
		{Name: "Check-in Bonus Credits", Remain: 10, Total: 100, ExpiresAt: same},
		{Name: "Free Plan Subscription", Remain: 50, Total: 100, ExpiresAt: same},
	}, now, true)
	if !ok || pkg.Name != "Free Plan Subscription" {
		t.Fatalf("equal-expiry rank package = %+v %v, want FPS first", pkg, ok)
	}
	pkg, ok = workBuddyRankPackage([]freetier.PackageCredit{
		{Name: "Bonus Pack", Remain: 30, Total: 100, ExpiresAt: same},
		{Name: "Check-in Bonus Credits", Remain: 10, Total: 100, ExpiresAt: same},
	}, now, true)
	if !ok || pkg.Name != "Check-in Bonus Credits" {
		t.Fatalf("equal-expiry Check-in vs Bonus = %+v %v, want Check-in", pkg, ok)
	}
}

func TestRankWorkBuddyEarlyBonusBeatsLaterUsedFPS(t *testing.T) {
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	bonusExpiry := now.Add(time.Minute)
	expiry := now.Add(48 * time.Hour)
	obs := []WorkBuddyObservation{
		{
			AuthID: "bonus-heavy.json", ObservedAt: now, PackageName: "Check-in Bonus Credits",
			Remain: 100, Total: 100, ExpiresAt: expiry, Eligible: true,
			Packages: []freetier.PackageCredit{
				{Name: "Bonus Pack", Remain: 99999, Total: 99999, ExpiresAt: bonusExpiry},
				{Name: "Check-in Bonus Credits", Remain: 100, Total: 100, ExpiresAt: expiry},
			},
		},
		{
			AuthID: "used-fps.json", ObservedAt: now, PackageName: "Free Plan Subscription",
			Remain: 40, Total: 100, ExpiresAt: expiry, Eligible: true,
			Packages: []freetier.PackageCredit{
				{Name: "Free Plan Subscription", Remain: 40, Total: 100, ExpiresAt: expiry},
				{Name: "Bonus Pack", Remain: 1, Total: 100, ExpiresAt: expiry},
			},
		},
	}
	for _, preferUsed := range []bool{true, false} {
		ranked := RankWorkBuddyObservations(obs, now, router.DefaultMaxAge, preferUsed)
		if len(ranked) != 2 {
			t.Fatalf("ranked = %+v", ranked)
		}
		if ranked[0].Observation.AuthID != "bonus-heavy.json" || ranked[0].FillFirst != 100 || !ranked[0].Eligible ||
			ranked[0].Used || ranked[0].Observation.PackageName != "Bonus Pack" ||
			ranked[0].Observation.Remain != 99999 || !ranked[0].Observation.ExpiresAt.Equal(bonusExpiry) {
			t.Fatalf("preferUsed=%v row 1 = %+v, want unused early Bonus Pack fill-first 100", preferUsed, ranked[0])
		}
		if ranked[1].Observation.AuthID != "used-fps.json" || ranked[1].FillFirst != 99 || !ranked[1].Used ||
			ranked[1].Observation.PackageName != "Free Plan Subscription" {
			t.Fatalf("preferUsed=%v row 2 = %+v, want later used FPS fill-first 99", preferUsed, ranked[1])
		}
	}
}

func TestWorkBuddyAccountRankOrderExpiryThenPreferUsedThenPrefThenPriority(t *testing.T) {
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	early := now.Add(time.Hour)
	same := now.Add(2 * time.Hour)
	row := func(id, name string, remain, total float64, exp time.Time, prio int) WorkBuddyObservation {
		return WorkBuddyObservation{
			AuthID: id, ObservedAt: now, PackageName: name, Remain: remain, Total: total,
			ExpiresAt: exp, Eligible: true, Priority: prio,
			Packages: []freetier.PackageCredit{{Name: name, Remain: remain, Total: total, ExpiresAt: exp}},
		}
	}
	assertOrder := func(t *testing.T, obs []WorkBuddyObservation, preferUsed bool, want ...string) {
		t.Helper()
		ranked := RankWorkBuddyObservations(obs, now, router.DefaultMaxAge, preferUsed)
		if len(ranked) != len(want) {
			t.Fatalf("ranked len = %d, want %d: %+v", len(ranked), len(want), ranked)
		}
		for i, id := range want {
			if ranked[i].Observation.AuthID != id || ranked[i].FillFirst != router.FillFirstPriorityBase-i {
				t.Fatalf("preferUsed=%v rank[%d] = %+v, want id %s fill-first %d", preferUsed, i, ranked[i], id, router.FillFirstPriorityBase-i)
			}
		}
	}

	t.Run("earliest expiry beats prefer_used pref and host priority", func(t *testing.T) {
		obs := []WorkBuddyObservation{
			row("early-unused-bonus.json", "Bonus Pack", 100, 100, early, 1),
			row("later-used-fps.json", "Free Plan Subscription", 10, 100, same, 999),
		}
		assertOrder(t, obs, true, "early-unused-bonus.json", "later-used-fps.json")
		assertOrder(t, obs, false, "early-unused-bonus.json", "later-used-fps.json")
	})

	t.Run("prefer_used breaks equal-expiry ties only when enabled", func(t *testing.T) {
		obs := []WorkBuddyObservation{
			row("unused-fps.json", "Free Plan Subscription", 100, 100, same, 99),
			row("used-bonus.json", "Bonus Pack", 20, 100, same, 1),
		}
		assertOrder(t, obs, true, "used-bonus.json", "unused-fps.json")
		assertOrder(t, obs, false, "unused-fps.json", "used-bonus.json")
	})

	t.Run("name pref at equal expiry beats host priority when usedness ties", func(t *testing.T) {
		obs := []WorkBuddyObservation{
			row("bonus-used.json", "Bonus Pack", 5, 100, same, 99),
			row("checkin-used.json", "Check-in Bonus Credits", 10, 100, same, 80),
			row("fps-used.json", "Free Plan Subscription", 40, 100, same, 1),
			row("bonus-unused.json", "Bonus Pack", 100, 100, same, 99),
			row("checkin-unused.json", "Check-in Bonus Credits", 100, 100, same, 1),
		}
		// Used rows group first under prefer_used; name pref then priority then ID order each group.
		assertOrder(t, obs, true,
			"fps-used.json", "checkin-used.json", "bonus-used.json",
			"checkin-unused.json", "bonus-unused.json")
		// Without prefer_used, name pref groups first; priority desc then ID asc order within each name.
		assertOrder(t, obs, false,
			"fps-used.json", "checkin-used.json", "checkin-unused.json",
			"bonus-unused.json", "bonus-used.json")
	})

	t.Run("host priority desc then stable id after all package keys", func(t *testing.T) {
		obs := []WorkBuddyObservation{
			row("b.json", "Free Plan Subscription", 40, 100, same, 50),
			row("a.json", "Free Plan Subscription", 40, 100, same, 50),
			row("c.json", "Free Plan Subscription", 40, 100, same, 80),
		}
		assertOrder(t, obs, true, "c.json", "a.json", "b.json")
	})
}

func TestWorkBuddyConsolePackagesAlwaysThreeBars(t *testing.T) {
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	obs := WorkBuddyObservation{
		AuthID: "wb.json", ObservedAt: now, PackageName: "Free Plan Subscription",
		Remain: 40, Total: 100, ExpiresAt: now.Add(time.Hour),
		Packages: []freetier.PackageCredit{
			wbCap(" Bonus Pack ", 80, 100, 80, 100, now.Add(2*time.Hour)),
			wbCap("Free Plan Subscription", 40, 100, 40, 100, now.Add(time.Hour)),
		},
	}
	bars := WorkBuddyConsolePackages(obs)
	if len(bars) != 3 {
		t.Fatalf("bars = %+v, want 3", bars)
	}
	if bars[0].Name != "Free Plan Subscription" || bars[0].Remain != 40 || bars[0].Total != 100 || !bars[0].CapacityPresent {
		t.Fatalf("FPS bar = %+v", bars[0])
	}
	if bars[1].Name != "Check-in Bonus Credits" || bars[1].Remain != 0 || bars[1].Total != 0 || bars[1].CapacityPresent {
		t.Fatalf("absent Check-in bar = %+v, want present=false remain/total 0", bars[1])
	}
	if bars[2].Name != "Bonus Pack" || bars[2].Remain != 80 || bars[2].Total != 100 || !bars[2].CapacityPresent {
		t.Fatalf("Bonus Pack bar = %+v", bars[2])
	}
	if WorkBuddyRemainingPercent(bars[2].Remain, bars[2].Total) != 80 {
		t.Fatalf("Bonus Pack remaining percent = %v, want 80", WorkBuddyRemainingPercent(bars[2].Remain, bars[2].Total))
	}
}

func TestWorkBuddyConsolePackagesSumsSameNameRemain(t *testing.T) {
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	soon := now.Add(time.Hour)
	later := now.Add(48 * time.Hour)
	obs := WorkBuddyObservation{
		AuthID: "wb.json", ObservedAt: now, PackageName: "Check-in Bonus Credits",
		Remain: 5, Total: 25, ExpiresAt: soon, Eligible: true,
		Packages: []freetier.PackageCredit{
			wbCap("Check-in Bonus Credits", 5, 25, 5, 25, soon),
			wbCap("Check-in Bonus Credits", 40, 400, 55, 425, later),
			wbCap("Free Plan Subscription", 0, 25, 79, 100, later),
			wbCap("Bonus Pack", 30, 30, 30, 30, later),
			wbCap("Bonus Pack", 420, 450, 420, 450, later),
		},
	}
	bars := WorkBuddyConsolePackages(obs)
	if bars[0].Remain != 0 || bars[0].Total != 25 || !bars[0].CapacityPresent {
		t.Fatalf("FPS bar = %+v, want ranking SUM 0/25 present", bars[0])
	}
	if bars[1].Remain != 45 || bars[1].Total != 425 || !bars[1].CapacityPresent {
		t.Fatalf("Check-in bar = %+v, want SUM 5/25+40/400 = 45/425", bars[1])
	}
	if bars[2].Remain != 450 || bars[2].Total != 480 || !bars[2].CapacityPresent {
		t.Fatalf("Bonus Pack bar = %+v, want SUM 30/30+420/450 = 450/480", bars[2])
	}
	pkg, ok := workBuddyRankPackage(obs.Packages, now, true)
	if !ok || pkg.Name != "Check-in Bonus Credits" || pkg.Remain != 5 || pkg.Total != 25 {
		t.Fatalf("rank package = %+v %v, want sooner cycle Check-in 5/25", pkg, ok)
	}
	if got := workBuddyQualifyingPackages(obs.Packages, now); len(got) != 4 {
		t.Fatalf("qualifying = %+v, want both positive Check-in and both positive Bonus Pack rows (FPS 0 excluded)", got)
	}
}

func TestRankWorkBuddyCycleExhaustedFPSIneligibleCapacityBarPresent(t *testing.T) {
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	expiry := now.Add(48 * time.Hour)
	obs := []WorkBuddyObservation{
		{
			AuthID: "fps.json", ObservedAt: now, PackageName: "Free Plan Subscription",
			Remain: 0, Total: 25, ExpiresAt: expiry, Eligible: false,
			Packages: []freetier.PackageCredit{
				wbCap("Free Plan Subscription", 0, 25, 79, 100, expiry),
				wbCap("Bonus Pack", 0, 30, 450, 480, expiry),
			},
		},
		{
			AuthID: "checkin.json", ObservedAt: now, PackageName: "Check-in Bonus Credits",
			Remain: 5, Total: 25, ExpiresAt: expiry, Eligible: true,
			Packages: []freetier.PackageCredit{
				wbCap("Check-in Bonus Credits", 5, 25, 55, 425, expiry),
			},
		},
	}
	ranked := RankWorkBuddyObservations(obs, now, router.DefaultMaxAge, true)
	if len(ranked) != 2 {
		t.Fatalf("ranked = %+v", ranked)
	}
	if ranked[0].Observation.AuthID != "checkin.json" || ranked[0].FillFirst != 100 || !ranked[0].Eligible {
		t.Fatalf("row 1 = %+v, want cycle-remaining Check-in fill-first 100", ranked[0])
	}
	if ranked[1].Observation.AuthID != "fps.json" || ranked[1].Eligible || ranked[1].FillFirst != 0 {
		t.Fatalf("row 2 = %+v, want cycle-exhausted FPS fill-first 0", ranked[1])
	}
	bars := WorkBuddyConsolePackages(ranked[1].Observation)
	if bars[0].Remain != 0 || bars[0].Total != 25 || !bars[0].CapacityPresent {
		t.Fatalf("exhausted FPS Remaining bar = %+v, want ranking SUM 0/25 present", bars[0])
	}
}

func TestRankWorkBuddyKeepsSoonerSmallerCycleCheckin(t *testing.T) {
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	soon := now.Add(time.Hour)
	later := now.Add(48 * time.Hour)
	obs := []WorkBuddyObservation{{
		AuthID: "dup.json", ObservedAt: now, PackageName: "Check-in Bonus Credits",
		Remain: 5, Total: 25, ExpiresAt: soon, Eligible: true,
		Packages: []freetier.PackageCredit{
			wbCap("Check-in Bonus Credits", 5, 25, 5, 25, soon),
			wbCap("Check-in Bonus Credits", 40, 400, 55, 425, later),
			wbCap("Bonus Pack", 99999, 99999, 99999, 99999, later),
		},
	}}
	ranked := RankWorkBuddyObservations(obs, now, router.DefaultMaxAge, true)
	if len(ranked) != 1 || !ranked[0].Eligible || ranked[0].FillFirst != 100 {
		t.Fatalf("ranked = %+v, want eligible Check-in fill-first 100", ranked)
	}
	if ranked[0].Observation.Remain != 5 || ranked[0].Observation.Total != 25 {
		t.Fatalf("ranking remain = %v/%v, want sooner cycle 5/25", ranked[0].Observation.Remain, ranked[0].Observation.Total)
	}
	bars := WorkBuddyConsolePackages(ranked[0].Observation)
	if bars[1].Remain != 45 || bars[1].Total != 425 {
		t.Fatalf("Check-in bar = %+v, want SUM 45/425", bars[1])
	}
	if _, ok := workBuddyRankPackage(obs[0].Packages, now, true); !ok {
		t.Fatal("sooner smaller-total cycle row was dropped from ranking")
	}
}

func TestRankWorkBuddyPerAccountCapacityBarsStayDistinct(t *testing.T) {
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	expiry := now.Add(48 * time.Hour)
	obs := []WorkBuddyObservation{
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
	ranked := RankWorkBuddyObservations(obs, now, router.DefaultMaxAge, true)
	if len(ranked) != 2 {
		t.Fatalf("ranked = %+v", ranked)
	}
	if ranked[0].Observation.AuthID != "used-fps.json" || ranked[0].FillFirst != 100 || !ranked[0].Eligible {
		t.Fatalf("row 1 = %+v, want used FPS fill-first 100", ranked[0])
	}
	if ranked[1].Observation.AuthID != "empty-fps.json" || ranked[1].FillFirst != 99 || !ranked[1].Eligible {
		t.Fatalf("row 2 = %+v, want unused Check-in fill-first 99", ranked[1])
	}
	usedBars := WorkBuddyConsolePackages(ranked[0].Observation)
	emptyBars := WorkBuddyConsolePackages(ranked[1].Observation)
	if usedBars[0].Remain != 79 || usedBars[0].Total != 100 || !usedBars[0].CapacityPresent {
		t.Fatalf("used FPS Remaining = %+v, want ranking 79/100", usedBars[0])
	}
	if emptyBars[0].Remain != 25 || emptyBars[0].Total != 25 || !emptyBars[0].CapacityPresent {
		t.Fatalf("other FPS Remaining = %+v, want ranking 25/25 present", emptyBars[0])
	}
}

func TestRankWorkBuddySharedPackagesSliceIsCopied(t *testing.T) {
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	expiry := now.Add(48 * time.Hour)
	shared := []freetier.PackageCredit{
		wbCap("Free Plan Subscription", 79, 100, 79, 100, expiry),
	}
	obs := []WorkBuddyObservation{
		{
			AuthID: "a.json", ObservedAt: now, PackageName: "Free Plan Subscription",
			Remain: 79, Total: 100, ExpiresAt: expiry, Eligible: true, Packages: shared,
		},
		{
			AuthID: "b.json", ObservedAt: now, PackageName: "Free Plan Subscription",
			Remain: 40, Total: 100, ExpiresAt: expiry.Add(time.Hour), Eligible: true, Packages: shared,
		},
	}
	ranked := RankWorkBuddyObservations(obs, now, router.DefaultMaxAge, true)
	if len(ranked) != 2 || len(ranked[0].Observation.Packages) == 0 || len(ranked[1].Observation.Packages) == 0 {
		t.Fatalf("ranked = %+v", ranked)
	}
	if &ranked[0].Observation.Packages[0] == &ranked[1].Observation.Packages[0] ||
		&ranked[0].Observation.Packages[0] == &shared[0] ||
		&obs[0].Packages[0] == &ranked[0].Observation.Packages[0] {
		t.Fatal("RankWorkBuddyObservations reused a Packages backing array")
	}
	ranked[0].Observation.Packages[0].CapacityRemain = -1
	if shared[0].CapacityRemain == -1 || ranked[1].Observation.Packages[0].CapacityRemain == -1 {
		t.Fatal("mutating one ranked Packages slice changed another observation")
	}
}

func TestRankWorkBuddyIdenticalPackageListsKeepIdenticalRemaining(t *testing.T) {
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	expiry := now.Add(48 * time.Hour)
	sameBars := []freetier.PackageCredit{
		wbCap("Free Plan Subscription", 100, 100, 100, 100, expiry),
		wbCap("Check-in Bonus Credits", 0, 75, 0, 75, expiry),
		wbCap("Bonus Pack", 30, 30, 30, 30, expiry),
	}
	obs := []WorkBuddyObservation{
		{
			AuthID: "used-fps.json", ObservedAt: now, PackageName: "Free Plan Subscription",
			Remain: 100, Total: 100, ExpiresAt: expiry, Eligible: true, Packages: sameBars,
		},
		{
			AuthID: "other.json", ObservedAt: now, PackageName: "Free Plan Subscription",
			Remain: 100, Total: 100, ExpiresAt: expiry.Add(time.Hour), Eligible: true, Packages: sameBars,
		},
	}
	ranked := RankWorkBuddyObservations(obs, now, router.DefaultMaxAge, true)
	if len(ranked) != 2 || ranked[0].FillFirst != 100 || ranked[1].FillFirst != 99 {
		t.Fatalf("fill-first = %+v, want 100 then 99", ranked)
	}
	first := WorkBuddyConsolePackages(ranked[0].Observation)
	second := WorkBuddyConsolePackages(ranked[1].Observation)
	if first[0].Remain != 100 || first[0].Total != 100 || first[1].Remain != 0 || first[1].Total != 75 || first[2].Remain != 30 || first[2].Total != 30 {
		t.Fatalf("first Remaining = %+v, want 100/100 0/75 30/30", first)
	}
	if second[0].Remain != first[0].Remain || second[0].Total != first[0].Total ||
		second[1].Remain != first[1].Remain || second[1].Total != first[1].Total ||
		second[2].Remain != first[2].Remain || second[2].Total != first[2].Total {
		t.Fatalf("identical package lists produced different Remaining: %+v vs %+v", first, second)
	}
}

func TestRankWorkBuddyRemainingSumCanMatchWhileRankingRemainDiffers(t *testing.T) {
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	soon := now.Add(time.Hour)
	later := now.Add(48 * time.Hour)
	obs := []WorkBuddyObservation{
		{
			AuthID: "sooner-small.json", ObservedAt: now, PackageName: "Check-in Bonus Credits",
			Remain: 5, Total: 25, ExpiresAt: soon, Eligible: true,
			Packages: []freetier.PackageCredit{
				wbCap("Check-in Bonus Credits", 5, 25, 5, 25, soon),
				wbCap("Check-in Bonus Credits", 40, 400, 40, 400, later),
			},
		},
		{
			AuthID: "sooner-large.json", ObservedAt: now, PackageName: "Check-in Bonus Credits",
			Remain: 40, Total: 400, ExpiresAt: soon, Eligible: true,
			Packages: []freetier.PackageCredit{
				wbCap("Check-in Bonus Credits", 40, 400, 40, 400, soon),
				wbCap("Check-in Bonus Credits", 5, 25, 5, 25, later),
			},
		},
	}
	ranked := RankWorkBuddyObservations(obs, now, router.DefaultMaxAge, true)
	if ranked[0].Observation.Remain == ranked[1].Observation.Remain {
		t.Fatalf("ranking remain = %+v, want Cycle remain to differ", ranked)
	}
	first := WorkBuddyConsolePackages(ranked[0].Observation)
	second := WorkBuddyConsolePackages(ranked[1].Observation)
	if first[1].Remain != 45 || first[1].Total != 425 || second[1].Remain != 45 || second[1].Total != 425 {
		t.Fatalf("Remaining Check-in = %+v / %+v, want SUM 45/425 on both", first[1], second[1])
	}
}

func TestWorkBuddyConsolePackagesOmittedNameIsNotSupplied(t *testing.T) {
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	obs := WorkBuddyObservation{
		AuthID: "fps-only.json", ObservedAt: now, PackageName: "Free Plan Subscription",
		Remain: 10, Total: 25, ExpiresAt: now.Add(time.Hour), Eligible: true,
		Packages: []freetier.PackageCredit{
			{Name: "Free Plan Subscription", Remain: 10, Total: 25, ExpiresAt: now.Add(time.Hour)},
		},
	}
	bars := WorkBuddyConsolePackages(obs)
	if bars[0].CapacityPresent || bars[0].Remain != 0 || bars[0].Total != 0 {
		t.Fatalf("FPS with incomplete display = %+v, want Not supplied", bars[0])
	}
	if obs.Remain != 10 || obs.Total != 25 {
		t.Fatalf("ranking remain = %v/%v, want 10/25 still on the observation", obs.Remain, obs.Total)
	}
	if bars[1].CapacityPresent || bars[1].Name != "Check-in Bonus Credits" || bars[1].Remain != 0 || bars[1].Total != 0 {
		t.Fatalf("absent Check-in = %+v, want Not supplied", bars[1])
	}
	if bars[2].CapacityPresent || bars[2].Name != "Bonus Pack" {
		t.Fatalf("absent Bonus Pack = %+v, want Not supplied", bars[2])
	}
}

func TestWorkBuddyConsolePackagesMixedIncompleteSameNameIsNotSupplied(t *testing.T) {
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	soon := now.Add(time.Hour)
	later := now.Add(48 * time.Hour)
	obs := WorkBuddyObservation{
		AuthID: "mixed.json", ObservedAt: now, PackageName: "Check-in Bonus Credits",
		Remain: 40, Total: 400, ExpiresAt: later, Eligible: true,
		Packages: []freetier.PackageCredit{
			wbCap("Check-in Bonus Credits", 40, 400, 40, 400, later),
			{Name: "Check-in Bonus Credits", Remain: 0, Total: 25, ExpiresAt: soon},
		},
	}
	bars := WorkBuddyConsolePackages(obs)
	if bars[1].CapacityPresent || bars[1].Remain != 0 || bars[1].Total != 0 {
		t.Fatalf("mixed Check-in Remaining = %+v, want Not supplied not a partial SUM", bars[1])
	}
	pkg, ok := workBuddyRankPackage(obs.Packages, now, true)
	if !ok || pkg.Remain != 40 || pkg.Total != 400 {
		t.Fatalf("rank package = %+v %v, want complete cycle 40/400 still eligible", pkg, ok)
	}
}

func TestWorkBuddyConsolePackagesDisplaySourceSelection(t *testing.T) {
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	expiry := now.Add(48 * time.Hour)
	case1 := WorkBuddyConsolePackages(WorkBuddyObservation{
		AuthID: "cycle-zero-cap.json", ObservedAt: now, PackageName: "Free Plan Subscription",
		Remain: 79, Total: 100, ExpiresAt: expiry, Eligible: true,
		Packages: []freetier.PackageCredit{
			wbCap("Free Plan Subscription", 79, 100, 79, 100, expiry),
			wbCap("Bonus Pack", 450, 480, 450, 480, expiry),
		},
	})
	if !case1[0].CapacityPresent || case1[0].Remain != 79 || case1[0].Total != 100 {
		t.Fatalf("case 1 Remaining = %+v, want 79/100 present", case1[0])
	}
	if !case1[2].CapacityPresent || case1[2].Remain != 450 || case1[2].Total != 480 {
		t.Fatalf("Bonus Pack Remaining = %+v, want 450/480", case1[2])
	}

	case2obs := WorkBuddyObservation{
		AuthID: "cycle-size-only-cap.json", ObservedAt: now, PackageName: "Free Plan Subscription",
		Remain: 0, Total: 25, ExpiresAt: expiry, Eligible: false,
		Packages: []freetier.PackageCredit{
			{
				Name: "Free Plan Subscription", Remain: 0, Total: 25, ExpiresAt: expiry,
				CapacityRemain: 79, CapacityTotal: 100, CapacityPresent: true,
			},
		},
	}
	case2 := WorkBuddyConsolePackages(case2obs)
	if case2[0].CapacityPresent || case2[0].Remain != 0 || case2[0].Total != 0 {
		t.Fatalf("case 2 Remaining = %+v, want Not supplied", case2[0])
	}
	if case2obs.Remain != 0 || case2obs.Total != 25 {
		t.Fatalf("case 2 ranking = %v/%v, want 0/25 still on the observation", case2obs.Remain, case2obs.Total)
	}

	case3 := WorkBuddyConsolePackages(WorkBuddyObservation{
		AuthID: "cycle-used-adjust.json", ObservedAt: now, PackageName: "Free Plan Subscription",
		Remain: 60, Total: 100, ExpiresAt: expiry, Eligible: true,
		Packages: []freetier.PackageCredit{
			wbCap("Free Plan Subscription", 60, 100, 60, 100, expiry),
		},
	})
	if !case3[0].CapacityPresent || case3[0].Remain != 60 || case3[0].Total != 100 {
		t.Fatalf("case 3 Remaining = %+v, want 60/100 present", case3[0])
	}
}

func TestWorkBuddyQualifiesFalseForStaleAndError(t *testing.T) {
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	expiry := now.Add(48 * time.Hour)
	live := WorkBuddyObservation{
		AuthID: "live.json", ObservedAt: now, PackageName: "Free Plan Subscription",
		Remain: 40, Total: 100, ExpiresAt: expiry, Eligible: true,
	}
	stale := live
	stale.AuthID = "stale.json"
	stale.Stale = true
	stale.StaleReason = "billing status 429"
	stale.FetchError = "billing status 429"
	stale.Eligible = false
	errRow := WorkBuddyObservation{AuthID: "error.json", FetchError: "billing status 401", Remain: 40, Total: 100, ExpiresAt: expiry, Eligible: true, ObservedAt: now}
	if !live.Qualifies(now, router.DefaultMaxAge) {
		t.Fatal("live row must qualify")
	}
	if stale.Qualifies(now, router.DefaultMaxAge) {
		t.Fatal("stale row must not qualify with last Remain>0")
	}
	if errRow.Qualifies(now, router.DefaultMaxAge) {
		t.Fatal("error row must not qualify with last Remain>0")
	}
	ranked := RankWorkBuddyObservations([]WorkBuddyObservation{stale, live, errRow}, now, router.DefaultMaxAge, true)
	if len(ranked) != 3 || ranked[0].Observation.AuthID != "live.json" || !ranked[0].Eligible || ranked[0].FillFirst != 100 {
		t.Fatalf("rank = %+v, want live first fill-first 100", ranked)
	}
	if ranked[1].Eligible || ranked[2].Eligible {
		t.Fatalf("stale/error ranked eligible: %+v", ranked)
	}
}

func TestWorkBuddyRankPackageBonusQualifyingFilterAndFallback(t *testing.T) {
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	firstExp := now.Add(2 * time.Hour)
	secondExp := now.Add(4 * time.Hour)
	pkgs := []freetier.PackageCredit{
		{Name: "Bonus Pack", Remain: 0, Total: 100, ExpiresAt: now.Add(time.Minute)},
		{Name: "Bonus Pack", Remain: -5, Total: 100, ExpiresAt: now.Add(time.Minute)},
		{Name: "Bonus Pack", Remain: math.NaN(), Total: 100, ExpiresAt: now.Add(time.Minute)},
		{Name: "Bonus Pack", Remain: math.Inf(1), Total: 100, ExpiresAt: now.Add(time.Minute)},
		{Name: "Bonus Pack", Remain: math.Inf(-1), Total: 100, ExpiresAt: now.Add(time.Minute)},
		{Name: "Bonus Pack", Remain: 50, Total: 100, ExpiresAt: time.Time{}},
		{Name: "Bonus Pack", Remain: 50, Total: 100, ExpiresAt: now},
		{Name: "Bonus Pack", Remain: 50, Total: 100, ExpiresAt: now.Add(-time.Second)},
		{Name: "Bonus Pack", Remain: 12, Total: 40, ExpiresAt: firstExp},
		{Name: "Bonus Pack", Remain: 100, Total: 100, ExpiresAt: secondExp},
	}
	if got := workBuddyQualifyingPackages(pkgs, now); len(got) != 2 {
		t.Fatalf("qualifying = %+v, want only the 2 positive finite future Bonus rows", got)
	}
	pkg, ok := workBuddyRankPackage(pkgs, now, true)
	if !ok || pkg.Remain != 12 || pkg.Total != 40 || !pkg.ExpiresAt.Equal(firstExp) || !workBuddyPackageUsed(pkg) {
		t.Fatalf("initial rank package = %+v %v, want first Bonus 12/40 used", pkg, ok)
	}
	pkg, ok = workBuddyRankPackage(pkgs, now.Add(3*time.Hour), true)
	if !ok || pkg.Remain != 100 || pkg.Total != 100 || !pkg.ExpiresAt.Equal(secondExp) || workBuddyPackageUsed(pkg) {
		t.Fatalf("after first Bonus expiry rank package = %+v %v, want second Bonus 100/100 unused", pkg, ok)
	}

	onlyInvalid := pkgs[:8]
	if _, ok := workBuddyRankPackage(onlyInvalid, now, true); ok {
		t.Fatal("only non-qualifying Bonus rows must not rank eligible")
	}
	fallback, ok := workBuddyDisplayPackage(onlyInvalid, now, true)
	if ok || fallback.Name != "Bonus Pack" {
		t.Fatalf("display fallback = %+v %v, want Bonus Pack row with eligible=false", fallback, ok)
	}
	obs := workBuddyObservationFromPackages("bonus-empty.json", now, onlyInvalid, 1, true)
	if obs.Eligible || obs.Qualifies(now, router.DefaultMaxAge) {
		t.Fatalf("observation from non-qualifying Bonus rows must be ineligible: %+v", obs)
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

func wbPermutations[T any](rows []T) [][]T {
	if len(rows) <= 1 {
		return [][]T{append([]T(nil), rows...)}
	}
	var out [][]T
	for i := range rows {
		rest := append(append([]T(nil), rows[:i]...), rows[i+1:]...)
		for _, perm := range wbPermutations(rest) {
			out = append(out, append([]T{rows[i]}, perm...))
		}
	}
	return out
}

func TestWorkBuddyRankPackageSelectionOrder(t *testing.T) {
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	e := now.Add(2 * time.Hour)
	pkg := func(name string, remain, total float64) freetier.PackageCredit {
		return freetier.PackageCredit{Name: name, Remain: remain, Total: total, ExpiresAt: e}
	}
	cases := []struct {
		name       string
		rows       []freetier.PackageCredit
		preferUsed bool
		wantName   string
		wantRemain float64
		wantTotal  float64
	}{
		{"same type preferUsed picks used", []freetier.PackageCredit{pkg("Bonus Pack", 100, 100), pkg("Bonus Pack", 10, 100)}, true, "Bonus Pack", 10, 100},
		{"same type preferUsed false lower remain", []freetier.PackageCredit{pkg("Bonus Pack", 100, 100), pkg("Bonus Pack", 10, 100)}, false, "Bonus Pack", 10, 100},
		{"mixed preferUsed picks used bonus", []freetier.PackageCredit{pkg("Free Plan Subscription", 100, 100), pkg("Bonus Pack", 10, 100)}, true, "Bonus Pack", 10, 100},
		{"mixed preferUsed false picks fps pref", []freetier.PackageCredit{pkg("Free Plan Subscription", 100, 100), pkg("Bonus Pack", 10, 100)}, false, "Free Plan Subscription", 100, 100},
		{"same type usedness beats remain true", []freetier.PackageCredit{pkg("Bonus Pack", 80, 80), pkg("Bonus Pack", 90, 100)}, true, "Bonus Pack", 90, 100},
		{"same type remain tie-break when false", []freetier.PackageCredit{pkg("Bonus Pack", 80, 80), pkg("Bonus Pack", 90, 100)}, false, "Bonus Pack", 80, 80},
		{"residual remain before total true", []freetier.PackageCredit{pkg("Bonus Pack", 20, 30), pkg("Bonus Pack", 10, 500)}, true, "Bonus Pack", 10, 500},
		{"residual remain before total false", []freetier.PackageCredit{pkg("Bonus Pack", 20, 30), pkg("Bonus Pack", 10, 500)}, false, "Bonus Pack", 10, 500},
		{"residual total finite before inf and nan false", []freetier.PackageCredit{pkg("Bonus Pack", 10, math.NaN()), pkg("Bonus Pack", 10, math.Inf(1)), pkg("Bonus Pack", 10, 100)}, false, "Bonus Pack", 10, 100},
		{"residual total finite before inf and nan true", []freetier.PackageCredit{pkg("Bonus Pack", 10, math.NaN()), pkg("Bonus Pack", 10, math.Inf(1)), pkg("Bonus Pack", 10, 100)}, true, "Bonus Pack", 10, 100},
		{"canonical name on exact tie", []freetier.PackageCredit{pkg(" bOnUs PaCk ", 10, 100), pkg("BONUS PACK", 10, 100)}, false, "Bonus Pack", 10, 100},
		{"non-qualifying rows ignored", []freetier.PackageCredit{
			{Name: "Bonus Pack", Remain: 0, Total: 100, ExpiresAt: now.Add(time.Minute)},
			{Name: "Bonus Pack", Remain: 50, Total: 100, ExpiresAt: now.Add(-time.Minute)},
			pkg("Free Plan Subscription", 5, 100),
		}, false, "Free Plan Subscription", 5, 100},
	}
	for _, tc := range cases {
		perms := wbPermutations(tc.rows)
		for i, perm := range perms {
			got, ok := workBuddyRankPackage(perm, now, tc.preferUsed)
			if !ok || got.Name != tc.wantName || got.Remain != tc.wantRemain || got.Total != tc.wantTotal || !got.ExpiresAt.Equal(e) {
				t.Fatalf("%s perm %d preferUsed=%v = %+v %v, want %s %v/%v at %s", tc.name, i, tc.preferUsed, got, ok, tc.wantName, tc.wantRemain, tc.wantTotal, e)
			}
		}
	}
}

func TestWorkBuddyAccountComparatorIgnoresResidualRemainTotal(t *testing.T) {
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	e := now.Add(2 * time.Hour)
	row := func(id string, remain float64, prio int) WorkBuddyObservation {
		p := freetier.PackageCredit{Name: "Bonus Pack", Remain: remain, Total: 100, ExpiresAt: e}
		return WorkBuddyObservation{
			AuthID: id, ObservedAt: now, PackageName: p.Name, Remain: p.Remain, Total: p.Total,
			ExpiresAt: e, Eligible: true, Priority: prio, Packages: []freetier.PackageCredit{p},
		}
	}
	obs := []WorkBuddyObservation{row("b.json", 10, 50), row("c.json", 20, 100), row("a.json", 50, 100)}
	for _, preferUsed := range []bool{true, false} {
		ranked := RankWorkBuddyObservations(obs, now, router.DefaultMaxAge, preferUsed)
		want := []string{"a.json", "c.json", "b.json"}
		if len(ranked) != len(want) {
			t.Fatalf("ranked = %+v, want %v", ranked, want)
		}
		for i, id := range want {
			if ranked[i].Observation.AuthID != id || ranked[i].FillFirst != 100-i {
				t.Fatalf("preferUsed=%v rank[%d] = %+v, want %s fill-first %d (priority/id only, not remain)", preferUsed, i, ranked[i], id, 100-i)
			}
		}
	}
}
