package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestGridShellEntrypointConnectsWithSavedContext(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, tc := range []struct {
		name      string
		args      []string
		state     string
		selection connectOptions
	}{
		{"defaults", nil, filepath.Join(home, ".local", "share", "somewear", "grid-shell"), connectOptions{Timeout: 3 * time.Minute}},
		{"diagnostics", []string{"--diagnostics"}, filepath.Join(home, ".local", "share", "somewear", "grid-shell"), connectOptions{Timeout: 3 * time.Minute, Diagnostics: true}},
		{"diagnostics off", []string{"--diagnostics=false"}, filepath.Join(home, ".local", "share", "somewear", "grid-shell"), connectOptions{Timeout: 3 * time.Minute}},
		{"selection", []string{"--state", "/custom state", "--channels", "radio", "--delivery", "reliable", "--timeout", "1m"}, "/custom state", connectOptions{Channels: "radio", Delivery: "reliable", Timeout: time.Minute}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			err := executeEntrypointWithRunners(context.Background(), "/installed/bin/grid-shell", tc.args, strings.NewReader(""), io.Discard,
				func(ctx context.Context, state string, selection connectOptions, run commandRunner) error {
					called = true
					if state != tc.state || selection != tc.selection {
						t.Fatalf("connect got %q %+v, want %q %+v", state, selection, tc.state, tc.selection)
					}
					return nil
				}, nil)
			if err != nil || !called {
				t.Fatalf("connect called=%v, error=%v", called, err)
			}
		})
	}
}

func TestGridShellHelpDoesNotLoadSetupOrConnect(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var out bytes.Buffer
	err := executeEntrypoint(context.Background(), "grid-shell", []string{"--help"}, strings.NewReader(""), &out)
	if !errors.Is(err, flag.ErrHelp) || !strings.Contains(out.String(), "Usage of grid-shell:") {
		t.Fatalf("unexpected help: error=%v output=%s", err, out.String())
	}
	if strings.Contains(out.String(), "grid-shell-wizard") {
		t.Fatalf("help uses the management command: %s", out.String())
	}
}

func TestGridRPCEntrypointForwardsArgumentsToSavedExecutable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	defaultState := filepath.Join(home, ".local", "share", "somewear", "grid-shell")
	customState := filepath.Join(home, "custom setup state")
	rpc := filepath.Join(home, "installed version with spaces", "rpc")
	customRPC := filepath.Join(home, "another installed version", "rpc")
	for _, state := range []string{defaultState, customState} {
		if err := os.MkdirAll(state, 0700); err != nil {
			t.Fatal(err)
		}
		path := rpc
		if state == customState {
			path = customRPC
		}
		if err := writeJSON(filepath.Join(state, "setup.json"), receipt{SchemaVersion: 1, Role: "remote", Phase: "remote-listening", RPC: path}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{"version", []string{"--version"}, []string{"--version"}},
		{"command help", []string{"shell", "--help"}, []string{"shell", "--help"}},
		{"no arguments", nil, nil},
		{"custom state", []string{"--state", customState, "shell", "--remote", "a host", "literal 'quote' \"double\" $(command)"}, []string{"shell", "--remote", "a host", "literal 'quote' \"double\" $(command)"}},
		{"equals state", []string{"--state=" + customState, "shell", "--help"}, []string{"shell", "--help"}},
		{"RPC state flag", []string{"shell", "--state", "RPC value"}, []string{"shell", "--state", "RPC value"}},
		{"RPC later state flag", []string{"--version", "--state=" + customState}, []string{"--version", "--state=" + customState}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			wantRPC := rpc
			if tc.name == "custom state" || tc.name == "equals state" {
				wantRPC = customRPC
			}
			err := executeEntrypointWithRunners(context.Background(), "/installed/bin/grid-rpc", tc.args, strings.NewReader(""), io.Discard, nil,
				func(ctx context.Context, name string, args ...string) error {
					called = true
					if name != wantRPC || !reflect.DeepEqual(args, tc.want) {
						t.Fatalf("RPC got %q %#v, want %q %#v", name, args, wantRPC, tc.want)
					}
					return nil
				})
			if err != nil || !called {
				t.Fatalf("RPC called=%v, error=%v", called, err)
			}
		})
	}
}

func TestGridRPCEntrypointRejectsInvalidSetup(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	state := filepath.Join(home, ".local", "share", "somewear", "grid-shell")
	if err := os.MkdirAll(state, 0700); err != nil {
		t.Fatal(err)
	}
	for _, saved := range []receipt{
		{SchemaVersion: 1, Role: "operator", Phase: "preparing", RPC: "/rpc"},
		{SchemaVersion: 2, Role: "operator", Phase: "operator-configured", RPC: "/rpc"},
		{SchemaVersion: 1, Role: "operator", Phase: "operator-configured"},
	} {
		if err := writeJSON(filepath.Join(state, "setup.json"), saved); err != nil {
			t.Fatal(err)
		}
		err := executeEntrypointWithRunners(context.Background(), "grid-rpc", []string{"--version"}, strings.NewReader(""), io.Discard, nil,
			func(context.Context, string, ...string) error { t.Fatal("launched with invalid setup"); return nil })
		if err == nil {
			t.Fatalf("accepted invalid setup %+v", saved)
		}
	}
}

func TestGridRPCEntrypointRejectsMissingStateValue(t *testing.T) {
	for _, args := range [][]string{{"--state"}, {"--state="}, {"--state", ""}, {"--state", "--version"}} {
		if _, _, err := rpcState(args, "/default"); err == nil {
			t.Fatalf("accepted missing state value: %v", args)
		}
	}
}

func TestWizardEntrypointRetainsManagementHelp(t *testing.T) {
	var out bytes.Buffer
	err := executeEntrypoint(context.Background(), "/installed/grid-shell-wizard", []string{"--help"}, strings.NewReader(""), &out)
	if err != nil || !strings.Contains(out.String(), "grid-shell-wizard setup") || !strings.Contains(out.String(), "grid-rpc") {
		t.Fatalf("unexpected management help: error=%v output=%s", err, out.String())
	}
}

func TestGridRPCHelpDoesNotRequireSetup(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, args := range [][]string{{"--help"}, {"-h"}, {"help"}, {"--state", "/missing setup", "--help"}, {"--state=/missing setup", "help"}} {
		var out bytes.Buffer
		err := executeEntrypoint(context.Background(), "grid-rpc", args, strings.NewReader(""), &out)
		if err != nil || !strings.Contains(out.String(), "Usage: grid-rpc") || !strings.Contains(out.String(), "version") || !strings.Contains(out.String(), "--state DIR") {
			t.Fatalf("unexpected RPC help for %v: error=%v output=%s", args, err, out.String())
		}
	}
}
