package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestResumeNodePreparationKeepsFlashedFirmware(t *testing.T) {
	w, _, _ := deviceFlowFixture(t)
	saved := receipt{Account: "42", Workspace: "7"}
	progress := nodeProgress{SchemaVersion: 1, Phase: "usb-lock-requested", Serial: "NODE1", Account: "42", Workspace: "7", Hardware: "HardwareFlavorPC02", Application: "new-app", Network: "new-net"}
	if err := writeJSON(filepath.Join(w.o.State, "node-progress.json"), progress); err != nil {
		t.Fatal(err)
	}
	w.o.KeepFirmware = false
	if err := w.resumeNodePreparation(&saved); err != nil {
		t.Fatal(err)
	}
	if !w.o.KeepFirmware || w.o.FirmwareManifest != "" || w.o.Serial != "NODE1" {
		t.Fatal("resume would repeat DFU or select another Node")
	}
	if !w.resumeNode.matches(attachedNode{Serial: "NODE1", Hardware: "HardwareFlavorPC02", Firmware: "new-app", NetworkFirmware: "new-net"}) {
		t.Fatal("matching firmware was rejected")
	}
	if w.resumeNode.matches(attachedNode{Serial: "NODE1", Hardware: "HardwareFlavorPC04", Firmware: "new-app", NetworkFirmware: "new-net"}) {
		t.Fatal("different hardware was accepted")
	}
}

func TestResumeNodePreparationRejectsDifferentIdentity(t *testing.T) {
	w, _, _ := deviceFlowFixture(t)
	progress := nodeProgress{SchemaVersion: 1, Phase: "dfu-complete", Serial: "NODE1", Account: "99", Workspace: "7", Hardware: "HardwareFlavorPC02", Application: "new-app"}
	if err := writeJSON(filepath.Join(w.o.State, "node-progress.json"), progress); err != nil {
		t.Fatal(err)
	}
	if err := w.resumeNodePreparation(&receipt{Account: "42", Workspace: "7"}); err == nil {
		t.Fatal("resumed a Node after changing the Beam identity")
	}
}

func TestResumeRecordsSuccessfulUSBLock(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	w.beamPaused = true
	flow.stopped = true
	progress := nodeProgress{SchemaVersion: 1, Phase: "dfu-complete", Serial: "NODE1", Account: "42", Workspace: "7", Hardware: "HardwareFlavorPC02", Application: "new-app", Network: "new-net"}
	w.resumeNode = &progress
	if err := w.lockNodeBeforeBeam(context.Background()); err != nil {
		t.Fatal(err)
	}
	var saved nodeProgress
	if err := readJSON(filepath.Join(w.o.State, "node-progress.json"), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Phase != "usb-lock-requested" || w.resumeNode.Phase != saved.Phase || !w.lockedBeforeBeam {
		t.Fatalf("USB lock checkpoint missing: %+v", saved)
	}
	if !strings.Contains(strings.Join(flow.events, "\n"), "device apply-usb-lock --serial NODE1") {
		t.Fatal("USB lock was not sent before checkpoint")
	}
}

func TestResumeSkipsPreviouslyRequestedUSBLock(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	w.beamPaused = true
	flow.stopped = true
	progress := nodeProgress{SchemaVersion: 1, Phase: "usb-lock-requested", Serial: "NODE1", Account: "42", Workspace: "7", Hardware: "HardwareFlavorPC02", Application: "new-app", Network: "new-net"}
	w.resumeNode = &progress
	if err := w.lockNodeBeforeBeam(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !w.lockedBeforeBeam || strings.Contains(strings.Join(flow.events, "\n"), "device apply-usb-lock") {
		t.Fatalf("repeated USB lock after checkpoint: %v", flow.events)
	}
}
