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
		if workBuddyTargetPackage(pkg.Name) && pkg.Remain > 0 && !math.IsNaN(pkg.Remain) && !math.IsInf(pkg.Remain, 0) && !pkg.ExpiresAt.IsZero() && pkg.ExpiresAt.After(now) {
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

// WorkBuddyRemainingBarNames is the console Remaining column order. All three
// names are also accepted ranking targets.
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

func finiteRemainTotal(remain, total float64) (float64, float64) {
	if math.IsNaN(remain) {
		remain = 0
	}
	if math.IsNaN(total) {
		total = 0
	}
	return remain, total
}

// workBuddySumNamedPackage SUMs display remain/total of every same-name row in this
// observation. Present only when every same-name row is display-present, including
// verified 0. If the name exists but any row is incomplete, or none are
// display-present, Remaining is unknown. Ranking Remain/Total are not summed.
func workBuddySumNamedPackage(packages []freetier.PackageCredit, name string) (freetier.PackageCredit, bool) {
	want := strings.ToLower(strings.TrimSpace(name))
	var remain, total float64
	var expiresAt time.Time
	found := false
	incomplete := false
	presentCount := 0
	for _, pkg := range packages {
		if strings.ToLower(strings.TrimSpace(pkg.Name)) != want {
			continue
		}
		found = true
		if !pkg.DisplayPresent {
			incomplete = true
			continue
		}
		presentCount++
		rowRemain, rowTotal := finiteRemainTotal(pkg.DisplayRemain, pkg.DisplayTotal)
		remain += rowRemain
		total += rowTotal
		if !pkg.ExpiresAt.IsZero() && (expiresAt.IsZero() || pkg.ExpiresAt.Before(expiresAt)) {
			expiresAt = pkg.ExpiresAt
		}
	}
	if !found || incomplete || presentCount == 0 {
		return freetier.PackageCredit{}, false
	}
	return freetier.PackageCredit{
		Name:            name,
		Remain:          remain,
		Total:           total,
		ExpiresAt:       expiresAt,
		CapacityRemain:  remain,
		CapacityTotal:   total,
		CapacityPresent: true,
		DisplayRemain:   remain,
		DisplayTotal:    total,
		DisplayPresent:  true,
	}, true
}

// WorkBuddyConsolePackages returns the three remaining-bar packages in display
// order from this observation only. Remain/Total on the returned rows are the
// SUM of display remain/total across every same-name PackageCredit. Display
// numbers reuse packageRemainUsed after the selected pair is complete: Cycle
// when explicit CycleCapacitySize > 0 and CycleCapacityRemain is present, else
// Capacity when CycleCapacitySize is missing or <= 0. Incomplete cycle stay
// unknown even if Capacity exists. Ranking Remain/Total on the observation stay
// per-row packageRemainUsed and are unchanged. A missing name, an incomplete
// same-name row, or no display-present rows is CapacityPresent=false with zero
// remain/total.
func WorkBuddyConsolePackages(o WorkBuddyObservation) []freetier.PackageCredit {
	packages := cloneWorkBuddyPackages(o.Packages)
	out := make([]freetier.PackageCredit, 0, len(WorkBuddyRemainingBarNames))
	for _, name := range WorkBuddyRemainingBarNames {
		if pkg, found := workBuddySumNamedPackage(packages, name); found {
			out = append(out, pkg)
			continue
		}
		out = append(out, freetier.PackageCredit{Name: name, CapacityPresent: false})
	}
	return out
}

func workBuddyRankPackageLess(a, b freetier.PackageCredit, preferUsed bool) bool {
	if !a.ExpiresAt.Equal(b.ExpiresAt) {
		return a.ExpiresAt.Before(b.ExpiresAt)
	}
	if preferUsed {
		if au, bu := workBuddyPackageUsed(a), workBuddyPackageUsed(b); au != bu {
			return au
		}
	}
	if ap, bp := workBuddyPackagePref(a.Name), workBuddyPackagePref(b.Name); ap != bp {
		return ap < bp
	}
	if workBuddyNumericLess(a.Remain, b.Remain) {
		return true
	}
	if workBuddyNumericLess(b.Remain, a.Remain) {
		return false
	}
	return workBuddyNumericLess(a.Total, b.Total)
}

// workBuddyNumericLess orders numbers ascending with NaN after all non-NaN values.
func workBuddyNumericLess(a, b float64) bool {
	if math.IsNaN(a) {
		return false
	}
	if math.IsNaN(b) {
		return true
	}
	return a < b
}

func workBuddyRankPackage(packages []freetier.PackageCredit, now time.Time, preferUsed bool) (freetier.PackageCredit, bool) {
	var best freetier.PackageCredit
	found := false
	for _, pkg := range workBuddyQualifyingPackages(packages, now) {
		if !found || workBuddyRankPackageLess(pkg, best, preferUsed) {
			best = pkg
			found = true
		}
	}
	if found {
		best.Name = WorkBuddyRemainingBarNames[workBuddyPackagePref(best.Name)]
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

func workBuddyRankPackageFromObservation(o WorkBuddyObservation, now time.Time, maxAge time.Duration, preferUsed bool) (freetier.PackageCredit, bool) {
	if !workBuddyThisCycleSuccess(o) {
		return freetier.PackageCredit{}, false
	}
	if !workBuddyObservationFresh(o, now, maxAge) {
		return freetier.PackageCredit{}, false
	}
	if len(o.Packages) > 0 {
		return workBuddyRankPackage(o.Packages, now, preferUsed)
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
		if !a.expiry.Equal(b.expiry) {
			if a.expiry.IsZero() {
				return false
			}
			if b.expiry.IsZero() {
				return true
			}
			return a.expiry.Before(b.expiry)
		}
		if preferUsed && a.used != b.used {
			return a.used
		}
		if a.pref != b.pref {
			return a.pref < b.pref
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
// fill-first integers: eligible before exhausted; earliest remaining expiry across
// Free Plan Subscription, Check-in Bonus Credits, and Bonus Pack; used before unused
// when preferUsed; Free Plan Subscription then Check-in Bonus Credits then Bonus Pack
// at equal expiry; host priority descending; stable auth ID.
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
		pkg, eligible := workBuddyRankPackageFromObservation(observation, now, maxAge, preferUsed)
		if !eligible {
			pkg = freetier.PackageCredit{Name: observation.PackageName, Remain: observation.Remain, Total: observation.Total, ExpiresAt: observation.ExpiresAt}
			if len(observation.Packages) > 0 {
				if fallback, _ := workBuddyDisplayPackage(observation.Packages, now, preferUsed); fallback.Name != "" {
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
	out := make([]WorkBuddyRankedAccount, len(rows))
	eligibleOrder := 0
	for i, row := range rows {
		assigned := WorkBuddyRankedAccount{
			Observation:       row.obs,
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
