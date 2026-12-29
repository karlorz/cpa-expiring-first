package router

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/karlorz/cpa-expiring-first/internal/probe/freetier"
	"gopkg.in/yaml.v3"
)

// DefaultSwitchAfter is how long a pinned credential must stay unavailable before the sticky
// fallback moves the pin. It outlasts CLIProxyAPI's one-minute transient-error cooldown, so a
// single 5xx does not move the pin, while quota exhaustion (cooldowns of hours) does.
const DefaultSwitchAfter = 5 * time.Minute

// DefaultMaxAge is how old an account's quota reading may be before it is ignored. It covers
// two or three missed polls at a ten-minute interval.
const DefaultMaxAge = 30 * time.Minute

// DefaultProbeInterval is how often the in-process probes refresh every credential's readings.
const DefaultProbeInterval = 5 * time.Minute

// DefaultCodexWindowStartAfter is how long an unused Codex weekly window may sit at 0% used
// before a safety request starts the provider timer.
const DefaultCodexWindowStartAfter = 30 * time.Minute

// DefaultCodexWindowStartJitter is the extra random delay added to CodexWindowStartAfter so
// unused accounts are not pinged on a shared clock.
const DefaultCodexWindowStartJitter = 10 * time.Minute

// PreviewModel is one provider+model route the console previews the next pick for. The host
// configures these in preview_models; nothing else invents a route, so the page never shows a
// provider or model the deployment does not use.
type PreviewModel struct {
	Provider string `yaml:"provider" json:"provider"`
	Model    string `yaml:"model" json:"model"`
}

// Config is a validated plugin configuration. Build it with ParseConfig.
type Config struct {
	// providers restricts routing to these provider keys; nil means every provider.
	providers   map[string]struct{}
	switchAfter time.Duration
	// pinsFile is an absolute path where pins are saved across restarts; empty keeps them in memory only.
	pinsFile string
	// quotaFile is an absolute path to the quota file; empty routes stickily only.
	quotaFile string
	maxAge    time.Duration
	// reservePercent is quota left untouched: a window counts as exhausted at 100 - reservePercent.
	reservePercent float64
	// clearCooldowns lets the plugin clear quota cooldowns that newer quota readings show over.
	clearCooldowns bool
	// probeInterval is how often the in-process probes refresh readings.
	probeInterval time.Duration
	// liveAuthIDs is the optional allowlist for Codex Live requests. Empty uses available Codex
	// OAuth credentials; if none are eligible, Live traffic stays with the host.
	liveAuthIDs []string
	// liveStateFile is an absolute path that keeps last-used Live picks and remembered Live
	// usage-limit deadlines across reloads; empty keeps them in memory only.
	liveStateFile string
	// liveAccessLog is an absolute gin access-log path used to remember a Live POST 429 against
	// the previous Live pick; empty disables that scan.
	liveAccessLog string
	// failClosed rejects a Live request when no allowlisted credential is available.
	failClosed bool
	// previewModels lists the provider+model routes the console previews next picks for.
	previewModels []PreviewModel
	// fillFirstPins is the operator pin list applied after weekly-soonest ranking.
	fillFirstPins []FillFirstPin
	// fillFirstPinsFile is an absolute path that keeps operator fill-first pins across reloads.
	fillFirstPinsFile string
	// probeAntigravityClaudeGPT probes Antigravity Claude/GPT/OpenAI quota. Default is off.
	probeAntigravityClaudeGPT bool
	// writePriorities writes fill-first order into credential priority after each probe.
	writePriorities bool
	// preferUsed ranks accounts that already have usage ahead of unused (0% used) accounts.
	// WorkBuddy Global fill-first uses this when workbuddyGlobalExpiryFirst is on. Default true.
	preferUsed bool
	// workbuddyGlobalExpiryFirst enables direct WorkBuddy Global fill-first picks on
	// single-provider freetier / WorkBuddy Global requests. Default true.
	workbuddyGlobalExpiryFirst bool
	// preferUnusedCodex ranks unused Codex weekly windows (0% used) ahead of started ones so
	// a real request starts the OpenAI timer. Default true.
	preferUnusedCodex bool
	// codexWindowStartPing sends one tiny Codex responses request when an unused weekly window
	// is still at 0% used after codexWindowStartAfter. Default true.
	codexWindowStartPing   bool
	codexWindowStartAfter  time.Duration
	codexWindowStartJitter time.Duration
	// codexWindowStartModel is the model used for that safety request. Empty uses gpt-6-luna.
	codexWindowStartModel string
}

// DefaultConfig routes every provider stickily, with no quota file.
func DefaultConfig() Config {
	return Config{
		switchAfter:                DefaultSwitchAfter,
		maxAge:                     DefaultMaxAge,
		clearCooldowns:             true,
		probeInterval:              DefaultProbeInterval,
		failClosed:                 true,
		writePriorities:            true,
		preferUsed:                 true,
		workbuddyGlobalExpiryFirst: true,
		preferUnusedCodex:          true,
		codexWindowStartPing:       true,
		codexWindowStartAfter:      DefaultCodexWindowStartAfter,
		codexWindowStartJitter:     DefaultCodexWindowStartJitter,
	}
}

// ClearCooldowns reports whether stale quota cooldowns are cleared.
func (c Config) ClearCooldowns() bool {
	return c.clearCooldowns
}

// SwitchAfter reports the grace period before an unavailable pinned credential is replaced.
func (c Config) SwitchAfter() time.Duration {
	return c.switchAfter
}

// PinsFile reports where pins are saved, or "" when they live in memory only.
func (c Config) PinsFile() string {
	return c.pinsFile
}

// QuotaFile reports the quota file path, or "" when routing is sticky only.
func (c Config) QuotaFile() string {
	return c.quotaFile
}

// MaxAge reports how old an account's quota reading may be.
func (c Config) MaxAge() time.Duration {
	return c.maxAge
}

// ReservePercent reports the quota share left untouched on every window.
func (c Config) ReservePercent() float64 {
	return c.reservePercent
}

// ProbeInterval reports how often the in-process probes refresh readings.
func (c Config) ProbeInterval() time.Duration {
	if c.probeInterval <= 0 {
		return DefaultProbeInterval
	}
	return c.probeInterval
}

// LiveAuthIDs reports the Codex Live allowlist; empty uses available Codex OAuth credentials.
func (c Config) LiveAuthIDs() []string {
	return c.liveAuthIDs
}

// LiveStateFile reports where last-used Live picks and remembered Live limits are saved.
func (c Config) LiveStateFile() string {
	return c.liveStateFile
}

// LiveAccessLog reports the gin access log scanned for Live POST 429s, or "".
func (c Config) LiveAccessLog() string {
	return c.liveAccessLog
}

// FailClosed reports whether a Live request without an available allowlisted credential is
// rejected rather than delegated to the built-in scheduler.
func (c Config) FailClosed() bool {
	return c.failClosed
}

// PreviewModels reports the provider+model routes the console previews, in configuration order.
// DefaultConfig leaves it empty: the deployment supplies its own routes.
func (c Config) ProbeAntigravityClaudeGPT() bool {
	return c.probeAntigravityClaudeGPT
}

// WritePriorities reports whether fill-first order is written into credential priority.
func (c Config) WritePriorities() bool {
	return c.writePriorities
}

// PreferUsed reports whether accounts with no usage rank after accounts that already have
// usage. WorkBuddy Global fill-first uses this when WorkBuddyGlobalExpiryFirst is on. Default true.
func (c Config) PreferUsed() bool {
	return c.preferUsed
}

// WorkBuddyGlobalExpiryFirst reports whether direct WorkBuddy Global fill-first picks and
// probes are enabled. Default true.
func (c Config) WorkBuddyGlobalExpiryFirst() bool {
	return c.workbuddyGlobalExpiryFirst
}

// PreferUnusedCodex reports whether unused Codex weekly windows rank before started ones.
func (c Config) PreferUnusedCodex() bool {
	return c.preferUnusedCodex
}

// CodexWindowStartPing reports whether unused Codex weekly windows get a safety request.
func (c Config) CodexWindowStartPing() bool {
	return c.codexWindowStartPing
}

// CodexWindowStartAfter reports how long an unused Codex weekly window may sit before a ping.
func (c Config) CodexWindowStartAfter() time.Duration {
	if c.codexWindowStartAfter < 0 {
		return DefaultCodexWindowStartAfter
	}
	return c.codexWindowStartAfter
}

// CodexWindowStartJitter reports the extra random delay added to CodexWindowStartAfter.
func (c Config) CodexWindowStartJitter() time.Duration {
	if c.codexWindowStartJitter < 0 {
		return DefaultCodexWindowStartJitter
	}
	return c.codexWindowStartJitter
}

// CodexWindowStartModel reports the model used for the unused-window safety request.
func (c Config) CodexWindowStartModel() string {
	return strings.TrimSpace(c.codexWindowStartModel)
}

func (c Config) PreviewModels() []PreviewModel {
	if len(c.previewModels) == 0 {
		return nil
	}
	models := make([]PreviewModel, len(c.previewModels))
	copy(models, c.previewModels)
	return models
}

// FillFirstPins reports the operator pin list applied after weekly-soonest ranking.
func (c Config) FillFirstPins() []FillFirstPin {
	return cloneFillFirstPins(c.fillFirstPins)
}

// FillFirstPinsFile reports where operator fill-first pins are saved, or "" when unset.
func (c Config) FillFirstPinsFile() string {
	return c.fillFirstPinsFile
}

// WithFillFirstPins returns a copy with pins replaced. It does not change live_auth_ids.
func (c Config) WithFillFirstPins(pins []FillFirstPin) Config {
	c.fillFirstPins = cloneFillFirstPins(pins)
	return c
}

// ExcludeFromScheduler keeps FreeTier / WorkBuddy outside the shared scheduler and priority
// writes. The separate WorkBuddy Global selector is handled by the probe worker.
func ExcludeFromScheduler(provider string) bool {
	p := normalizeProvider(provider)
	switch p {
	case "freetier", "freetier2api":
		return true
	}
	return freetier.IsProvider(p) || freetier.IsProvider(provider)
}

// Applies reports whether the plugin routes the given provider key.
func (c Config) Applies(provider string) bool {
	if ExcludeFromScheduler(provider) {
		return false
	}
	if c.providers == nil {
		return true
	}
	_, ok := c.providers[normalizeProvider(provider)]
	return ok
}

// Providers reports the configured provider restriction, or nil when every provider is routed.
func (c Config) Providers() []string {
	if c.providers == nil {
		return nil
	}
	keys := make([]string, 0, len(c.providers))
	for key := range c.providers {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

type rawConfig struct {
	Providers                  []string       `yaml:"providers"`
	SwitchAfter                string         `yaml:"switch_after"`
	PinsFile                   string         `yaml:"pins_file"`
	QuotaFile                  string         `yaml:"quota_file"`
	MaxAge                     string         `yaml:"max_age"`
	ReservePercent             *float64       `yaml:"reserve_percent"`
	ClearCooldowns             *bool          `yaml:"clear_stale_cooldowns"`
	ProbeInterval              string         `yaml:"probe_interval"`
	LiveAuthIDs                []string       `yaml:"live_auth_ids"`
	LiveOAuthIDs               []string       `yaml:"live_oauth_ids"`
	LiveStateFile              string         `yaml:"live_state_file"`
	LiveAccessLog              string         `yaml:"live_access_log"`
	FailClosed                 *bool          `yaml:"fail_closed"`
	PreviewModels              []PreviewModel `yaml:"preview_models"`
	ProbeAntigravityClaudeGPT  *bool          `yaml:"probe_antigravity_claude_gpt"`
	WritePriorities            *bool          `yaml:"write_priorities"`
	PreferUsed                 *bool          `yaml:"prefer_used"`
	WorkBuddyGlobalExpiryFirst *bool          `yaml:"workbuddy_global_expiry_first"`
	PreferUnusedCodex          *bool          `yaml:"prefer_unused_codex"`
	CodexWindowStartPing       *bool          `yaml:"codex_window_start_ping"`
	CodexWindowStartAfter      string         `yaml:"codex_window_start_after"`
	CodexWindowStartJitter     string         `yaml:"codex_window_start_jitter"`
	CodexWindowStartModel      string         `yaml:"codex_window_start_model"`
	FillFirstPins              []FillFirstPin `yaml:"fill_first_pins"`
	FillFirstPinsFile          string         `yaml:"fill_first_pins_file"`
}

// ParseConfig decodes the plugins.configs.expiring-first YAML block. Unknown keys such as
// enabled and priority belong to the host and are ignored.
func ParseConfig(raw []byte) (Config, error) {
	var parsed rawConfig
	if errUnmarshal := yaml.Unmarshal(raw, &parsed); errUnmarshal != nil {
		return Config{}, fmt.Errorf("decode config: %w", errUnmarshal)
	}

	cfg := DefaultConfig()
	var errDuration error
	if cfg.switchAfter, errDuration = parseDuration("switch_after", parsed.SwitchAfter, cfg.switchAfter, 0); errDuration != nil {
		return Config{}, errDuration
	}
	if cfg.maxAge, errDuration = parseDuration("max_age", parsed.MaxAge, cfg.maxAge, time.Minute); errDuration != nil {
		return Config{}, errDuration
	}
	if cfg.probeInterval, errDuration = parseDuration("probe_interval", parsed.ProbeInterval, cfg.probeInterval, time.Minute); errDuration != nil {
		return Config{}, errDuration
	}

	var errPath error
	if cfg.pinsFile, errPath = parsePath("pins_file", parsed.PinsFile); errPath != nil {
		return Config{}, errPath
	}
	if cfg.quotaFile, errPath = parsePath("quota_file", parsed.QuotaFile); errPath != nil {
		return Config{}, errPath
	}
	if cfg.liveStateFile, errPath = parsePath("live_state_file", parsed.LiveStateFile); errPath != nil {
		return Config{}, errPath
	}
	if cfg.liveAccessLog, errPath = parsePath("live_access_log", parsed.LiveAccessLog); errPath != nil {
		return Config{}, errPath
	}
	if cfg.fillFirstPinsFile, errPath = parsePath("fill_first_pins_file", parsed.FillFirstPinsFile); errPath != nil {
		return Config{}, errPath
	}

	if parsed.ReservePercent != nil {
		reserve := *parsed.ReservePercent
		if reserve < 0 || reserve >= 100 {
			return Config{}, fmt.Errorf("reserve_percent must be at least 0 and below 100, got %v", reserve)
		}
		cfg.reservePercent = reserve
	}
	if parsed.ClearCooldowns != nil {
		cfg.clearCooldowns = *parsed.ClearCooldowns
	}
	if parsed.FailClosed != nil {
		cfg.failClosed = *parsed.FailClosed
	}
	if parsed.ProbeAntigravityClaudeGPT != nil {
		cfg.probeAntigravityClaudeGPT = *parsed.ProbeAntigravityClaudeGPT
	}
	if parsed.WritePriorities != nil {
		cfg.writePriorities = *parsed.WritePriorities
	}
	if parsed.PreferUsed != nil {
		cfg.preferUsed = *parsed.PreferUsed
	}
	if parsed.WorkBuddyGlobalExpiryFirst != nil {
		cfg.workbuddyGlobalExpiryFirst = *parsed.WorkBuddyGlobalExpiryFirst
	}
	if parsed.PreferUnusedCodex != nil {
		cfg.preferUnusedCodex = *parsed.PreferUnusedCodex
	}
	if parsed.CodexWindowStartPing != nil {
		cfg.codexWindowStartPing = *parsed.CodexWindowStartPing
	}
	if cfg.codexWindowStartAfter, errDuration = parseDuration("codex_window_start_after", parsed.CodexWindowStartAfter, cfg.codexWindowStartAfter, 0); errDuration != nil {
		return Config{}, errDuration
	}
	if cfg.codexWindowStartJitter, errDuration = parseDuration("codex_window_start_jitter", parsed.CodexWindowStartJitter, cfg.codexWindowStartJitter, 0); errDuration != nil {
		return Config{}, errDuration
	}
	if model := strings.TrimSpace(parsed.CodexWindowStartModel); model != "" {
		cfg.codexWindowStartModel = model
	}

	seenLive := make(map[string]struct{}, len(parsed.LiveAuthIDs)+len(parsed.LiveOAuthIDs))
	appendLiveID := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, okSeen := seenLive[id]; okSeen {
			return
		}
		seenLive[id] = struct{}{}
		cfg.liveAuthIDs = append(cfg.liveAuthIDs, id)
	}
	for _, id := range parsed.LiveAuthIDs {
		appendLiveID(id)
	}
	for _, id := range parsed.LiveOAuthIDs {
		appendLiveID(id)
	}

	for _, provider := range parsed.Providers {
		key := normalizeProvider(provider)
		if key == "" {
			continue
		}
		if cfg.providers == nil {
			cfg.providers = make(map[string]struct{}, len(parsed.Providers))
		}
		cfg.providers[key] = struct{}{}
	}

	seenPreview := make(map[PreviewModel]struct{}, len(parsed.PreviewModels))
	for index, preview := range parsed.PreviewModels {
		provider := normalizeProvider(preview.Provider)
		model := strings.TrimSpace(preview.Model)
		if provider == "" || model == "" {
			return Config{}, fmt.Errorf("preview_models[%d] needs both a provider and a model", index)
		}
		entry := PreviewModel{Provider: provider, Model: model}
		if _, okSeen := seenPreview[entry]; okSeen {
			continue
		}
		seenPreview[entry] = struct{}{}
		cfg.previewModels = append(cfg.previewModels, entry)
	}

	pins, errPins := normalizeFillFirstPins(parsed.FillFirstPins)
	if errPins != nil {
		return Config{}, errPins
	}
	cfg.fillFirstPins = pins
	return cfg, nil
}

// parseDuration reads an optional Go duration that must be at least minimum.
func parseDuration(name, value string, fallback, minimum time.Duration) (time.Duration, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return fallback, nil
	}
	duration, errParse := time.ParseDuration(value)
	if errParse != nil {
		return 0, fmt.Errorf("%s: %w", name, errParse)
	}
	if duration < minimum {
		return 0, fmt.Errorf("%s must be at least %s, got %s", name, minimum, value)
	}
	return duration, nil
}

// parsePath reads an optional absolute path. The host's working directory is not part of its
// contract, so a relative path has no stable meaning.
func parsePath(name, value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	if !filepath.IsAbs(value) {
		return "", fmt.Errorf("%s must be an absolute path, got %s", name, value)
	}
	return filepath.Clean(value), nil
}

func normalizeProvider(provider string) string {
	return strings.ToLower(strings.TrimSpace(provider))
}
