package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// workBuddyMaxPhysicalAuthBytes bounds physical auth file reads during priority verification.
const workBuddyMaxPhysicalAuthBytes = 16 << 20

// WorkBuddyPriorityStatus classifies one WorkBuddy ensure-and-verify outcome.
type WorkBuddyPriorityStatus int

const (
	// WorkBuddyPriorityFailed means physical target verification did not succeed. No retry ran.
	WorkBuddyPriorityFailed WorkBuddyPriorityStatus = iota
	// WorkBuddyPriorityVerifiedUnchanged means physical JSON already held explicit integer target.
	WorkBuddyPriorityVerifiedUnchanged
	// WorkBuddyPriorityPatchedVerified means one SaveAuth ran and physical readback held target.
	WorkBuddyPriorityPatchedVerified
)

// Fixed sanitized errors: never wrap host/OS/JSON errors or embed paths, names, IDs, or tokens.
var (
	ErrWorkBuddyPriorityAuthIndex = errors.New("workbuddy priority: auth index mismatch")
	ErrWorkBuddyPriorityMapping   = errors.New("workbuddy priority: credential mapping mismatch")
	ErrWorkBuddyPriorityPath      = errors.New("workbuddy priority: invalid physical path")
	ErrWorkBuddyPriorityRead      = errors.New("workbuddy priority: physical read failed")
	ErrWorkBuddyPriorityDocument  = errors.New("workbuddy priority: credential document is not a JSON object")
	ErrWorkBuddyPriorityValue     = errors.New("workbuddy priority: priority is not an integer")
	ErrWorkBuddyPriorityConflict  = errors.New("workbuddy priority: physical file changed before save")
	ErrWorkBuddyPriorityInactive  = errors.New("workbuddy priority: cycle or write context inactive")
	ErrWorkBuddyPrioritySave      = errors.New("workbuddy priority: host save failed")
	ErrWorkBuddyPriorityVerify    = errors.New("workbuddy priority: physical readback mismatch")
)

type workBuddyPhysicalSnapshot struct {
	path        string
	docName     string
	raw         []byte
	size        int64
	modTime     time.Time
	info        os.FileInfo
	object      map[string]json.RawMessage
	hasPriority bool
	priority    int
}

// EnsureWorkBuddyPriority ensures target fill-first priority on one WorkBuddy Global credential.
// It calls callbacks.GetAuth directly (never Client.GetAuth's JSON fallback) and verifies bytes
// read from the canonical physical file itself. Patch path calls SaveAuth at most once per call,
// with no retry loop, no provider HTTP call, and no direct auth file writes.
// beforeSave, when non-nil, is checked immediately before SaveAuth for caller cycle/gen/opt-out gates.
func (c *Client) EnsureWorkBuddyPriority(ctx context.Context, file AuthFile, target int, beforeSave func() bool) (WorkBuddyPriorityStatus, error) {
	if ctx == nil || ctx.Err() != nil {
		return WorkBuddyPriorityFailed, ErrWorkBuddyPriorityInactive
	}
	if c == nil || c.callbacks == nil {
		return WorkBuddyPriorityFailed, ErrWorkBuddyPriorityRead
	}
	if beforeSave != nil && !beforeSave() {
		return WorkBuddyPriorityFailed, ErrWorkBuddyPriorityInactive
	}
	authIndex := strings.TrimSpace(file.AuthIndex)
	if authIndex == "" {
		return WorkBuddyPriorityFailed, ErrWorkBuddyPriorityAuthIndex
	}
	name, err := workBuddyCanonicalSaveName(file)
	if err != nil {
		return WorkBuddyPriorityFailed, err
	}

	// Fresh physical read immediately before decision; ignores listed Priority and callback JSON.
	s1, err := c.readWorkBuddyPhysical(ctx, authIndex, name, "", "", true)
	if err != nil {
		return WorkBuddyPriorityFailed, err
	}
	if s1.hasPriority && s1.priority == target {
		return WorkBuddyPriorityVerifiedUnchanged, nil
	}

	// Non-null object guard must precede SetPriorityJSON (its nil-map assignment would panic on null).
	if s1.object == nil || len(s1.raw) == 0 {
		return WorkBuddyPriorityFailed, ErrWorkBuddyPriorityDocument
	}
	patched, err := SetPriorityJSON(s1.raw, target)
	if err != nil || len(patched) == 0 {
		return WorkBuddyPriorityFailed, ErrWorkBuddyPriorityDocument
	}
	var checkObj map[string]json.RawMessage
	if errUnmarshal := json.Unmarshal(patched, &checkObj); errUnmarshal != nil || checkObj == nil {
		return WorkBuddyPriorityFailed, ErrWorkBuddyPriorityDocument
	}
	checkPriority, errPri := parseWorkBuddyPriorityInt(checkObj["priority"])
	if errPri != nil || checkPriority != target {
		return WorkBuddyPriorityFailed, ErrWorkBuddyPriorityValue
	}

	// Bounded conflict check: one reread comparing mapping, file metadata, and bytes immediately
	// before save. Residual race: host.auth.save has no CAS, so an external writer can still change
	// the file between this check (or the active guard below) and completion of SaveAuth.
	s2, err := c.readWorkBuddyPhysical(ctx, authIndex, name, s1.path, s1.docName, false)
	if err != nil {
		return WorkBuddyPriorityFailed, err
	}
	if !os.SameFile(s1.info, s2.info) || !bytes.Equal(s1.raw, s2.raw) || s1.size != s2.size || !s1.modTime.Equal(s2.modTime) {
		return WorkBuddyPriorityFailed, ErrWorkBuddyPriorityConflict
	}

	if ctx.Err() != nil || (beforeSave != nil && !beforeSave()) {
		return WorkBuddyPriorityFailed, ErrWorkBuddyPriorityInactive
	}
	if errSave := c.SaveAuth(ctx, name, patched); errSave != nil {
		return WorkBuddyPriorityFailed, ErrWorkBuddyPrioritySave
	}

	// Strict same-mapping physical readback once. Never trust callback JSON or retry SaveAuth.
	s3, err := c.readWorkBuddyPhysical(ctx, authIndex, name, s1.path, s1.docName, false)
	if err != nil {
		return WorkBuddyPriorityFailed, err
	}
	if !s3.hasPriority || s3.priority != target {
		return WorkBuddyPriorityFailed, ErrWorkBuddyPriorityVerify
	}
	return WorkBuddyPriorityPatchedVerified, nil
}

// workBuddyCanonicalSaveName picks listedName else listedID and requires a safe bare .json name
// that host.auth.save can target without path traversal.
func workBuddyCanonicalSaveName(file AuthFile) (string, error) {
	name := strings.TrimSpace(file.Name)
	if name == "" {
		name = strings.TrimSpace(file.ID)
	}
	if name == "" || name == "." || name == ".." ||
		filepath.Base(name) != name || strings.ContainsAny(name, "/\\") ||
		filepath.VolumeName(name) != "" ||
		!strings.HasSuffix(strings.ToLower(name), ".json") {
		return "", ErrWorkBuddyPriorityMapping
	}
	return name, nil
}

func (c *Client) readWorkBuddyPhysical(ctx context.Context, authIndex, name, wantPath, wantDocName string, first bool) (workBuddyPhysicalSnapshot, error) {
	if ctx == nil || ctx.Err() != nil {
		return workBuddyPhysicalSnapshot{}, ErrWorkBuddyPriorityInactive
	}
	if c == nil || c.callbacks == nil {
		return workBuddyPhysicalSnapshot{}, ErrWorkBuddyPriorityRead
	}
	doc, errGet := c.callbacks.GetAuth(ctx, authIndex)
	if errGet != nil {
		return workBuddyPhysicalSnapshot{}, ErrWorkBuddyPriorityRead
	}
	if doc.AuthIndex == "" || doc.AuthIndex != authIndex {
		return workBuddyPhysicalSnapshot{}, ErrWorkBuddyPriorityAuthIndex
	}
	p := doc.Path
	if p == "" || strings.TrimSpace(p) != p || !filepath.IsAbs(p) || filepath.Clean(p) != p {
		return workBuddyPhysicalSnapshot{}, ErrWorkBuddyPriorityPath
	}
	if !first && p != wantPath {
		return workBuddyPhysicalSnapshot{}, ErrWorkBuddyPriorityPath
	}
	if filepath.Base(p) != name {
		return workBuddyPhysicalSnapshot{}, ErrWorkBuddyPriorityMapping
	}
	trimmedDocName := strings.TrimSpace(doc.Name)
	if trimmedDocName != "" && trimmedDocName != name {
		return workBuddyPhysicalSnapshot{}, ErrWorkBuddyPriorityMapping
	}
	if !first && doc.Name != wantDocName {
		return workBuddyPhysicalSnapshot{}, ErrWorkBuddyPriorityMapping
	}

	lstatInfo, errLstat := os.Lstat(p)
	if errLstat != nil {
		return workBuddyPhysicalSnapshot{}, ErrWorkBuddyPriorityRead
	}
	if lstatInfo.Mode()&os.ModeSymlink != 0 || !lstatInfo.Mode().IsRegular() {
		return workBuddyPhysicalSnapshot{}, ErrWorkBuddyPriorityPath
	}
	f, errOpen := os.Open(p)
	if errOpen != nil {
		return workBuddyPhysicalSnapshot{}, ErrWorkBuddyPriorityRead
	}
	fstatInfo, errStat := f.Stat()
	if errStat != nil {
		_ = f.Close()
		return workBuddyPhysicalSnapshot{}, ErrWorkBuddyPriorityRead
	}
	if !fstatInfo.Mode().IsRegular() || !os.SameFile(lstatInfo, fstatInfo) {
		_ = f.Close()
		return workBuddyPhysicalSnapshot{}, ErrWorkBuddyPriorityPath
	}
	if fstatInfo.Size() > workBuddyMaxPhysicalAuthBytes {
		_ = f.Close()
		return workBuddyPhysicalSnapshot{}, ErrWorkBuddyPriorityRead
	}
	data, errRead := io.ReadAll(io.LimitReader(f, workBuddyMaxPhysicalAuthBytes+1))
	afterInfo, errAfter := f.Stat()
	pathInfo, errPath := os.Lstat(p)
	errClose := f.Close()
	if errAfter != nil || errPath != nil || !os.SameFile(fstatInfo, afterInfo) || !os.SameFile(afterInfo, pathInfo) ||
		!pathInfo.Mode().IsRegular() || afterInfo.Size() != fstatInfo.Size() || !afterInfo.ModTime().Equal(fstatInfo.ModTime()) {
		return workBuddyPhysicalSnapshot{}, ErrWorkBuddyPriorityConflict
	}
	if errRead != nil || errClose != nil || len(data) == 0 || len(data) > workBuddyMaxPhysicalAuthBytes {
		return workBuddyPhysicalSnapshot{}, ErrWorkBuddyPriorityRead
	}

	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return workBuddyPhysicalSnapshot{}, ErrWorkBuddyPriorityDocument
	}
	var obj map[string]json.RawMessage
	if errUnmarshal := json.Unmarshal(data, &obj); errUnmarshal != nil || obj == nil {
		return workBuddyPhysicalSnapshot{}, ErrWorkBuddyPriorityDocument
	}
	rawPri, present := obj["priority"]
	priority := 0
	if present {
		var err error
		priority, err = parseWorkBuddyPriorityInt(rawPri)
		if err != nil {
			return workBuddyPhysicalSnapshot{}, err
		}
	}
	return workBuddyPhysicalSnapshot{
		path:        p,
		docName:     doc.Name,
		raw:         data,
		size:        fstatInfo.Size(),
		modTime:     fstatInfo.ModTime(),
		info:        fstatInfo,
		object:      obj,
		hasPriority: present,
		priority:    priority,
	}, nil
}

// parseWorkBuddyPriorityInt accepts only explicit JSON integer literals in platform int range.
// Null, bool, string, fraction, exponent, and overflow values fail without coercion.
func parseWorkBuddyPriorityInt(raw []byte) (int, error) {
	s := string(bytes.TrimSpace(raw))
	if s == "" {
		return 0, ErrWorkBuddyPriorityValue
	}
	start := 0
	if s[0] == '-' {
		start = 1
	}
	if start >= len(s) {
		return 0, ErrWorkBuddyPriorityValue
	}
	for i := start; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, ErrWorkBuddyPriorityValue
		}
	}
	n, errParse := strconv.ParseInt(s, 10, strconv.IntSize)
	if errParse != nil {
		return 0, ErrWorkBuddyPriorityValue
	}
	return int(n), nil
}
