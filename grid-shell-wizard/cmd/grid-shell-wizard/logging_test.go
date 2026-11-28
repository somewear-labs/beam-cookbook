package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWizardKeepsOutputAndDiagnosticsSeparate(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	stdout, err := os.CreateTemp(t.TempDir(), "stdout-*")
	if err != nil {
		t.Fatal(err)
	}
	defer stdout.Close()
	stderr, err := os.CreateTemp(t.TempDir(), "stderr-*")
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	if status := runLoggedWizard(context.Background(), "grid-shell-wizard", []string{"unknown"}, strings.NewReader(""), stdout, stderr); status != 1 {
		t.Fatalf("exit status = %d", status)
	}
	dir := filepath.Join(home, ".somewear/grid-shell/log")
	output, err := os.ReadFile(filepath.Join(dir, "wizard-output.log"))
	if err != nil || !strings.Contains(string(output), "Unable to continue") || !strings.Contains(string(output), "unknown command") {
		t.Fatalf("output log: %s %v", output, err)
	}
	diagnostics, err := os.ReadFile(filepath.Join(dir, "wizard-diagnostic.log"))
	if err != nil || !strings.Contains(string(diagnostics), "INFO  Wizard") || !strings.Contains(string(diagnostics), "runLoggedWizard: start; command=unknown") || !strings.Contains(string(diagnostics), "ERROR Wizard") || !strings.Contains(string(diagnostics), "runLoggedWizard: failed; command=unknown; error=unknown command") {
		t.Fatalf("diagnostic log: %s %v", diagnostics, err)
	}
	for _, name := range []string{"wizard-output.log", "wizard-diagnostic.log"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("%s mode: %v %v", name, info, err)
		}
	}
}

func TestSetupUsesGridShellDiagnosticLog(t *testing.T) {
	w, _ := fixture(t, false)
	w.o.SkipBackup = true
	w.o.SkipNode = true
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	logs, err := openRunLogs(home)
	if err != nil {
		t.Fatal(err)
	}
	ctx := withRunLogs(context.Background(), logs)
	w.c.ctx = ctx
	if err := w.setup(ctx); err != nil {
		t.Fatal(err)
	}
	path := logs.diagnostic.path
	logs.Close()
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "setup: complete") {
		t.Fatalf("setup diagnostics: %s %v", data, err)
	}
	legacy, err := filepath.Glob(filepath.Join(w.o.State, "logs", "setup-*.log"))
	if err != nil || len(legacy) != 0 {
		t.Fatalf("unexpected legacy setup log: %v %v", legacy, err)
	}
}

func TestCommandDiagnosticsKeepHistory(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	logs, err := openRunLogs(home)
	if err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	ctx := withRunLogs(context.Background(), logs)
	for _, word := range []string{"first", "second"} {
		if _, err := captureWizardCommand(ctx, state, "sh", "-c", "printf "+word+" >&2"); err != nil {
			t.Fatal(err)
		}
	}
	path := logs.diagnostic.path
	logs.Close()
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "DEBUG Command") || !strings.Contains(string(data), "captureWizardCommand: stderr; command=sh -c printf first >&2; text=first") || !strings.Contains(string(data), "captureWizardCommand: stderr; command=sh -c printf second >&2; text=second") {
		t.Fatalf("command history: %s %v", data, err)
	}
	last, err := os.ReadFile(filepath.Join(state, "last-command.log"))
	if err != nil || string(last) != "second" {
		t.Fatalf("latest command output: %s %v", last, err)
	}
}

func TestOutputLogOmitsTerminalFrames(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	logs, err := openRunLogs(home)
	if err != nil {
		t.Fatal(err)
	}
	target, err := os.CreateTemp(t.TempDir(), "terminal-*")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	writer := &recordedOutput{target: target, log: logs.output}
	if _, err := writer.Write([]byte("\x1b[32mReady\x1b[0m\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("\rSpinner frame")); err != nil {
		t.Fatal(err)
	}
	writer.Flush()
	path := logs.output.path
	logs.Close()
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "Ready") || strings.Contains(string(data), "Spinner frame") || strings.Contains(string(data), "\x1b") {
		t.Fatalf("output log: %q %v", data, err)
	}
}

func TestDiagnosticLogRecordsBeamAPIStatus(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	logs, err := openRunLogs(home)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	api, err := newAPI(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.request(withRunLogs(context.Background(), logs), "GET", "/api/system", nil, nil); err == nil {
		t.Fatal("expected Beam API failure")
	}
	path := logs.diagnostic.path
	logs.Close()
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "ERROR BeamAPI") || !strings.Contains(string(data), "request: failed; method=GET; path=/api/system; status=503") {
		t.Fatalf("API diagnostics: %s %v", data, err)
	}
}

func TestWizardLogRotatesAtSizeLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "diagnostic.log")
	log, err := openRotatingLog(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := log.Write(bytes.Repeat([]byte("x"), wizardLogLimit)); err != nil {
		t.Fatal(err)
	}
	if _, err := log.Write([]byte("new run\n")); err != nil {
		t.Fatal(err)
	}
	log.Close()
	if _, err := os.Stat(path + ".1"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "new run\n" {
		t.Fatalf("active log: %q %v", data, err)
	}
}
