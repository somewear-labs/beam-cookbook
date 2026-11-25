package main

import (
	"path/filepath"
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
