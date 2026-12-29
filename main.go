// Command expiring-first is a CLIProxyAPI scheduler plugin built as a C shared library.
// See internal/router for the routing behavior.
package main

/*
#include <stdint.h>
#include <stdlib.h>

typedef struct {
	void* ptr;
	size_t len;
} cliproxy_buffer;

typedef int (*cliproxy_host_call_fn)(void*, const char*, const uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_host_free_fn)(void*, size_t);

typedef struct {
	uint32_t abi_version;
	void* host_ctx;
	cliproxy_host_call_fn call;
	cliproxy_host_free_fn free_buffer;
} cliproxy_host_api;

typedef int (*cliproxy_plugin_call_fn)(char*, uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_plugin_free_fn)(void*, size_t);
typedef void (*cliproxy_plugin_shutdown_fn)(void);

typedef struct {
	uint32_t abi_version;
	cliproxy_plugin_call_fn call;
	cliproxy_plugin_free_fn free_buffer;
	cliproxy_plugin_shutdown_fn shutdown;
} cliproxy_plugin_api;

extern int cliproxyPluginCall(char*, uint8_t*, size_t, cliproxy_buffer*);
extern void cliproxyPluginFree(void*, size_t);
extern void cliproxyPluginShutdown(void);

static const cliproxy_host_api* stored_host;

static void store_host_api(const cliproxy_host_api* host) {
	stored_host = host;
}

static int call_host_api(const char* method, const uint8_t* request, size_t request_len, cliproxy_buffer* response) {
	if (stored_host == NULL || stored_host->call == NULL) {
		return 1;
	}
	return stored_host->call(stored_host->host_ctx, method, request, request_len, response);
}

static void free_host_buffer(void* ptr, size_t len) {
	if (stored_host != NULL && stored_host->free_buffer != NULL && ptr != NULL) {
		stored_host->free_buffer(ptr, len);
	}
}
*/
import "C"

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/karlorz/cpa-expiring-first/internal/console"
	"github.com/karlorz/cpa-expiring-first/internal/live"
	"github.com/karlorz/cpa-expiring-first/internal/probe"
	"github.com/karlorz/cpa-expiring-first/internal/probe/host"
	"github.com/karlorz/cpa-expiring-first/internal/router"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// version is set at release build time with -ldflags "-X main.version=<version>".
var version = "dev"

const repository = "https://github.com/karlorz/cpa-expiring-first"

// hostStateTTL bounds how stale a host auth listing may be. A burst of picks while the pinned
// credential is absent shares one host.auth.list call.
const hostStateTTL = 2 * time.Second

// quotaCheckTTL bounds how often picks check the quota file for changes.
const quotaCheckTTL = 2 * time.Second

// shutdownGrace bounds how long shutdown waits for the probe loop to finish its cycle.
const shutdownGrace = 5 * time.Second

// memoryQuota holds the probe readings; the scheduler ranks on these unless a quota file
// overrides an individual account.
var memoryQuota = router.NewMemoryQuota()

var scheduler = router.NewScheduler(router.DefaultConfig(), router.NewCachedInspector(listHostAuthStates, hostStateTTL))

// probeWorker refreshes the in-process readings on the configured interval.
var probeWorker = probe.NewWorker(memoryQuota)

// liveSelector handles Codex Live requests from this plugin's own allowlist.
var liveSelector = live.NewSelector()

// consoleHandler serves the read-only status page and the quota and pins routes.
var consoleHandler = console.NewHandler(consoleSources{})

type envelope struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *envelopeError  `json:"error,omitempty"`
}

type envelopeError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type lifecycleRequest struct {
	ConfigYAML []byte `json:"config_yaml"`
}

type registration struct {
	SchemaVersion uint32             `json:"schema_version"`
	Metadata      pluginapi.Metadata `json:"metadata"`
	Capabilities  capabilities       `json:"capabilities"`
}

type capabilities struct {
	Scheduler bool `json:"scheduler"`
	// SchedulerAcrossPriorities lets the plugin see lower-priority credentials, which it
	// needs to stay on a failover credential after a higher-priority one recovers.
	SchedulerAcrossPriorities bool `json:"scheduler_across_priorities"`
	// ManagementAPI exposes the read-only pins route, guarded by the host's management key.
	ManagementAPI bool `json:"management_api"`
}

type managementRegistration struct {
	Routes    []pluginapi.ManagementRoute `json:"routes,omitempty"`
	Resources []pluginapi.ResourceRoute   `json:"resources,omitempty"`
}

type managementRequest struct {
	Method  string              `json:"Method"`
	Path    string              `json:"Path"`
	Query   map[string][]string `json:"Query"`
	Headers http.Header         `json:"Headers"`
	// Body arrives base64-encoded, because the host marshals the request body as a byte slice.
	Body []byte `json:"Body"`
}

type hostLogRequest struct {
	Level   string         `json:"level"`
	Message string         `json:"message"`
	Fields  map[string]any `json:"fields,omitempty"`
}

func main() {}

//export cliproxy_plugin_init
func cliproxy_plugin_init(host *C.cliproxy_host_api, plugin *C.cliproxy_plugin_api) C.int {
	if plugin == nil {
		return 1
	}
	C.store_host_api(host)
	plugin.abi_version = C.uint32_t(pluginabi.ABIVersion)
	plugin.call = C.cliproxy_plugin_call_fn(C.cliproxyPluginCall)
	plugin.free_buffer = C.cliproxy_plugin_free_fn(C.cliproxyPluginFree)
	plugin.shutdown = C.cliproxy_plugin_shutdown_fn(C.cliproxyPluginShutdown)
	return 0
}

//export cliproxyPluginCall
func cliproxyPluginCall(method *C.char, request *C.uint8_t, requestLen C.size_t, response *C.cliproxy_buffer) C.int {
	if response != nil {
		response.ptr = nil
		response.len = 0
	}
	if method == nil {
		writeResponse(response, errorEnvelope("invalid_method", "method is required"))
		return 1
	}
	var requestBytes []byte
	if request != nil && requestLen > 0 {
		requestBytes = C.GoBytes(unsafe.Pointer(request), C.int(requestLen))
	}
	raw, errHandle := handleMethod(C.GoString(method), requestBytes)
	if errHandle != nil {
		writeResponse(response, errorEnvelope("plugin_error", errHandle.Error()))
		return 1
	}
	writeResponse(response, raw)
	return 0
}

//export cliproxyPluginFree
func cliproxyPluginFree(ptr unsafe.Pointer, _ C.size_t) {
	if ptr != nil {
		C.free(ptr)
	}
}

//export cliproxyPluginShutdown
func cliproxyPluginShutdown() {
	// Stop the probe loop before the host unloads the library, so no cycle calls back into a
	// host that is going away.
	ctx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	probeWorker.Stop(ctx)
}

func handleMethod(method string, request []byte) ([]byte, error) {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		if errConfigure := configure(request); errConfigure != nil {
			return nil, errConfigure
		}
		return okEnvelope(pluginRegistration())
	case pluginabi.MethodSchedulerPick:
		return pick(request)
	case pluginabi.MethodManagementRegister:
		return okEnvelope(managementRegistration{
			Routes:    console.Routes(),
			Resources: console.Resources(),
		})
	case pluginabi.MethodManagementHandle:
		return handleManagement(request)
	default:
		return errorEnvelope("unknown_method", "unknown method: "+method), nil
	}
}

func configure(raw []byte) error {
	var req lifecycleRequest
	if len(raw) > 0 {
		if errUnmarshal := json.Unmarshal(raw, &req); errUnmarshal != nil {
			return fmt.Errorf("decode lifecycle request: %w", errUnmarshal)
		}
	}
	cfg, errParse := router.ParseConfig(req.ConfigYAML)
	if errParse != nil {
		return errParse
	}
	scheduler.Configure(cfg)
	attachPinsFile(cfg.PinsFile())
	attachQuotaFile(cfg.QuotaFile(), cfg.MaxAge())
	attachLive(cfg)
	attachLiveState(cfg.LiveStateFile())
	attachLiveFallbackOrder(cfg)
	liveAccessLogMu.Lock()
	liveAccessLogPath = cfg.LiveAccessLog()
	liveAccessLogMu.Unlock()
	probeWorker.Configure(cfg)
	attachFillFirstPinsFile(router.ResolveFillFirstPinsFile(cfg))
	probeWorker.SetBeforeCodexPriorityWrite(prepareLiveFallbackOrder)
	probeWorker.SetLog(logWarn)
	probeWorker.Start(hostCallbacks{})
	return nil
}

// attachLive copies this plugin's own Live Voice settings into the selector.
func attachLive(cfg router.Config) {
	liveSelector.Configure(live.Config{
		AuthIDs:    cfg.LiveAuthIDs(),
		Strategy:   live.DefaultStrategy,
		FailClosed: cfg.FailClosed(),
	})
}

var liveFallbackOrder live.FallbackOrder
var liveFallbackMu sync.Mutex

func attachLiveFallbackOrder(cfg router.Config) {
	liveFallbackMu.Lock()
	defer liveFallbackMu.Unlock()
	base := cfg.LiveStateFile()
	if base == "" {
		base = router.ResolveFillFirstPinsFile(cfg)
	}
	path := filepath.Join(filepath.Dir(base), live.FallbackOrderFileName)
	order, err := liveFallbackOrder.SetPath(path)
	if err != nil {
		logWarn("expiring-first: Live fallback state invalid; Codex priority writes held")
	}
	liveSelector.SetFallbackOrder(order)
}

func prepareLiveFallbackOrder(files []host.AuthFile) bool {
	liveFallbackMu.Lock()
	defer liveFallbackMu.Unlock()
	candidates := make([]pluginapi.SchedulerAuthCandidate, 0, len(files))
	for _, file := range files {
		provider := strings.ToLower(strings.TrimSpace(file.Provider))
		if provider == "" {
			provider = strings.ToLower(strings.TrimSpace(file.Type))
		}
		if provider == "codex" && file.ID != "" {
			candidates = append(candidates, pluginapi.SchedulerAuthCandidate{ID: file.ID, Provider: provider, Priority: file.Priority})
		}
	}
	order, err := liveFallbackOrder.Observe(candidates)
	if err != nil {
		liveSelector.HoldFallbackOrder()
		logWarn("expiring-first: Live fallback state not durable; Codex priority writes held")
		return false
	}
	liveSelector.SetFallbackOrder(order)
	return true
}

var (
	liveStateMu sync.Mutex
	// liveStatePath is the live-state file currently attached; "" keeps last-used in memory only.
	liveStatePath string
	liveStateFile live.StateFile

	liveAccessLogMu sync.Mutex
	// liveAccessLogPath is the gin access log scanned for Live POST 429s; "" disables the scan.
	liveAccessLogPath string
)

// attachLiveState restores last-used Live picks, remembered Live limits, and the Live decision
// audit from path. Reattaching the same path keeps in-memory state, so a reconfigure does not
// replace a newer pick with an older file.
func attachLiveState(path string) {
	liveStateMu.Lock()
	defer liveStateMu.Unlock()
	if path == liveStatePath {
		return
	}
	liveStatePath = path
	if path == "" {
		liveStateFile = live.StateFile{}
		return
	}
	file := live.NewStateFile(path)
	liveStateFile = file
	saved, errLoad := file.Load()
	if errLoad != nil {
		logWarn(fmt.Sprintf("expiring-first: ignoring saved live state: %v", errLoad))
		return
	}
	liveSelector.Restore(saved)
}

func saveLiveState() {
	liveStateMu.Lock()
	path := liveStatePath
	file := liveStateFile
	liveStateMu.Unlock()
	if path == "" {
		return
	}
	if errSave := file.Save(liveSelector.Snapshot()); errSave != nil {
		logWarn(fmt.Sprintf("expiring-first: saving live state failed: %v", errSave))
	}
}

// noteLiveAccessLog remembers a Live usage limit when the previous Live pick was followed by a
// POST /v1/realtime/calls 429. The host listing often omits that Codex Live error; without a
// parsed resets_at the skip lasts AccessLogLimitWindow (one hour), not a week.
func noteLiveAccessLog() {
	liveAccessLogMu.Lock()
	path := liveAccessLogPath
	liveAccessLogMu.Unlock()
	if path == "" {
		return
	}
	stats := liveSelector.Stats()
	if stats.LastAuthID == "" || stats.LastAt.IsZero() {
		return
	}
	call, ok := live.LastRealtimeCallAfterFile(path, stats.LastAt)
	if !ok || call.Status != 429 {
		return
	}
	until := call.At.Add(live.AccessLogLimitWindow)
	liveSelector.RememberLimit(stats.LastAuthID, until)
	_ = hostLog(hostLogRequest{
		Level: "info",
		Message: fmt.Sprintf("expiring-first live: remembered usage limit until %s after POST /v1/realtime/calls 429",
			until.UTC().Format(time.RFC3339)),
	})
}

var (
	quotaFileMu sync.Mutex
	// quotaFilePath is the quota file currently attached to the scheduler; "" when none.
	quotaFilePath   string
	quotaFileMaxAge time.Duration
	// quotaAttached records that the overlay has been given to the scheduler at least once, so
	// the default empty path still attaches it on the first configure.
	quotaAttached bool
)

// attachQuotaFile makes the file overlay use path, or keeps the probe readings alone when path
// is empty. Reattaching the same path keeps the cached readings.
func attachQuotaFile(path string, maxAge time.Duration) {
	quotaFileMu.Lock()
	defer quotaFileMu.Unlock()
	if quotaAttached && path == quotaFilePath && maxAge == quotaFileMaxAge {
		return
	}
	quotaFilePath = path
	quotaFileMaxAge = maxAge
	quotaAttached = true
	var file router.QuotaSource
	if path != "" {
		file = router.NewQuotaFile(path, quotaCheckTTL, func(err error) {
			logWarn(fmt.Sprintf("expiring-first: quota file: %v", err))
		})
	}
	quotaOverlay := router.NewOverlayQuota(memoryQuota, file, maxAge)
	scheduler.UseQuota(quotaOverlay)
}

var (
	pinsFileMu sync.Mutex
	// pinsFilePath is the pins file currently attached to the scheduler; "" when none.
	pinsFilePath string

	fillFirstPinsMu sync.Mutex
	// fillFirstPinsPath is where operator fill-first pins are saved; "" means memory only.
	fillFirstPinsPath string
)

// attachPinsFile restores pins from path and saves every later change there. It does nothing
// when path is already attached, so a reconfigure never replaces live pins with older saved ones.
// A file that cannot be read is logged and replaced on the next save: losing pins only sends
// routes back to priority order, which must not stop the plugin from loading.
func attachPinsFile(path string) {
	pinsFileMu.Lock()
	defer pinsFileMu.Unlock()
	if path == pinsFilePath {
		return
	}
	pinsFilePath = path
	if path == "" {
		scheduler.Persist(nil, nil)
		return
	}

	file := router.NewPinFile(path)
	saved, errLoad := file.Load()
	if errLoad != nil {
		logWarn(fmt.Sprintf("expiring-first: ignoring saved pins: %v", errLoad))
	}
	scheduler.Persist(saved, func(pins []router.SavedPin) {
		if errSave := file.Save(pins); errSave != nil {
			logWarn(fmt.Sprintf("expiring-first: saving pins failed: %v", errSave))
		}
	})
}

// attachFillFirstPinsFile restores operator fill-first pins from path after every configure.
// Host rearrange reloads empty YAML, so the file is the source of truth once a pin has been saved.
func attachFillFirstPinsFile(path string) {
	fillFirstPinsMu.Lock()
	fillFirstPinsPath = path
	fillFirstPinsMu.Unlock()
	if path == "" {
		return
	}
	pins, errLoad := router.LoadFillFirstPins(path)
	if errLoad != nil {
		logWarn(fmt.Sprintf("expiring-first: ignoring saved fill-first pins: %v", errLoad))
		return
	}
	if pins == nil {
		return
	}
	cfg := scheduler.Configuration().WithFillFirstPins(pins)
	scheduler.Configure(cfg)
	probeWorker.Configure(cfg)
}

// logWarn is best effort: a failed host log call must not affect routing.
func logWarn(message string) {
	_ = hostLog(hostLogRequest{Level: "warn", Message: message})
}

func pick(raw []byte) ([]byte, error) {
	var req pluginapi.SchedulerPickRequest
	if errUnmarshal := json.Unmarshal(raw, &req); errUnmarshal != nil {
		return nil, fmt.Errorf("decode scheduler request: %w", errUnmarshal)
	}
	now := time.Now()
	// Live Voice first. A Live request is never answered by the weekly-soonest ranking. With
	// live_auth_ids, fill-first follows that list. With none, available Codex OAuth credentials
	// are used; if none are eligible the request stays unhandled so the host scheduler decides.
	if live.IsLiveRequest(req) {
		if files, errList := listHostAuthFiles(); errList == nil {
			liveSelector.NoteHostStates(liveHostStates(files), now)
		}
		noteLiveAccessLog()
		if resp, handled := liveSelector.Pick(req); handled {
			saveLiveState()
			logLivePick(resp)
			return okEnvelope(resp)
		}
		return okEnvelope(pluginapi.SchedulerPickResponse{})
	}
	// WorkBuddy Global fill-first ranking runs ahead of scheduler.Pick on its own in-memory
	// snapshot so it never touches shared quota pins. Unhandled WorkBuddy requests still fall
	// through to scheduler.Pick (unhandled for freetier / WorkBuddy) and the host.
	if authID, okPick := probeWorker.PickWorkBuddyGlobal(req); okPick {
		return okEnvelope(pluginapi.SchedulerPickResponse{AuthID: authID, Handled: true})
	}
	resp, moved := scheduler.Pick(req, now)
	if moved != nil {
		logSwitch(*moved)
	}
	maybeClearCooldowns(now)
	return okEnvelope(resp)
}

// cooldownCheckInterval bounds how often picks look for stale quota cooldowns. Quota readings
// change every few minutes, so checking more often finds nothing new.
const cooldownCheckInterval = time.Minute

var (
	cooldownCheckMu sync.Mutex
	// cooldownCheckAt is when the last check started; zero before the first.
	cooldownCheckAt time.Time
)

// maybeClearCooldowns starts a check for stale quota cooldowns at most once per interval. It
// runs in the background so a pick never waits on host callbacks.
func maybeClearCooldowns(now time.Time) {
	cooldownCheckMu.Lock()
	if !cooldownCheckAt.IsZero() && now.Sub(cooldownCheckAt) < cooldownCheckInterval {
		cooldownCheckMu.Unlock()
		return
	}
	cooldownCheckAt = now
	cooldownCheckMu.Unlock()
	go clearStaleCooldowns()
}

// clearStaleCooldowns clears quota cooldowns that newer quota readings show to be over, for
// example after a limit reset was spent on an exhausted account. Without this, the host keeps
// skipping the account until the original reset time.
func clearStaleCooldowns() {
	states, errList := listHostAuthStates()
	if errList != nil {
		return
	}
	liveIDs := scheduler.Configuration().LiveAuthIDs()
	for _, stale := range scheduler.StaleCooldowns(states, time.Now()) {
		if live.MatchesAllowlist(stale.AuthID, liveIDs) {
			continue
		}
		if errReset := resetCooldown(stale.AuthIndex); errReset != nil {
			// Hosts before CLIProxyAPI 8.0.12 lack the callback; each failure is a rare event.
			logWarn(fmt.Sprintf("expiring-first: clearing cooldown of %s failed: %v", stale.AuthID, errReset))
			continue
		}
		_ = hostLog(hostLogRequest{
			Level: "info",
			Message: fmt.Sprintf("expiring-first: cleared cooldown of %s (until %s): quota reading at %s shows quota left",
				stale.AuthID, stale.Until.UTC().Format(time.RFC3339), stale.ReadAt.UTC().Format(time.RFC3339)),
		})
	}
}

// resetCooldown asks the host to clear the quota and cooldown state of one credential.
func resetCooldown(authIndex string) error {
	payload, errMarshal := json.Marshal(pluginapi.HostRoutingResetCooldownRequest{AuthIndex: authIndex})
	if errMarshal != nil {
		return errMarshal
	}
	raw, errCall := callHost(pluginabi.MethodHostRoutingResetCooldown, payload)
	if errCall != nil {
		return errCall
	}
	var resp envelope
	if errUnmarshal := json.Unmarshal(raw, &resp); errUnmarshal != nil {
		return fmt.Errorf("decode %s envelope: %w", pluginabi.MethodHostRoutingResetCooldown, errUnmarshal)
	}
	if !resp.OK {
		if resp.Error != nil {
			return fmt.Errorf("%s: %s", resp.Error.Code, resp.Error.Message)
		}
		return errors.New("host refused")
	}
	return nil
}

func handleManagement(raw []byte) ([]byte, error) {
	var req managementRequest
	if errUnmarshal := json.Unmarshal(raw, &req); errUnmarshal != nil {
		return nil, fmt.Errorf("decode management request: %w", errUnmarshal)
	}
	request := pluginapi.ManagementRequest{
		Method:  req.Method,
		Path:    req.Path,
		Headers: req.Headers,
		Query:   req.Query,
		Body:    req.Body,
	}
	resp, errHandle := consoleHandler.Handle(context.Background(), request)
	if errHandle != nil {
		return nil, errHandle
	}
	return okEnvelope(pluginapi.ManagementResponse{
		StatusCode: resp.StatusCode,
		Headers:    resp.Headers,
		Body:       resp.Body,
	})
}

func logSwitch(moved router.Switch) {
	var why string
	switch moved.Reason {
	case router.ReasonCooldown:
		why = "in cooldown until " + moved.Until.UTC().Format(time.RFC3339)
	case router.ReasonDisabled:
		why = "disabled"
	case router.ReasonQuota:
		if moved.Until.IsZero() {
			why = "quota ranking, window not started"
		} else {
			why = "quota ranking, window resets " + moved.Until.UTC().Format(time.RFC3339)
		}
	default:
		why = fmt.Sprintf("unavailable for %s", moved.MissingFor.Round(time.Second))
	}
	// Best effort: a failed host log call must not affect routing.
	// The host log formatter prints only well-known field names, so the details go in the message.
	_ = hostLog(hostLogRequest{
		Level:   "info",
		Message: fmt.Sprintf("expiring-first: pin moved from %s to %s: %s", moved.From, moved.To, why),
		Fields: map[string]any{
			"provider": moved.Provider,
			"model":    moved.Model,
		},
	})
}

func hostLog(req hostLogRequest) error {
	payload, errMarshal := json.Marshal(req)
	if errMarshal != nil {
		return errMarshal
	}
	_, errCall := callHost(pluginabi.MethodHostLog, payload)
	return errCall
}

// hostAuthEntry is the subset of pluginapi.HostAuthFileEntry the scheduler reads. Status
// messages are deliberately ignored: they can carry raw upstream error text.
type hostAuthEntry struct {
	ID             string    `json:"id"`
	AuthIndex      string    `json:"auth_index"`
	Disabled       bool      `json:"disabled"`
	Unavailable    bool      `json:"unavailable"`
	NextRetryAfter time.Time `json:"next_retry_after"`
	StatusMessage  string    `json:"status_message"`
}

// listHostAuthStates asks the host for every credential's runtime state via host.auth.list.
func listHostAuthFiles() ([]hostAuthEntry, error) {
	raw, errCall := callHost(pluginabi.MethodHostAuthList, []byte("{}"))
	if errCall != nil {
		return nil, errCall
	}
	var resp envelope
	if errUnmarshal := json.Unmarshal(raw, &resp); errUnmarshal != nil {
		return nil, fmt.Errorf("decode host.auth.list envelope: %w", errUnmarshal)
	}
	if !resp.OK {
		return nil, errors.New("host.auth.list failed")
	}
	var result struct {
		Files []hostAuthEntry `json:"files"`
	}
	if errUnmarshal := json.Unmarshal(resp.Result, &result); errUnmarshal != nil {
		return nil, fmt.Errorf("decode host.auth.list result: %w", errUnmarshal)
	}
	return result.Files, nil
}

func listHostAuthStates() (map[string]router.AuthState, error) {
	files, errList := listHostAuthFiles()
	if errList != nil {
		return nil, errList
	}
	// Entries without an ID come from the host's on-disk fallback and describe no runtime state.
	states := make(map[string]router.AuthState, len(files))
	for _, entry := range files {
		if entry.ID != "" {
			states[entry.ID] = router.AuthState{AuthIndex: entry.AuthIndex, Disabled: entry.Disabled, NextRetryAfter: entry.NextRetryAfter}
		}
	}
	return states, nil
}

func liveHostStates(files []hostAuthEntry) []live.HostState {
	states := make([]live.HostState, 0, len(files))
	for _, entry := range files {
		if entry.ID == "" {
			continue
		}
		states = append(states, live.HostState{
			AuthID:         entry.ID,
			Disabled:       entry.Disabled,
			Unavailable:    entry.Unavailable,
			NextRetryAfter: entry.NextRetryAfter,
			StatusMessage:  entry.StatusMessage,
		})
	}
	return states
}

func logLivePick(resp pluginapi.SchedulerPickResponse) {
	if !resp.Handled {
		return
	}
	message := "expiring-first live: "
	switch {
	case resp.Reject:
		message += "rejected; no eligible live_auth_ids credential"
	case resp.AuthID != "":
		message += "picked " + resp.AuthID
	case resp.DelegateBuiltin != "":
		message += "delegated to " + resp.DelegateBuiltin
	default:
		return
	}
	for _, skip := range liveSelector.LastSkips() {
		if skip.AuthID == "" || skip.Reason == "" {
			continue
		}
		message += "; skipped " + skip.AuthID + " (" + skip.Reason + ")"
	}
	_ = hostLog(hostLogRequest{Level: "info", Message: message})
}

// callHost invokes a host callback and returns a copy of its response envelope.
func callHost(method string, payload []byte) ([]byte, error) {
	cMethod := C.CString(method)
	defer C.free(unsafe.Pointer(cMethod))
	body := C.CBytes(payload)
	defer C.free(body)

	var response C.cliproxy_buffer
	status := C.call_host_api(cMethod, (*C.uint8_t)(body), C.size_t(len(payload)), &response)
	var raw []byte
	if response.ptr != nil && response.len > 0 {
		raw = C.GoBytes(response.ptr, C.int(response.len))
	}
	C.free_host_buffer(response.ptr, response.len)
	if status != 0 {
		return nil, fmt.Errorf("%s call failed", method)
	}
	return raw, nil
}

func pluginRegistration() registration {
	return registration{
		SchemaVersion: pluginabi.SchemaVersion,
		Metadata: pluginapi.Metadata{
			Name:             "Expiring First",
			Version:          version,
			Author:           "karlorz",
			GitHubRepository: repository,
			ConfigFields:     configFields(),
		},
		Capabilities: capabilities{
			Scheduler:                 true,
			SchedulerAcrossPriorities: true,
			ManagementAPI:             true,
		},
	}
}

func configFields() []pluginapi.ConfigField {
	return []pluginapi.ConfigField{
		{Name: "providers", Type: pluginapi.ConfigFieldTypeArray, Description: "Provider keys to route, for example claude and codex. Default empty: every provider except freetier / WorkBuddy (FreeTier 2API owns that queue)."},
		{Name: "quota_file", Type: pluginapi.ConfigFieldTypeString, Description: "Optional quota file overlay (schema expiring-first.quota.v1). Default empty: in-process probes."},
		{Name: "max_age", Type: pluginapi.ConfigFieldTypeString, Description: "How old an account quota reading may be before it is ignored. Default 30m."},
		{Name: "reserve_percent", Type: pluginapi.ConfigFieldTypeNumber, Description: "Quota share left untouched: a window counts as exhausted at 100 minus this. Default 0."},
		{Name: "clear_stale_cooldowns", Type: pluginapi.ConfigFieldTypeBoolean, Description: "Clear quota cooldowns that newer quota readings show to be over. Default true. Needs CLIProxyAPI 8.0.12+."},
		{Name: "switch_after", Type: pluginapi.ConfigFieldTypeString, Description: "Sticky fallback: how long the pinned credential must stay unavailable before the pin moves. Default 5m."},
		{Name: "pins_file", Type: pluginapi.ConfigFieldTypeString, Description: "Absolute path of a JSON file that keeps pins across restarts. Default empty: memory only."},
		{Name: "probe_interval", Type: pluginapi.ConfigFieldTypeString, Description: "How often the in-process quota probes refresh every credential reading. Default 5m."},
		{Name: "preview_models", Type: pluginapi.ConfigFieldTypeArray, Description: "Pinned preview routes as {provider, model} objects. Default empty: observed scheduler picks only."},
		{Name: "probe_antigravity_claude_gpt", Type: pluginapi.ConfigFieldTypeBoolean, Description: "Probe Antigravity Claude/GPT/OpenAI quota. Default false: Gemini only."},
		{Name: "write_priorities", Type: pluginapi.ConfigFieldTypeBoolean, Description: "After each probe, write fill-first order into credential priority integers (larger = higher) so CPA fill-first follows that queue. Codex uses weekly-soonest integers; WorkBuddy Global uses applied fill-first 100, 99, 98 when workbuddy_global_expiry_first is on. Default true."},
		{Name: "prefer_used", Type: pluginapi.ConfigFieldTypeBoolean, Description: "Rank accounts that already have usage ahead of unused ones. Applies to WorkBuddy Global fill-first when workbuddy_global_expiry_first is on, and to the existing FreeTier preference. Default true."},
		{Name: "workbuddy_global_expiry_first", Type: pluginapi.ConfigFieldTypeBoolean, Description: "Direct scheduler picks for single-provider freetier / WorkBuddy Global queues by applied fill-first / usage: eligible first, used before unused when prefer_used, Free Plan Subscription before Check-in Bonus Credits, then earliest remaining expiry. write_priorities patches 100, 99, 98 onto WorkBuddy Global credentials only. Default true: FreeTier 2API no longer keeps the queue by default."},
		{Name: "prefer_unused_codex", Type: pluginapi.ConfigFieldTypeBoolean, Description: "Rank unused Codex weekly windows (0% used) first so a real request starts the OpenAI timer. Default true."},
		{Name: "codex_window_start_ping", Type: pluginapi.ConfigFieldTypeBoolean, Description: "Send one tiny jittered Codex responses request when an unused weekly window is still at 0% used after the wait. Default true."},
		{Name: "codex_window_start_after", Type: pluginapi.ConfigFieldTypeString, Description: "How long an unused Codex weekly window may sit at 0% used before the safety request. Default 30m."},
		{Name: "codex_window_start_jitter", Type: pluginapi.ConfigFieldTypeString, Description: "Extra random delay added to codex_window_start_after so unused accounts are not pinged together. Default 10m."},
		{Name: "codex_window_start_model", Type: pluginapi.ConfigFieldTypeString, Description: "Model for the unused Codex weekly safety request. Default gpt-6-luna."},
		{Name: "live_auth_ids", Type: pluginapi.ConfigFieldTypeArray, Description: "Credential IDs allowed for Codex Live/Realtime voice traffic, in fill-first order. Alias: live_oauth_ids. Default empty: all available Codex OAuth credentials in independently saved automatic Live order; if none, host built-in scheduler."},
		{Name: "live_state_file", Type: pluginapi.ConfigFieldTypeString, Description: "Absolute path of a JSON file that keeps last-used Live picks and remembered Live usage-limit deadlines across reloads. Default empty: memory only."},
		{Name: "live_access_log", Type: pluginapi.ConfigFieldTypeString, Description: "Absolute gin access-log path. A POST /v1/realtime/calls 429 after the last Live pick is remembered for 1h when Codex did not give resets_at. Default empty: do not scan logs."},
		{Name: "fail_closed", Type: pluginapi.ConfigFieldTypeBoolean, Description: "Reject a Live request when no configured live_auth_ids credential is available. Default true. Does not apply to the default available-Codex pool."},
		{Name: "fill_first_pins", Type: pluginapi.ConfigFieldTypeArray, Description: "Ordered fill-first pins as {kind: plan|auth, id} objects. Eligible unused Codex weekly periods temporarily precede the pins when prefer_unused_codex is enabled. Then pins take priority in saved order, followed by automatic weekly-soonest. Empty: today's weekly-soonest integers. Does not change live_auth_ids."},
		{Name: "fill_first_pins_file", Type: pluginapi.ConfigFieldTypeString, Description: "Absolute JSON path that keeps fill_first_pins across rearrange and restart. Default: next to live_state_file or pins_file, otherwise expiring-first-fill-first-pins.json in the process working directory."},
	}
}

func okEnvelope(v any) ([]byte, error) {
	raw, errMarshal := json.Marshal(v)
	if errMarshal != nil {
		return nil, errMarshal
	}
	return json.Marshal(envelope{OK: true, Result: raw})
}

func errorEnvelope(code, message string) []byte {
	raw, _ := json.Marshal(envelope{OK: false, Error: &envelopeError{Code: code, Message: message}})
	return raw
}

func writeResponse(response *C.cliproxy_buffer, raw []byte) {
	if response == nil || len(raw) == 0 {
		return
	}
	ptr := C.CBytes(raw)
	if ptr == nil {
		return
	}
	response.ptr = ptr
	response.len = C.size_t(len(raw))
}

// hostCallbacks adapts the C host API to the probe package's callback interface. It performs
// only reads: list credentials, read one credential, and issue an upstream HTTP request.
type hostCallbacks struct{}

func (hostCallbacks) ListAuthFiles(ctx context.Context) ([]host.AuthFile, error) {
	raw, errCall := callHost(pluginabi.MethodHostAuthList, []byte("{}"))
	if errCall != nil {
		return nil, errCall
	}
	result, errDecode := decodeHostResult(raw)
	if errDecode != nil {
		return nil, errDecode
	}
	var list struct {
		Files []host.AuthFile `json:"files"`
	}
	if errUnmarshal := json.Unmarshal(result, &list); errUnmarshal != nil {
		return nil, fmt.Errorf("decode host.auth.list result: %w", errUnmarshal)
	}
	return list.Files, nil
}

func (hostCallbacks) SaveAuth(ctx context.Context, name string, raw json.RawMessage) error {
	payload, errMarshal := json.Marshal(pluginapi.HostAuthSaveRequest{Name: name, JSON: raw})
	if errMarshal != nil {
		return errMarshal
	}
	response, errCall := callHost(pluginabi.MethodHostAuthSave, payload)
	if errCall != nil {
		return errCall
	}
	if _, errDecode := decodeHostResult(response); errDecode != nil {
		return errDecode
	}
	return nil
}

func (hostCallbacks) GetAuth(ctx context.Context, authIndex string) (host.AuthDocument, error) {
	payload, errMarshal := json.Marshal(pluginapi.HostAuthGetRequest{AuthIndex: authIndex})
	if errMarshal != nil {
		return host.AuthDocument{}, errMarshal
	}
	raw, errCall := callHost(pluginabi.MethodHostAuthGet, payload)
	if errCall != nil {
		return host.AuthDocument{}, errCall
	}
	result, errDecode := decodeHostResult(raw)
	if errDecode != nil {
		return host.AuthDocument{}, errDecode
	}
	var document host.AuthDocument
	if errUnmarshal := json.Unmarshal(result, &document); errUnmarshal != nil {
		return host.AuthDocument{}, fmt.Errorf("decode host.auth.get result: %w", errUnmarshal)
	}
	return document, nil
}

func (hostCallbacks) HTTPDo(ctx context.Context, request host.HTTPRequest) (host.HTTPResponse, error) {
	payload, errMarshal := json.Marshal(request)
	if errMarshal != nil {
		return host.HTTPResponse{}, errMarshal
	}
	raw, errCall := callHost(pluginabi.MethodHostHTTPDo, payload)
	if errCall != nil {
		return host.HTTPResponse{}, errCall
	}
	result, errDecode := decodeHostResult(raw)
	if errDecode != nil {
		return host.HTTPResponse{}, errDecode
	}
	var response host.HTTPResponse
	if errUnmarshal := json.Unmarshal(result, &response); errUnmarshal != nil {
		return host.HTTPResponse{}, fmt.Errorf("decode host.http.do result: %w", errUnmarshal)
	}
	return response, nil
}

// decodeHostResult unwraps a host callback envelope and returns its result payload.
func decodeHostResult(raw []byte) (json.RawMessage, error) {
	var resp envelope
	if errUnmarshal := json.Unmarshal(raw, &resp); errUnmarshal != nil {
		return nil, fmt.Errorf("decode host envelope: %w", errUnmarshal)
	}
	if !resp.OK {
		if resp.Error != nil {
			return nil, fmt.Errorf("%s: %s", resp.Error.Code, resp.Error.Message)
		}
		return nil, errors.New("host callback failed")
	}
	return resp.Result, nil
}

// consoleSources adapts the scheduler, the probe worker and the host callbacks to the console
// package's read-only view. It never writes configuration and never calls a provider on its own.
type consoleSources struct{}

func (consoleSources) Pins() []router.PinView { return scheduler.Pins() }

func (consoleSources) Quota() router.Quota { return scheduler.QuotaSnapshot() }

func (consoleSources) Accounts() []probe.Account { return probeWorker.Snapshot().Accounts }

func (consoleSources) PickStats() map[string]router.PickStat { return scheduler.PickStats() }

// Candidates lists the credentials the host offers, grouped by the provider key a pick would
// route on. One listing serves every provider the page previews.
func (consoleSources) Candidates(ctx context.Context) (map[string][]pluginapi.SchedulerAuthCandidate, error) {
	raw, errCall := callHost(pluginabi.MethodHostAuthList, []byte("{}"))
	if errCall != nil {
		return nil, errCall
	}
	result, errDecode := decodeHostResult(raw)
	if errDecode != nil {
		return nil, errDecode
	}
	var list struct {
		Files []pluginapi.HostAuthFileEntry `json:"files"`
	}
	if errUnmarshal := json.Unmarshal(result, &list); errUnmarshal != nil {
		return nil, fmt.Errorf("decode preview candidates: %w", errUnmarshal)
	}
	states := make([]live.HostState, 0, len(list.Files))
	for _, file := range list.Files {
		if file.ID == "" {
			continue
		}
		states = append(states, live.HostState{
			AuthID:         file.ID,
			Disabled:       file.Disabled,
			Unavailable:    file.Unavailable,
			NextRetryAfter: file.NextRetryAfter,
			StatusMessage:  file.StatusMessage,
		})
	}
	liveSelector.NoteHostStates(states, time.Now())
	saveLiveState()
	return previewCandidates(list.Files), nil
}

func previewCandidates(files []pluginapi.HostAuthFileEntry) map[string][]pluginapi.SchedulerAuthCandidate {
	byProvider := make(map[string][]pluginapi.SchedulerAuthCandidate)
	for _, file := range files {
		if file.ID == "" {
			continue
		}
		provider := strings.ToLower(strings.TrimSpace(file.Provider))
		if provider == "" {
			provider = strings.ToLower(strings.TrimSpace(file.Type))
		}
		if provider == "" {
			continue
		}
		byProvider[provider] = append(byProvider[provider], pluginapi.SchedulerAuthCandidate{
			ID: file.ID, Provider: provider, Priority: file.Priority, Status: file.Status,
			Attributes: map[string]string{
				"account_priority": strconv.Itoa(file.Priority),
				"websockets":       strconv.FormatBool(file.Websockets),
				"disabled":         strconv.FormatBool(file.Disabled),
				"unavailable":      strconv.FormatBool(file.Unavailable),
				"next_retry_after": file.NextRetryAfter.Format(time.RFC3339Nano),
				"status_message":   file.StatusMessage,
			},
		})
	}
	return byProvider
}

func (consoleSources) Config() router.Config { return scheduler.Configuration() }

func (consoleSources) Live() live.Config { return liveSelector.Config() }

func (consoleSources) LiveStats() live.Stats { return liveSelector.Stats() }

func (consoleSources) SetFillFirstPins(pins []router.FillFirstPin) error {
	cfg := scheduler.Configuration().WithFillFirstPins(pins)
	scheduler.Configure(cfg)
	probeWorker.Configure(cfg)
	fillFirstPinsMu.Lock()
	path := fillFirstPinsPath
	fillFirstPinsMu.Unlock()
	if path == "" {
		path = router.ResolveFillFirstPinsFile(cfg)
		fillFirstPinsMu.Lock()
		fillFirstPinsPath = path
		fillFirstPinsMu.Unlock()
	}
	if path == "" {
		return nil
	}
	if errSave := router.SaveFillFirstPins(path, pins); errSave != nil {
		logWarn(fmt.Sprintf("expiring-first: saving fill-first pins failed: %v", errSave))
		return errSave
	}
	return nil
}

func (consoleSources) Refresh(ctx context.Context) error {
	before := probeWorker.Snapshot().At
	after := probeWorker.Refresh(ctx, hostCallbacks{})
	if after.At.Equal(before) {
		return errors.New("probe could not publish a new snapshot; a cycle is running or credential listing failed")
	}
	return nil
}

// Enabled reports registration; handled pick counters provide routing evidence.
func (consoleSources) Enabled() bool { return true }

func (consoleSources) Version() string { return version }

func (consoleSources) ProbeInterval() time.Duration { return scheduler.Configuration().ProbeInterval() }

func (consoleSources) LastProbeAt() time.Time { return probeWorker.Snapshot().At }

func (consoleSources) WorkBuddyObservations() []probe.WorkBuddyObservation {
	return probeWorker.WorkBuddyObservations()
}
