package probe

import (
	"encoding/json"
	"testing"
)

func TestParseAuthMaterialWorkBuddyNested(t *testing.T) {
	raw := json.RawMessage(`{"vendor":"workbuddyglobal","auth":{"accessToken":"at","domain":"www.workbuddy.ai","realm":"global"},"account":{"uid":"u-1","enterpriseId":"ent"},"device_token":"dev"}`)
	got := parseAuthMaterial(raw)
	if got.AccessToken != "at" || got.UID != "u-1" || got.Domain != "www.workbuddy.ai" || got.EnterpriseID != "ent" || got.DeviceToken != "dev" || got.Vendor != "workbuddyglobal" || got.Realm != "global" {
		t.Fatalf("material = %+v", got)
	}
}

func TestParseAuthMaterialWorkBuddyNestedAuthUID(t *testing.T) {
	raw := json.RawMessage(`{"vendor":"workbuddyglobal","auth":{"accessToken":"at","uid":"auth-uid","domain":"www.workbuddy.ai"}}`)
	got := parseAuthMaterial(raw)
	if got.UID != "auth-uid" || got.UserID != "auth-uid" {
		t.Fatalf("nested auth uid = %+v, want auth-uid", got)
	}
}

func TestParseAuthMaterialWorkBuddyTopLevelVendorAndRealm(t *testing.T) {
	raw := json.RawMessage(`{"vendor":" workbuddyglobal ","realm":"global","access_token":"tok","domain":"www.workbuddy.ai"}`)
	got := parseAuthMaterial(raw)
	if got.Vendor != "workbuddyglobal" || got.Realm != "global" || got.AccessToken != "tok" {
		t.Fatalf("material = %+v", got)
	}
	if normalizeProvider("freetier") != "" {
		t.Fatal("generic freetier host provider must still not normalize to a probed provider key")
	}
}

func TestNormalizeProviderWorkBuddy(t *testing.T) {
	if got := normalizeProvider("workbuddyglobal"); got != "workbuddyglobal" || supportedProvider(got) {
		t.Fatalf("normalizeProvider = %q supported=%v, want skipped", got, supportedProvider(got))
	}
	if normalizeProvider("gemini") != "" {
		t.Fatal("unknown provider must stay empty")
	}
}
