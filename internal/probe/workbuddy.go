package probe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/karlorz/cpa-expiring-first/internal/probe/freetier"
	"github.com/karlorz/cpa-expiring-first/internal/probe/host"
	"github.com/karlorz/cpa-expiring-first/internal/router"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

var errWorkBuddyCycleInactive = errors.New("workbuddy cycle inactive")

// workBuddyAccountGap is the pause between same-vendor WorkBuddy Global billing POSTs.
// It matches FreeTier 2API batchAccountGap. WorkBuddy WAF looks at same-IP burst rate,
// so overlapping meter calls 429. Tests that are not about pacing run with gap 0;
// the dedicated pacing test restores 600ms and stubs sleep.
var workBuddyAccountGap = 600 * time.Millisecond

func init() {
	if testing.Testing() {
		workBuddyAccountGap = 0
	}
}

// workBuddySleep waits for d or until ctx/abort. Tests replace this to record
// gaps without waiting wall-clock time.
var workBuddySleep = sleepWorkBuddyGap

func sleepWorkBuddyGap(ctx context.Context, abort <-chan struct{}, d time.Duration) error {
	if d <= 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if abort != nil {
			select {
			case <-abort:
				return errWorkBuddyCycleInactive
			default:
			}
		}
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	if abort == nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-abort:
		return errWorkBuddyCycleInactive
	case <-timer.C:
		return nil
	}
}

// workBuddyGlobalEntry holds remaining qualifying packages from one observation.
type workBuddyGlobalEntry struct {
	observedAt time.Time
	packages   []freetier.PackageCredit
}

// WorkBuddyObservation is one WorkBuddy Global console catalog row. This-cycle successes
// (including exhausted accounts) are stored cleanly. A transient fetch failure overlays the
// last successful remain/packages with Stale=true. A missing last success or a definitive
// credential failure keeps the account as an error stub. Picks never read stale or error rows.
type WorkBuddyObservation struct {
	AuthID      string
	ObservedAt  time.Time
	PackageName string
	Remain      float64
	Total       float64
	ExpiresAt   time.Time
	Eligible    bool
	Priority    int
	Packages    []freetier.PackageCredit
	Stale       bool
	StaleReason string
	FetchError  string
}

var errWorkBuddyProbeFailed = errors.New("probe failed")

// Qualifies reports whether this observation is still pick-eligible at now: a named
// qualifying package with positive finite Remain and a future expiry, observed within
// maxAge. Stale overlays and fetch-error stubs never qualify, even when last Remain is
// still positive.
func (o WorkBuddyObservation) Qualifies(now time.Time, maxAge time.Duration) bool {
	if !workBuddyThisCycleSuccess(o) {
		return false
	}
	if !o.Eligible || !workBuddyTargetPackage(o.PackageName) || o.Remain <= 0 || math.IsNaN(o.Remain) || math.IsInf(o.Remain, 0) || o.ExpiresAt.IsZero() || !o.ExpiresAt.After(now) {
		return false
	}
	if o.ObservedAt.IsZero() {
		return false
	}
	if maxAge <= 0 {
		maxAge = router.DefaultMaxAge
	}
	return now.Sub(o.ObservedAt) <= maxAge
}

// RemainingPercent is remain/total as a 0–100 percentage for the console bar.
func (o WorkBuddyObservation) RemainingPercent() float64 {
	return WorkBuddyRemainingPercent(o.Remain, o.Total)
}

// WorkBuddyRemainingPercent is remain/total as a 0–100 percentage. A missing or
// zero remain is 0%; a positive remain with no total is 100%.
func WorkBuddyRemainingPercent(remain, total float64) float64 {
	if remain <= 0 || math.IsNaN(remain) {
		return 0
	}
	if total > 0 && !math.IsNaN(total) {
		pct := remain / total * 100
		if pct > 100 {
			return 100
		}
		if pct < 0 {
			return 0
		}
		return pct
	}
	return 100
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
		Vendor      string `json:"vendor"`
		Provider    string `json:"provider"`
		Type        string `json:"type"`
		Realm       string `json:"realm"`
		Domain      string `json:"domain"`
		BaseURL     string `json:"base_url"`
		UID         string `json:"uid"`
		UserID      string `json:"user_id"`
		UserIDCamel string `json:"userId"`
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
	// WorkBuddy-only: nested auth uid is the meter X-User-Id. Do not write UserID;
	// that field is the v0.3.41 xAI subject and must ignore auth.uid.
	material.UID = firstNonEmpty(material.UID, nestedAuth.UID, nestedAuth.UserID, nestedAuth.UserIDCamel)
	return material, true
}

// listWorkBuddyGlobalCredentials discovers only positively identified WorkBuddy Global
// credentials with an access token. It is called only when the feature flag is enabled.
func listWorkBuddyGlobalCredentials(ctx context.Context, client *host.Client) ([]credential, map[string]host.AuthFile, error) {
	files, errList := client.ListAuthFiles(ctx)
	if errList != nil {
		return nil, nil, errList
	}
	credentials := make([]credential, 0)
	fileByID := make(map[string]host.AuthFile)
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
			priority:  file.Priority,
		}
		item.material.BaseURL = firstNonEmpty(file.BaseURL, item.material.BaseURL)
		credentials = append(credentials, item)
		fileByID[item.id] = file
	}
	return credentials, fileByID, nil
}

func workBuddyTargetPackage(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "free plan subscription", "check-in bonus credits", "bonus pack":
		return true
	default:
		return false
	}
}

func workBuddyConsolePackage(name string) bool {
	return workBuddyTargetPackage(name)
}

func workBuddyTargetExpiries(packages []freetier.PackageCredit, now time.Time) []time.Time {
	var expiries []time.Time
	for _, pkg := range workBuddyQualifyingPackages(packages, now) {
		expiries = append(expiries, pkg.ExpiresAt)
	}
	return expiries
}

func earliestWorkBuddyExpiry(expiries []time.Time, now time.Time) time.Time {
	var best time.Time
	for _, expiry := range expiries {
		if expiry.After(now) && (best.IsZero() || expiry.Before(best)) {
			best = expiry
		}
	}
	return best
}

func (w *Worker) workBuddyCycleActive(gen uint64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.ranking.WorkBuddyGlobalExpiryFirst() && w.workbuddyGen == gen
}

func (w *Worker) clearWorkBuddyGlobal() {
	w.mu.Lock()
	w.workbuddySnapshot = nil
	w.workbuddyObservations = nil
	w.workbuddyLastSuccess = nil
	w.mu.Unlock()
}

func cloneWorkBuddyObservation(o WorkBuddyObservation) WorkBuddyObservation {
	o.Packages = cloneWorkBuddyPackages(o.Packages)
	return o
}

func cloneWorkBuddyLastSuccessMap(src map[string]WorkBuddyObservation) map[string]WorkBuddyObservation {
	if len(src) == 0 {
		return map[string]WorkBuddyObservation{}
	}
	out := make(map[string]WorkBuddyObservation, len(src))
	for id, observation := range src {
		out[id] = cloneWorkBuddyObservation(observation)
	}
	return out
}

func workBuddyThisCycleSuccess(o WorkBuddyObservation) bool {
	return !o.Stale && strings.TrimSpace(o.FetchError) == ""
}

func workBuddyThisCycleSuccesses(obs []WorkBuddyObservation) []WorkBuddyObservation {
	out := make([]WorkBuddyObservation, 0, len(obs))
	for _, observation := range obs {
		if workBuddyThisCycleSuccess(observation) {
			out = append(out, observation)
		}
	}
	return out
}

func workBuddyCleanLastSuccess(o WorkBuddyObservation) WorkBuddyObservation {
	o = cloneWorkBuddyObservation(o)
	o.Stale = false
	o.StaleReason = ""
	o.FetchError = ""
	return o
}

func workBuddyStaleOverlay(last WorkBuddyObservation, reason string) WorkBuddyObservation {
	o := cloneWorkBuddyObservation(last)
	o.Stale = true
	o.StaleReason = reason
	o.FetchError = reason
	o.Eligible = false
	return o
}

func workBuddyErrorStub(id string, priority int, reason string) WorkBuddyObservation {
	return WorkBuddyObservation{
		AuthID:     id,
		Priority:   priority,
		FetchError: reason,
		Eligible:   false,
	}
}

func workBuddyShortError(err error) string {
	if err == nil {
		return "probe failed"
	}
	msg := strings.TrimSpace(err.Error())
	if msg == "" {
		return "probe failed"
	}
	lower := strings.ToLower(msg)
	if strings.Contains(lower, "bearer ") || strings.Contains(lower, "access_token") {
		return "probe failed"
	}
	if len(msg) > 160 {
		return msg[:160]
	}
	return msg
}

func workBuddyDefinitiveFailure(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(strings.TrimSpace(err.Error()))
	if strings.Contains(msg, "unauthorized") || strings.Contains(msg, "invalid token") || strings.Contains(msg, "credential invalid") {
		return true
	}
	return strings.Contains(msg, "billing status 401") || strings.Contains(msg, "billing status 403")
}

func (w *Worker) markWorkBuddyCatalogListError(err error) {
	reason := workBuddyShortError(err)
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.workbuddyObservations) == 0 {
		return
	}
	next := make([]WorkBuddyObservation, 0, len(w.workbuddyObservations))
	for _, obs := range w.workbuddyObservations {
		if last, ok := w.workbuddyLastSuccess[obs.AuthID]; ok {
			next = append(next, workBuddyStaleOverlay(last, reason))
			continue
		}
		next = append(next, workBuddyErrorStub(obs.AuthID, obs.Priority, reason))
	}
	w.workbuddyObservations = next
}

// WorkBuddyObservations returns a copy of the console-facing WorkBuddy Global meter list,
// including exhausted accounts. It never reads or writes shared router quota.
func (w *Worker) WorkBuddyObservations() []WorkBuddyObservation {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.workbuddyObservations) == 0 {
		return nil
	}
	out := make([]WorkBuddyObservation, len(w.workbuddyObservations))
	for i, observation := range w.workbuddyObservations {
		observation.Packages = cloneWorkBuddyPackages(observation.Packages)
		out[i] = observation
	}
	return out
}

// refreshWorkBuddyGlobal runs one separate WorkBuddy Global package probe pass. It never runs
// when the feature is disabled and never touches shared router quota, pins, live order, or
// other providers' credential files.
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
	items, fileByID, errList := listWorkBuddyGlobalCredentials(ctx, client)
	if errList != nil {
		w.markWorkBuddyCatalogListError(errList)
		return
	}
	observed, observations, lastSuccess := w.probeWorkBuddyGlobal(ctx, client, gen, items)

	w.mu.Lock()
	if ctx.Err() != nil || !w.ranking.WorkBuddyGlobalExpiryFirst() || w.workbuddyGen != gen {
		w.mu.Unlock()
		return
	}
	w.workbuddySnapshot = observed
	w.workbuddyObservations = observations
	w.workbuddyLastSuccess = lastSuccess
	cfg := w.ranking
	write := w.writePriorities
	w.mu.Unlock()

	if write {
		w.applyWorkBuddyPriorityWrites(ctx, client, gen, fileByID, workBuddyThisCycleSuccesses(observations), cfg)
	}
}

// workBuddyPriorityWriteActive mirrors Configure's generation guard and current write/feature
// gates under a short lock. The lock is never held across host callbacks or disk I/O.
func (w *Worker) workBuddyPriorityWriteActive(gen uint64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writePriorities && w.ranking.WritePriorities() && w.ranking.WorkBuddyGlobalExpiryFirst() && w.workbuddyGen == gen
}

func (w *Worker) applyWorkBuddyPriorityWrites(ctx context.Context, client *host.Client, gen uint64, fileByID map[string]host.AuthFile, observations []WorkBuddyObservation, cfg router.Config) {
	if ctx == nil || client == nil || ctx.Err() != nil {
		return
	}
	observations = workBuddyThisCycleSuccesses(observations)
	if len(observations) == 0 || len(fileByID) == 0 {
		return
	}
	if !w.workBuddyPriorityWriteActive(gen) {
		return
	}
	now := time.Now().UTC()
	ranked := RankWorkBuddyObservations(observations, now, cfg.MaxAge(), cfg.PreferUsed())
	started := time.Now()
	checked, unchanged, patched, failed := 0, 0, 0, 0
	beforeSave := func() bool {
		return ctx.Err() == nil && w.workBuddyPriorityWriteActive(gen)
	}
	for _, row := range ranked {
		if !beforeSave() {
			break
		}
		checked++
		file, okFile := fileByID[row.Observation.AuthID]
		if !okFile {
			failed++
			continue
		}
		status, _ := client.EnsureWorkBuddyPriority(ctx, file, row.FillFirst, beforeSave)
		switch status {
		case host.WorkBuddyPriorityVerifiedUnchanged:
			unchanged++
		case host.WorkBuddyPriorityPatchedVerified:
			patched++
		default:
			failed++
		}
	}
	w.mu.Lock()
	starter := w.starter
	w.mu.Unlock()
	if starter != nil {
		// Sanitized cycle/time/count summary only: no paths, names, IDs, tokens, or raw errors.
		starter.report(fmt.Sprintf(
			"expiring-first: WorkBuddy Global priority cycle summary time=%s cycle_ms=%d checked=%d verified_unchanged=%d patched_verified=%d failed=%d",
			time.Now().UTC().Format(time.RFC3339), time.Since(started).Milliseconds(), checked, unchanged, patched, failed,
		))
	}
}

type workBuddyProbeOutcome struct {
	id         string
	observedAt time.Time
	packages   []freetier.PackageCredit
	priority   int
	ok         bool
	err        error
}

// probeWorkBuddyGlobal fetches usage for listed WorkBuddy Global auths serially with
// workBuddyAccountGap between accounts (no leading gap). Peak in-flight billing POSTs is 1.
func (w *Worker) probeWorkBuddyGlobal(ctx context.Context, client *host.Client, gen uint64, items []credential) (map[string]workBuddyGlobalEntry, []WorkBuddyObservation, map[string]WorkBuddyObservation) {
	w.mu.Lock()
	lastSuccess := cloneWorkBuddyLastSuccessMap(w.workbuddyLastSuccess)
	abort := w.workbuddyAbort
	preferUsed := w.ranking.PreferUsed()
	w.mu.Unlock()

	next := make(map[string]workBuddyGlobalEntry, len(items))
	if len(items) == 0 {
		return next, nil, map[string]WorkBuddyObservation{}
	}
	outcomes := make([]workBuddyProbeOutcome, len(items))
	for index, item := range items {
		if ctx.Err() != nil || !w.workBuddyCycleActive(gen) {
			break
		}
		if index > 0 {
			if errSleep := workBuddySleep(ctx, abort, workBuddyAccountGap); errSleep != nil {
				break
			}
			if !w.workBuddyCycleActive(gen) {
				break
			}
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
			outcomes[index] = workBuddyProbeOutcome{id: item.id, priority: item.priority, err: errFetch}
			continue
		}
		outcomes[index] = workBuddyProbeOutcome{id: item.id, observedAt: observedAt, packages: packages, priority: item.priority, ok: true}
	}
	catalog := make([]WorkBuddyObservation, 0, len(items))
	listed := make(map[string]struct{}, len(items))
	for index, item := range items {
		listed[item.id] = struct{}{}
		outcome := outcomes[index]
		if outcome.ok {
			obs := workBuddyObservationFromPackages(outcome.id, outcome.observedAt, outcome.packages, outcome.priority, preferUsed)
			catalog = append(catalog, obs)
			lastSuccess[item.id] = workBuddyCleanLastSuccess(obs)
			remaining := workBuddyQualifyingPackages(outcome.packages, outcome.observedAt)
			if len(remaining) == 0 {
				continue
			}
			next[item.id] = workBuddyGlobalEntry{observedAt: outcome.observedAt, packages: cloneWorkBuddyPackages(remaining)}
			continue
		}
		errFetch := outcome.err
		if errFetch == nil {
			errFetch = errWorkBuddyProbeFailed
		}
		reason := workBuddyShortError(errFetch)
		if last, ok := lastSuccess[item.id]; ok && !workBuddyDefinitiveFailure(errFetch) {
			catalog = append(catalog, workBuddyStaleOverlay(last, reason))
			continue
		}
		catalog = append(catalog, workBuddyErrorStub(item.id, item.priority, reason))
	}
	for id := range lastSuccess {
		if _, ok := listed[id]; !ok {
			delete(lastSuccess, id)
		}
	}
	return next, catalog, lastSuccess
}

func workBuddyObservationFromPackages(id string, observedAt time.Time, packages []freetier.PackageCredit, priority int, preferUsed bool) WorkBuddyObservation {
	pkg, eligible := workBuddyDisplayPackage(packages, observedAt, preferUsed)
	return WorkBuddyObservation{
		AuthID:      id,
		ObservedAt:  observedAt,
		PackageName: pkg.Name,
		Remain:      pkg.Remain,
		Total:       pkg.Total,
		ExpiresAt:   pkg.ExpiresAt,
		Eligible:    eligible,
		Priority:    priority,
		Packages:    cloneWorkBuddyPackages(workBuddyConsoleNamedPackages(packages)),
	}
}

func workBuddyDisplayPackage(packages []freetier.PackageCredit, now time.Time, preferUsed bool) (freetier.PackageCredit, bool) {
	if best, found := workBuddyRankPackage(packages, now, preferUsed); found {
		return best, true
	}
	var fallback freetier.PackageCredit
	has := false
	for _, pkg := range packages {
		if !workBuddyTargetPackage(pkg.Name) {
			continue
		}
		if !has || workBuddyPackagePref(pkg.Name) < workBuddyPackagePref(fallback.Name) {
			fallback = pkg
			has = true
		}
	}
	if has {
		fallback.Name = WorkBuddyRemainingBarNames[workBuddyPackagePref(fallback.Name)]
	}
	return fallback, false
}

func workBuddyPackagePref(name string) int {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "free plan subscription":
		return 0
	case "check-in bonus credits":
		return 1
	default:
		return 2
	}
}

// PickWorkBuddyGlobalExpiry chooses one auth ID from candidates using only the separate
// in-memory WorkBuddy Global fill-first snapshot. Signature matches a scheduler hook of shape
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

	preferUsed := w.ranking.PreferUsed()
	bestID := ""
	var bestKey workBuddyRankKey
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
		pkg, okPkg := workBuddyRankPackage(entry.packages, now, preferUsed)
		if !okPkg {
			continue
		}
		key := workBuddyRankKeyFromPackage(candidate.ID, candidate.Priority, pkg, true)
		if !found || workBuddyRankLess(key, bestKey, preferUsed) {
			found = true
			bestID = candidate.ID
			bestKey = key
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
