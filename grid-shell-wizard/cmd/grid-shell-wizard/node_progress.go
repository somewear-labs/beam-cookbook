package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

type nodeProgress struct {
	SchemaVersion int    `json:"schemaVersion"`
	Phase         string `json:"phase"`
	Serial        string `json:"serial"`
	Account       string `json:"accountId"`
	Workspace     string `json:"workspaceId"`
	Hardware      string `json:"hardwareFlavor"`
	Application   string `json:"applicationVersion"`
	Network       string `json:"networkVersion"`
}

func (p nodeProgress) matches(node attachedNode) bool {
	return node.Serial == p.Serial && node.Hardware == p.Hardware && node.Firmware == p.Application && (p.Network == "" || node.NetworkFirmware == p.Network)
}

func (w *wizard) saveNodeProgress(account string, firmware *nodeFirmware, phase string) error {
	return writeJSON(filepath.Join(w.o.State, "node-progress.json"), nodeProgress{
		SchemaVersion: 1,
		Phase:         phase,
		Serial:        w.o.Serial,
		Account:       account,
		Workspace:     w.o.Workspace,
		Hardware:      firmware.Hardware,
		Application:   firmware.Application.Version,
		Network:       firmware.Network.Version,
	})
}

func (w *wizard) resumeNodePreparation(saved *receipt) error {
	path := filepath.Join(w.o.State, "node-progress.json")
	var progress nodeProgress
	if err := readJSON(path, &progress); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if progress.SchemaVersion != 1 || progress.Serial == "" || progress.Account == "" || progress.Workspace == "" || progress.Hardware == "" || progress.Application == "" {
		return errors.New("saved Node preparation is incomplete; inspect node-progress.json before retrying")
	}
	if progress.Account != saved.Account || progress.Workspace != saved.Workspace || w.o.Serial != "" && w.o.Serial != progress.Serial {
		return fmt.Errorf("saved Node preparation belongs to serial %s in a different identity or workspace", progress.Serial)
	}
	if w.o.FirmwareManifest != "" {
		return nil
	}
	w.resumeNode = &progress
	w.o.Serial = progress.Serial
	w.o.KeepFirmware = true
	printSection(w.c.out, "Resume Node setup", "Firmware was already uploaded to "+progress.Serial+"; verify its readback and continue without another DFU.")
	return nil
}
