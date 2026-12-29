package freetier

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/karlorz/cpa-expiring-first/internal/probe/host"
)

// maxPersonalPackagePageSize is the PageSize requested by personalMeterBody. A page with that
// many entries may have further pages, so expiry ranking cannot prove it saw every package.
const maxPersonalPackagePageSize = 100

// PackageCredit is one personal credit package observed on WorkBuddy Global. ExpiresAt is zero
// when the package expiry is missing or unparseable. Remain/Total are packageRemainUsed ranking
// inputs (CycleCapacity when CycleCapacitySize > 0, else Capacity); missing cycle remain/size
// still decode as 0 on that ranking path. DisplayRemain, DisplayTotal, and DisplayPresent are
// Remaining-bar meters and are never ranking inputs. Display is present only after the selected
// source pair is complete: explicit CycleCapacitySize > 0 requires explicit CycleCapacityRemain
// (missing/null remain is unknown even if Capacity exists); CycleCapacitySize missing or <= 0
// uses the explicit Capacity pair. Nil cycle size is not treated as 0 for source selection.
// Display numbers reuse packageRemainUsed after that presence check, including CycleCapacityUsed.
// CapacityRemain, CapacityTotal, and CapacityPresent stay the Capacity-only meter.
// Total is the ranking package size when the meter reported one; zero means the ranking
// remaining percent cannot be computed.
type PackageCredit struct {
	Name            string
	Remain          float64
	Total           float64
	ExpiresAt       time.Time
	CapacityRemain  float64
	CapacityTotal   float64
	CapacityPresent bool
	DisplayRemain   float64
	DisplayTotal    float64
	DisplayPresent  bool
}

// GlobalPersonalPackages reads personal credit packages for a WorkBuddy Global credential from
// the fixed https://www.workbuddy.ai meter endpoint. Unlike Probe it never falls back to
// enterprise usage, never contacts CN hosts, never sends a tokenless request, rejects malformed
// envelopes or missing Response.Data.Accounts, and fails closed on a full 100-entry page.
// Retrying follows existing WorkBuddy behavior: only HTTP 404 retries the /v2 meter path.
func (p Prober) GlobalPersonalPackages(ctx context.Context, request ProbeRequest) ([]PackageCredit, error) {
	if strings.TrimSpace(request.AccessToken) == "" {
		return nil, fmt.Errorf("missing access token")
	}
	if Normalize(request.Provider) == "workbuddycn" {
		return nil, fmt.Errorf("non-global provider")
	}
	region := regionOf("workbuddyglobal", "")
	if regionOf("workbuddyglobal", request.Domain).productCode != region.productCode {
		return nil, fmt.Errorf("non-global domain")
	}
	if p.host == nil {
		return nil, fmt.Errorf("host http client is required")
	}
	request.Provider = "workbuddyglobal"
	observedAt := time.Now().UTC()
	if p.clock != nil {
		observedAt = p.clock.Now().UTC()
	}
	encoded, errMarshal := json.Marshal(personalMeterBody(observedAt))
	if errMarshal != nil {
		return nil, fmt.Errorf("encode billing body failed")
	}
	headers := probeHeaders(request, region)
	var lastErr error
	for _, path := range []string{meterPath, meterPathV2} {
		resp, errDo := p.host.HTTPDoRaw(ctx, host.HTTPRequest{
			AuthIndex: request.AuthIndex,
			Method:    http.MethodPost,
			URL:       region.billingBase + path,
			Headers:   headers,
			Body:      encoded,
		})
		if errDo != nil {
			return nil, fmt.Errorf("host http do failed")
		}
		if resp.StatusCode == http.StatusNotFound {
			lastErr = fmt.Errorf("billing status %d", resp.StatusCode)
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("billing status %d", resp.StatusCode)
		}
		return parseGlobalPackagesBody(resp.Body)
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, fmt.Errorf("billing endpoint is unavailable")
}

// parseGlobalPackagesBody strictly decodes Response.Data.Accounts. Empty objects, missing
// intermediate objects, null Accounts, and non-array Accounts are errors; only an explicit
// Accounts array (including []) is a successful observation.
func parseGlobalPackagesBody(raw []byte) ([]PackageCredit, error) {
	root, errRoot := rawJSONObject(raw)
	if errRoot != nil {
		return nil, fmt.Errorf("decode billing body failed")
	}
	var payloadRaw json.RawMessage = raw
	if codeRaw, hasCode := root["code"]; hasCode {
		var code *int
		if errCode := json.Unmarshal(codeRaw, &code); errCode != nil || code == nil {
			return nil, fmt.Errorf("decode billing code failed")
		}
		if *code != 0 {
			return nil, fmt.Errorf("billing code %d", *code)
		}
		dataRaw, hasData := root["data"]
		if !hasData {
			return nil, fmt.Errorf("missing billing data")
		}
		payloadRaw = dataRaw
	}
	payloadObj, errPayload := rawJSONObject(payloadRaw)
	if errPayload != nil {
		return nil, fmt.Errorf("invalid billing data")
	}
	respRaw, hasResponse := payloadObj["Response"]
	if !hasResponse {
		return nil, fmt.Errorf("missing meter response")
	}
	respObj, errResp := rawJSONObject(respRaw)
	if errResp != nil {
		return nil, fmt.Errorf("invalid meter response")
	}
	dataRaw, hasMeterData := respObj["Data"]
	if !hasMeterData {
		return nil, fmt.Errorf("missing meter data")
	}
	dataObj, errData := rawJSONObject(dataRaw)
	if errData != nil {
		return nil, fmt.Errorf("invalid meter data")
	}
	accountsRaw, hasAccounts := dataObj["Accounts"]
	if !hasAccounts {
		return nil, fmt.Errorf("missing meter accounts")
	}
	trimmedAccounts := strings.TrimSpace(string(accountsRaw))
	if len(trimmedAccounts) == 0 || trimmedAccounts[0] != '[' {
		return nil, fmt.Errorf("invalid meter accounts")
	}
	var accounts []json.RawMessage
	if errAccounts := json.Unmarshal(accountsRaw, &accounts); errAccounts != nil {
		return nil, fmt.Errorf("decode meter accounts failed")
	}
	if len(accounts) >= maxPersonalPackagePageSize {
		return nil, fmt.Errorf("meter page may be incomplete: %d accounts", len(accounts))
	}
	if totalRaw, hasTotal := dataObj["TotalCount"]; hasTotal {
		var total *int
		if errTotal := json.Unmarshal(totalRaw, &total); errTotal != nil || total == nil || *total < 0 || *total > len(accounts) {
			return nil, fmt.Errorf("meter page may be incomplete")
		}
	}
	out := make([]PackageCredit, 0, len(accounts))
	for _, accountRaw := range accounts {
		if _, errObject := rawJSONObject(accountRaw); errObject != nil {
			return nil, fmt.Errorf("invalid meter account")
		}
		var account billingResourceAccount
		if errAccount := json.Unmarshal(accountRaw, &account); errAccount != nil || strings.TrimSpace(account.PackageName) == "" {
			return nil, fmt.Errorf("invalid meter account")
		}
		cycleSize := int64OrZero(account.CycleCapacitySize)
		if cycleSize > 0 && account.CycleCapacityUsed > cycleSize {
			return nil, fmt.Errorf("invalid meter capacity")
		}
		remain, _, size := packageRemainUsed(account)
		capRemain, capSize, capPresent := packageCapacityRemainSize(account)
		dispRemain, dispSize, dispPresent := packageDisplayRemainSize(account)
		var expiresAt time.Time
		if expSec := personalPackageExpiryUnix(account.CycleEndTime); expSec > 0 {
			expiresAt = time.Unix(expSec, 0).UTC()
		}
		out = append(out, PackageCredit{
			Name:            strings.TrimSpace(account.PackageName),
			Remain:          float64(remain),
			Total:           float64(size),
			ExpiresAt:       expiresAt,
			CapacityRemain:  float64(capRemain),
			CapacityTotal:   float64(capSize),
			CapacityPresent: capPresent,
			DisplayRemain:   float64(dispRemain),
			DisplayTotal:    float64(dispSize),
			DisplayPresent:  dispPresent,
		})
	}
	return out, nil
}

func rawJSONObject(raw []byte) (map[string]json.RawMessage, error) {
	trimmed := strings.TrimSpace(string(raw))
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, fmt.Errorf("expected json object")
	}
	var obj map[string]json.RawMessage
	if errUnmarshal := json.Unmarshal(raw, &obj); errUnmarshal != nil || obj == nil {
		return nil, fmt.Errorf("decode json object failed")
	}
	return obj, nil
}

// packageCapacityRemainSize reads OAuth 资源包明细 Capacity remain/size. Present only when
// both CapacitySize and CapacityRemain were explicit JSON numbers. Missing or null on
// either field is not supplied. CycleCapacity is never this Capacity-only meter.
func packageCapacityRemainSize(account billingResourceAccount) (remain, size int64, present bool) {
	if account.CapacitySize == nil || account.CapacityRemain == nil {
		return 0, 0, false
	}
	remain, size = clampRemainSize(*account.CapacityRemain, *account.CapacitySize)
	return remain, size, true
}

// packageDisplayRemainSize is the Remaining-bar pair for one Accounts[] row.
// Select the source pair first, then reuse packageRemainUsed for the numbers:
//   - explicit CycleCapacitySize > 0 requires explicit CycleCapacityRemain;
//     missing or null remain is unknown even if Capacity exists.
//   - CycleCapacitySize missing or <= 0 uses the explicit Capacity pair.
//
// Nil cycle size is not treated as 0 for source selection. Ranking
// packageRemainUsed still treats missing cycle remain/size as 0.
func packageDisplayRemainSize(account billingResourceAccount) (remain, size int64, present bool) {
	if account.CycleCapacitySize != nil && *account.CycleCapacitySize > 0 {
		if account.CycleCapacityRemain == nil {
			return 0, 0, false
		}
		remain, _, size = packageRemainUsed(account)
		return remain, size, true
	}
	if account.CapacitySize == nil || account.CapacityRemain == nil {
		return 0, 0, false
	}
	remain, _, size = packageRemainUsed(account)
	return remain, size, true
}

func clampRemainSize(remain, size int64) (int64, int64) {
	if remain < 0 {
		remain = 0
	}
	if remain > size {
		remain = size
	}
	return remain, size
}

func personalPackageExpiryUnix(raw string) int64 {
	if sec := parsePackageExpiry(raw); sec > 0 {
		return sec
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0
	}
	if parsed, errParse := time.Parse(time.RFC3339, trimmed); errParse == nil {
		return parsed.Unix()
	}
	return 0
}
