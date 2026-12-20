package router

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFillFirstPinsFileRoundTripAndReconfigure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FillFirstPinsDefaultName)
	pins := []FillFirstPin{
		{Kind: FillFirstPinKindPlan, ID: "plus"},
		{Kind: FillFirstPinKindAuth, ID: "alice.json"},
	}
	if err := SaveFillFirstPins(path, pins); err != nil {
		t.Fatal(err)
	}
	got, err := LoadFillFirstPins(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Kind != FillFirstPinKindPlan || got[0].ID != "plus" || got[1].ID != "alice.json" {
		t.Fatalf("load = %+v", got)
	}

	cfg, errCfg := ParseConfig([]byte("live_state_file: " + filepath.Join(dir, "live.json") + "\n"))
	if errCfg != nil {
		t.Fatal(errCfg)
	}
	resolved := ResolveFillFirstPinsFile(cfg)
	if resolved != path {
		t.Fatalf("ResolveFillFirstPinsFile = %q, want %q", resolved, path)
	}

	emptyYAML, errEmpty := ParseConfig([]byte("write_priorities: true\n"))
	if errEmpty != nil {
		t.Fatal(errEmpty)
	}
	if len(emptyYAML.FillFirstPins()) != 0 {
		t.Fatal("empty YAML must not invent pins")
	}
	restored, errLoad := LoadFillFirstPins(path)
	if errLoad != nil || len(restored) != 2 {
		t.Fatalf("restore after empty YAML = %+v, %v", restored, errLoad)
	}
}

func TestLoadFillFirstPinsMissingFile(t *testing.T) {
	pins, err := LoadFillFirstPins(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil || pins != nil {
		t.Fatalf("missing = %+v, %v", pins, err)
	}
}

func TestResolveFillFirstPinsFileUsesWorkingDir(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	got := ResolveFillFirstPinsFile(DefaultConfig())
	want := filepath.Join(wd, FillFirstPinsDefaultName)
	if got != want {
		t.Fatalf("ResolveFillFirstPinsFile() = %q, want %q", got, want)
	}
}
