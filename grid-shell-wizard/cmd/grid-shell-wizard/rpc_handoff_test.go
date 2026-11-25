package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func rpcHandoffFixture(t *testing.T) (*wizard, net.Listener) {
	t.Helper()
	w, _, _ := handoffFixture(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	w.o.Port = listener.Addr().(*net.TCPAddr).Port
	w.o.Role = "remote"
	w.o.ReplaceRPCService = "grid-rpc.service"
	unit := filepath.Join(w.o.State, "grid-rpc.service")
	if err := os.WriteFile(unit, []byte("legacy RPC unit"), 0600); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(w.o.State, "old-grid-rpc")
	if err := os.WriteFile(binary, []byte("old RPC"), 0700); err != nil {
		t.Fatal(err)
	}
	w.rpcRuntimeProbe = func(context.Context) (beamRuntime, error) {
		var info beamRuntime
		info.Process.PID = 4343
		info.Runtime.ExecutablePath = binary
		return info, nil
	}
	w.cgroup = func(int) (string, error) {
		return "0::/user.slice/user-1000.slice/user@1000.service/app.slice/grid-rpc.service\n", nil
	}
	w.output = func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name != "systemctl" || len(args) < 3 || args[2] != "grid-rpc.service" {
			t.Fatalf("unexpected owner lookup: %s %v", name, args)
		}
		return []byte(fmt.Sprintf("FragmentPath=%s\nActiveState=active\nUnitFileState=enabled\nControlGroup=/user.slice/user-1000.slice/user@1000.service/app.slice/grid-rpc.service\n", unit)), nil
	}
	return w, listener
}

func TestRPCReplacementBacksUpAndStopsVerifiedOwner(t *testing.T) {
	w, listener := rpcHandoffFixture(t)
	if err := w.prepareRPCHandoff(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !w.o.Backup || w.rpcHandoff == nil {
		t.Fatal("replacement bypassed backup")
	}
	called := false
	w.run = func(_ context.Context, name string, args ...string) error {
		if name != "systemctl" || strings.Join(args, " ") != "--user disable --now grid-rpc.service" {
			t.Fatalf("wrong service mutation: %s %v", name, args)
		}
		called = true
		return listener.Close()
	}
	if err := w.replaceRPCService(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("did not replace approved owner")
	}
	if _, err := os.Stat(w.rpcHandoff.FragmentPath); err != nil {
		t.Fatal("deleted rollback unit", err)
	}
	if _, err := os.Stat(filepath.Join(w.o.State, "previous-rpc-service.json")); err != nil {
		t.Fatal("missing owner metadata", err)
	}
}

func TestRPCReplacementRejectsWrongOwnerOrMissingAuthorization(t *testing.T) {
	for _, kind := range []string{"wrong unit", "missing flag", "skip backup", "changed process", "changed group"} {
		t.Run(kind, func(t *testing.T) {
			w, _ := rpcHandoffFixture(t)
			switch kind {
			case "wrong unit":
				w.o.ReplaceRPCService = "other.service"
			case "missing flag":
				w.o.ReplaceRPCService = ""
			case "skip backup":
				w.o.SkipBackup = true
			}
			err := w.prepareRPCHandoff(context.Background())
			if kind == "changed process" || kind == "changed group" {
				if err != nil {
					t.Fatal(err)
				}
				if kind == "changed process" {
					original := w.rpcRuntimeProbe
					w.rpcRuntimeProbe = func(ctx context.Context) (beamRuntime, error) {
						info, err := original(ctx)
						info.Process.PID++
						return info, err
					}
				} else {
					w.cgroup = func(int) (string, error) { return "0::/user.slice/unrelated.service\n", nil }
				}
				err = w.replaceRPCService(context.Background())
			}
			if err == nil {
				t.Fatal("accepted unsafe replacement")
			}
		})
	}
}

func TestRPCReplacementRequiresListenerToClose(t *testing.T) {
	w, _ := rpcHandoffFixture(t)
	if err := w.prepareRPCHandoff(context.Background()); err != nil {
		t.Fatal(err)
	}
	w.run = func(context.Context, string, ...string) error { return nil }
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := w.replaceRPCService(ctx); err == nil {
		t.Fatal("reported success with old listener still active")
	}
}

func TestExistingWizardRPCIsHandledByNormalServiceInstaller(t *testing.T) {
	w, _ := rpcHandoffFixture(t)
	w.cgroup = func(int) (string, error) { return "0::/user.slice/" + serviceName + "\n", nil }
	if err := w.prepareRPCHandoff(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w.rpcHandoff != nil {
		t.Fatal("scheduled a legacy handoff for the wizard's own service")
	}
}
