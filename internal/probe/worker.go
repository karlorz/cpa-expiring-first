// Package probe runs the in-process quota probes and keeps their latest readings in memory.
//
// The worker probes Antigravity, Claude, Codex and xAI credentials through the host's HTTP
// transport, never through the provider SDKs, and publishes one snapshot per cycle. After a
// cycle it may send one tiny Codex responses request to start an unused weekly window. Picks
// read the snapshot; they never call a provider. When workbuddy_global_expiry_first is enabled,
// positively identified WorkBuddy Global accounts are also probed serially (600ms same-vendor
// gap) into a separate in-memory package-expiry snapshot used only for direct WorkBuddy Global
// picks, never shared router quota or cooldown clears. When write_priorities is on, fill-first
// integers are patched onto WorkBuddy Global credentials only. Other credential JSON writes
// from this package are Codex fill-first integers; stale cooldown clears stay in main.go.
package probe

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/karlorz/cpa-expiring-first/internal/probe/antigravity"
	"github.com/karlorz/cpa-expiring-first/internal/probe/claude"
	"github.com/karlorz/cpa-expiring-first/internal/probe/codex"
	"github.com/karlorz/cpa-expiring-first/internal/probe/host"
	"github.com/karlorz/cpa-expiring-first/internal/probe/reading"
	"github.com/karlorz/cpa-expiring-first/internal/probe/xai"
	"github.com/karlorz/cpa-expiring-first/internal/router"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// DefaultInterval is how often the worker refreshes every credential's quota readings.
const DefaultInterval = 5 * time.Minute

// maxConcurrentProbes bounds how many Antigravity, Claude, Codex and xAI probes run at once, so
// one slow provider cannot delay the whole cycle without limit. WorkBuddy Global usage fetches
// are same-vendor serial with workBuddyAccountGap and do not use this bound.
const maxConcurrentProbes = 4

// Account is one credential's latest probe outcome, kept for the console page.
type Account struct {
	AuthID     string
	AuthIndex  string
	Provider   string
	Group      string
	ObservedAt time.Time
	Windows    []reading.Window
	PlanType   reading.PlanType
	Error      string
}

// Snapshot is one probe cycle's complete result.
type Snapshot struct {
	At       time.Time
	Accounts []Account
}

// Quota converts the snapshot into router readings, keyed by auth ID.
func (s Snapshot) Quota() router.Quota {
	if len(s.Accounts) == 0 {
		return nil
	}
	quota := make(router.Quota, len(s.Accounts))
	for _, account := range s.Accounts {
		if len(account.Windows) == 0 {
			continue
		}
		windows := make([]router.QuotaWindow, 0, len(account.Windows))
		for _, window := range account.Windows {
			if window.Minutes <= 0 {
				continue
			}
			windows = append(windows, router.QuotaWindow{
				Minutes:     window.Minutes,
				UsedPercent: window.UsedPercent,
				ResetsAt:    window.ResetsAt,
				Models:      window.Models,
			})
		}
		if len(windows) == 0 {
			continue
		}
		quota[account.AuthID] = router.QuotaAccount{UpdatedAt: account.ObservedAt, Windows: windows, PlanType: string(account.PlanType)}
	}
	return quota
}

// Worker probes every credential on an interval and publishes snapshots. It is safe for
// concurrent use.
type Worker struct {
	memory *router.MemoryQuota

	mu       sync.Mutex
	interval time.Duration
	snapshot Snapshot
	// running guards against overlapping cycles when a refresh is requested while one runs.
	running bool
	// probeAntigravityClaudeGPT probes Antigravity Claude/GPT/OpenAI quota. Default is off.
	probeAntigravityClaudeGPT bool
	writePriorities           bool
	beforeCodexPriorityWrite  func([]host.AuthFile) bool
	ranking                   router.Config
	starter                   *windowStarter
	// workbuddySnapshot holds only this-cycle successful qualifying WorkBuddy Global packages
	// and is guarded by mu. It is replaced atomically per cycle and never written into shared
	// router quota. Stale overlays and error stubs never enter it.
	workbuddySnapshot map[string]workBuddyGlobalEntry
	// workbuddyObservations is the console catalog: one row per currently listed WorkBuddy
	// Global host auth, including stale overlays and error stubs. Picks never read it.
	workbuddyObservations []WorkBuddyObservation
	// workbuddyLastSuccess is the last clean (Stale=false, no fetch error) meter reading per
	// listed auth. Transient failures overlay a copy for display and leave this cache unchanged.
	workbuddyLastSuccess map[string]WorkBuddyObservation
	// workbuddyGen invalidates in-flight WorkBuddy probes across reconfigures and opt-outs.
	workbuddyGen uint64
	// workbuddyAbort is closed by Configure so in-flight same-vendor gap waits return
	// instead of sleeping the full workBuddyAccountGap after opt-out or gen change.
	workbuddyAbort chan struct{}
	// cancel stops the background loop; nil while it is not running.
	cancel context.CancelFunc
	done   chan struct{}
}

// NewWorker returns a worker that publishes readings into memory.
func NewWorker(memory *router.MemoryQuota) *Worker {
	return &Worker{memory: memory, interval: DefaultInterval, starter: newWindowStarter(), workbuddyAbort: make(chan struct{})}
}

// SetLog receives sanitized window-start messages. A nil log discards them.
func (w *Worker) SetLog(log func(string)) {
	w.mu.Lock()
	starter := w.starter
	w.mu.Unlock()
	if starter != nil {
		starter.setLog(log)
	}
}

// SetBeforeCodexPriorityWrite installs the barrier used to preserve automatic Live
// order before any text priority update. False holds Codex writes for this cycle.
func (w *Worker) SetBeforeCodexPriorityWrite(hook func([]host.AuthFile) bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.beforeCodexPriorityWrite = hook
}

// SetInterval changes how often the background loop probes.
func (w *Worker) SetInterval(interval time.Duration) {
	w.mu.Lock()
	if interval <= 0 {
		interval = DefaultInterval
	}
	w.interval = interval
	w.mu.Unlock()
}

// Configure applies probe interval, Antigravity Claude/GPT probing, and priority write-back.
func (w *Worker) Configure(cfg router.Config) {
	interval := cfg.ProbeInterval()
	if interval <= 0 {
		interval = DefaultInterval
	}
	w.mu.Lock()
	w.interval = interval
	w.probeAntigravityClaudeGPT = cfg.ProbeAntigravityClaudeGPT()
	w.writePriorities = cfg.WritePriorities()
	w.ranking = cfg
	w.workbuddyGen++
	if w.workbuddyAbort != nil {
		close(w.workbuddyAbort)
	}
	w.workbuddyAbort = make(chan struct{})
	if !cfg.WorkBuddyGlobalExpiryFirst() {
		w.workbuddySnapshot = nil
		w.workbuddyObservations = nil
		w.workbuddyLastSuccess = nil
	}
	w.mu.Unlock()
}

// ProbeAntigravityClaudeGPT reports whether Antigravity Claude/GPT/OpenAI quota is probed.
func (w *Worker) ProbeAntigravityClaudeGPT() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.probeAntigravityClaudeGPT
}

// Start launches the background loop with an immediate first probe cycle. Each wait re-reads
// the interval, so a reconfigure takes effect without restarting the loop.
func (w *Worker) Start(callbacks host.Callbacks) {
	w.mu.Lock()
	if w.cancel != nil {
		w.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	w.cancel, w.done = cancel, make(chan struct{})
	done := w.done
	w.mu.Unlock()

	go func() {
		defer close(done)
		// First cycle runs off the register stack immediately so weekly-soonest is available
		// without waiting a full probe_interval; later cycles keep the configured cadence.
		w.Refresh(ctx, callbacks)
		timer := time.NewTimer(w.currentInterval())
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			w.Refresh(ctx, callbacks)
			timer.Reset(w.currentInterval())
		}
	}()
}

func (w *Worker) currentInterval() time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.interval <= 0 {
		return DefaultInterval
	}
	return w.interval
}

// Stop ends the background loop and waits for the current cycle to finish.
func (w *Worker) Stop(ctx context.Context) {
	w.mu.Lock()
	cancel, done := w.cancel, w.done
	w.cancel, w.done = nil, nil
	w.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// Snapshot returns the latest published readings.
func (w *Worker) Snapshot() Snapshot {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.snapshot
}

// Refresh runs one probe cycle and publishes it. It returns the snapshot it published, or the
// previous one when a cycle was already running or the host gave no credentials.
func (w *Worker) Refresh(ctx context.Context, callbacks host.Callbacks) Snapshot {
	w.mu.Lock()
	if w.running {
		previous := w.snapshot
		w.mu.Unlock()
		return previous
	}
	w.running = true
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		w.running = false
		w.mu.Unlock()
	}()

	client := host.NewClient(callbacks)
	credentials, errList := listCredentials(ctx, client)
	if errList != nil {
		// Preserve other providers' readings and the last WorkBuddy catalog. Picks stay
		// fail-closed through max_age on the last successful pick snapshot.
		w.markWorkBuddyCatalogListError(errList)
		return w.Snapshot()
	}
	accounts := retainEvidence(w.Snapshot().Accounts, w.probeAll(ctx, client, credentials))
	if !w.ProbeAntigravityClaudeGPT() {
		accounts = dropClaudeGPTAccounts(accounts)
	}
	snapshot := w.publish(Snapshot{At: time.Now().UTC(), Accounts: accounts})
	w.applyPriorityWrites(ctx, client, snapshot)
	w.startUnusedCodexWindows(ctx, client, credentials, snapshot)
	w.refreshWorkBuddyGlobal(ctx, client)
	return snapshot
}

func (w *Worker) applyPriorityWrites(ctx context.Context, client *host.Client, snapshot Snapshot) {
	if !w.writePriorityEnabled() {
		return
	}
	files, errList := client.ListAuthFiles(ctx)
	if errList != nil {
		return
	}
	w.mu.Lock()
	cfg := w.ranking
	beforeCodexWrite := w.beforeCodexPriorityWrite
	w.mu.Unlock()
	if cfg.MaxAge() == 0 {
		cfg = router.DefaultConfig()
	}
	quota := snapshot.Quota()
	now := snapshot.At
	if now.IsZero() {
		now = time.Now().UTC()
	}
	planByID := make(map[string]string)
	for _, account := range snapshot.Accounts {
		if account.PlanType != "" && account.PlanType != reading.PlanTypeUnknown {
			planByID[account.AuthID] = string(account.PlanType)
		}
	}
	byProvider := make(map[string][]pluginapi.SchedulerAuthCandidate)
	fileByID := make(map[string]host.AuthFile, len(files))
	for _, file := range files {
		if file.ID == "" || file.Disabled {
			continue
		}
		provider := strings.ToLower(strings.TrimSpace(file.Provider))
		if provider == "" {
			provider = strings.ToLower(strings.TrimSpace(file.Type))
		}
		if provider == "" {
			continue
		}
		fileByID[file.ID] = file
		candidate := pluginapi.SchedulerAuthCandidate{
			ID:       file.ID,
			Provider: provider,
			Priority: file.Priority,
		}
		if provider == "codex" {
			candidate.Attributes = map[string]string{
				"unavailable":      strconv.FormatBool(file.Unavailable),
				"next_retry_after": file.NextRetryAfter.Format(time.RFC3339Nano),
			}
		}
		byProvider[provider] = append(byProvider[provider], candidate)
	}
	for provider, candidates := range byProvider {
		if router.ExcludeFromScheduler(provider) {
			continue
		}
		if provider == "codex" && beforeCodexWrite != nil && !beforeCodexWrite(files) {
			continue
		}
		model := "model"
		if provider == "antigravity" {
			model = "gemini"
		}
		rows := router.RankCandidates(candidates, quota, provider, model, now, cfg)
		rows = router.ApplyFillFirstPins(rows, cfg.FillFirstPins(), func(authID string) string {
			return planByID[authID]
		})
		failedWrites := 0
		for _, write := range router.AssignPriorityWrites(rows) {
			file, okFile := fileByID[write.AuthID]
			if !okFile {
				continue
			}
			if err := client.PatchPriority(ctx, file, write.To); err != nil {
				failedWrites++
			}
		}
		if failedWrites > 0 {
			w.mu.Lock()
			starter := w.starter
			w.mu.Unlock()
			if starter != nil {
				starter.report(fmt.Sprintf("expiring-first: %d priority writes failed for provider %s; host priority readback may differ from the rank", failedWrites, provider))
			}
		}
	}
}

func (w *Worker) writePriorityEnabled() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writePriorities
}

func (w *Worker) publish(snapshot Snapshot) Snapshot {
	w.mu.Lock()
	w.snapshot = snapshot
	w.mu.Unlock()
	if w.memory != nil {
		w.memory.Replace(snapshot.Quota())
	}
	return snapshot
}

// probeAll runs one probe per credential, bounded by maxConcurrentProbes.
func (w *Worker) probeAll(ctx context.Context, client *host.Client, credentials []credential) []Account {
	if len(credentials) == 0 {
		return nil
	}
	accounts := make([]Account, len(credentials))
	slots := make(chan struct{}, maxConcurrentProbes)
	var wg sync.WaitGroup
	for index, item := range credentials {
		index, item := index, item
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			accounts[index] = probeCredential(ctx, client, item, w.ProbeAntigravityClaudeGPT())
		}()
	}
	wg.Wait()
	return accounts
}

// probeCredential probes one credential and returns one account entry per model group. An
// Antigravity credential is probed once per group because the provider meters them separately.
func probeCredential(ctx context.Context, client *host.Client, item credential, probeAntigravityClaudeGPT bool) Account {
	now := time.Now().UTC()
	switch item.provider {
	case "antigravity":
		return probeAntigravityCredential(ctx, client, item, now, probeAntigravityClaudeGPT)
	case "claude":
		result := claude.NewProber(client, fixedClock{now: now}).Probe(ctx, claude.ProbeRequest{
			AuthID:           item.id,
			AuthIndex:        item.authIndex,
			AccessToken:      item.material.AccessToken,
			OrganizationUUID: item.material.OrganizationUUID,
			BaseURL:          item.material.BaseURL,
		})
		return Account{
			AuthID:     item.id,
			AuthIndex:  item.authIndex,
			Provider:   item.provider,
			ObservedAt: now,
			Windows:    claude.Windows(result),
			PlanType:   result.PlanType,
			Error:      sanitizeError(result.Error),
		}
	case "xai":
		result := xai.NewProber(client, fixedClock{now: now}).Probe(ctx, xai.ProbeRequest{
			AuthID:      item.id,
			AuthIndex:   item.authIndex,
			AccessToken: item.material.AccessToken,
			BaseURL:     item.material.BaseURL,
			AuthKind:    item.material.AuthKind,
			UserID:      item.material.UserID,
		})
		return Account{
			AuthID:     item.id,
			AuthIndex:  item.authIndex,
			Provider:   item.provider,
			ObservedAt: now,
			Windows:    xai.Windows(result),
			PlanType:   result.PlanType,
			Error:      sanitizeError(result.Error),
		}
	case "codex":
		result := codex.NewProber(client, fixedClock{now: now}).Probe(ctx, codex.ProbeRequest{
			AuthID:      item.id,
			AuthIndex:   item.authIndex,
			AccountID:   item.material.AccountID,
			AccessToken: item.material.AccessToken,
		})
		return Account{
			AuthID:     item.id,
			AuthIndex:  item.authIndex,
			Provider:   item.provider,
			ObservedAt: now,
			Windows:    codex.Windows(result),
			PlanType:   result.PlanType,
			Error:      sanitizeError(result.Error),
		}
	default:
		// Unknown or non-global FreeTier providers never fall through to Codex or a probe URL.
		return Account{
			AuthID:     item.id,
			AuthIndex:  item.authIndex,
			Provider:   item.provider,
			ObservedAt: now,
			Error:      "unsupported probe provider",
		}
	}
}

// probeAntigravityCredential probes both Antigravity model groups. The gemini group's windows
// apply only to Gemini models and the claude_gpt group's only to Claude, GPT and OpenAI models,
// matching how the provider meters them.
func probeAntigravityCredential(ctx context.Context, client *host.Client, item credential, now time.Time, probeClaudeGPT bool) Account {
	prober := antigravity.NewProber(client, fixedClock{now: now})
	account := Account{
		AuthID:     item.id,
		AuthIndex:  item.authIndex,
		Provider:   item.provider,
		ObservedAt: now,
	}
	groups := []antigravity.ModelGroup{antigravity.ModelGroupGemini}
	if probeClaudeGPT {
		groups = append(groups, antigravity.ModelGroupClaudeGPT)
	}
	for _, group := range groups {
		result := prober.Probe(ctx, antigravity.ProbeRequest{
			AuthID:      item.id,
			AuthIndex:   item.authIndex,
			AccessToken: item.material.AccessToken,
			ProjectID:   item.material.ProjectID,
			ModelGroup:  group,
		})
		account.Windows = append(account.Windows, antigravity.WindowsForGroup(result)...)
		if result.PlanType != reading.PlanTypeUnknown {
			account.PlanType = result.PlanType
		}
		if message := sanitizeError(result.Error); message != "" {
			account.Error = joinErrors(account.Error, group+": "+message)
		}
	}
	return account
}

func joinErrors(existing, message string) string {
	if existing == "" {
		return message
	}
	return existing + "; " + message
}

// sanitizeError keeps probe errors short and free of credential-shaped text.
func sanitizeError(message string) string {
	trimmed := host.RedactText(message)
	if len(trimmed) > 240 {
		trimmed = trimmed[:240]
	}
	return trimmed
}

type fixedClock struct {
	now time.Time
}

func (c fixedClock) Now() time.Time {
	return c.now.UTC()
}

// retainEvidence preserves original observation times when a provider cannot refresh a reading.
func retainEvidence(previous, current []Account) []Account {
	old := make(map[string]Account, len(previous))
	for _, account := range previous {
		old[account.AuthID] = account
	}
	for index := range current {
		account := &current[index]
		prior, ok := old[account.AuthID]
		if !ok || account.Error == "" || len(prior.Windows) == 0 {
			continue
		}
		if len(account.Windows) == 0 {
			account.Windows = prior.Windows
			account.ObservedAt = prior.ObservedAt
			continue
		}
		// Partial group success keeps the oldest evidence timestamp for the combined account.
		refreshedGroups := make(map[string]bool)
		for _, fresh := range account.Windows {
			refreshedGroups[strings.Join(fresh.Models, ",")] = true
		}
		for _, window := range prior.Windows {
			if !refreshedGroups[strings.Join(window.Models, ",")] {
				account.Windows = append(account.Windows, window)
				account.ObservedAt = prior.ObservedAt
			}
		}
	}
	return current
}

func dropClaudeGPTAccounts(accounts []Account) []Account {
	for index := range accounts {
		windows := accounts[index].Windows[:0]
		for _, window := range accounts[index].Windows {
			if router.ClaudeGPTWindow(window.Models) {
				continue
			}
			windows = append(windows, window)
		}
		accounts[index].Windows = windows
		accounts[index].Error = dropClaudeGPTError(accounts[index].Error)
	}
	return accounts
}

func dropClaudeGPTError(message string) string {
	parts := strings.Split(message, "; ")
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		if strings.HasPrefix(strings.TrimSpace(part), "claude_gpt:") {
			continue
		}
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			kept = append(kept, trimmed)
		}
	}
	return strings.Join(kept, "; ")
}
