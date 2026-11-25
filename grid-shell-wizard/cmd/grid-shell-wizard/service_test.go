package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestWorkingDirectoryUsesPathSyntax(t *testing.T) {
	state := `/home/operator/a b/100%/$literal/quote"/back\slash`
	data, err := serviceUnit(options{RPC: "/home/operator/bin/rpc", State: state, Port: 8081})
	if err != nil {
		t.Fatal(err)
	}
	expected := `WorkingDirectory=/home/operator/a b/100%%/$literal/quote"/back\slash` + "\n"
	if !strings.Contains(string(data), expected) || strings.Contains(string(data), `WorkingDirectory="`) {
		t.Fatalf("invalid path directive: %s", data)
	}
	for _, state := range []string{"relative", "/bad\nExecStart=evil", "/bad\tpath", "/trailing ", "/trailing\\"} {
		if _, err := unitDirectory(state); err == nil {
			t.Fatalf("accepted unsupported path %q", state)
		}
	}
}

func serviceInstallFixture(t *testing.T) (options, string) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	state := filepath.Join(home, "state")
	dir := filepath.Join(home, ".config", "systemd", "user")
	for _, path := range []string{state, dir} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	rpc := filepath.Join(state, "rpc")
	if err := os.WriteFile(rpc, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	return options{RPC: rpc, State: state, Port: port}, filepath.Join(dir, serviceName)
}

func TestServiceRepairValidatesAndReloadsBeforeStopping(t *testing.T) {
	o, path := serviceInstallFixture(t)
	legacy, err := legacyServiceUnit(o)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, legacy, 0600); err != nil {
		t.Fatal(err)
	}
	verified, reloaded, stopped := false, false, false
	var listener net.Listener
	defer func() {
		if listener != nil {
			listener.Close()
		}
	}()
	run := func(_ context.Context, name string, args ...string) error {
		switch name + " " + strings.Join(args, " ") {
		case "systemd-analyze --user verify " + path:
			data, _ := os.ReadFile(path)
			if strings.Contains(string(data), `WorkingDirectory="`) {
				t.Fatal("validated the malformed unit")
			}
			verified = true
		case "systemctl --user daemon-reload":
			if !verified {
				t.Fatal("reloaded before validation")
			}
			reloaded = true
		case "systemctl --user stop " + serviceName:
			if !reloaded {
				t.Fatal("stopped bad-setting unit before reloading corrected file")
			}
			stopped = true
		case "systemctl --user enable --now " + serviceName:
			if !verified || !stopped {
				t.Fatal("started before verification/repair")
			}
			var err error
			listener, err = net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(o.Port)))
			return err
		case "systemctl --user is-active --quiet " + serviceName:
		default:
			t.Fatalf("unexpected command: %s %v", name, args)
		}
		return nil
	}
	if err := installService(context.Background(), o, run); err != nil {
		t.Fatal(err)
	}
	expected, _ := serviceUnit(o)
	actual, _ := os.ReadFile(path)
	if string(actual) != string(expected) {
		t.Fatal("did not persist corrected unit")
	}
}

func TestServiceValidationFailureRestoresFileWithoutServiceChanges(t *testing.T) {
	for _, existing := range []bool{false, true} {
		o, path := serviceInstallFixture(t)
		previous, _ := legacyServiceUnit(o)
		if existing {
			if err := os.WriteFile(path, previous, 0600); err != nil {
				t.Fatal(err)
			}
		}
		run := func(_ context.Context, name string, args ...string) error {
			if name != "systemd-analyze" {
				t.Fatal("changed services after failed validation")
			}
			return errors.New("parser rejected unit")
		}
		if err := installService(context.Background(), o, run); err == nil {
			t.Fatal("ignored validation failure")
		}
		actual, err := os.ReadFile(path)
		if existing {
			if err != nil || string(actual) != string(previous) {
				t.Fatal("did not restore previous unit")
			}
		} else if !os.IsNotExist(err) {
			t.Fatal("left invalid new unit behind")
		}
	}
}

func TestServiceRepairRejectsCustomizedUnits(t *testing.T) {
	o, path := serviceInstallFixture(t)
	previous, _ := legacyServiceUnit(o)
	previous = append(previous, []byte("# custom unit\n")...)
	if err := os.WriteFile(path, previous, 0600); err != nil {
		t.Fatal(err)
	}
	if err := installService(context.Background(), o, func(context.Context, string, ...string) error { t.Fatal("changed customized unit"); return nil }); err == nil {
		t.Fatal("adopted customized service")
	}
	actual, _ := os.ReadFile(path)
	if string(actual) != string(previous) {
		t.Fatal("overwrote customized unit")
	}
}

func TestWizardServiceAcceptsPriorPackageAndRepairsFailedUnit(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		o, _ := serviceInstallFixture(t)
		old := o
		old.RPC = filepath.Join(o.State, "software", strings.Repeat("a", 64), "rpc")
		old.Port = 8082
		if err := os.MkdirAll(filepath.Dir(old.RPC), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(old.RPC, []byte("old RPC"), 0700); err != nil {
			t.Fatal(err)
		}
		var previous []byte
		if legacy {
			previous, _ = legacyServiceUnit(old)
		} else {
			previous, _ = serviceUnit(old)
		}
		if !previousManagedUnit(previous, o) {
			t.Fatal("rejected previous wizard-owned package")
		}
		customized := append(append([]byte(nil), previous...), []byte("# local customization\n")...)
		if previousManagedUnit(customized, o) {
			t.Fatal("accepted customized unit")
		}
		if err := os.Remove(old.RPC); err != nil {
			t.Fatal(err)
		}
		if previousManagedUnit(previous, o) {
			t.Fatal("accepted unverified package path")
		}
	}
}

func TestWizardServiceRejectsOtherSetupPackages(t *testing.T) {
	o, _ := serviceInstallFixture(t)
	old := o
	old.RPC = filepath.Join(t.TempDir(), "software", strings.Repeat("a", 64), "rpc")
	if err := os.MkdirAll(filepath.Dir(old.RPC), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old.RPC, []byte("other RPC"), 0700); err != nil {
		t.Fatal(err)
	}
	unit, _ := serviceUnit(old)
	if previousManagedUnit(unit, o) {
		t.Fatal("accepted another setup's package")
	}
}
