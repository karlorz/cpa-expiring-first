package freetier

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/karlorz/cpa-expiring-first/internal/probe/host"
)

func expiryTestBody(t *testing.T, accounts []map[string]any) []byte {
	t.Helper()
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

func TestGlobalPersonalPackagesUsesFixedGlobalMeter(t *testing.T) {
	now := time.Date(2026, 12, 29, 3, 0, 0, 0, time.UTC)
	body := expiryTestBody(t, []map[string]any{
		{"PackageName": "Free Plan Subscription", "CapacitySize": 500, "CapacityRemain": 125, "CycleCapacitySize": 500, "CycleCapacityRemain": 125, "CycleEndTime": "2027-01-05 12:00:00"},
		{"PackageName": "Check-in Bonus Credits", "CapacitySize": 100, "CapacityRemain": 40, "CycleEndTime": "2027-01-03 08:00:00"},
	})
	stub := &stubHTTP{serve: func(req host.HTTPRequest) (host.HTTPResponse, error) {
		if req.Method != http.MethodPost || req.URL != "https://www.workbuddy.ai/billing/meter/get-user-resource" {
			t.Fatalf("unexpected request %s %s", req.Method, req.URL)
		}
		if got := req.Headers["X-Domain"][0]; got != "www.workbuddy.ai" {
			t.Fatalf("X-Domain = %q", got)
		}
		if !strings.HasPrefix(req.Headers["Authorization"][0], "Bearer tok") {
			t.Fatal("missing bearer token")
		}
		return host.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
	}}
	pkgs, errFetch := NewProber(stub, fixedClock{now: now}).GlobalPersonalPackages(context.Background(), ProbeRequest{
		Provider:    "freetier",
		AccessToken: "tok",
		UID:         "u-1",
		Domain:      "www.workbuddy.ai",
	})
	if errFetch != nil {
		t.Fatal(errFetch)
	}
	if len(pkgs) != 2 || pkgs[0].Remain != 125 || pkgs[0].Total != 500 || pkgs[1].Remain != 40 || pkgs[1].Total != 100 {
		t.Fatalf("packages = %+v", pkgs)
	}
	wantExp := time.Date(2027, 1, 5, 4, 0, 0, 0, time.UTC) // 12:00 CST = 04:00 UTC
	if !pkgs[0].ExpiresAt.Equal(wantExp) {
		t.Fatalf("ExpiresAt = %s, want %s", pkgs[0].ExpiresAt, wantExp)
	}
	if len(stub.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(stub.calls))
	}
}

func TestGlobalPersonalPackagesNeverProbesCNUnknownOrTokenless(t *testing.T) {
	for _, tc := range []struct {
		name string
		req  ProbeRequest
	}{
		{"missing token", ProbeRequest{Provider: "freetier", Domain: "www.workbuddy.ai"}},
		{"cn provider", ProbeRequest{Provider: "workbuddycn", AccessToken: "tok"}},
		{"codebuddy vendor provider", ProbeRequest{Provider: "codebuddy", AccessToken: "tok"}},
		{"cn domain", ProbeRequest{Provider: "workbuddyglobal", AccessToken: "tok", Domain: "www.workbuddy.cn"}},
		{"codebuddy domain", ProbeRequest{Provider: "workbuddyglobal", AccessToken: "tok", Domain: "api.codebuddy.cn"}},
	} {
		stub := &stubHTTP{serve: func(req host.HTTPRequest) (host.HTTPResponse, error) {
			t.Fatalf("unexpected HTTP call to %s", req.URL)
			return host.HTTPResponse{}, nil
		}}
		pkgs, errFetch := NewProber(stub, nil).GlobalPersonalPackages(context.Background(), tc.req)
		if errFetch == nil || pkgs != nil {
			t.Fatalf("%s: pkgs=%v err=%v, want error and nil", tc.name, pkgs, errFetch)
		}
		if len(stub.calls) != 0 {
			t.Fatalf("%s: made %d HTTP calls, want 0", tc.name, len(stub.calls))
		}
	}
}

func TestGlobalPersonalPackagesNeverUsesEnterpriseFallback(t *testing.T) {
	body := expiryTestBody(t, []map[string]any{})
	stub := &stubHTTP{serve: func(req host.HTTPRequest) (host.HTTPResponse, error) {
		if strings.Contains(req.URL, "enterprise") {
			t.Fatalf("enterprise endpoint must not be called: %s", req.URL)
		}
		return host.HTTPResponse{StatusCode: http.StatusOK, Body: body}, nil
	}}
	pkgs, errFetch := NewProber(stub, nil).GlobalPersonalPackages(context.Background(), ProbeRequest{
		Provider:     "workbuddyglobal",
		AccessToken:  "tok",
		EnterpriseID: "ent-1",
	})
	if errFetch != nil || pkgs == nil || len(pkgs) != 0 {
		t.Fatalf("empty personal list must be a valid noneligible observation: pkgs=%v err=%v", pkgs, errFetch)
	}
	if len(stub.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(stub.calls))
	}
}

func TestGlobalPersonalPackagesRetriesOnly404AndGlobalHosts(t *testing.T) {
	okBody := expiryTestBody(t, []map[string]any{
		{"PackageName": "Check-in Bonus Credits", "CapacitySize": 50, "CapacityRemain": 10},
	})
	stub := &stubHTTP{serve: func(req host.HTTPRequest) (host.HTTPResponse, error) {
		if strings.HasPrefix(req.URL, "https://www.workbuddy.ai/v2/billing/meter/get-user-resource") {
			return host.HTTPResponse{StatusCode: http.StatusOK, Body: okBody}, nil
		}
		return host.HTTPResponse{StatusCode: http.StatusNotFound}, nil
	}}
	pkgs, errFetch := NewProber(stub, nil).GlobalPersonalPackages(context.Background(), ProbeRequest{
		Provider:    "workbuddyglobal",
		AccessToken: "tok",
		Domain:      "https://www.workbuddy.cn", // rejected before any call
	})
	if errFetch == nil {
		t.Fatal("CN domain must fail even though global fallback would succeed")
	}
	if len(stub.calls) != 0 {
		t.Fatal("CN domain sent traffic")
	}

	stub2 := &stubHTTP{serve: func(req host.HTTPRequest) (host.HTTPResponse, error) {
		if strings.HasPrefix(req.URL, "https://www.workbuddy.ai/v2/billing/meter/get-user-resource") {
			return host.HTTPResponse{StatusCode: http.StatusOK, Body: okBody}, nil
		}
		if req.URL != "https://www.workbuddy.ai/billing/meter/get-user-resource" {
			t.Fatalf("non-global URL requested: %s", req.URL)
		}
		return host.HTTPResponse{StatusCode: http.StatusNotFound}, nil
	}}
	pkgs, errFetch = NewProber(stub2, nil).GlobalPersonalPackages(context.Background(), ProbeRequest{AccessToken: "tok"})
	if errFetch != nil || len(pkgs) != 1 || len(stub2.calls) != 2 {
		t.Fatalf("v2 fallback failed: pkgs=%v err=%v calls=%d", pkgs, errFetch, len(stub2.calls))
	}

	stub403 := &stubHTTP{serve: func(req host.HTTPRequest) (host.HTTPResponse, error) {
		return host.HTTPResponse{StatusCode: http.StatusForbidden, Body: []byte(`{"code":11140}`)}, nil
	}}
	if _, errForbidden := NewProber(stub403, nil).GlobalPersonalPackages(context.Background(), ProbeRequest{AccessToken: "tok"}); errForbidden == nil || len(stub403.calls) != 1 {
		t.Fatalf("403 must fail without retry: err=%v calls=%d", errForbidden, len(stub403.calls))
	}

	stubErr := &stubHTTP{serve: func(req host.HTTPRequest) (host.HTTPResponse, error) {
		return host.HTTPResponse{}, errors.New("offline")
	}}
	if _, errOffline := NewProber(stubErr, nil).GlobalPersonalPackages(context.Background(), ProbeRequest{AccessToken: "tok"}); errOffline == nil || len(stubErr.calls) != 1 {
		t.Fatalf("transport error must fail without retry: err=%v calls=%d", errOffline, len(stubErr.calls))
	}
}

func TestParseGlobalPackagesBodyRejectsMalformedStructure(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{"empty object", `{}`},
		{"null root", `null`},
		{"array root", `[]`},
		{"not json", `not-json`},
		{"code without data", `{"code":0}`},
		{"null data", `{"code":0,"data":null}`},
		{"empty data", `{"code":0,"data":{}}`},
		{"null response", `{"code":0,"data":{"Response":null}}`},
		{"missing data obj", `{"code":0,"data":{"Response":{}}}`},
		{"null Data", `{"code":0,"data":{"Response":{"Data":null}}}`},
		{"missing Accounts", `{"code":0,"data":{"Response":{"Data":{}}}}`},
		{"null Accounts", `{"code":0,"data":{"Response":{"Data":{"Accounts":null}}}}`},
		{"object Accounts", `{"code":0,"data":{"Response":{"Data":{"Accounts":{}}}}}`},
		{"nonzero code", `{"code":10001,"msg":"fail","data":{"Response":{"Data":{"Accounts":[]}}}}`},
		{"string code", `{"code":"0","data":{"Response":{"Data":{"Accounts":[]}}}}`},
		{"null code", `{"code":null,"data":{"Response":{"Data":{"Accounts":[]}}}}`},
		{"null account", `{"code":0,"data":{"Response":{"Data":{"Accounts":[null]}}}}`},
		{"empty account", `{"code":0,"data":{"Response":{"Data":{"Accounts":[{}]}}}}`},
		{"partial page", `{"code":0,"data":{"Response":{"Data":{"TotalCount":2,"Accounts":[{"PackageName":"Free Plan Subscription"}]}}}}`},
		{"invalid capacity", `{"code":0,"data":{"Response":{"Data":{"Accounts":[{"PackageName":"Free Plan Subscription","CycleCapacitySize":100,"CycleCapacityRemain":100,"CycleCapacityUsed":150}]}}}}`},
	} {
		pkgs, errParse := parseGlobalPackagesBody([]byte(tc.body))
		if errParse == nil || pkgs != nil {
			t.Errorf("%s: pkgs=%v err=%v, want error and nil", tc.name, pkgs, errParse)
		}
	}
	empty, errEmpty := parseGlobalPackagesBody([]byte(`{"code":0,"data":{"Response":{"Data":{"Accounts":[]}}}}`))
	if errEmpty != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("explicit empty Accounts array: pkgs=%v err=%v, want non-nil empty slice", empty, errEmpty)
	}
}

func TestParseGlobalPackagesBodyFailsClosedAtFullPage(t *testing.T) {
	makeAccounts := func(n int) []map[string]any {
		out := make([]map[string]any, 0, n)
		for i := 0; i < n; i++ {
			out = append(out, map[string]any{
				"PackageName":    "Free Plan Subscription",
				"CapacitySize":   100,
				"CapacityRemain": 50,
				"CycleEndTime":   fmt.Sprintf("2027-01-%02d 00:00:00", (i%28)+1),
			})
		}
		return out
	}
	if pkgs, errParse := parseGlobalPackagesBody(expiryTestBody(t, makeAccounts(99))); errParse != nil || len(pkgs) != 99 {
		t.Fatalf("99 accounts must parse: len=%d err=%v", len(pkgs), errParse)
	}
	for _, n := range []int{100, 105} {
		pkgs, errParse := parseGlobalPackagesBody(expiryTestBody(t, makeAccounts(n)))
		if errParse == nil || pkgs != nil {
			t.Fatalf("%d accounts: len=%d err=%v, want fail-closed error and no partial packages", n, len(pkgs), errParse)
		}
	}
}

func TestParseGlobalPackagesBodyHandlesMissingExpiryAndClamps(t *testing.T) {
	body := `{"code":0,"data":{"Response":{"Data":{"Accounts":[` +
		`{"PackageName":" Check-in Bonus Credits ","CycleCapacitySize":100,"CycleCapacityRemain":150,"CycleEndTime":"bad-date"},` +
		`{"PackageName":"Bonus Pack","CapacitySize":100,"CapacityRemain":80,"CycleEndTime":"2027-01-01 00:00:00"}` +
		`]}}}}`
	pkgs, errParse := parseGlobalPackagesBody([]byte(body))
	if errParse != nil || len(pkgs) != 2 {
		t.Fatalf("pkgs=%v err=%v", pkgs, errParse)
	}
	if pkgs[0].Name != "Check-in Bonus Credits" || pkgs[0].Remain != 100 || pkgs[0].Total != 100 || pkgs[0].CapacityPresent || !pkgs[0].ExpiresAt.IsZero() {
		t.Fatalf("pkg[0] = %+v, want trimmed name, clamped ranking remain 100, no Capacity display, zero expiry", pkgs[0])
	}
	if pkgs[1].Remain != 80 || pkgs[1].Total != 100 || pkgs[1].CapacityRemain != 80 || pkgs[1].CapacityTotal != 100 || !pkgs[1].CapacityPresent {
		t.Fatalf("pkg[1] = %+v, want Bonus Pack ranking and display 80/100", pkgs[1])
	}
}

func TestParseGlobalPackagesBodyKeepsCycleRankingAndCapacityDisplay(t *testing.T) {
	body := expiryTestBody(t, []map[string]any{
		{
			"PackageName": "Free Plan Subscription", "CycleCapacitySize": 25, "CycleCapacityRemain": 0, "CycleCapacityUsed": 25,
			"CapacitySize": 100, "CapacityRemain": 79, "CycleEndTime": "2027-01-05 12:00:00",
		},
		{
			"PackageName": "Check-in Bonus Credits", "CycleCapacitySize": 25, "CycleCapacityRemain": 0, "CycleCapacityUsed": 25,
			"CapacitySize": 425, "CapacityRemain": 45, "CycleEndTime": "2027-01-05 12:00:00",
		},
		{
			"PackageName": "Bonus Pack", "CycleCapacitySize": 30, "CycleCapacityRemain": 0, "CycleCapacityUsed": 30,
			"CapacitySize": 480, "CapacityRemain": 450, "CycleEndTime": "2027-01-05 12:00:00",
		},
	})
	pkgs, errParse := parseGlobalPackagesBody(body)
	if errParse != nil {
		t.Fatal(errParse)
	}
	if len(pkgs) != 3 {
		t.Fatalf("packages = %+v", pkgs)
	}
	if pkgs[0].Remain != 0 || pkgs[0].Total != 25 {
		t.Fatalf("FPS ranking = %+v, want CycleCapacity 0/25", pkgs[0])
	}
	if pkgs[0].CapacityRemain != 79 || pkgs[0].CapacityTotal != 100 || !pkgs[0].CapacityPresent {
		t.Fatalf("FPS Capacity meter = %+v, want Capacity 79/100", pkgs[0])
	}
	if !pkgs[0].DisplayPresent || pkgs[0].DisplayRemain != 0 || pkgs[0].DisplayTotal != 25 {
		t.Fatalf("FPS Remaining display = %+v, want Cycle 0/25 present", pkgs[0])
	}
	if pkgs[1].Remain != 0 || pkgs[1].Total != 25 || pkgs[1].CapacityRemain != 45 || pkgs[1].CapacityTotal != 425 {
		t.Fatalf("Check-in = %+v, want ranking 0/25 display 45/425", pkgs[1])
	}
	if pkgs[2].Remain != 0 || pkgs[2].Total != 30 || pkgs[2].CapacityRemain != 450 || pkgs[2].CapacityTotal != 480 {
		t.Fatalf("Bonus Pack = %+v, want ranking 0/30 display 450/480", pkgs[2])
	}
}

func TestParseGlobalPackagesBodyCapacityMissingNullVsExplicitZero(t *testing.T) {
	omittedRemain := expiryTestBody(t, []map[string]any{
		{"PackageName": "Free Plan Subscription", "CapacitySize": 100, "CycleCapacitySize": 25, "CycleCapacityRemain": 10, "CycleEndTime": "2027-01-05 12:00:00"},
	})
	pkgs, errParse := parseGlobalPackagesBody(omittedRemain)
	if errParse != nil || len(pkgs) != 1 {
		t.Fatalf("omitted remain: pkgs=%v err=%v", pkgs, errParse)
	}
	if pkgs[0].CapacityPresent || pkgs[0].CapacityRemain != 0 || pkgs[0].CapacityTotal != 0 {
		t.Fatalf("omitted CapacityRemain = %+v, want present=false not 0/100", pkgs[0])
	}
	if pkgs[0].Remain != 10 || pkgs[0].Total != 25 {
		t.Fatalf("omitted remain ranking = %+v, want CycleCapacity 10/25", pkgs[0])
	}

	nullRemain := []byte(`{"code":0,"data":{"Response":{"Data":{"Accounts":[{"PackageName":"Free Plan Subscription","CapacitySize":100,"CapacityRemain":null}]}}}}`)
	pkgs, errParse = parseGlobalPackagesBody(nullRemain)
	if errParse != nil || len(pkgs) != 1 || pkgs[0].CapacityPresent {
		t.Fatalf("null CapacityRemain = %+v err=%v, want present=false", pkgs, errParse)
	}

	nullSize := []byte(`{"code":0,"data":{"Response":{"Data":{"Accounts":[{"PackageName":"Free Plan Subscription","CapacitySize":null,"CapacityRemain":0}]}}}}`)
	pkgs, errParse = parseGlobalPackagesBody(nullSize)
	if errParse != nil || len(pkgs) != 1 || pkgs[0].CapacityPresent {
		t.Fatalf("null CapacitySize = %+v err=%v, want present=false", pkgs, errParse)
	}

	explicitZero := expiryTestBody(t, []map[string]any{
		{"PackageName": "Free Plan Subscription", "CapacitySize": 100, "CapacityRemain": 0},
	})
	pkgs, errParse = parseGlobalPackagesBody(explicitZero)
	if errParse != nil || len(pkgs) != 1 {
		t.Fatalf("explicit 0: pkgs=%v err=%v", pkgs, errParse)
	}
	if !pkgs[0].CapacityPresent || pkgs[0].CapacityRemain != 0 || pkgs[0].CapacityTotal != 100 {
		t.Fatalf("explicit CapacityRemain 0 = %+v, want present 0/100", pkgs[0])
	}
}

func TestParseGlobalPackagesBodyCycleCapacityOnlyIsNotSupplied(t *testing.T) {
	body := expiryTestBody(t, []map[string]any{
		{"PackageName": "Free Plan Subscription", "CycleCapacitySize": 25, "CycleCapacityRemain": 0, "CycleCapacityUsed": 25},
		{"PackageName": "Bonus Pack", "CycleCapacitySize": 30, "CycleCapacityRemain": 0},
	})
	pkgs, errParse := parseGlobalPackagesBody(body)
	if errParse != nil || len(pkgs) != 2 {
		t.Fatalf("pkgs=%v err=%v", pkgs, errParse)
	}
	if pkgs[0].Remain != 0 || pkgs[0].Total != 25 {
		t.Fatalf("CycleCapacity-only FPS ranking = %+v, want 0/25", pkgs[0])
	}
	if pkgs[0].CapacityPresent || pkgs[0].CapacityRemain != 0 || pkgs[0].CapacityTotal != 0 {
		t.Fatalf("CycleCapacity-only FPS Capacity meter = %+v, want CapacityPresent=false", pkgs[0])
	}
	if !pkgs[0].DisplayPresent || pkgs[0].DisplayRemain != 0 || pkgs[0].DisplayTotal != 25 {
		t.Fatalf("CycleCapacity-only FPS Remaining display = %+v, want 0/25 present", pkgs[0])
	}
	if pkgs[1].CapacityPresent || pkgs[1].CapacityRemain != 0 || pkgs[1].CapacityTotal != 0 {
		t.Fatalf("CycleCapacity-only Bonus Pack Capacity meter = %+v, want CapacityPresent=false", pkgs[1])
	}
	if !pkgs[1].DisplayPresent || pkgs[1].DisplayRemain != 0 || pkgs[1].DisplayTotal != 30 {
		t.Fatalf("CycleCapacity-only Bonus Pack Remaining display = %+v, want 0/30 present", pkgs[1])
	}
}

func TestParseGlobalPackagesBodyDisplayPresenceReproAAndB(t *testing.T) {
	sizeOnly := expiryTestBody(t, []map[string]any{
		{"PackageName": "Bonus Pack", "CapacitySize": 100},
	})
	pkgs, errParse := parseGlobalPackagesBody(sizeOnly)
	if errParse != nil || len(pkgs) != 1 {
		t.Fatalf("Repro A size-only: pkgs=%v err=%v", pkgs, errParse)
	}
	if pkgs[0].DisplayPresent || pkgs[0].DisplayRemain != 0 || pkgs[0].DisplayTotal != 0 {
		t.Fatalf("Repro A CapacitySize-only = %+v, want Remaining Not supplied not 0/100", pkgs[0])
	}
	if pkgs[0].Remain != 0 || pkgs[0].Total != 100 {
		t.Fatalf("Repro A ranking = %+v, want packageRemainUsed 0/100", pkgs[0])
	}

	nullRemain := []byte(`{"code":0,"data":{"Response":{"Data":{"Accounts":[{"PackageName":"Bonus Pack","CapacitySize":100,"CapacityRemain":null}]}}}}`)
	pkgs, errParse = parseGlobalPackagesBody(nullRemain)
	if errParse != nil || len(pkgs) != 1 || pkgs[0].DisplayPresent {
		t.Fatalf("Repro A null CapacityRemain = %+v err=%v, want Remaining Not supplied", pkgs, errParse)
	}

	cycleSizeOnly := expiryTestBody(t, []map[string]any{
		{"PackageName": "Free Plan Subscription", "CycleCapacitySize": 25},
	})
	pkgs, errParse = parseGlobalPackagesBody(cycleSizeOnly)
	if errParse != nil || len(pkgs) != 1 {
		t.Fatalf("Repro B: pkgs=%v err=%v", pkgs, errParse)
	}
	if pkgs[0].DisplayPresent || pkgs[0].DisplayRemain != 0 || pkgs[0].DisplayTotal != 0 {
		t.Fatalf("Repro B omitted CycleCapacityRemain = %+v, want Remaining Not supplied not 0/25", pkgs[0])
	}
	if pkgs[0].Remain != 0 || pkgs[0].Total != 25 {
		t.Fatalf("Repro B ranking = %+v, want packageRemainUsed 0/25", pkgs[0])
	}

	explicitCapZero := expiryTestBody(t, []map[string]any{
		{"PackageName": "Free Plan Subscription", "CapacitySize": 100, "CapacityRemain": 0},
	})
	pkgs, errParse = parseGlobalPackagesBody(explicitCapZero)
	if errParse != nil || len(pkgs) != 1 || !pkgs[0].DisplayPresent || pkgs[0].DisplayRemain != 0 || pkgs[0].DisplayTotal != 100 {
		t.Fatalf("explicit Capacity 0/100 = %+v err=%v, want Remaining present 0/100", pkgs, errParse)
	}

	explicitCycleZero := expiryTestBody(t, []map[string]any{
		{"PackageName": "Free Plan Subscription", "CycleCapacitySize": 25, "CycleCapacityRemain": 0},
	})
	pkgs, errParse = parseGlobalPackagesBody(explicitCycleZero)
	if errParse != nil || len(pkgs) != 1 {
		t.Fatalf("explicit Cycle 0/25: pkgs=%v err=%v", pkgs, errParse)
	}
	if !pkgs[0].DisplayPresent || pkgs[0].DisplayRemain != 0 || pkgs[0].DisplayTotal != 25 {
		t.Fatalf("explicit Cycle 0/25 display = %+v, want Remaining present 0/25", pkgs[0])
	}
	if pkgs[0].Remain != 0 || pkgs[0].Total != 25 {
		t.Fatalf("explicit Cycle 0/25 ranking = %+v, want 0/25 exhausted", pkgs[0])
	}

	mixed := expiryTestBody(t, []map[string]any{
		{"PackageName": "Check-in Bonus Credits", "CycleCapacitySize": 400, "CycleCapacityRemain": 40, "CycleEndTime": "2027-01-05 12:00:00"},
		{"PackageName": "Check-in Bonus Credits", "CycleCapacitySize": 25},
	})
	pkgs, errParse = parseGlobalPackagesBody(mixed)
	if errParse != nil || len(pkgs) != 2 {
		t.Fatalf("mixed Check-in: pkgs=%v err=%v", pkgs, errParse)
	}
	if !pkgs[0].DisplayPresent || pkgs[0].DisplayRemain != 40 || pkgs[0].DisplayTotal != 400 {
		t.Fatalf("complete Check-in display = %+v, want 40/400 present", pkgs[0])
	}
	if pkgs[1].DisplayPresent {
		t.Fatalf("incomplete Check-in display = %+v, want not present", pkgs[1])
	}
	if pkgs[0].Remain != 40 || pkgs[0].Total != 400 || pkgs[1].Remain != 0 || pkgs[1].Total != 25 {
		t.Fatalf("mixed ranking = %+v, want 40/400 and 0/25", pkgs)
	}
}

func TestParseGlobalPackagesBodyDisplaySourceSelection(t *testing.T) {
	case1 := expiryTestBody(t, []map[string]any{
		{
			"PackageName":       "Free Plan Subscription",
			"CycleCapacitySize": 0, "CycleCapacityRemain": 0,
			"CapacitySize": 100, "CapacityRemain": 79,
		},
	})
	pkgs, errParse := parseGlobalPackagesBody(case1)
	if errParse != nil || len(pkgs) != 1 {
		t.Fatalf("case 1 cycle 0/0: pkgs=%v err=%v", pkgs, errParse)
	}
	if !pkgs[0].DisplayPresent || pkgs[0].DisplayRemain != 79 || pkgs[0].DisplayTotal != 100 {
		t.Fatalf("case 1 Remaining = %+v, want Capacity 79/100 present", pkgs[0])
	}
	if pkgs[0].Remain != 79 || pkgs[0].Total != 100 {
		t.Fatalf("case 1 ranking = %+v, want Capacity 79/100", pkgs[0])
	}

	case2 := expiryTestBody(t, []map[string]any{
		{
			"PackageName":       "Free Plan Subscription",
			"CycleCapacitySize": 25,
			"CapacitySize":      100, "CapacityRemain": 79,
		},
	})
	pkgs, errParse = parseGlobalPackagesBody(case2)
	if errParse != nil || len(pkgs) != 1 {
		t.Fatalf("case 2 omitted cycle remain: pkgs=%v err=%v", pkgs, errParse)
	}
	if pkgs[0].DisplayPresent || pkgs[0].DisplayRemain != 0 || pkgs[0].DisplayTotal != 0 {
		t.Fatalf("case 2 Remaining = %+v, want Not supplied even with Capacity 79/100", pkgs[0])
	}
	if pkgs[0].Remain != 0 || pkgs[0].Total != 25 {
		t.Fatalf("case 2 ranking = %+v, want packageRemainUsed 0/25 exhausted", pkgs[0])
	}

	nullCycleRemain := []byte(`{"code":0,"data":{"Response":{"Data":{"Accounts":[{"PackageName":"Free Plan Subscription","CycleCapacitySize":25,"CycleCapacityRemain":null,"CapacitySize":100,"CapacityRemain":79}]}}}}`)
	pkgs, errParse = parseGlobalPackagesBody(nullCycleRemain)
	if errParse != nil || len(pkgs) != 1 || pkgs[0].DisplayPresent {
		t.Fatalf("null CycleCapacityRemain Remaining = %+v err=%v, want Not supplied", pkgs, errParse)
	}
	if pkgs[0].Remain != 0 || pkgs[0].Total != 25 {
		t.Fatalf("null CycleCapacityRemain ranking = %+v, want 0/25", pkgs[0])
	}

	case3 := expiryTestBody(t, []map[string]any{
		{
			"PackageName":       "Free Plan Subscription",
			"CycleCapacitySize": 100, "CycleCapacityRemain": 90, "CycleCapacityUsed": 40,
		},
	})
	pkgs, errParse = parseGlobalPackagesBody(case3)
	if errParse != nil || len(pkgs) != 1 {
		t.Fatalf("case 3 used adjust: pkgs=%v err=%v", pkgs, errParse)
	}
	if !pkgs[0].DisplayPresent || pkgs[0].DisplayRemain != 60 || pkgs[0].DisplayTotal != 100 {
		t.Fatalf("case 3 Remaining = %+v, want packageRemainUsed 60/100 present", pkgs[0])
	}
	if pkgs[0].Remain != 60 || pkgs[0].Total != 100 {
		t.Fatalf("case 3 ranking = %+v, want 60/100", pkgs[0])
	}

	nilCycleSize := expiryTestBody(t, []map[string]any{
		{"PackageName": "Free Plan Subscription", "CapacitySize": 100, "CapacityRemain": 79},
	})
	pkgs, errParse = parseGlobalPackagesBody(nilCycleSize)
	if errParse != nil || len(pkgs) != 1 || !pkgs[0].DisplayPresent || pkgs[0].DisplayRemain != 79 || pkgs[0].DisplayTotal != 100 {
		t.Fatalf("nil CycleCapacitySize Remaining = %+v err=%v, want Capacity 79/100", pkgs, errParse)
	}

	explicitZeros := expiryTestBody(t, []map[string]any{
		{"PackageName": "Free Plan Subscription", "CapacitySize": 100, "CapacityRemain": 0},
		{"PackageName": "Check-in Bonus Credits", "CycleCapacitySize": 25, "CycleCapacityRemain": 0},
	})
	pkgs, errParse = parseGlobalPackagesBody(explicitZeros)
	if errParse != nil || len(pkgs) != 2 {
		t.Fatalf("explicit zeros: pkgs=%v err=%v", pkgs, errParse)
	}
	if !pkgs[0].DisplayPresent || pkgs[0].DisplayRemain != 0 || pkgs[0].DisplayTotal != 100 {
		t.Fatalf("explicit Capacity 0/100 = %+v, want present", pkgs[0])
	}
	if !pkgs[1].DisplayPresent || pkgs[1].DisplayRemain != 0 || pkgs[1].DisplayTotal != 25 {
		t.Fatalf("explicit Cycle 0/25 = %+v, want present", pkgs[1])
	}

	sumComplete := expiryTestBody(t, []map[string]any{
		{"PackageName": "Check-in Bonus Credits", "CycleCapacitySize": 25, "CycleCapacityRemain": 5},
		{"PackageName": "Check-in Bonus Credits", "CycleCapacitySize": 400, "CycleCapacityRemain": 40},
	})
	pkgs, errParse = parseGlobalPackagesBody(sumComplete)
	if errParse != nil || len(pkgs) != 2 {
		t.Fatalf("complete SUM rows: pkgs=%v err=%v", pkgs, errParse)
	}
	if !pkgs[0].DisplayPresent || pkgs[0].DisplayRemain != 5 || pkgs[0].DisplayTotal != 25 {
		t.Fatalf("complete 5/25 = %+v", pkgs[0])
	}
	if !pkgs[1].DisplayPresent || pkgs[1].DisplayRemain != 40 || pkgs[1].DisplayTotal != 400 {
		t.Fatalf("complete 40/400 = %+v", pkgs[1])
	}

	bonus := expiryTestBody(t, []map[string]any{
		{"PackageName": "Bonus Pack", "CapacitySize": 480, "CapacityRemain": 450},
	})
	pkgs, errParse = parseGlobalPackagesBody(bonus)
	if errParse != nil || len(pkgs) != 1 || !pkgs[0].DisplayPresent || pkgs[0].DisplayRemain != 450 || pkgs[0].DisplayTotal != 480 {
		t.Fatalf("Bonus Pack Capacity-only Remaining = %+v err=%v, want 450/480 present", pkgs, errParse)
	}
}
