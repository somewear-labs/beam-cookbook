package main

import "testing"

func TestSavedNodeOptionsRetainsSetupWebhook(t *testing.T) {
	saved := receipt{
		Role:      "operator",
		Beam:      "/installed/beam",
		RPC:       "/installed/rpc",
		Workspace: "75605",
		Port:      8080,
	}
	got := savedNodeOptions(saved, "/existing/setup", "NGBCCFYC8563", false, true, deviceOptions{KeepFirmware: true})

	if got.Port != 8080 || got.Workspace != "75605" || got.State != "/existing/setup" {
		t.Fatalf("provisioning lost setup context: port=%d workspace=%q state=%q", got.Port, got.Workspace, got.State)
	}
	if got.Serial != "NGBCCFYC8563" || !got.KeepFirmware || !got.AutoProgress {
		t.Fatalf("provisioning lost selected Node or firmware choice")
	}
}
