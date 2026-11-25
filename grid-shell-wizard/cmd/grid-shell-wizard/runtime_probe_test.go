package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBeamListenerRequiresUnambiguousOwnership(t *testing.T) {
	for _, tc := range []struct {
		name, table string
		expected    int
	}{
		{"Java IPv6 wildcard", `LISTEN 0 511 *:9091 *:* users:(("java",pid=4242,fd=19))`, 4242},
		{"loopback", `LISTEN 0 511 127.0.0.1:9091 0.0.0.0:* users:(("beam",pid=4242,fd=19))`, 4242},
		{"same process on two sockets", "LISTEN 0 511 [::]:9091 [::]:* users:((\"java\",pid=4242,fd=19))\nLISTEN 0 511 127.0.0.1:9091 *:* users:((\"java\",pid=4242,fd=20))", 4242},
		{"wrong port", `LISTEN 0 511 *:8081 *:* users:(("java",pid=4242,fd=19))`, 0},
		{"external address", `LISTEN 0 511 192.168.1.27:9091 *:* users:(("java",pid=4242,fd=19))`, 0},
		{"hidden owner", `LISTEN 0 511 *:9091 *:*`, 0},
		{"two owners", `LISTEN 0 511 *:9091 *:* users:(("java",pid=4242,fd=19),("other",pid=3333,fd=19))`, 0},
		{"invalid owner", `LISTEN 0 511 *:9091 *:* users:(("java",pid=0,fd=19))`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pid, err := beamListenerPID(tc.table, net.ParseIP("127.0.0.1"), "9091")
			if tc.expected == 0 {
				if err == nil {
					t.Fatal("accepted ambiguous or unrelated listener")
				}
			} else if err != nil || pid != tc.expected {
				t.Fatalf("pid=%d error=%v", pid, err)
			}
		})
	}
}

func TestListenerRuntimeResolvesJavaAndNativeArtifacts(t *testing.T) {
	for _, kind := range []string{"java", "relative JAR", "native", "missing JAR"} {
		t.Run(kind, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			process := filepath.Join(root, "proc", "4242")
			if err := os.MkdirAll(process, 0700); err != nil {
				t.Fatal(err)
			}
			binary := filepath.Join(root, "beam")
			if kind != "native" {
				binary = filepath.Join(root, "java")
			}
			if err := os.WriteFile(binary, []byte("binary"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(binary, filepath.Join(process, "exe")); err != nil {
				t.Fatal(err)
			}
			jar := filepath.Join(root, "beam.jar")
			if err := os.WriteFile(jar, []byte("jar"), 0600); err != nil {
				t.Fatal(err)
			}
			argument := jar
			if kind == "relative JAR" {
				argument = "beam.jar"
				if err := os.Symlink(root, filepath.Join(process, "cwd")); err != nil {
					t.Fatal(err)
				}
			}
			args := []byte("java\x00-Dunrelated=private\x00-jar\x00" + argument + "\x00")
			if kind == "missing JAR" {
				args = []byte("java\x00")
			}
			if err := os.WriteFile(filepath.Join(process, "cmdline"), args, 0600); err != nil {
				t.Fatal(err)
			}
			output := func(_ context.Context, name string, args ...string) ([]byte, error) {
				if name != "ss" || args[len(args)-1] != "sport = :9091" {
					t.Fatalf("unexpected listener query: %s %v", name, args)
				}
				return []byte(`LISTEN 0 511 *:9091 *:* users:(("java",pid=4242,fd=19))`), nil
			}
			actual, err := listenerRuntime(context.Background(), "http://127.0.0.1:9091", filepath.Join(root, "proc"), output)
			if kind == "missing JAR" {
				if err == nil {
					t.Fatal("accepted unidentified Java runtime")
				}
				return
			}
			expected := jar
			if kind == "native" {
				expected = binary
			}
			if err != nil || actual.Process.PID != 4242 || actual.Runtime.ExecutablePath != expected {
				t.Fatalf("runtime=%+v error=%v", actual, err)
			}
		})
	}
}

func unavailableSystemAPI(t *testing.T) (*localAPI, *httptest.Server) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/auth/state" {
			io.WriteString(w, `{"state":"SignedIn"}`)
			return
		}
		w.WriteHeader(500)
		io.WriteString(w, "java/lang/management/ManagementFactory")
	}))
	t.Cleanup(server.Close)
	api, _ := newAPI(server.URL)
	return api, server
}

func TestSystem500UsesVerifiedProcessForBothHandoffChecks(t *testing.T) {
	w, _, _ := handoffFixture(t)
	api, server := unavailableSystemAPI(t)
	w.api = api
	probes := 0
	w.runtimeProbe = func(context.Context) (beamRuntime, error) {
		probes++
		var info beamRuntime
		info.Process.PID = 4242
		info.Runtime.ExecutablePath = "/var/lib/somewear/uxs/bin/beam.jar"
		return info, nil
	}
	if err := w.prepareBeamHandoff(context.Background(), "/new/beam"); err != nil {
		t.Fatal(err)
	}
	called := false
	w.run = func(_ context.Context, name string, args ...string) error {
		if name != "systemctl" || strings.Join(args, " ") != "--user disable --now somewear-uxs-example.service" {
			t.Fatal("wrong owner stopped")
		}
		called = true
		server.Close()
		return nil
	}
	if err := w.replaceBeamService(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !called || probes != 2 || !w.o.Backup {
		t.Fatalf("handoff bypassed checks: called=%v probes=%d backup=%v", called, probes, w.o.Backup)
	}
}

func TestFailedLocalRuntimeCheckNeverStopsService(t *testing.T) {
	w, _, _ := handoffFixture(t)
	w.api, _ = unavailableSystemAPI(t)
	w.runtimeProbe = func(context.Context) (beamRuntime, error) { return beamRuntime{}, errors.New("listener owner hidden") }
	err := w.prepareBeamHandoff(context.Background(), "/new/beam")
	if err == nil || !strings.Contains(err.Error(), "No service was stopped") || w.handoff != nil {
		t.Fatalf("unsafe result: %v", err)
	}
}

func TestFallbackRejectsProcessChangingBeforeReplacement(t *testing.T) {
	w, _, _ := handoffFixture(t)
	w.api, _ = unavailableSystemAPI(t)
	pid := 4242
	w.runtimeProbe = func(context.Context) (beamRuntime, error) {
		var info beamRuntime
		info.Process.PID = pid
		info.Runtime.ExecutablePath = "/var/lib/somewear/uxs/bin/beam.jar"
		return info, nil
	}
	if err := w.prepareBeamHandoff(context.Background(), "/new/beam"); err != nil {
		t.Fatal(err)
	}
	pid = 4343
	if err := w.replaceBeamService(context.Background()); err == nil {
		t.Fatal("stopped service after listener changed")
	}
}
