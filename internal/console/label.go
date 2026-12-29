package console

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strings"
	"unicode"
)

// credentialLabel maps a credential filename and optional host plan_type onto the operator
// labels used on the status page. It never returns emails, tokens, SDP, or call IDs.
func credentialLabel(authID, planType string) string {
	stem := credentialStem(authID)
	redacted := strings.Contains(stem, "@") || strings.Contains(stem, "token") || strings.Contains(stem, "sdp")
	if !redacted {
		switch {
		case strings.Contains(stem, "karl"):
			return "Karl Plus"
		case strings.Contains(stem, "alice"):
			return "Alice Plus"
		case planMatches(stem, planType, "team"):
			return "Team"
		}
	}
	if plan := planTypeLabel(planType); plan != "" {
		if redacted {
			return plan
		}
		return withPlanSuffix(titleStem(stem), plan)
	}
	if redacted || stem == "" {
		return "Account"
	}
	return titleStem(stem)
}

func planTypeLabel(planType string) string {
	switch strings.ToLower(strings.TrimSpace(planType)) {
	case "plus":
		return "Plus"
	case "pro":
		return "Pro"
	case "team":
		return "Team"
	case "free":
		return "Free"
	default:
		return ""
	}
}

func planMatches(stem, planType, planID string) bool {
	if strings.ToLower(strings.TrimSpace(planType)) == planID {
		return true
	}
	return stem == planID || strings.HasSuffix(stem, "-"+planID) || strings.HasSuffix(stem, "_"+planID)
}

func identitySuffix(authID string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(authID)))
	return hex.EncodeToString(sum[:2])
}

func applyIdentitySuffixes(rows []CombinedAccountView) {
	counts := make(map[string]int, len(rows))
	for _, row := range rows {
		counts[row.Label]++
	}
	for i := range rows {
		if counts[rows[i].Label] < 2 {
			continue
		}
		rows[i].IdentitySuffix = identitySuffix(rows[i].AuthID)
		rows[i].Label = rows[i].Label + " · " + rows[i].IdentitySuffix
	}
}

func credentialStem(authID string) string {
	base := strings.ToLower(strings.TrimSpace(filepath.Base(authID)))
	return strings.TrimSuffix(base, ".json")
}

// redactCredentialID masks the middle of a credential filename the way the combined Codex
// account column shows host IDs: keep a recognizable prefix, then bullets, then the extension.
func redactCredentialID(authID string) string {
	base := strings.TrimSpace(filepath.Base(authID))
	if base == "" || base == "." {
		return "Account"
	}
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if len(stem) <= 12 {
		return base
	}
	keep := 20
	if len(stem) < keep {
		keep = len(stem) - 4
		if keep < 8 {
			keep = 8
		}
	}
	return stem[:keep] + "••••" + ext
}

func workBuddyShortLabel(authID string) string {
	stem := credentialStem(authID)
	if rest, ok := strings.CutPrefix(stem, "workbuddyglobal-"); ok && rest != "" {
		if len(rest) > 4 {
			rest = rest[:4]
		}
		return "wb-" + rest
	}
	if len(stem) > 8 {
		return stem[:8]
	}
	if stem == "" {
		return "account"
	}
	return stem
}

func withPlanSuffix(title, plan string) string {
	if title == "" || title == "Account" || strings.EqualFold(title, plan) {
		return plan
	}
	suffix := " " + plan
	if strings.HasSuffix(title, suffix) {
		return title
	}
	return title + suffix
}

func titleStem(stem string) string {
	parts := strings.FieldsFunc(stem, func(r rune) bool {
		return r == '-' || r == '_' || r == '.'
	})
	skip := map[string]bool{"codex": true, "antigravity": true, "claude": true, "xai": true, "account": true, "primary": true, "backup": true, "json": true}
	words := make([]string, 0, len(parts))
	for _, part := range parts {
		if skip[part] {
			continue
		}
		if part == "" {
			continue
		}
		runes := []rune(part)
		runes[0] = unicode.ToUpper(runes[0])
		words = append(words, string(runes))
	}
	if len(words) == 0 {
		for _, part := range parts {
			if part == "" || part == "json" {
				continue
			}
			runes := []rune(part)
			runes[0] = unicode.ToUpper(runes[0])
			words = append(words, string(runes))
		}
	}
	if len(words) == 0 {
		return "Account"
	}
	return strings.Join(words, " ")
}
