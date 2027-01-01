package host

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var allWorkBuddyPrioritySentinels = []error{
	ErrWorkBuddyPriorityAuthIndex,
	ErrWorkBuddyPriorityMapping,
	ErrWorkBuddyPriorityPath,
	ErrWorkBuddyPriorityRead,
	ErrWorkBuddyPriorityDocument,
	ErrWorkBuddyPriorityValue,
	ErrWorkBuddyPriorityConflict,
	ErrWorkBuddyPriorityInactive,
	ErrWorkBuddyPrioritySave,
	ErrWorkBuddyPriorityVerify,
}

type wbStrictHost struct {
	mu        sync.Mutex
	dir       string
	listed    []AuthFile
	cache     map[string]json.RawMessage
	diskPaths map[string]string
	docNames  map[string]string
	getErr    map[string]error
	getCalls  map[string]int
	saves     []string
	savedRaw  []json.RawMessage
	httpCalls int
	saveImpl  func(h *wbStrictHost, name string, raw json.RawMessage) error
	getHook   func(h *wbStrictHost, call int, authIndex string, doc AuthDocument) (AuthDocument, error)
}

func newWBStrictHostRaw(t *testing.T, authIndex, name string, diskRaw []byte, listedPriority int) (*wbStrictHost, AuthFile) {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, name)
	if errWrite := os.WriteFile(p, diskRaw, 0o600); errWrite != nil {
		t.Fatal(errWrite)
	}
	file := AuthFile{ID: name, Name: name, AuthIndex: authIndex, Provider: "freetier", Type: "freetier", Priority: listedPriority}
	h := &wbStrictHost{
		dir:       dir,
		listed:    []AuthFile{file},
		cache:     map[string]json.RawMessage{authIndex: json.RawMessage(`{"access_token":"cache-bait-token","priority":100}`)},
		diskPaths: map[string]string{authIndex: p},
		docNames:  map[string]string{authIndex: name},
		getErr:    make(map[string]error),
		getCalls:  make(map[string]int),
	}
	return h, file
}

func (h *wbStrictHost) ListAuthFiles(ctx context.Context) ([]AuthFile, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]AuthFile, len(h.listed))
	copy(out, h.listed)
	return out, nil
}

func (h *wbStrictHost) GetAuth(ctx context.Context, authIndex string) (AuthDocument, error) {
	h.mu.Lock()
	h.getCalls[authIndex]++
	call := h.getCalls[authIndex]
	if errGet := h.getErr[authIndex]; errGet != nil {
		h.mu.Unlock()
		return AuthDocument{}, errGet
	}
	raw := append([]byte(nil), h.cache[authIndex]...)
	doc := AuthDocument{
		AuthIndex: authIndex,
		Name:      h.docNames[authIndex],
		Path:      h.diskPaths[authIndex],
		JSON:      raw,
	}
	hook := h.getHook
	h.mu.Unlock()
	if hook != nil {
		return hook(h, call, authIndex, doc)
	}
	return doc, nil
}

func (h *wbStrictHost) SaveAuth(ctx context.Context, name string, raw json.RawMessage) error {
	h.mu.Lock()
	h.saves = append(h.saves, name)
	h.savedRaw = append(h.savedRaw, append([]byte(nil), raw...))
	impl := h.saveImpl
	h.mu.Unlock()
	if impl != nil {
		return impl(h, name, raw)
	}
	return h.persistDefault(name, raw)
}

func (h *wbStrictHost) persistDefault(name string, raw json.RawMessage) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	for idx, p := range h.diskPaths {
		if filepath.Base(p) != name {
			continue
		}
		if errWrite := os.WriteFile(p, raw, 0o600); errWrite != nil {
			return errWrite
		}
		h.cache[idx] = append([]byte(nil), raw...)
		var obj map[string]json.RawMessage
		if json.Unmarshal(raw, &obj) == nil && obj != nil {
			var pri int
			if json.Unmarshal(obj["priority"], &pri) == nil {
				for i := range h.listed {
					if h.listed[i].AuthIndex == idx {
						h.listed[i].Priority = pri
					}
				}
			}
		}
		return nil
	}
	return errors.New("unknown save name")
}

func (h *wbStrictHost) HTTPDo(ctx context.Context, req HTTPRequest) (HTTPResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.httpCalls++
	return HTTPResponse{}, errors.New("unexpected HTTPDo from priority writer")
}

func (h *wbStrictHost) counts() (int, int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.saves), h.httpCalls
}

func (h *wbStrictHost) path(authIndex string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.diskPaths[authIndex]
}

func (h *wbStrictHost) diskRaw(t *testing.T, authIndex string) []byte {
	t.Helper()
	raw, errRead := os.ReadFile(h.path(authIndex))
	if errRead != nil {
		t.Fatalf("read physical disk: %v", errRead)
	}
	return raw
}

func (h *wbStrictHost) diskPriority(t *testing.T, authIndex string) int {
	t.Helper()
	raw := h.diskRaw(t, authIndex)
	var obj map[string]json.RawMessage
	if errUnmarshal := json.Unmarshal(raw, &obj); errUnmarshal != nil || obj == nil {
		t.Fatalf("disk is not a JSON object: %q", string(raw))
	}
	var pri int
	if errPri := json.Unmarshal(obj["priority"], &pri); errPri != nil {
		t.Fatalf("disk priority not int: %s: %v", string(raw), errPri)
	}
	return pri
}

func assertFixedSanitizedErr(t *testing.T, err error, forbidden ...string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected non-nil error, got nil")
	}
	matched := false
	for _, sentinel := range allWorkBuddyPrioritySentinels {
		if errors.Is(err, sentinel) {
			matched = true
			break
		}
	}
	if !matched {
		t.Fatalf("error %q is not a fixed sanitized sentinel", err.Error())
	}
	msg := err.Error()
	for _, bad := range forbidden {
		if bad != "" && strings.Contains(msg, bad) {
			t.Fatalf("error %q leaked forbidden substring %q", msg, bad)
		}
	}
}

func TestEnsureWorkBuddyPriorityNoopAndVerifiedPatch(t *testing.T) {
	secret := "tok-secret-physical-999"
	t.Run("explicit equal integer is verified noop", func(t *testing.T) {
		h, file := newWBStrictHostRaw(t, "idx-a", "wb-a.json", []byte(`{"access_token":"`+secret+`","priority":100}`), 1)
		client := NewClient(h)
		status, errEnsure := client.EnsureWorkBuddyPriority(context.Background(), file, 100, nil)
		if errEnsure != nil || status != WorkBuddyPriorityVerifiedUnchanged {
			t.Fatalf("status=%v err=%v, want verified unchanged", status, errEnsure)
		}
		saves, httpCalls := h.counts()
		if saves != 0 || httpCalls != 0 {
			t.Fatalf("saves=%d http=%d, want 0/0", saves, httpCalls)
		}
	})

	t.Run("explicit zero target noop for exhausted", func(t *testing.T) {
		h, file := newWBStrictHostRaw(t, "idx-z", "wb-z.json", []byte(`{"priority":0,"access_token":"`+secret+`"}`), 50)
		status, errEnsure := NewClient(h).EnsureWorkBuddyPriority(context.Background(), file, 0, nil)
		if errEnsure != nil || status != WorkBuddyPriorityVerifiedUnchanged {
			t.Fatalf("status=%v err=%v, want verified unchanged", status, errEnsure)
		}
		if saves, _ := h.counts(); saves != 0 {
			t.Fatalf("saves=%d, want 0", saves)
		}
	})

	t.Run("absent priority initializes preserving fields", func(t *testing.T) {
		h, file := newWBStrictHostRaw(t, "idx-a", "wb-a.json", []byte(`{"access_token":"`+secret+`","nested":{"k":"v","n":7}}`), 100)
		status, errEnsure := NewClient(h).EnsureWorkBuddyPriority(context.Background(), file, 99, nil)
		if errEnsure != nil || status != WorkBuddyPriorityPatchedVerified {
			t.Fatalf("status=%v err=%v, want patched+verified", status, errEnsure)
		}
		if saves, httpCalls := h.counts(); saves != 1 || httpCalls != 0 {
			t.Fatalf("saves=%d http=%d, want 1/0", saves, httpCalls)
		}
		if got := h.diskPriority(t, "idx-a"); got != 99 {
			t.Fatalf("disk priority=%d, want 99", got)
		}
		raw := string(h.diskRaw(t, "idx-a"))
		if !strings.Contains(raw, secret) || !strings.Contains(raw, `"k":"v"`) || !strings.Contains(raw, `"n":7`) {
			t.Fatalf("unrelated/token fields lost: %s", raw)
		}
	})

	t.Run("different integer patches via listedID when listedName empty", func(t *testing.T) {
		h, file := newWBStrictHostRaw(t, "idx-a", "wb-a.json", []byte(`{"priority":42,"access_token":"`+secret+`"}`), 100)
		file.Name = ""
		file.ID = "wb-a.json"
		status, errEnsure := NewClient(h).EnsureWorkBuddyPriority(context.Background(), file, 100, nil)
		if errEnsure != nil || status != WorkBuddyPriorityPatchedVerified {
			t.Fatalf("status=%v err=%v, want patched+verified", status, errEnsure)
		}
		if got := h.diskPriority(t, "idx-a"); got != 100 {
			t.Fatalf("disk priority=%d, want 100", got)
		}
		if saves, _ := h.counts(); saves != 1 {
			t.Fatalf("saves=%d, want 1", saves)
		}
	})
}

func TestEnsureWorkBuddyPriorityInvalidPriorityTypesNoCoercion(t *testing.T) {
	badValues := []string{
		"null", "true", "false", `""`, `"100"`, `"99"`, `"abc"`,
		"99.5", "100.0", "100.000", "-0.25", "1e2", "1E2", "100e0",
		"9223372036854775808", "-9223372036854775809",
		"99999999999999999999999999999999", "-99999999999999999999999999999999",
	}
	for _, bad := range badValues {
		t.Run("priority="+bad, func(t *testing.T) {
			original := []byte(`{"access_token":"tok-must-not-leak","priority":` + bad + `}`)
			h, file := newWBStrictHostRaw(t, "idx-secret", fileNameForPriorityTest(), original, 100)
			status, errEnsure := NewClient(h).EnsureWorkBuddyPriority(context.Background(), file, 100, nil)
			if status != WorkBuddyPriorityFailed {
				t.Fatalf("status=%v, want failed", status)
			}
			assertFixedSanitizedErr(t, errEnsure, "tok-must-not-leak", file.Name, h.path("idx-secret"), "idx-secret")
			if errEnsure != ErrWorkBuddyPriorityValue {
				t.Fatalf("err=%v, want ErrWorkBuddyPriorityValue", errEnsure)
			}
			if saves, httpCalls := h.counts(); saves != 0 || httpCalls != 0 {
				t.Fatalf("saves=%d http=%d, want 0/0 on invalid priority", saves, httpCalls)
			}
			after := h.diskRaw(t, "idx-secret")
			if string(after) != string(original) {
				t.Fatalf("disk mutated on invalid priority: %s", string(after))
			}
		})
	}
	// String "100" must also fail even when target is 100 (no string->int coercion into a noop).
	h, file := newWBStrictHostRaw(t, "idx-s", "wb-s.json", []byte(`{"priority":"100"}`), 0)
	status, errEnsure := NewClient(h).EnsureWorkBuddyPriority(context.Background(), file, 100, nil)
	if status != WorkBuddyPriorityFailed || !errors.Is(errEnsure, ErrWorkBuddyPriorityValue) {
		t.Fatalf(`string "100" target 100: status=%v err=%v, want value failure`, status, errEnsure)
	}
	if saves, _ := h.counts(); saves != 0 {
		t.Fatalf("string priority caused %d saves, want 0", saves)
	}
}

func fileNameForPriorityTest() string { return "wb-acct-secret.json" }

func TestEnsureWorkBuddyPriorityRejectsNullNonObjectMalformedAndPathIssues(t *testing.T) {
	diskCases := []struct {
		name string
		raw  string
		want error
	}{
		{"null document with target bait in cache", "null", ErrWorkBuddyPriorityDocument},
		{"array document", `[{"priority":100}]`, ErrWorkBuddyPriorityDocument},
		{"string document", `"priority"`, ErrWorkBuddyPriorityDocument},
		{"number document", `100`, ErrWorkBuddyPriorityDocument},
		{"bool document", `true`, ErrWorkBuddyPriorityDocument},
		{"malformed object", `{"priority":100,`, ErrWorkBuddyPriorityDocument},
		{"trailing tokens", `{"priority":100} {"priority":100}`, ErrWorkBuddyPriorityDocument},
		{"empty file", ``, ErrWorkBuddyPriorityRead},
		{"whitespace only", "  \n ", ErrWorkBuddyPriorityDocument},
	}
	for _, tc := range diskCases {
		t.Run(tc.name, func(t *testing.T) {
			h, file := newWBStrictHostRaw(t, "idx-1", "wb-one.json", []byte(tc.raw), 100)
			// Cache and listed metadata claim target 100; strict physical path must reject disk.
			h.cache["idx-1"] = json.RawMessage(`{"access_token":"tok","priority":100}`)
			status, errEnsure := NewClient(h).EnsureWorkBuddyPriority(context.Background(), file, 100, nil)
			if status != WorkBuddyPriorityFailed {
				t.Fatalf("status=%v, want failed", status)
			}
			if errEnsure != tc.want {
				t.Fatalf("err=%v, want %v", errEnsure, tc.want)
			}
			assertFixedSanitizedErr(t, errEnsure, h.path("idx-1"), "wb-one.json", "idx-1")
			if saves, _ := h.counts(); saves != 0 {
				t.Fatalf("saves=%d, want 0", saves)
			}
		})
	}

	t.Run("missing physical file never falls back to cache JSON", func(t *testing.T) {
		h, file := newWBStrictHostRaw(t, "idx-1", "wb-one.json", []byte(`{"priority":5}`), 100)
		if err := os.Remove(h.path("idx-1")); err != nil {
			t.Fatal(err)
		}
		status, errEnsure := NewClient(h).EnsureWorkBuddyPriority(context.Background(), file, 100, nil)
		if status != WorkBuddyPriorityFailed || errEnsure != ErrWorkBuddyPriorityRead {
			t.Fatalf("status=%v err=%v, want read failure", status, errEnsure)
		}
		if saves, _ := h.counts(); saves != 0 {
			t.Fatalf("missing file produced %d saves, want 0", saves)
		}
	})

	t.Run("directory at path rejected as non-regular", func(t *testing.T) {
		h, file := newWBStrictHostRaw(t, "idx-1", "wb-one.json", []byte(`{"priority":5}`), 100)
		if err := os.Remove(h.path("idx-1")); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(h.path("idx-1"), 0o700); err != nil {
			t.Fatal(err)
		}
		status, errEnsure := NewClient(h).EnsureWorkBuddyPriority(context.Background(), file, 100, nil)
		if status != WorkBuddyPriorityFailed || errEnsure != ErrWorkBuddyPriorityPath {
			t.Fatalf("status=%v err=%v, want path failure", status, errEnsure)
		}
		if saves, _ := h.counts(); saves != 0 {
			t.Fatalf("directory produced %d saves, want 0", saves)
		}
	})

	t.Run("symlink path rejected and target untouched", func(t *testing.T) {
		h, file := newWBStrictHostRaw(t, "idx-1", "wb-one.json", []byte(`{"priority":5}`), 100)
		realPath := filepath.Join(h.dir, "real-target.json")
		if err := os.WriteFile(realPath, []byte(`{"priority":5,"access_token":"real"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		linkPath := h.path("idx-1")
		if err := os.Remove(linkPath); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(realPath, linkPath); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		status, errEnsure := NewClient(h).EnsureWorkBuddyPriority(context.Background(), file, 100, nil)
		if status != WorkBuddyPriorityFailed || errEnsure != ErrWorkBuddyPriorityPath {
			t.Fatalf("status=%v err=%v, want symlink rejection", status, errEnsure)
		}
		if saves, _ := h.counts(); saves != 0 {
			t.Fatalf("symlink produced %d saves, want 0", saves)
		}
		realRaw, _ := os.ReadFile(realPath)
		if string(realRaw) != `{"priority":5,"access_token":"real"}` {
			t.Fatalf("symlink target modified: %s", string(realRaw))
		}
	})

	t.Run("relative and non-clean paths rejected", func(t *testing.T) {
		for _, mutate := range []func(string) string{
			func(string) string { return "relative.json" },
			func(p string) string {
				return filepath.Dir(p) + string(filepath.Separator) + "." + string(filepath.Separator) + filepath.Base(p)
			},
			func(p string) string { return p + " " },
			func(string) string { return "" },
		} {
			h, file := newWBStrictHostRaw(t, "idx-1", "wb-one.json", []byte(`{"priority":5}`), 100)
			p := h.path("idx-1")
			h.diskPaths["idx-1"] = mutate(p)
			status, errEnsure := NewClient(h).EnsureWorkBuddyPriority(context.Background(), file, 100, nil)
			if status != WorkBuddyPriorityFailed || errEnsure != ErrWorkBuddyPriorityPath {
				t.Fatalf("path %q: status=%v err=%v, want path failure", h.diskPaths["idx-1"], status, errEnsure)
			}
			if saves, _ := h.counts(); saves != 0 {
				t.Fatalf("bad path produced %d saves, want 0", saves)
			}
		}
	})

	t.Run("basename and doc name mismatch rejected", func(t *testing.T) {
		h, file := newWBStrictHostRaw(t, "idx-1", "wb-one.json", []byte(`{"priority":5}`), 100)
		otherPath := filepath.Join(h.dir, "other.json")
		if err := os.WriteFile(otherPath, []byte(`{"priority":100}`), 0o600); err != nil {
			t.Fatal(err)
		}
		h.diskPaths["idx-1"] = otherPath
		status, errEnsure := NewClient(h).EnsureWorkBuddyPriority(context.Background(), file, 100, nil)
		if status != WorkBuddyPriorityFailed || errEnsure != ErrWorkBuddyPriorityMapping {
			t.Fatalf("basename mismatch: status=%v err=%v, want mapping failure", status, errEnsure)
		}

		h2, file2 := newWBStrictHostRaw(t, "idx-1", "wb-one.json", []byte(`{"priority":5}`), 100)
		h2.docNames["idx-1"] = "different.json"
		status2, err2 := NewClient(h2).EnsureWorkBuddyPriority(context.Background(), file2, 100, nil)
		if status2 != WorkBuddyPriorityFailed || err2 != ErrWorkBuddyPriorityMapping {
			t.Fatalf("doc name mismatch: status=%v err=%v, want mapping failure", status2, err2)
		}

		h3, file3 := newWBStrictHostRaw(t, "idx-1", "wb-one.json", []byte(`{"priority":5}`), 100)
		file3.Name = "sub/wb-one.json"
		status3, err3 := NewClient(h3).EnsureWorkBuddyPriority(context.Background(), file3, 100, nil)
		if status3 != WorkBuddyPriorityFailed || err3 != ErrWorkBuddyPriorityMapping {
			t.Fatalf("unsafe listedName: status=%v err=%v, want mapping failure", status3, err3)
		}
		if saves, _ := h.counts(); saves != 0 {
			t.Fatalf("mapping mismatch produced saves: %d", saves)
		}
	})
}

func TestEnsureWorkBuddyPriorityAuthIndexAndReadbackMapping(t *testing.T) {
	t.Run("exact AuthIndex verification", func(t *testing.T) {
		for _, badIndex := range []string{"", "idx-other", " idx-auth"} {
			h, file := newWBStrictHostRaw(t, "idx-auth", "wb-a.json", []byte(`{"priority":5}`), 0)
			h.getHook = func(h *wbStrictHost, call int, idx string, doc AuthDocument) (AuthDocument, error) {
				doc.AuthIndex = badIndex
				return doc, nil
			}
			status, errEnsure := NewClient(h).EnsureWorkBuddyPriority(context.Background(), file, 100, nil)
			if status != WorkBuddyPriorityFailed || errEnsure != ErrWorkBuddyPriorityAuthIndex {
				t.Fatalf("doc.AuthIndex=%q: status=%v err=%v, want AuthIndex failure", badIndex, status, errEnsure)
			}
			assertFixedSanitizedErr(t, errEnsure, badIndex, "idx-auth")
			if saves, _ := h.counts(); saves != 0 {
				t.Fatalf("saves=%d, want 0", saves)
			}
		}
	})

	t.Run("callback GetAuth error is fixed sanitized and no fallback", func(t *testing.T) {
		h, file := newWBStrictHostRaw(t, "idx-auth", "wb-a.json", []byte(`{"priority":5}`), 0)
		h.getErr["idx-auth"] = errors.New("host callback boom path=/secret/dir/wb-a.json token=tok-callback")
		status, errEnsure := NewClient(h).EnsureWorkBuddyPriority(context.Background(), file, 100, nil)
		if status != WorkBuddyPriorityFailed || errEnsure != ErrWorkBuddyPriorityRead {
			t.Fatalf("status=%v err=%v, want read failure", status, errEnsure)
		}
		assertFixedSanitizedErr(t, errEnsure, "/secret", "wb-a.json", "tok-callback", "idx-auth", "boom")
		if saves, _ := h.counts(); saves != 0 {
			t.Fatalf("saves=%d, want 0", saves)
		}
	})

	t.Run("path change before save rejected without reading new path", func(t *testing.T) {
		h, file := newWBStrictHostRaw(t, "idx-auth", "wb-a.json", []byte(`{"priority":5}`), 0)
		otherPath := filepath.Join(h.dir, "other-name.json")
		if err := os.WriteFile(otherPath, []byte(`{"priority":5}`), 0o600); err != nil {
			t.Fatal(err)
		}
		h.getHook = func(h *wbStrictHost, call int, idx string, doc AuthDocument) (AuthDocument, error) {
			if call >= 2 {
				// Same basename impossible here since other-name differs; mapping/path fails either way.
				doc.Path = otherPath
				doc.Name = "other-name.json"
			}
			return doc, nil
		}
		status, errEnsure := NewClient(h).EnsureWorkBuddyPriority(context.Background(), file, 100, nil)
		if status != WorkBuddyPriorityFailed {
			t.Fatalf("status=%v, want failed", status)
		}
		assertFixedSanitizedErr(t, errEnsure, otherPath, "other-name")
		if saves, _ := h.counts(); saves != 0 {
			t.Fatalf("saves=%d, want 0", saves)
		}
	})

	t.Run("path change to different directory with same basename rejected", func(t *testing.T) {
		h, file := newWBStrictHostRaw(t, "idx-auth", "wb-a.json", []byte(`{"priority":5}`), 0)
		sub := filepath.Join(h.dir, "sub")
		if err := os.Mkdir(sub, 0o700); err != nil {
			t.Fatal(err)
		}
		otherPath := filepath.Join(sub, "wb-a.json")
		if err := os.WriteFile(otherPath, []byte(`{"priority":5}`), 0o600); err != nil {
			t.Fatal(err)
		}
		h.getHook = func(h *wbStrictHost, call int, idx string, doc AuthDocument) (AuthDocument, error) {
			if call >= 2 {
				doc.Path = otherPath
			}
			return doc, nil
		}
		status, errEnsure := NewClient(h).EnsureWorkBuddyPriority(context.Background(), file, 100, nil)
		if status != WorkBuddyPriorityFailed || errEnsure != ErrWorkBuddyPriorityPath {
			t.Fatalf("status=%v err=%v, want path-change failure", status, errEnsure)
		}
		if saves, _ := h.counts(); saves != 0 {
			t.Fatalf("saves=%d, want 0", saves)
		}
	})

	t.Run("path change after save fails readback without following new path", func(t *testing.T) {
		h, file := newWBStrictHostRaw(t, "idx-auth", "wb-a.json", []byte(`{"priority":5}`), 0)
		sub := filepath.Join(h.dir, "sub")
		if err := os.Mkdir(sub, 0o700); err != nil {
			t.Fatal(err)
		}
		otherPath := filepath.Join(sub, "wb-a.json")
		if err := os.WriteFile(otherPath, []byte(`{"priority":100}`), 0o600); err != nil {
			t.Fatal(err)
		}
		h.getHook = func(h *wbStrictHost, call int, idx string, doc AuthDocument) (AuthDocument, error) {
			if call >= 3 {
				doc.Path = otherPath
			}
			return doc, nil
		}
		status, errEnsure := NewClient(h).EnsureWorkBuddyPriority(context.Background(), file, 100, nil)
		if status != WorkBuddyPriorityFailed || errEnsure != ErrWorkBuddyPriorityPath {
			t.Fatalf("status=%v err=%v, want readback path failure", status, errEnsure)
		}
		if saves, _ := h.counts(); saves != 1 {
			t.Fatalf("saves=%d, want exactly 1 (no retry)", saves)
		}
	})
}

func TestEnsureWorkBuddyPriorityConflictDeferAndActiveGuards(t *testing.T) {
	t.Run("bytes change between fresh read and reread defers without save", func(t *testing.T) {
		h, file := newWBStrictHostRaw(t, "idx-c", "wb-c.json", []byte(`{"priority":5,"access_token":"tok-old"}`), 0)
		h.getHook = func(h *wbStrictHost, call int, idx string, doc AuthDocument) (AuthDocument, error) {
			if call == 2 {
				external := []byte(`{"priority":77,"access_token":"tok-refreshed-external"}`)
				if err := os.WriteFile(doc.Path, external, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			return doc, nil
		}
		status, errEnsure := NewClient(h).EnsureWorkBuddyPriority(context.Background(), file, 100, nil)
		if status != WorkBuddyPriorityFailed || errEnsure != ErrWorkBuddyPriorityConflict {
			t.Fatalf("status=%v err=%v, want conflict defer", status, errEnsure)
		}
		if saves, _ := h.counts(); saves != 0 {
			t.Fatalf("conflict caused %d saves, want 0", saves)
		}
		if got := string(h.diskRaw(t, "idx-c")); got != `{"priority":77,"access_token":"tok-refreshed-external"}` {
			t.Fatalf("external disk write clobbered: %s", got)
		}
	})

	t.Run("metadata-only change between fresh read and reread defers", func(t *testing.T) {
		h, file := newWBStrictHostRaw(t, "idx-c", "wb-c.json", []byte(`{"priority":5}`), 0)
		h.getHook = func(h *wbStrictHost, call int, idx string, doc AuthDocument) (AuthDocument, error) {
			if call == 2 {
				info, err := os.Stat(doc.Path)
				if err != nil {
					t.Fatal(err)
				}
				stamp := info.ModTime().Add(10 * time.Second)
				if err := os.Chtimes(doc.Path, stamp, stamp); err != nil {
					t.Fatal(err)
				}
			}
			return doc, nil
		}
		status, errEnsure := NewClient(h).EnsureWorkBuddyPriority(context.Background(), file, 100, nil)
		if status != WorkBuddyPriorityFailed || errEnsure != ErrWorkBuddyPriorityConflict {
			t.Fatalf("status=%v err=%v, want metadata conflict defer", status, errEnsure)
		}
		if saves, _ := h.counts(); saves != 0 {
			t.Fatalf("metadata conflict caused %d saves, want 0", saves)
		}
	})

	t.Run("same bytes and mtime at replaced inode defer", func(t *testing.T) {
		h, file := newWBStrictHostRaw(t, "idx-c", "wb-c.json", []byte(`{"priority":5}`), 0)
		h.getHook = func(h *wbStrictHost, call int, idx string, doc AuthDocument) (AuthDocument, error) {
			if call == 2 {
				info, err := os.Stat(doc.Path)
				if err != nil {
					t.Fatal(err)
				}
				replacement := doc.Path + ".replacement"
				if err := os.WriteFile(replacement, []byte(`{"priority":5}`), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(replacement, info.ModTime(), info.ModTime()); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(replacement, doc.Path); err != nil {
					t.Fatal(err)
				}
			}
			return doc, nil
		}
		status, errEnsure := NewClient(h).EnsureWorkBuddyPriority(context.Background(), file, 100, nil)
		if status != WorkBuddyPriorityFailed || errEnsure != ErrWorkBuddyPriorityConflict {
			t.Fatalf("status=%v err=%v, want replacement conflict", status, errEnsure)
		}
		if saves, _ := h.counts(); saves != 0 {
			t.Fatalf("replacement conflict saves=%d", saves)
		}
	})

	t.Run("beforeSave false blocks SaveAuth", func(t *testing.T) {
		h, file := newWBStrictHostRaw(t, "idx-c", "wb-c.json", []byte(`{"priority":5}`), 0)
		calls := 0
		status, errEnsure := NewClient(h).EnsureWorkBuddyPriority(context.Background(), file, 100, func() bool {
			calls++
			return calls < 2
		})
		if status != WorkBuddyPriorityFailed || errEnsure != ErrWorkBuddyPriorityInactive {
			t.Fatalf("status=%v err=%v, want inactive failure", status, errEnsure)
		}
		if saves, _ := h.counts(); saves != 0 {
			t.Fatalf("beforeSave=false still saved %d times", saves)
		}
	})

	t.Run("context canceled mid-ensure saves nothing", func(t *testing.T) {
		h, file := newWBStrictHostRaw(t, "idx-c", "wb-c.json", []byte(`{"priority":5}`), 0)
		ctx, cancel := context.WithCancel(context.Background())
		h.getHook = func(h *wbStrictHost, call int, idx string, doc AuthDocument) (AuthDocument, error) {
			if call == 1 {
				cancel()
			}
			return doc, nil
		}
		status, errEnsure := NewClient(h).EnsureWorkBuddyPriority(ctx, file, 100, nil)
		if status != WorkBuddyPriorityFailed || errEnsure != ErrWorkBuddyPriorityInactive {
			t.Fatalf("status=%v err=%v, want inactive failure", status, errEnsure)
		}
		if saves, _ := h.counts(); saves != 0 {
			t.Fatalf("canceled ctx caused %d saves, want 0", saves)
		}
	})
}

func TestEnsureWorkBuddyPrioritySaveAndReadbackFailuresNeverRetry(t *testing.T) {
	cases := []struct {
		name    string
		setup   func(h *wbStrictHost)
		wantErr error
	}{
		{
			name: "save nil but disk unchanged",
			setup: func(h *wbStrictHost) {
				h.saveImpl = func(h *wbStrictHost, name string, raw json.RawMessage) error { return nil }
			},
			wantErr: ErrWorkBuddyPriorityVerify,
		},
		{
			name: "save nil updates only callback cache and listed priority",
			setup: func(h *wbStrictHost) {
				h.saveImpl = func(h *wbStrictHost, name string, raw json.RawMessage) error {
					h.mu.Lock()
					h.cache["idx-r"] = append([]byte(nil), raw...)
					h.listed[0].Priority = 100
					h.mu.Unlock()
					return nil
				}
			},
			wantErr: ErrWorkBuddyPriorityVerify,
		},
		{
			name: "save cache only with physical file removed would fool shared GetAuth fallback",
			setup: func(h *wbStrictHost) {
				h.saveImpl = func(h *wbStrictHost, name string, raw json.RawMessage) error {
					if err := os.Remove(h.path("idx-r")); err != nil {
						return err
					}
					h.mu.Lock()
					h.cache["idx-r"] = append([]byte(nil), raw...)
					h.mu.Unlock()
					return nil
				}
			},
			wantErr: ErrWorkBuddyPriorityRead,
		},
		{
			name: "revert disk before SaveAuth returns",
			setup: func(h *wbStrictHost) {
				h.saveImpl = func(h *wbStrictHost, name string, raw json.RawMessage) error {
					p := h.path("idx-r")
					if err := os.WriteFile(p, raw, 0o600); err != nil {
						return err
					}
					return os.WriteFile(p, []byte(`{"priority":5,"access_token":"tok-orig"}`), 0o600)
				}
			},
			wantErr: ErrWorkBuddyPriorityVerify,
		},
		{
			name: "revert disk between SaveAuth and physical readback",
			setup: func(h *wbStrictHost) {
				h.saveImpl = func(h *wbStrictHost, name string, raw json.RawMessage) error {
					return h.persistDefault(name, raw)
				}
				h.getHook = func(h *wbStrictHost, call int, idx string, doc AuthDocument) (AuthDocument, error) {
					if call == 3 {
						if err := os.WriteFile(doc.Path, []byte(`{"priority":5,"access_token":"tok-orig"}`), 0o600); err != nil {
							t.Fatal("revert write failed")
						}
					}
					return doc, nil
				}
			},
			wantErr: ErrWorkBuddyPriorityVerify,
		},
		{
			name: "readback physical document null",
			setup: func(h *wbStrictHost) {
				h.saveImpl = func(h *wbStrictHost, name string, raw json.RawMessage) error {
					return os.WriteFile(h.path("idx-r"), []byte(`null`), 0o600)
				}
			},
			wantErr: ErrWorkBuddyPriorityDocument,
		},
		{
			name: "readback priority null",
			setup: func(h *wbStrictHost) {
				h.saveImpl = func(h *wbStrictHost, name string, raw json.RawMessage) error {
					return os.WriteFile(h.path("idx-r"), []byte(`{"priority":null}`), 0o600)
				}
			},
			wantErr: ErrWorkBuddyPriorityValue,
		},
		{
			name: "save returns raw error is sanitized",
			setup: func(h *wbStrictHost) {
				h.saveImpl = func(h *wbStrictHost, name string, raw json.RawMessage) error {
					return errors.New("host save failed at /private/secret/idx-r.json token=tok-save-leak")
				}
			},
			wantErr: ErrWorkBuddyPrioritySave,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			original := []byte(`{"priority":5,"access_token":"tok-orig"}`)
			h, file := newWBStrictHostRaw(t, "idx-r", "wb-r.json", original, 5)
			tc.setup(h)
			status, errEnsure := NewClient(h).EnsureWorkBuddyPriority(context.Background(), file, 100, nil)
			if status != WorkBuddyPriorityFailed {
				t.Fatalf("status=%v, want failed classification", status)
			}
			if errEnsure != tc.wantErr {
				t.Fatalf("err=%v, want %v", errEnsure, tc.wantErr)
			}
			assertFixedSanitizedErr(t, errEnsure, "/private/secret", "tok-save-leak", "wb-r.json", "idx-r")
			saves, httpCalls := h.counts()
			if saves != 1 {
				t.Fatalf("SaveAuth calls=%d, want exactly 1 (no retry)", saves)
			}
			if httpCalls != 0 {
				t.Fatalf("HTTPDo calls=%d, want 0 provider calls", httpCalls)
			}
			if tc.wantErr == ErrWorkBuddyPriorityVerify && tc.name != "revert disk between SaveAuth and physical readback" {
				if tc.name == "save nil but disk unchanged" || tc.name == "save nil updates only callback cache and listed priority" {
					raw, readErr := os.ReadFile(h.path("idx-r"))
					if readErr != nil || string(raw) != `{"priority":5,"access_token":"tok-orig"}` {
						t.Fatalf("disk unexpectedly modified on no-op save failure: %s %v", string(raw), readErr)
					}
				}
			}
		})
	}

	t.Run("shared GetAuth fallback contrast", func(t *testing.T) {
		h, file := newWBStrictHostRaw(t, "idx-r", "wb-r.json", []byte(`{"priority":5}`), 5)
		h.saveImpl = func(h *wbStrictHost, name string, raw json.RawMessage) error {
			if err := os.Remove(h.path("idx-r")); err != nil {
				return err
			}
			h.mu.Lock()
			h.cache["idx-r"] = append([]byte(nil), raw...)
			h.mu.Unlock()
			return nil
		}
		client := NewClient(h)
		status, errEnsure := client.EnsureWorkBuddyPriority(context.Background(), file, 100, nil)
		if status != WorkBuddyPriorityFailed || errEnsure == nil {
			t.Fatalf("strict helper must fail when physical file missing: %v %v", status, errEnsure)
		}
		// The shared GetAuth still falls back to callback JSON (unchanged for other providers),
		// which would report priority 100 despite no physical file.
		doc, errGet := client.GetAuth(context.Background(), "idx-r")
		if errGet != nil {
			t.Fatalf("shared GetAuth error: %v", errGet)
		}
		var sharedObj map[string]any
		if err := json.Unmarshal(doc.JSON, &sharedObj); err != nil || sharedObj["priority"].(float64) != 100 {
			t.Fatalf("expected shared GetAuth cache fallback bait to hold 100: %+v %v", sharedObj, err)
		}
	})
}

func TestEnsureWorkBuddyPriorityIgnoresCallbackJSONBaitOnNoop(t *testing.T) {
	// Physical disk has explicit priority 5 (needs patch), while callback doc.JSON claims 100.
	// A callback-JSON reader would wrongly report noop; strict physical read patches disk.
	h, file := newWBStrictHostRaw(t, "idx-b", "wb-b.json", []byte(`{"priority":5,"access_token":"tok-disk"}`), 100)
	h.cache["idx-b"] = json.RawMessage(`{"priority":100,"access_token":"tok-cache-stale"}`)
	status, errEnsure := NewClient(h).EnsureWorkBuddyPriority(context.Background(), file, 100, nil)
	if errEnsure != nil || status != WorkBuddyPriorityPatchedVerified {
		t.Fatalf("status=%v err=%v, want patched+verified", status, errEnsure)
	}
	raw := string(h.diskRaw(t, "idx-b"))
	if !strings.Contains(raw, `"access_token":"tok-disk"`) || h.diskPriority(t, "idx-b") != 100 {
		t.Fatalf("patched wrong source or lost disk token: %s", raw)
	}

	// Inverse: disk already has target 100, cache claims 5 -> verified noop with 0 saves.
	h2, file2 := newWBStrictHostRaw(t, "idx-b2", "wb-b2.json", []byte(`{"priority":100,"access_token":"tok-disk2"}`), 5)
	h2.cache["idx-b2"] = json.RawMessage(`{"priority":5,"access_token":"tok-cache2"}`)
	status2, err2 := NewClient(h2).EnsureWorkBuddyPriority(context.Background(), file2, 100, nil)
	if err2 != nil || status2 != WorkBuddyPriorityVerifiedUnchanged {
		t.Fatalf("inverse bait: status=%v err=%v, want verified noop", status2, err2)
	}
	if saves, _ := h2.counts(); saves != 0 {
		t.Fatalf("noop with matching physical disk made %d saves, want 0", saves)
	}
}
