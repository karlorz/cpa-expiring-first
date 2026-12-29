package probe

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/karlorz/cpa-expiring-first/internal/probe/freetier"
	"github.com/karlorz/cpa-expiring-first/internal/probe/host"
	"github.com/karlorz/cpa-expiring-first/internal/router"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// workBuddyGlobalEntry is one eligible WorkBuddy Global account's earliest qualifying expiry.
// Only entries with positive remaining target credits and a future expiry are stored.
type workBuddyGlobalEntry struct {
	observedAt time.Time
	expiresAt  time.Time
}

// workBuddyGlobalVendor reports whether vendor is an explicit WorkBuddy Global vendor ID.
func workBuddyGlobalVendor(vendor string) bool {
	switch strings.ToLower(strings.TrimSpace(vendor)) {
	case "workbuddyglobal", "workbuddy-global", "workbuddy_global":
		return true
	default:
		return false
	}
}

// canonicalWorkBuddyRouteProvider maps an allowed single-provider routing key to its canonical
// form: "freetier" or "workbuddyglobal". Filenames and CN vendors are not routing keys.
func canonicalWorkBuddyRouteProvider(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "freetier":
		return "freetier"
	case "workbuddyglobal", "workbuddy-global", "workbuddy_global":
		return "workbuddyglobal"
	default:
		return ""
	}
}

// workBuddyRouteRequest reports whether req is a single-provider request on the FreeTier
// WorkBuddy queue. req.Provider and req.Providers must agree when both are set.
func workBuddyRouteRequest(req pluginapi.SchedulerPickRequest) bool {
	if len(req.Providers) > 1 {
		return false
	}
	rawPrimary := strings.TrimSpace(req.Provider)
	primary := canonicalWorkBuddyRouteProvider(rawPrimary)
	if rawPrimary != "" && primary == "" {
		return false
	}
	if primary != "" {
		if len(req.Providers) == 1 {
			return canonicalWorkBuddyRouteProvider(req.Providers[0]) == primary
		}
		return true
	}
	return len(req.Providers) == 1 && canonicalWorkBuddyRouteProvider(req.Providers[0]) != ""
}

// workBuddyCandidateFile pre-filters host auth files before reading their credential JSON.
func workBuddyCandidateFile(file host.AuthFile) bool {
	if file.Disabled || strings.TrimSpace(file.ID) == "" || strings.TrimSpace(file.AuthIndex) == "" {
		return false
	}
	knownProvider := false
	for _, key := range []string{file.Provider, file.Type} {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if canonicalWorkBuddyRouteProvider(key) == "" {
			return false
		}
		knownProvider = true
	}
	if knownProvider {
		return true
	}
	return normalizeProvider(file.ID) == "workbuddyglobal" || normalizeProvider(file.Name) == "workbuddyglobal"
}

func nonGlobalWorkBuddyRealm(realm string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(realm))
	return trimmed != "" && trimmed != "global"
}

func nonGlobalWorkBuddyDomain(domain string) bool {
	value := strings.TrimSpace(domain)
	if value == "" {
		return false
	}
	if !strings.Contains(value, "://") {
		value = "https://" + value
	}
	parsed, errParse := url.Parse(value)
	if errParse != nil || parsed.User != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return true
	}
	hostname := strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
	return hostname != "workbuddy.ai" && !strings.HasSuffix(hostname, ".workbuddy.ai")
}

// workBuddyGlobalMaterial verifies from the credential JSON itself that the account is
// WorkBuddy Global. Explicit conflicting vendors, realms, or domains in the credential win
// over filename or host provider hints.
func workBuddyGlobalMaterial(file host.AuthFile, raw json.RawMessage) (authMaterial, bool) {
	var doc struct {
		Vendor   string          `json:"vendor"`
		Provider string          `json:"provider"`
		Type     string          `json:"type"`
		Realm    string          `json:"realm"`
		Domain   string          `json:"domain"`
		BaseURL  string          `json:"base_url"`
		Auth     json.RawMessage `json:"auth"`
	}
	if errUnmarshal := json.Unmarshal(raw, &doc); errUnmarshal != nil {
		return authMaterial{}, false
	}
	var nestedAuth struct {
		Vendor   string `json:"vendor"`
		Provider string `json:"provider"`
		Type     string `json:"type"`
		Realm    string `json:"realm"`
		Domain   string `json:"domain"`
		BaseURL  string `json:"base_url"`
	}
	if len(doc.Auth) > 0 && string(doc.Auth) != "null" {
		if errAuth := json.Unmarshal(doc.Auth, &nestedAuth); errAuth != nil {
			return authMaterial{}, false
		}
	}
	material := parseAuthMaterial(raw)
	if strings.TrimSpace(material.AccessToken) == "" {
		return authMaterial{}, false
	}

	for _, key := range []string{doc.Provider, doc.Type, nestedAuth.Provider, nestedAuth.Type} {
		if strings.TrimSpace(key) != "" && canonicalWorkBuddyRouteProvider(key) == "" {
			return authMaterial{}, false
		}
	}
	hasVendor := false
	for _, vendor := range []string{doc.Vendor, nestedAuth.Vendor} {
		if strings.TrimSpace(vendor) == "" {
			continue
		}
		hasVendor = true
		if !workBuddyGlobalVendor(vendor) {
			return authMaterial{}, false
		}
	}
	for _, realm := range []string{doc.Realm, nestedAuth.Realm} {
		if nonGlobalWorkBuddyRealm(realm) {
			return authMaterial{}, false
		}
	}
	for _, domain := range []string{doc.Domain, nestedAuth.Domain, material.Domain, doc.BaseURL, nestedAuth.BaseURL, file.BaseURL} {
		if nonGlobalWorkBuddyDomain(domain) {
			return authMaterial{}, false
		}
	}
	if !hasVendor {
		return authMaterial{}, false
	}
	if material.Domain != "" {
		domain := material.Domain
		if !strings.Contains(domain, "://") {
			domain = "https://" + domain
		}
		parsed, errParse := url.Parse(domain)
		if errParse != nil {
			return authMaterial{}, false
		}
		material.Domain = strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
	}
	return material, true
}

// listWorkBuddyGlobalCredentials discovers only positively identified WorkBuddy Global
// credentials with an access token. It is called only when the feature flag is enabled.
func listWorkBuddyGlobalCredentials(ctx context.Context, client *host.Client) ([]credential, error) {
	files, errList := client.ListAuthFiles(ctx)
	if errList != nil {
		return nil, errList
	}
	credentials := make([]credential, 0)
	for _, file := range files {
		if !workBuddyCandidateFile(file) {
			continue
		}
		raw, errRead := client.GetAuthJSON(ctx, file.AuthIndex)
		if errRead != nil {
			continue
		}
		material, ok := workBuddyGlobalMaterial(file, raw)
		if !ok {
			continue
		}
		item := credential{
			id:        strings.TrimSpace(file.ID),
			authIndex: strings.TrimSpace(file.AuthIndex),
			provider:  "workbuddyglobal",
			material:  material,
		}
		item.material.BaseURL = firstNonEmpty(file.BaseURL, item.material.BaseURL)
		credentials = append(credentials, item)
	}
	return credentials, nil
}

func workBuddyTargetPackage(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "free plan subscription", "check-in bonus credits":
		return true
	default:
		return false
	}
}

// workBuddyTargetExpiry returns the minimum future expiry among target packages with positive
// remaining credits. Bonus Pack, zero-remaining, missing-expiry and past-expiry packs never
// qualify and do not make an account ineligible when another target pack qualifies.
func workBuddyTargetExpiry(packages []freetier.PackageCredit, now time.Time) (time.Time, bool) {
	var best time.Time
	for _, pkg := range packages {
		if !workBuddyTargetPackage(pkg.Name) || !(pkg.Remain > 0) || pkg.ExpiresAt.IsZero() {
			continue
		}
		if !pkg.ExpiresAt.After(now) {
			continue
		}
		if best.IsZero() || pkg.ExpiresAt.Before(best) {
			best = pkg.ExpiresAt
		}
	}
	return best, !best.IsZero()
}

func (w *Worker) workBuddyCycleActive(gen uint64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.ranking.WorkBuddyGlobalExpiryFirst() && w.workbuddyGen == gen
}

func (w *Worker) clearWorkBuddyGlobal() {
	w.mu.Lock()
	w.workbuddySnapshot = nil
	w.mu.Unlock()
}

// refreshWorkBuddyGlobal runs one separate WorkBuddy Global package probe pass. It never runs
// when the feature is disabled and never touches shared router quota, priority writes, or
// normal account snapshots.
func (w *Worker) refreshWorkBuddyGlobal(ctx context.Context, client *host.Client) {
	w.mu.Lock()
	if !w.ranking.WorkBuddyGlobalExpiryFirst() {
		w.mu.Unlock()
		return
	}
	gen := w.workbuddyGen
	w.mu.Unlock()

	if !w.workBuddyCycleActive(gen) {
		return
	}
	items, errList := listWorkBuddyGlobalCredentials(ctx, client)
	if errList != nil {
		w.clearWorkBuddyGlobal()
		return
	}
	observed := w.probeWorkBuddyGlobal(ctx, client, gen, items)

	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.ranking.WorkBuddyGlobalExpiryFirst() || w.workbuddyGen != gen {
		return
	}
	w.workbuddySnapshot = observed
}

type workBuddyProbeOutcome struct {
	id         string
	observedAt time.Time
	packages   []freetier.PackageCredit
	ok         bool
}

func (w *Worker) probeWorkBuddyGlobal(ctx context.Context, client *host.Client, gen uint64, items []credential) map[string]workBuddyGlobalEntry {
	next := make(map[string]workBuddyGlobalEntry, len(items))
	if len(items) == 0 {
		return next
	}
	outcomes := make([]workBuddyProbeOutcome, len(items))
	slots := make(chan struct{}, maxConcurrentProbes)
	var wg sync.WaitGroup
	for index, item := range items {
		index, item := index, item
		if !w.workBuddyCycleActive(gen) {
			break
		}
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			// Drop queued work after opt-out; in-flight results cannot be published.
			if !w.workBuddyCycleActive(gen) {
				return
			}
			observedAt := time.Now().UTC()
			packages, errFetch := freetier.NewProber(client, fixedClock{now: observedAt}).GlobalPersonalPackages(ctx, freetier.ProbeRequest{
				AuthID:       item.id,
				AuthIndex:    item.authIndex,
				Provider:     "workbuddyglobal",
				AccessToken:  item.material.AccessToken,
				UID:          firstNonEmpty(item.material.UID, item.material.UserID),
				Domain:       item.material.Domain,
				EnterpriseID: item.material.EnterpriseID,
				DeviceToken:  item.material.DeviceToken,
			})
			if errFetch != nil {
				return
			}
			outcomes[index] = workBuddyProbeOutcome{id: item.id, observedAt: observedAt, packages: packages, ok: true}
		}()
	}
	wg.Wait()
	for _, outcome := range outcomes {
		if !outcome.ok {
			continue
		}
		expiry, okExpiry := workBuddyTargetExpiry(outcome.packages, outcome.observedAt)
		if !okExpiry {
			continue
		}
		next[outcome.id] = workBuddyGlobalEntry{observedAt: outcome.observedAt, expiresAt: expiry}
	}
	return next
}

// PickWorkBuddyGlobalExpiry chooses one auth ID from candidates using only the separate
// in-memory WorkBuddy Global expiry snapshot. Signature matches a scheduler hook of shape
// func([]pluginapi.SchedulerAuthCandidate) (string, bool): callers that invoke it outside
// main.go's pick handler must gate routing keys themselves (PickWorkBuddyGlobal does).
// It returns ok=false when workbuddy_global_expiry_first is off or no candidate qualifies.
func (w *Worker) PickWorkBuddyGlobalExpiry(candidates []pluginapi.SchedulerAuthCandidate) (string, bool) {
	return w.selectWorkBuddyGlobalExpiry(candidates, time.Now().UTC())
}

// PickWorkBuddyGlobal chooses one auth ID from req.Candidates for a single-provider freetier or
// canonical WorkBuddy Global request when workbuddy_global_expiry_first is enabled. ok=false
// means the caller must leave the pick unhandled for the host / FreeTier 2API.
func (w *Worker) PickWorkBuddyGlobal(req pluginapi.SchedulerPickRequest) (string, bool) {
	return w.selectWorkBuddyGlobalRequest(req, time.Now().UTC())
}

func (w *Worker) selectWorkBuddyGlobalRequest(req pluginapi.SchedulerPickRequest, now time.Time) (string, bool) {
	if !workBuddyRouteRequest(req) {
		return "", false
	}
	return w.selectWorkBuddyGlobalExpiry(req.Candidates, now)
}

func (w *Worker) selectWorkBuddyGlobalExpiry(candidates []pluginapi.SchedulerAuthCandidate, now time.Time) (string, bool) {
	now = now.UTC()
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.ranking.WorkBuddyGlobalExpiryFirst() || len(candidates) == 0 || len(w.workbuddySnapshot) == 0 {
		return "", false
	}
	maxAge := w.ranking.MaxAge()
	if maxAge <= 0 {
		maxAge = router.DefaultMaxAge
	}

	bestID := ""
	var bestPriority int
	var bestExpiry time.Time
	found := false
	for _, candidate := range candidates {
		if !workBuddyCandidateEligible(candidate, now) {
			continue
		}
		entry, okEntry := w.workbuddySnapshot[candidate.ID]
		if !okEntry {
			continue
		}
		if entry.observedAt.IsZero() || now.Sub(entry.observedAt) > maxAge {
			continue
		}
		if entry.expiresAt.IsZero() || !entry.expiresAt.After(now) {
			continue
		}
		if !found ||
			entry.expiresAt.Before(bestExpiry) ||
			(entry.expiresAt.Equal(bestExpiry) && (candidate.Priority > bestPriority ||
				(candidate.Priority == bestPriority && candidate.ID < bestID))) {
			found = true
			bestID = candidate.ID
			bestPriority = candidate.Priority
			bestExpiry = entry.expiresAt
		}
	}
	return bestID, found
}

func workBuddyCandidateEligible(candidate pluginapi.SchedulerAuthCandidate, now time.Time) bool {
	if strings.TrimSpace(candidate.ID) == "" {
		return false
	}
	if cp := strings.TrimSpace(candidate.Provider); cp != "" && canonicalWorkBuddyRouteProvider(cp) == "" {
		return false
	}
	if status := strings.ToLower(strings.TrimSpace(candidate.Status)); status == "disabled" || status == "statusdisabled" {
		return false
	}
	if len(candidate.Attributes) == 0 {
		return true
	}
	if disabled, errParse := strconv.ParseBool(strings.TrimSpace(candidate.Attributes["disabled"])); errParse == nil && disabled {
		return false
	}
	if unavailable, errParse := strconv.ParseBool(strings.TrimSpace(candidate.Attributes["unavailable"])); errParse == nil && unavailable {
		return false
	}
	if next := strings.TrimSpace(candidate.Attributes["next_retry_after"]); next != "" {
		if retryAt, errParse := time.Parse(time.RFC3339Nano, next); errParse == nil && retryAt.After(now) {
			return false
		}
	}
	if vendor := strings.TrimSpace(candidate.Attributes["vendor"]); vendor != "" && !workBuddyGlobalVendor(vendor) {
		return false
	}
	if candidateType := strings.TrimSpace(candidate.Attributes["type"]); candidateType != "" && canonicalWorkBuddyRouteProvider(candidateType) == "" {
		return false
	}
	if nonGlobalWorkBuddyRealm(candidate.Attributes["realm"]) || nonGlobalWorkBuddyDomain(candidate.Attributes["domain"]) || nonGlobalWorkBuddyDomain(candidate.Attributes["base_url"]) {
		return false
	}
	return true
}
