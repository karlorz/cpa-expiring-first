package router

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const fillFirstPinsFileVersion = 1

// FillFirstPinsDefaultName is the JSON file used when fill_first_pins_file is empty.
const FillFirstPinsDefaultName = "expiring-first-fill-first-pins.json"

type fillFirstPinsBody struct {
	Version int            `json:"version"`
	Pins    []FillFirstPin `json:"pins"`
}

// ResolveFillFirstPinsFile picks where operator fill-first pins are saved. An explicit
// fill_first_pins_file wins. Otherwise the file sits next to live_state_file or pins_file,
// then the process working directory, so a host rearrange that reloads empty YAML does not
// drop pins.
func ResolveFillFirstPinsFile(cfg Config) string {
	if path := strings.TrimSpace(cfg.FillFirstPinsFile()); path != "" {
		return path
	}
	if live := cfg.LiveStateFile(); live != "" {
		return filepath.Join(filepath.Dir(live), FillFirstPinsDefaultName)
	}
	if pins := cfg.PinsFile(); pins != "" {
		return filepath.Join(filepath.Dir(pins), FillFirstPinsDefaultName)
	}
	if wd, err := os.Getwd(); err == nil && wd != "" {
		return filepath.Join(wd, FillFirstPinsDefaultName)
	}
	return FillFirstPinsDefaultName
}

// LoadFillFirstPins reads saved operator pins. A missing file yields nil, not an error.
func LoadFillFirstPins(path string) ([]FillFirstPin, error) {
	if strings.TrimSpace(path) == "" {
		return nil, nil
	}
	raw, errRead := os.ReadFile(path)
	if errors.Is(errRead, fs.ErrNotExist) {
		return nil, nil
	}
	if errRead != nil {
		return nil, fmt.Errorf("read fill-first pins file: %w", errRead)
	}
	var body fillFirstPinsBody
	if errUnmarshal := json.Unmarshal(raw, &body); errUnmarshal != nil {
		return nil, fmt.Errorf("decode fill-first pins file: %w", errUnmarshal)
	}
	if body.Version != fillFirstPinsFileVersion {
		return nil, fmt.Errorf("fill-first pins file version %d, want %d", body.Version, fillFirstPinsFileVersion)
	}
	pins, errPins := ParseFillFirstPins(body.Pins)
	if errPins != nil {
		return nil, errPins
	}
	return pins, nil
}

// SaveFillFirstPins writes operator pins atomically with mode 0600.
func SaveFillFirstPins(path string, pins []FillFirstPin) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("fill-first pins file path is empty")
	}
	normalized, errPins := ParseFillFirstPins(pins)
	if errPins != nil {
		return errPins
	}
	if normalized == nil {
		normalized = []FillFirstPin{}
	}
	raw, errMarshal := json.MarshalIndent(fillFirstPinsBody{Version: fillFirstPinsFileVersion, Pins: normalized}, "", "  ")
	if errMarshal != nil {
		return fmt.Errorf("encode fill-first pins file: %w", errMarshal)
	}
	dir := filepath.Dir(path)
	if errMkdir := os.MkdirAll(dir, 0o700); errMkdir != nil {
		return fmt.Errorf("create fill-first pins directory: %w", errMkdir)
	}
	tmp, errCreate := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if errCreate != nil {
		return fmt.Errorf("create fill-first pins file: %w", errCreate)
	}
	tmpPath := tmp.Name()
	_, errWrite := tmp.Write(append(raw, '\n'))
	if errWrite == nil {
		errWrite = tmp.Chmod(0o600)
	}
	if errWrite == nil {
		errWrite = tmp.Sync()
	}
	if errClose := tmp.Close(); errWrite == nil {
		errWrite = errClose
	}
	if errWrite == nil {
		errWrite = os.Rename(tmpPath, path)
	}
	if errWrite != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("write fill-first pins file: %w", errWrite)
	}
	return nil
}
