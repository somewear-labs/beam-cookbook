package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func handoffFixture(t *testing.T) (*wizard, *httptest.Server, string) {
	t.Helper()
	state, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	os.Chmod(state, 0700)
	unit := filepath.Join(state, "somewear-uxs-example.service")
	os.WriteFile(unit, []byte("original UXS unit"), 0600)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth/state":
			io.WriteString(w, `{"state":"SignedIn"}`)
		case "/api/system":
			io.WriteString(w, `{"runtime":{"executablePath":"/var/lib/somewear/uxs/bin/beam.jar"},"process":{"pid":4242}}`)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(server.Close)
	api, _ := newAPI(server.URL)
	w := &wizard{o: options{State: state, ReplaceService: "somewear-uxs-example.service"}, api: api, c: &console{nonInteractive: true}, emit: func(string) {}, cgroup: func(pid int) (string, error) {
		return "0::/user.slice/user-1000.slice/user@1000.service/app.slice/somewear-uxs-example.service\n", nil
	}, output: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name != "systemctl" {
			t.Fatal("unexpected process")
		}
		return []byte(fmt.Sprintf("FragmentPath=%s\nActiveState=active\nUnitFileState=enabled\nControlGroup=/user.slice/user-1000.slice/user@1000.service/app.slice/somewear-uxs-example.service\n", unit)), nil
	}, run: func(context.Context, string, ...string) error { t.Fatal("unexpected service mutation"); return nil }}
	return w, server, unit
}
func TestReplacementTargetsVerifiedSupervisorInsteadOfDefaultBeamUnit(t *testing.T) {
	w, server, unit := handoffFixture(t)
	if err := w.prepareBeamHandoff(context.Background(), "/new/beam"); err != nil {
		t.Fatal(err)
	}
	if !w.o.Backup || w.handoff == nil {
		t.Fatal("replacement did not require a backup")
	}
	called := false
	w.run = func(ctx context.Context, name string, args ...string) error {
		called = true
		if name != "systemctl" || strings.Join(args, " ") != "--user disable --now somewear-uxs-example.service" {
			t.Fatalf("wrong supervisor command: %s %v", name, args)
		}
		server.Close()
		return nil
	}
	if err := w.replaceBeamService(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("never stopped approved supervisor")
	}
	data, _ := os.ReadFile(unit)
	if string(data) != "original UXS unit" {
		t.Fatal("deleted rollback service file")
	}
	if _, err := os.Stat(filepath.Join(w.o.State, "previous-beam-service.json")); err != nil {
		t.Fatal("missing rollback metadata")
	}
}
func TestSuccessfulStopWithAPIStillListeningIsBounded(t *testing.T) {
	w, _, _ := handoffFixture(t)
	started := time.Now()
	err := waitBeamStopped(context.Background(), w.api, 30*time.Millisecond, time.Millisecond)
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("reported success while API remains reachable: %v", err)
	}
	if time.Since(started) > time.Second {
		t.Fatal("wait exceeded its bound")
	}
}
func TestReplacementRejectsServiceThatDoesNotOwnBeam(t *testing.T) {
	w, _, _ := handoffFixture(t)
	w.o.ReplaceService = "other.service"
	if err := w.prepareBeamHandoff(context.Background(), "/new/beam"); err == nil {
		t.Fatal("accepted another supervisor")
	}
	if w.handoff != nil {
		t.Fatal("recorded unauthorized replacement")
	}
}
func TestNonInteractiveReplacementNeedsExplicitService(t *testing.T) {
	w, _, _ := handoffFixture(t)
	w.o.ReplaceService = ""
	if err := w.prepareBeamHandoff(context.Background(), "/new/beam"); err == nil || !strings.Contains(err.Error(), "--replace-beam-service") {
		t.Fatalf("missing explicit replacement guard: %v", err)
	}
}
func TestReplacementRejectsChangedControlGroup(t *testing.T) {
	w, _, _ := handoffFixture(t)
	if err := w.prepareBeamHandoff(context.Background(), "/new/beam"); err != nil {
		t.Fatal(err)
	}
	w.cgroup = func(int) (string, error) { return "0::/user.slice/other.service\n", nil }
	if err := w.replaceBeamService(context.Background()); err == nil {
		t.Fatal("stopped service after ownership changed")
	}
}
func TestMatchingJarRuntimeNeedsNoSupervisorReplacement(t *testing.T) {
	w, _, _ := handoffFixture(t)
	w.o.ReplaceService = ""
	w.cgroup = func(int) (string, error) {
		t.Fatal("looked for a supervisor for an already matching runtime")
		return "", nil
	}
	if err := w.prepareBeamHandoff(context.Background(), "/var/lib/somewear/uxs/bin/beam"); err != nil {
		t.Fatal(err)
	}
	if w.handoff != nil {
		t.Fatal("scheduled unnecessary JAR restart")
	}
}
