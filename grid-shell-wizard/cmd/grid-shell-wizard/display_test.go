package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
)

func TestGuidedSetupAdvancesOnlyAfterEachCheckpoint(t *testing.T) {
	w, _ := fixture(t, false)
	w.o.Yes = false
	w.o.Serial = ""
	w.o.SkipBackup = true
	w.c.nonInteractive = false
	w.c.input = bufio.NewReader(strings.NewReader("y\n\n\n2\n"))
	var output bytes.Buffer
	w.c.out = &output
	w.emit = func(text string) { printStatus(&output, text) }
	if err := w.setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	previous := -1
	for _, marker := range []string{"Step 1 of 3: Prepare software", "Continue to Set up Beam?", "Step 2 of 3: Set up Beam", "Continue to Set up shell?", "Step 3 of 3: Set up shell", "Set up a Node for radio?", "1. Set up a Node", "2. Finish setup", "Setup complete", "Next"} {
		at := strings.Index(text[previous+1:], marker)
		if at < 0 {
			t.Fatalf("missing or out-of-order %q:\n%s", marker, text)
		}
		previous += 1 + at
	}
	if strings.Contains(text, "Step 1 of 9:") || strings.Contains(text, "\nOptional Node setup\n") || strings.Contains(text, "Skipped (--skip-node)") {
		t.Fatal("entered device flow after choosing to finish")
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			t.Fatalf("unexpected blanket indentation: %q", line)
		}
	}
	if _, err := loadSetup(w.o.State); err != nil {
		t.Fatal(err)
	}
	logs, err := filepath.Glob(filepath.Join(w.o.State, "logs", "setup-*.log"))
	if err != nil || len(logs) != 1 {
		t.Fatalf("expected one setup log, got %v: %v", logs, err)
	}
	logData, err := os.ReadFile(logs[0])
	if err != nil || !strings.Contains(string(logData), "setup: complete") || !strings.Contains(string(logData), "step: entered; index=3; total=3; title=Set up shell") {
		t.Fatalf("missing setup progress log: %s %v", logData, err)
	}
}

func TestAutoProgressSkipsStepPause(t *testing.T) {
	w, _ := fixture(t, false)
	w.o.AutoProgress = true
	w.o.Yes = false
	w.c.nonInteractive = false
	w.c.input = bufio.NewReader(strings.NewReader(""))
	var output bytes.Buffer
	w.c.out = &output
	if err := w.step(2, 9, "Connect USB"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Step 2 of 9: Connect USB") || strings.Contains(output.String(), "Continue to") {
		t.Fatalf("auto progress paused: %s", output.String())
	}
}

func TestGuidedStopBeforeBeamDoesNotCallAPI(t *testing.T) {
	w, calls := fixture(t, false)
	w.o.Yes = false
	w.o.SkipBackup = true
	w.c.nonInteractive = false
	w.c.input = bufio.NewReader(strings.NewReader("y\n2\n"))
	if err := w.setup(context.Background()); err == nil {
		t.Fatal("expected user stop")
	}
	if len(*calls) != 0 {
		t.Fatalf("API called after stopping before Beam setup: %v", *calls)
	}
}

func TestProgressLogsArePlainAndReportFailure(t *testing.T) {
	var output bytes.Buffer
	c := console{out: &output}
	failure := errors.New("operation failed")
	err := c.task("Verifying installation…", "Installation verified", func() error { return failure })
	if !errors.Is(err, failure) {
		t.Fatal(err)
	}
	text := output.String()
	if strings.ContainsAny(text, "\r\x1b") || strings.Contains(text, "OK Installation verified") || !strings.Contains(text, "Failed: Verifying installation") {
		t.Fatal(text)
	}
}

func TestProgressSpinnerShowsElapsedTime(t *testing.T) {
	progress := taskProgress{spinner: spinner.New(spinner.WithSpinner(spinner.MiniDot)), active: "Verifying Node over USB…", started: time.Now().Add(-3 * time.Second)}
	if view := progress.View(); !strings.Contains(view, "Verifying Node over USB… (3s)") {
		t.Fatalf("progress did not show elapsed time: %q", view)
	}
}

func TestSetupCommandKeepsDiagnosticsOutOfJSON(t *testing.T) {
	state := t.TempDir()
	output, err := captureWizardCommand(context.Background(), state, "sh", "-c", `printf '{"ready":true}'; printf 'diagnostic detail' >&2`)
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(output) {
		t.Fatalf("diagnostics mixed into command result: %s", output)
	}
	path := filepath.Join(state, "last-command.log")
	log, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(log), "diagnostic detail") {
		t.Fatalf("missing diagnostic log: %s %v", log, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("log is not private: %v", err)
	}
	err = runWizardCommand(context.Background(), state, "sh", "-c", `printf 'failure detail' >&2; exit 7`)
	if err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("missing failure log reference: %v", err)
	}
}

func TestChoicePromptUsesListedValues(t *testing.T) {
	for _, tc := range []struct {
		input, initial, expected string
		failed                   bool
	}{
		{"\n", "9", "9", false}, {"2\n", "7", "9", false}, {"7\n", "9", "7", false},
		{"\n", "missing", "7", false}, {"q\n", "7", "", true}, {"other\n", "7", "", true},
	} {
		var output bytes.Buffer
		c := console{input: bufio.NewReader(strings.NewReader(tc.input)), out: &output}
		actual, err := c.choose("Workspace", []choice{{"Field (7)", "7"}, {"Lab (9)", "9"}}, tc.initial)
		if actual != tc.expected || (err != nil) != tc.failed {
			t.Fatalf("input=%q result=%q error=%v", tc.input, actual, err)
		}
	}
}
