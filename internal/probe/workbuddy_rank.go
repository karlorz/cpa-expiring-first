package probe

import (
	"math"
	"sort"
	"strings"
	"time"

	"github.com/karlorz/cpa-expiring-first/internal/probe/freetier"
	"github.com/karlorz/cpa-expiring-first/internal/router"
)

// WorkBuddyRankedAccount is one WorkBuddy Global observation after fill-first ranking.
// FillFirst is 100 for eligible #1, then 99, 98, …; exhausted rows are 0.
type WorkBuddyRankedAccount struct {
	Observation       WorkBuddyObservation
	Eligible          bool
	Used              bool
	FillFirst         int
	FillFirstOrder    int
	FillFirstAssigned bool
}

type workBuddyRankKey struct {
	id       string
	priority int
	eligible bool
	used     bool
	pref     int
	expiry   time.Time
}

func cloneWorkBuddyPackages(packages []freetier.PackageCredit) []freetier.PackageCredit {
	if packages == nil {
		return nil
	}
	out := make([]freetier.PackageCredit, len(packages))
	copy(out, packages)
	return out
}

func workBuddyQualifyingPackages(packages []freetier.PackageCredit, now time.Time) []freetier.PackageCredit {
	var out []freetier.PackageCredit
	for _, pkg := range packages {
		if workBuddyTargetPackage(pkg.Name) && pkg.Remain > 0 && !math.IsNaN(pkg.Remain) && pkg.ExpiresAt.After(now) {
			out = append(out, pkg)
		}
	}
	return out
}

func workBuddyConsoleNamedPackages(packages []freetier.PackageCredit) []freetier.PackageCredit {
	var out []freetier.PackageCredit
	for _, pkg := range packages {
		if workBuddyConsolePackage(pkg.Name) {
			out = append(out, pkg)
		}
	}
	return out
}

func workBuddyCapacityPresent(pkg freetier.PackageCredit) bool {
	return pkg.CapacityPresent
}

func workBuddyCapacityBetter(candidate, current freetier.PackageCredit) bool {
	if candidate.CapacityTotal != current.CapacityTotal {
		return candidate.CapacityTotal > current.CapacityTotal
	}
	return candidate.CapacityRemain > current.CapacityRemain
}

// WorkBuddyRemainingBarNames is the console Remaining column order. The last
// name is display-only and never a ranking target.
var WorkBuddyRemainingBarNames = []string{
	"Free Plan Subscription",
	"Check-in Bonus Credits",
	"Bonus Pack",
}

func workBuddyPackageByName(packages []freetier.PackageCredit, name string) (freetier.PackageCredit, bool) {
	want := strings.ToLower(strings.TrimSpace(name))
	for _, pkg := range packages {
		if strings.ToLower(strings.TrimSpace(pkg.Name)) == want {
			return pkg, true
		}
	}
	return freetier.PackageCredit{}, false
}

func workBuddyCapacityPackageByName(packages []freetier.PackageCredit, name string) (freetier.PackageCredit, bool) {
	want := strings.ToLower(strings.TrimSpace(name))
	var best freetier.PackageCredit
	found := false
	for _, pkg := range packages {
		if strings.ToLower(strings.TrimSpace(pkg.Name)) != want || !workBuddyCapacityPresent(pkg) {
			continue
		}
		if !found || workBuddyCapacityBetter(pkg, best) {
			best = pkg
			found = true
		}
	}
	return best, found
}

type workBuddyCapacityFP struct {
	present [3]bool
	remain  [3]float64
	total   [3]float64
}

func workBuddyCapacityFingerprint(o WorkBuddyObservation) (fp workBuddyCapacityFP, anyPresent bool) {
	bars := WorkBuddyConsolePackages(o)
	for i := 0; i < len(WorkBuddyRemainingBarNames) && i < len(bars); i++ {
		fp.present[i] = bars[i].CapacityPresent
		fp.remain[i] = bars[i].CapacityRemain
		fp.total[i] = bars[i].CapacityTotal
		if bars[i].CapacityPresent {
			anyPresent = true
		}
	}
	return fp, anyPresent
}

func workBuddyCapacityLooksShared(obs []WorkBuddyObservation) bool {
	if len(obs) < 2 {
		return false
	}
	var fp workBuddyCapacityFP
	fpSet := false
	anyPresent := false
	rankingDiffers := false
	var remain, total float64
	remainSet := false
	for _, o := range obs {
		if !remainSet {
			remain, total = o.Remain, o.Total
			remainSet = true
		} else if o.Remain != remain || o.Total != total {
			rankingDiffers = true
		}
		cur, present := workBuddyCapacityFingerprint(o)
		if present {
			anyPresent = true
		}
		if !fpSet {
			fp = cur
			fpSet = true
			continue
		}
		if cur != fp {
			return false
		}
	}
	return anyPresent && rankingDiffers
}

func workBuddyClearCapacityDisplay(packages []freetier.PackageCredit) []freetier.PackageCredit {
	out := cloneWorkBuddyPackages(packages)
	for i := range out {
		out[i].CapacityPresent = false
		out[i].CapacityRemain = 0
		out[i].CapacityTotal = 0
	}
	return out
}

// WorkBuddyConsolePackages returns the three remaining-bar packages in display
// order from this observation only. Remain/Total on the returned rows are
// Capacity remain/size. Ranking Remain/Total on the observation are unchanged.
// A missing Capacity meter is CapacityPresent=false with zero remain/total;
// totals are never invented from CycleCapacity. Duplicate names keep the
// largest CapacityTotal, then remain, within this observation's Packages.
func WorkBuddyConsolePackages(o WorkBuddyObservation) []freetier.PackageCredit {
	packages := cloneWorkBuddyPackages(o.Packages)
	out := make([]freetier.PackageCredit, 0, len(WorkBuddyRemainingBarNames))
	for _, name := range WorkBuddyRemainingBarNames {
		if pkg, found := workBuddyCapacityPackageByName(packages, name); found {
			remain := pkg.CapacityRemain
			total := pkg.CapacityTotal
			if math.IsNaN(remain) {
				remain = 0
			}
			if math.IsNaN(total) {
				total = 0
			}
			out = append(out, freetier.PackageCredit{
				Name:            name,
				Remain:          remain,
				Total:           total,
				ExpiresAt:       pkg.ExpiresAt,
				CapacityRemain:  remain,
				CapacityTotal:   total,
				CapacityPresent: true,
			})
			continue
		}
		out = append(out, freetier.PackageCredit{Name: name, CapacityPresent: false})
	}
	return out
}

func workBuddyRankPackageLess(a, b freetier.PackageCredit) bool {
	ap, bp := workBuddyPackagePref(a.Name), workBuddyPackagePref(b.Name)
	if ap != bp {
		return ap < bp
	}
	if !a.ExpiresAt.Equal(b.ExpiresAt) {
		return a.ExpiresAt.Before(b.ExpiresAt)
	}
	return false
}

func workBuddyRankPackage(packages []freetier.PackageCredit, now time.Time) (freetier.PackageCredit, bool) {
	var best freetier.PackageCredit
	found := false
	for _, pkg := range workBuddyQualifyingPackages(packages, now) {
		if !found || workBuddyRankPackageLess(pkg, best) {
			best = pkg
			found = true
		}
	}
	return best, found
}

func workBuddyPackageUsed(pkg freetier.PackageCredit) bool {
	return pkg.Remain > 0 && !math.IsNaN(pkg.Remain) && pkg.Total > 0 && !math.IsNaN(pkg.Total) && pkg.Remain < pkg.Total
}

func workBuddyObservationFresh(o WorkBuddyObservation, now time.Time, maxAge time.Duration) bool {
	if o.ObservedAt.IsZero() {
		return false
	}
	if maxAge <= 0 {
		maxAge = router.DefaultMaxAge
	}
	return now.Sub(o.ObservedAt) <= maxAge
}

func workBuddyRankPackageFromObservation(o WorkBuddyObservation, now time.Time, maxAge time.Duration) (freetier.PackageCredit, bool) {
	if !workBuddyObservationFresh(o, now, maxAge) {
		return freetier.PackageCredit{}, false
	}
	if len(o.Packages) > 0 {
		return workBuddyRankPackage(o.Packages, now)
	}
	pkg := freetier.PackageCredit{Name: o.PackageName, Remain: o.Remain, Total: o.Total, ExpiresAt: o.ExpiresAt}
	if o.Qualifies(now, maxAge) {
		return pkg, true
	}
	return pkg, false
}

func workBuddyRankKeyFromPackage(id string, priority int, pkg freetier.PackageCredit, eligible bool) workBuddyRankKey {
	return workBuddyRankKey{
		id:       id,
		priority: priority,
		eligible: eligible,
		used:     eligible && workBuddyPackageUsed(pkg),
		pref:     workBuddyPackagePref(pkg.Name),
		expiry:   pkg.ExpiresAt,
	}
}

func workBuddyRankLess(a, b workBuddyRankKey, preferUsed bool) bool {
	if a.eligible != b.eligible {
		return a.eligible
	}
	if a.eligible {
		if preferUsed && a.used != b.used {
			return a.used
		}
		if a.pref != b.pref {
			return a.pref < b.pref
		}
		if !a.expiry.Equal(b.expiry) {
			if a.expiry.IsZero() {
				return false
			}
			if b.expiry.IsZero() {
				return true
			}
			return a.expiry.Before(b.expiry)
		}
	}
	if a.priority != b.priority {
		return a.priority > b.priority
	}
	return a.id < b.id
}

func workBuddyFillFirstInteger(eligibleOrder int, eligible bool) int {
	if !eligible || eligibleOrder <= 0 {
		return 0
	}
	to := router.FillFirstPriorityBase - (eligibleOrder - 1)
	if to < 1 {
		return 1
	}
	return to
}

// RankWorkBuddyObservations orders WorkBuddy Global rows for display, next-pick, and
// fill-first integers: eligible before exhausted; used before unused when preferUsed;
// Free Plan Subscription before Check-in Bonus Credits; earliest remaining expiry;
// host priority descending; stable auth ID.
func RankWorkBuddyObservations(obs []WorkBuddyObservation, now time.Time, maxAge time.Duration, preferUsed bool) []WorkBuddyRankedAccount {
	now = now.UTC()
	type scored struct {
		obs   WorkBuddyObservation
		key   workBuddyRankKey
		index int
	}
	rows := make([]scored, 0, len(obs))
	for i, observation := range obs {
		if strings.TrimSpace(observation.AuthID) == "" {
			continue
		}
		observation.Packages = cloneWorkBuddyPackages(observation.Packages)
		pkg, eligible := workBuddyRankPackageFromObservation(observation, now, maxAge)
		if !eligible {
			pkg = freetier.PackageCredit{Name: observation.PackageName, Remain: observation.Remain, Total: observation.Total, ExpiresAt: observation.ExpiresAt}
			if len(observation.Packages) > 0 {
				if fallback, _ := workBuddyDisplayPackage(observation.Packages, now); fallback.Name != "" {
					pkg = fallback
				}
			}
		} else {
			observation.PackageName = pkg.Name
			observation.Remain = pkg.Remain
			observation.Total = pkg.Total
			observation.ExpiresAt = pkg.ExpiresAt
			observation.Eligible = true
		}
		rows = append(rows, scored{
			obs:   observation,
			key:   workBuddyRankKeyFromPackage(observation.AuthID, observation.Priority, pkg, eligible),
			index: i,
		})
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if workBuddyRankLess(rows[i].key, rows[j].key, preferUsed) {
			return true
		}
		if workBuddyRankLess(rows[j].key, rows[i].key, preferUsed) {
			return false
		}
		return rows[i].index < rows[j].index
	})
	rankedObs := make([]WorkBuddyObservation, len(rows))
	for i, row := range rows {
		rankedObs[i] = row.obs
	}
	hideSharedCapacity := workBuddyCapacityLooksShared(rankedObs)
	out := make([]WorkBuddyRankedAccount, len(rows))
	eligibleOrder := 0
	for i, row := range rows {
		obs := row.obs
		if hideSharedCapacity {
			obs.Packages = workBuddyClearCapacityDisplay(obs.Packages)
		}
		assigned := WorkBuddyRankedAccount{
			Observation:       obs,
			Eligible:          row.key.eligible,
			Used:              row.key.used,
			FillFirstAssigned: true,
		}
		if row.key.eligible {
			eligibleOrder++
			assigned.FillFirstOrder = eligibleOrder
			assigned.FillFirst = workBuddyFillFirstInteger(eligibleOrder, true)
		}
		out[i] = assigned
	}
	return out
}
