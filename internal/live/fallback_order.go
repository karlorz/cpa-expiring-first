package live

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const fallbackOrderVersion = 1
const fallbackOrderLimit = 4096
const FallbackOrderFileName = "expiring-first-live-fallback-order.json"

// FallbackOrder stores a separate, durable order for the automatic Live pool.
// It contains SHA-256 credential identifiers only, never auth documents or tokens.
// Once observed, an identity's order is stable; new identities append. Eligibility
// (disabled, unavailable, cooldown and Live limits) is still evaluated per pick.
type FallbackOrder struct {
	mu      sync.Mutex
	path    string
	order   []string
	loadErr error
}

type fallbackOrderBody struct {
	Version int      `json:"version"`
	Order   []string `json:"order"`
}

func fallbackIdentity(id string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(id)))
	return hex.EncodeToString(sum[:])
}

// SetPath attaches the durable baseline before any Codex priority write. Invalid
// state fails closed for the writer rather than quietly reseeding from Text ranks.
func (f *FallbackOrder) SetPath(path string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.path != path {
		f.path = path
		f.order, f.loadErr = loadFallbackOrder(path)
	}
	return append([]string(nil), f.order...), f.loadErr
}

// Observe must be passed the full successful host listing before Text writes.
// An initial migration captures current host priority order. New arrivals append
// in the same deterministic host order, never moving previously observed IDs.
func (f *FallbackOrder) Observe(candidates []pluginapi.SchedulerAuthCandidate) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.loadErr != nil {
		return nil, f.loadErr
	}
	if f.path == "" {
		return nil, errors.New("Live fallback state path unavailable")
	}
	prior := orderByHostFillFirst(liveCapableCandidates(candidates))
	if len(prior) == 0 {
		return nil, errors.New("Live fallback host listing has no candidates")
	}
	next := append([]string(nil), f.order...)
	seen := make(map[string]bool, len(next))
	for _, id := range next {
		seen[id] = true
	}
	for _, row := range prior {
		id := fallbackIdentity(row.ID)
		if !seen[id] {
			next = append(next, id)
			seen[id] = true
		}
	}
	if len(next) > fallbackOrderLimit {
		return nil, errors.New("Live fallback state capacity exceeded")
	}
	if len(next) != len(f.order) {
		if err := saveFallbackOrder(f.path, next); err != nil {
			return nil, err
		}
		f.order = next
	}
	return append([]string(nil), f.order...), nil
}

func loadFallbackOrder(path string) ([]string, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("Live fallback state path unavailable")
	}
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !st.Mode().IsRegular() || st.Size() > fallbackOrderLimit*72+1024 {
		return nil, errors.New("Live fallback state is unreadable or invalid")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read Live fallback state: %w", err)
	}
	var body fallbackOrderBody
	if json.Unmarshal(raw, &body) != nil || body.Version != fallbackOrderVersion || len(body.Order) == 0 || len(body.Order) > fallbackOrderLimit {
		return nil, errors.New("invalid Live fallback state schema")
	}
	seen := map[string]bool{}
	for _, id := range body.Order {
		b, err := hex.DecodeString(id)
		if err != nil || len(b) != sha256.Size || id != strings.ToLower(id) || seen[id] {
			return nil, errors.New("invalid Live fallback state identity")
		}
		seen[id] = true
	}
	return body.Order, nil
}

func saveFallbackOrder(path string, order []string) error {
	raw, err := json.MarshalIndent(fallbackOrderBody{Version: fallbackOrderVersion, Order: order}, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".live-fallback-order-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	_, err = tmp.Write(append(raw, '\n'))
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Chmod(name, 0600); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// orderByIndependentFallback uses a stored baseline first. It appends not-yet
// observed credentials in current host order without changing known positions.
func orderByIndependentFallback(matching []pluginapi.SchedulerAuthCandidate, fallback []string) []pluginapi.SchedulerAuthCandidate {
	matching = orderByHostFillFirst(matching)
	if len(fallback) == 0 {
		return matching
	}
	slots := make(map[string]int, len(fallback))
	for i, id := range fallback {
		slots[id] = i + 1
	}
	sort.SliceStable(matching, func(i, j int) bool {
		a, b := slots[fallbackIdentity(matching[i].ID)], slots[fallbackIdentity(matching[j].ID)]
		if a == 0 {
			return false
		}
		if b == 0 {
			return true
		}
		return a < b
	})
	return matching
}
