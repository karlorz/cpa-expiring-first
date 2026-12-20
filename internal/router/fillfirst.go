package router

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Fill-first pin kinds stored in fill_first_pins.
const (
	FillFirstPinKindPlan = "plan"
	FillFirstPinKindAuth = "auth"
)

// FillFirstPin is one operator pin: a plan type that expands to matching credentials, or one
// exact credential id. List order becomes fill-first 100, 99, …
type FillFirstPin struct {
	Kind string `yaml:"kind" json:"kind"`
	ID   string `yaml:"id" json:"id"`
}

func cloneFillFirstPins(pins []FillFirstPin) []FillFirstPin {
	if len(pins) == 0 {
		return nil
	}
	out := make([]FillFirstPin, len(pins))
	copy(out, pins)
	return out
}

// ParseFillFirstPins validates and deduplicates a pin list from YAML or a management POST.
func ParseFillFirstPins(pins []FillFirstPin) ([]FillFirstPin, error) {
	return normalizeFillFirstPins(pins)
}

func normalizeFillFirstPins(pins []FillFirstPin) ([]FillFirstPin, error) {
	if len(pins) == 0 {
		return nil, nil
	}
	seen := make(map[FillFirstPin]struct{}, len(pins))
	out := make([]FillFirstPin, 0, len(pins))
	for index, pin := range pins {
		kind := strings.ToLower(strings.TrimSpace(pin.Kind))
		id := strings.TrimSpace(pin.ID)
		if kind == "" && id == "" {
			continue
		}
		if kind != FillFirstPinKindPlan && kind != FillFirstPinKindAuth {
			return nil, fmt.Errorf("fill_first_pins[%d] kind must be plan or auth", index)
		}
		if id == "" {
			return nil, fmt.Errorf("fill_first_pins[%d] needs an id", index)
		}
		if kind == FillFirstPinKindPlan {
			id = strings.ToLower(id)
		}
		entry := FillFirstPin{Kind: kind, ID: id}
		if _, okSeen := seen[entry]; okSeen {
			continue
		}
		seen[entry] = struct{}{}
		out = append(out, entry)
	}
	return out, nil
}

// ApplyFillFirstPins assigns fill-first integers after weekly-soonest ranking. Pinned accounts
// take 100, 99, … in pin-list order, including exhausted accounts. Remaining eligible accounts
// take the next integers in weekly-soonest order. Exhausted unpinned accounts stay 0. An empty
// pin list leaves rows unchanged so AssignPriorityWrites keeps current weekly-soonest integers.
func ApplyFillFirstPins(rows []CandidateRank, pins []FillFirstPin, planType func(authID string) string) []CandidateRank {
	if len(rows) == 0 || len(pins) == 0 {
		return rows
	}
	if planType == nil {
		planType = func(string) string { return "" }
	}
	pinnedIDs := expandFillFirstPins(pins, rows, planType)
	if len(pinnedIDs) == 0 {
		return rows
	}
	pinnedAt := make(map[string]int, len(pinnedIDs))
	for index, id := range pinnedIDs {
		pinnedAt[id] = index
	}
	next := FillFirstPriorityBase
	assign := func(i int) {
		rows[i].Pinned = true
		rows[i].FillFirst = next
		next--
		if next < 1 {
			next = 1
		}
	}
	for _, id := range pinnedIDs {
		for i := range rows {
			if rows[i].AuthID == id {
				assign(i)
				break
			}
		}
	}
	for i := range rows {
		if rows[i].Pinned || rows[i].Order <= 0 {
			continue
		}
		rows[i].FillFirst = next
		next--
		if next < 1 {
			next = 1
		}
	}
	return rows
}

func expandFillFirstPins(pins []FillFirstPin, rows []CandidateRank, planType func(authID string) string) []string {
	seen := make(map[string]struct{}, len(rows))
	out := make([]string, 0, len(rows))
	appendID := func(id string) {
		if id == "" {
			return
		}
		if _, okSeen := seen[id]; okSeen {
			return
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	known := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		known[row.AuthID] = struct{}{}
	}
	for _, pin := range pins {
		switch pin.Kind {
		case FillFirstPinKindAuth:
			if _, ok := known[pin.ID]; ok {
				appendID(pin.ID)
			}
		case FillFirstPinKindPlan:
			for _, row := range rows {
				if MatchesPlan(row.AuthID, planType(row.AuthID), pin.ID) {
					appendID(row.AuthID)
				}
			}
		}
	}
	return out
}

// MatchesPlan reports that a credential belongs to a plan pin, from host plan_type or from a
// filename suffix such as team.json or karl-plus.json.
func MatchesPlan(authID, planType, planID string) bool {
	planID = strings.ToLower(strings.TrimSpace(planID))
	if planID == "" {
		return false
	}
	if strings.ToLower(strings.TrimSpace(planType)) == planID {
		return true
	}
	stem := credentialStem(authID)
	if stem == planID {
		return true
	}
	return strings.HasSuffix(stem, "-"+planID) || strings.HasSuffix(stem, "_"+planID)
}

func credentialStem(authID string) string {
	base := strings.ToLower(strings.TrimSpace(filepath.Base(authID)))
	base = strings.TrimSuffix(base, ".json")
	return base
}
