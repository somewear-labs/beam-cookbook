package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

func (w *wizard) rpcRuntime(ctx context.Context) (beamRuntime, error) {
	if w.rpcRuntimeProbe != nil {
		return w.rpcRuntimeProbe(ctx)
	}
	if runtime.GOOS != "linux" {
		return beamRuntime{}, errors.New("RPC service replacement requires Linux")
	}
	return listenerRuntime(ctx, webhookURL(w.o.Port), "/proc", w.output)
}

func (w *wizard) prepareRPCHandoff(ctx context.Context) error {
	if w.o.Role != "remote" {
		return nil
	}
	port, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", w.o.Port))
	if err == nil {
		port.Close()
		return nil
	}
	current, err := w.rpcRuntime(ctx)
	if err != nil {
		return fmt.Errorf("cannot verify the existing RPC listener: %w", err)
	}
	if current.Process.PID <= 0 || !filepath.IsAbs(current.Runtime.ExecutablePath) {
		return errors.New("RPC listener process could not be verified")
	}
	data, err := w.readCgroup(current.Process.PID)
	if err != nil {
		return err
	}
	unit := serviceForCgroup(data)
	if unit == serviceName {
		return nil
	}
	if unit == "" {
		return errors.New("remote webhook port is occupied; inspect the existing shell service before retrying")
	}
	if w.o.ReplaceRPCService == "" && (w.o.NonInteractive || w.c.nonInteractive) {
		return fmt.Errorf("remote webhook port is owned by %s; use --replace-rpc-service %s or choose --webhook-port", unit, unit)
	}
	if w.o.ReplaceRPCService != "" && w.o.ReplaceRPCService != unit {
		return errors.New("--replace-rpc-service does not own the remote webhook port")
	}
	if w.o.SkipBackup {
		return errors.New("RPC service replacement requires a backup; remove --skip-backup")
	}
	output, err := w.output(ctx, "systemctl", "--user", "show", unit, "--property=FragmentPath", "--property=ControlGroup", "--property=ActiveState", "--property=UnitFileState")
	if err != nil {
		return err
	}
	values := map[string]string{}
	for _, line := range strings.Split(string(output), "\n") {
		if key, value, found := strings.Cut(line, "="); found {
			values[key] = value
		}
	}
	if values["ActiveState"] != "active" || !groupContains(data, values["ControlGroup"]) || !filepath.IsAbs(values["FragmentPath"]) {
		return errors.New("RPC supervisor does not match the process owning the remote webhook port")
	}
	if _, err := os.ReadFile(values["FragmentPath"]); err != nil {
		return fmt.Errorf("cannot back up the existing RPC unit: %w", err)
	}
	owner := &serviceOwner{Unit: unit, FragmentPath: values["FragmentPath"], ControlGroup: values["ControlGroup"], UnitFileState: values["UnitFileState"], PID: current.Process.PID, ExecutablePath: current.Runtime.ExecutablePath}
	printSection(w.c.out, "Existing remote shell service", unit, "Its unit and installation files will be kept for rollback.")
	if w.o.ReplaceRPCService == "" {
		if err := w.c.confirm("Back up and replace this RPC service?", false); err != nil {
			return err
		}
	}
	w.rpcHandoff = owner
	w.o.Backup = true
	return writeJSON(filepath.Join(w.o.State, "previous-rpc-service.json"), owner)
}

func (w *wizard) replaceRPCService(ctx context.Context) error {
	owner := w.rpcHandoff
	if owner == nil {
		return nil
	}
	current, err := w.rpcRuntime(ctx)
	if err != nil {
		return err
	}
	if current.Process.PID != owner.PID || current.Runtime.ExecutablePath != owner.ExecutablePath {
		return errors.New("RPC listener changed during setup; replacement stopped before making changes")
	}
	data, err := w.readCgroup(owner.PID)
	if err != nil {
		return err
	}
	if !groupContains(data, owner.ControlGroup) || serviceForCgroup(data) != owner.Unit {
		return errors.New("RPC no longer belongs to the approved supervisor")
	}
	return w.task("Replacing existing RPC service…", "Previous RPC service stopped", func() error {
		if err := w.run(ctx, "systemctl", "--user", "disable", "--now", owner.Unit); err != nil {
			return err
		}
		api, err := newAPI(webhookURL(w.o.Port))
		if err != nil {
			return err
		}
		if err := waitBeamStopped(ctx, api, 10*time.Second, 100*time.Millisecond); err != nil {
			return fmt.Errorf("RPC port is still listening after stopping %s: %w", owner.Unit, err)
		}
		return nil
	})
}
