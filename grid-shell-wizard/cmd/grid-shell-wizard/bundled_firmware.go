package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const bundledFirmwareSelection = "@bundled"

type firmwareCatalog struct {
	SchemaVersion int               `json:"schemaVersion"`
	Release       string            `json:"release"`
	Manifests     map[string]string `json:"manifests"`
}

func installedFirmwareRoot() (string, error) {
	executable, err := os.Executable()
	if err == nil {
		if resolved, resolveErr := filepath.EvalSymlinks(executable); resolveErr == nil {
			bundled := filepath.Join(filepath.Dir(resolved), "bundle", "firmware")
			if available, statErr := bundledFirmwareAvailable(bundled); statErr == nil && available {
				return bundled, nil
			}
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "share", "somewear", "beam", "firmware"), nil
}

func (w *wizard) firmwareRootPath() (string, error) {
	if w.firmwareRoot != "" {
		return w.firmwareRoot, nil
	}
	return installedFirmwareRoot()
}

func bundledFirmwareAvailable(root string) (bool, error) {
	_, err := os.Stat(filepath.Join(root, "defaults.json"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func bundledFirmwareManifest(root, hardware string) (string, error) {
	data, err := os.ReadFile(filepath.Join(root, "defaults.json"))
	if err != nil {
		return "", err
	}
	var catalog firmwareCatalog
	if err := json.Unmarshal(data, &catalog); err != nil {
		return "", fmt.Errorf("bundled firmware catalog is invalid: %w", err)
	}
	if catalog.SchemaVersion != 1 || catalog.Release == "" {
		return "", errors.New("bundled firmware catalog has an unsupported schema")
	}
	relative := catalog.Manifests[hardware]
	if !safeRelative(relative) {
		return "", fmt.Errorf("no safe bundled firmware manifest for %s", hardware)
	}
	return regularBundleFile(root, relative)
}

func validateHardwareFlavor(o deviceOptions) error {
	if o.HardwareFlavor == "" {
		return nil
	}
	if o.KeepFirmware {
		return errors.New("--hardware-flavor requires a firmware update")
	}
	switch o.HardwareFlavor {
	case "pc01", "pc02", "pc04":
		return nil
	default:
		return errors.New("--hardware-flavor must be pc01, pc02, or pc04")
	}
}

func hardwareFlavorName(flavor string) (string, error) {
	switch strings.TrimSpace(flavor) {
	case "HardwareFlavorPC01":
		return "pc01", nil
	case "HardwareFlavorPC02":
		return "pc02", nil
	case "HardwareFlavorPC04":
		return "pc04", nil
	default:
		return "", fmt.Errorf("unsupported Node hardware flavor %q", flavor)
	}
}

func hardwareFlavorValue(name string) string {
	switch name {
	case "pc01":
		return "HardwareFlavorPC01"
	case "pc02":
		return "HardwareFlavorPC02"
	case "pc04":
		return "HardwareFlavorPC04"
	default:
		return ""
	}
}
