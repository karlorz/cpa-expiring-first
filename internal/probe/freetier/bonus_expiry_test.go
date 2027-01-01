package freetier

import (
	"testing"
	"time"
)

func TestBonusPackageParserBoundaries(t *testing.T) {
	expiry := "2027-01-05 12:00:00"
	for _, tc := range []struct {
		name          string
		row           map[string]any
		remain        float64
		unknownExpiry bool
	}{
		{"missing cycle remain", map[string]any{"CycleCapacitySize": 25, "CapacitySize": 100, "CapacityRemain": 90}, 0, false},
		{"null cycle remain", map[string]any{"CycleCapacitySize": 25, "CycleCapacityRemain": nil, "CapacitySize": 100, "CapacityRemain": 90}, 0, false},
		{"zero cycle remain", map[string]any{"CycleCapacitySize": 25, "CycleCapacityRemain": 0, "CapacitySize": 100, "CapacityRemain": 90}, 0, false},
		{"invalid expiry", map[string]any{"CapacitySize": 100, "CapacityRemain": 50, "CycleEndTime": "unsupported"}, 50, true},
		{"positive cycle", map[string]any{"CycleCapacitySize": 25, "CycleCapacityRemain": 5, "CapacitySize": 100, "CapacityRemain": 90}, 5, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.row["PackageName"] = "Bonus Pack"
			if _, ok := tc.row["CycleEndTime"]; !ok {
				tc.row["CycleEndTime"] = expiry
			}
			pkgs, err := parseGlobalPackagesBody(expiryTestBody(t, []map[string]any{tc.row}))
			if err != nil || len(pkgs) != 1 {
				t.Fatalf("packages=%+v err=%v", pkgs, err)
			}
			if pkgs[0].Remain != tc.remain || pkgs[0].ExpiresAt.IsZero() != tc.unknownExpiry {
				t.Fatalf("package=%+v", pkgs[0])
			}
			if !tc.unknownExpiry && !pkgs[0].ExpiresAt.Equal(time.Date(2027, 1, 5, 4, 0, 0, 0, time.UTC)) {
				t.Fatalf("expiry=%s", pkgs[0].ExpiresAt)
			}
		})
	}
	for _, n := range []int{99, 100} {
		rows := make([]map[string]any, n)
		for i := range rows {
			rows[i] = map[string]any{"PackageName": "Bonus Pack", "CapacitySize": 100, "CapacityRemain": 50, "CycleEndTime": expiry}
		}
		pkgs, err := parseGlobalPackagesBody(expiryTestBody(t, rows))
		if n == 99 && (err != nil || len(pkgs) != 99) {
			t.Fatalf("99 Bonus rows len=%d err=%v", len(pkgs), err)
		}
		if n == 100 && (err == nil || pkgs != nil) {
			t.Fatalf("100 Bonus rows len=%d err=%v", len(pkgs), err)
		}
	}
}
