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

func TestRankWorkBuddyIgnoresHugeBonusPackForUsedFPS(t *testing.T) {
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	expiry := now.Add(48 * time.Hour)
	obs := []WorkBuddyObservation{
		{
			AuthID: "bonus-heavy.json", ObservedAt: now, PackageName: "Check-in Bonus Credits",
			Remain: 100, Total: 100, ExpiresAt: expiry, Eligible: true,
			Packages: []freetier.PackageCredit{
				{Name: "Bonus Pack", Remain: 99999, Total: 99999, ExpiresAt: now.Add(time.Minute)},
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
	ranked := RankWorkBuddyObservations(obs, now, router.DefaultMaxAge, true)
	if len(ranked) != 2 {
		t.Fatalf("ranked = %+v", ranked)
	}
	if ranked[0].Observation.AuthID != "used-fps.json" || ranked[0].FillFirst != 100 || !ranked[0].Eligible {
		t.Fatalf("row 1 = %+v, want used FPS fill-first 100 despite huge Bonus Pack", ranked[0])
	}
	if ranked[1].Observation.AuthID != "bonus-heavy.json" || ranked[1].FillFirst != 99 {
		t.Fatalf("row 2 = %+v, want unused Check-in fill-first 99", ranked[1])
	}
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

func TestWorkBuddyConsolePackagesPicksLargestCapacityDuplicate(t *testing.T) {
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	soon := now.Add(time.Hour)
	later := now.Add(48 * time.Hour)
	obs := WorkBuddyObservation{
		AuthID: "wb.json", ObservedAt: now, PackageName: "Check-in Bonus Credits",
		Remain: 5, Total: 25, ExpiresAt: soon, Eligible: true,
		Packages: []freetier.PackageCredit{
			wbCap("Check-in Bonus Credits", 5, 25, 5, 25, soon),
			wbCap("Check-in Bonus Credits", 0, 25, 55, 425, later),
			wbCap("Free Plan Subscription", 0, 25, 79, 100, later),
			wbCap("Bonus Pack", 0, 30, 450, 480, later),
		},
	}
	bars := WorkBuddyConsolePackages(obs)
	if bars[0].Remain != 79 || bars[0].Total != 100 || !bars[0].CapacityPresent {
		t.Fatalf("FPS bar = %+v, want 79/100", bars[0])
	}
	if bars[1].Remain != 55 || bars[1].Total != 425 || !bars[1].CapacityPresent {
		t.Fatalf("Check-in bar = %+v, want 55/425 not 0/25", bars[1])
	}
	if bars[2].Remain != 450 || bars[2].Total != 480 {
		t.Fatalf("Bonus Pack bar = %+v, want 450/480", bars[2])
	}
	pkg, ok := workBuddyRankPackage(obs.Packages, now)
	if !ok || pkg.Name != "Check-in Bonus Credits" || pkg.Remain != 5 || pkg.Total != 25 {
		t.Fatalf("rank package = %+v %v, want sooner cycle Check-in 5/25", pkg, ok)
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
	if bars[0].Remain != 79 || bars[0].Total != 100 || !bars[0].CapacityPresent {
		t.Fatalf("exhausted FPS Remaining bar = %+v, want 79/100 present", bars[0])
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
			wbCap("Check-in Bonus Credits", 0, 25, 55, 425, later),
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
	if bars[1].Remain != 55 || bars[1].Total != 425 {
		t.Fatalf("Check-in bar = %+v, want Capacity 55/425", bars[1])
	}
	if _, ok := workBuddyRankPackage(obs[0].Packages, now); !ok {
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
		t.Fatalf("used FPS Remaining = %+v, want 79/100", usedBars[0])
	}
	if emptyBars[0].Remain != 0 || emptyBars[0].Total != 100 || !emptyBars[0].CapacityPresent {
		t.Fatalf("other FPS Remaining = %+v, want 0/100 present", emptyBars[0])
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

func TestRankWorkBuddyIdenticalCapacityAcrossTokensIsNotSupplied(t *testing.T) {
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	expiry := now.Add(48 * time.Hour)
	sameBars := func(remain, total float64) []freetier.PackageCredit {
		return []freetier.PackageCredit{
			wbCap("Free Plan Subscription", remain, total, 100, 100, expiry),
			wbCap("Check-in Bonus Credits", 0, 25, 0, 75, expiry),
			wbCap("Bonus Pack", 30, 30, 30, 30, expiry),
		}
	}
	obs := []WorkBuddyObservation{
		{
			AuthID: "used-fps.json", ObservedAt: now, PackageName: "Free Plan Subscription",
			Remain: 79, Total: 100, ExpiresAt: expiry, Eligible: true, Packages: sameBars(79, 100),
		},
		{
			AuthID: "exhausted.json", ObservedAt: now, PackageName: "Free Plan Subscription",
			Remain: 0, Total: 100, ExpiresAt: expiry, Eligible: false, Packages: sameBars(0, 100),
		},
	}
	ranked := RankWorkBuddyObservations(obs, now, router.DefaultMaxAge, true)
	if ranked[0].FillFirst != 100 || ranked[1].FillFirst != 0 {
		t.Fatalf("fill-first = %+v, want 100 then 0", ranked)
	}
	if ranked[0].Observation.Remain != 79 || ranked[0].Observation.Total != 100 {
		t.Fatalf("ranking remain mixed into display path: %+v", ranked[0].Observation)
	}
	for _, row := range ranked {
		bars := WorkBuddyConsolePackages(row.Observation)
		if bars[0].CapacityPresent || bars[0].Remain != 0 || bars[0].Total != 0 {
			t.Fatalf("%s Remaining = %+v, want Not supplied not cloned 100/100", row.Observation.AuthID, bars[0])
		}
		if bars[1].CapacityPresent || bars[2].CapacityPresent {
			t.Fatalf("%s still copied shared Capacity bars: %+v", row.Observation.AuthID, bars)
		}
		if row.Observation.Remain == bars[0].Remain && bars[0].CapacityPresent {
			t.Fatal("Remaining was filled from CycleCapacity ranking remain")
		}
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
	}
}
