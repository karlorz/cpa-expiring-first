package console

import "testing"

func TestCredentialLabelUsesOperatorNames(t *testing.T) {
	cases := map[string]string{
		"team.json":  "Team",
		"karl.json":  "Karl Plus",
		"alice.json": "Alice Plus",
	}
	for authID, want := range cases {
		if got := credentialLabel(authID, ""); got != want {
			t.Errorf("credentialLabel(%q) = %q, want %q", authID, got, want)
		}
	}
	if got := credentialLabel("plus-account.json", "plus"); got != "Plus" {
		t.Errorf("plus plan label = %q, want Plus", got)
	}
	if got := credentialLabel("token-file.json", "plus"); got != "Plus" {
		t.Errorf("redacted plus filename = %q, want Plus", got)
	}
	if got := credentialLabel("token-oauth.json", "free"); got != "Free" {
		t.Errorf("redacted free filename = %q, want Free", got)
	}
}

func TestRedactCredentialIDKeepsPrefix(t *testing.T) {
	if got := redactCredentialID("workbuddyglobal-206c1234.json"); got != "workbuddyglobal-206c••••.json" {
		t.Errorf("redactCredentialID = %q", got)
	}
	if got := workBuddyShortLabel("workbuddyglobal-206c1234.json"); got != "wb-206c" {
		t.Errorf("workBuddyShortLabel = %q", got)
	}
	if got := redactCredentialID("short.json"); got != "short.json" {
		t.Errorf("short id = %q", got)
	}
}
