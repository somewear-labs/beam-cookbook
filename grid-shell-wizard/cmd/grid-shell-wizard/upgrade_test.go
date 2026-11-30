package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

type upgradeFixture struct {
	w                           *wizard
	bundle                      *nativeBundle
	saved                       receipt
	commands                    []string
	account, workspace, webhook string
}

func newUpgradeFixture(t *testing.T) *upgradeFixture {
	t.Helper()
	b, state := nativeFixture(t)
	if err := os.Chmod(state, 0700); err != nil {
		t.Fatal(err)
	}
	beam, rpc, err := b.install(context.Background(), state)
	if err != nil {
		t.Fatal(err)
	}
	f := &upgradeFixture{bundle: b, account: "42", workspace: "7", webhook: webhookURL(8080)}
	f.saved = receipt{SchemaVersion: 1, Role: "operator", Beam: beam, RPC: rpc, Account: "42", Workspace: "7", Port: 8080, Phase: "operator-configured", Serial: "NODE1", RadioVerified: true, FirmwareManifest: "/retained/firmware.json"}
	if err := writeJSON(filepath.Join(state, "setup.json"), f.saved); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("upgrade mutated API: %s %s", r.Method, r.URL.Path)
		}
		switch r.URL.Path {
		case "/api/account/user-id":
			fmt.Fprintf(w, `{"userId":%s}`, f.account)
		case "/api/workspaces":
			fmt.Fprintf(w, `{"activeWorkspaceId":%q}`, f.workspace)
		case "/api/properties":
			fmt.Fprintf(w, `{"properties":[{"key":"webhook-address","value":%q}]}`, f.webhook)
		case "/api/auth/state":
			io.WriteString(w, `{"state":"SignedIn"}`)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(server.Close)
	api, _ := newAPI(server.URL)
	f.w = &wizard{o: options{State: state, Yes: true, SkipBackup: true}, api: api, c: &console{input: bufio.NewReader(strings.NewReader("")), out: io.Discard, nonInteractive: true}, output: func(context.Context, string, ...string) ([]byte, error) { return []byte("--listen-address"), nil }}
	f.w.run = func(_ context.Context, name string, args ...string) error {
		f.commands = append(f.commands, name+" "+strings.Join(args, " "))
		return nil
	}
	f.w.runtimeProbe = func(context.Context) (beamRuntime, error) {
		var r beamRuntime
		r.Process.PID = 42
		r.Runtime.ExecutablePath = beam
		return r, nil
	}
	f.w.waitStopped = func(context.Context) error { return nil }
	return f
}
func (f *upgradeFixture) change(t *testing.T, beam, rpc bool) {
	t.Helper()
	if beam {
		data := nativeArchive(t, map[string]string{"bin/beam": "new Beam"}, nil)
		if err := os.WriteFile(filepath.Join(f.bundle.root, "beam.tar.gz"), data, 0600); err != nil {
			t.Fatal(err)
		}
		f.bundle.Beam.SHA256 = digest(data)
	}
	if rpc {
		data := nativeArchive(t, map[string]string{"rpc": "new RPC", "seismograph": "new simulator"}, nil)
		if err := os.WriteFile(filepath.Join(f.bundle.root, "rpc.tar.gz"), data, 0600); err != nil {
			t.Fatal(err)
		}
		f.bundle.GridShell.SHA256 = digest(data)
	}
	data, _ := json.Marshal(f.bundle)
	if err := os.WriteFile(filepath.Join(f.bundle.root, "install.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}
func (f *upgradeFixture) result(t *testing.T) receipt {
	t.Helper()
	saved, err := loadSetup(f.w.o.State)
	if err != nil {
		t.Fatal(err)
	}
	return saved
}
func TestUpgradeNoopAndCheckDoNotChangeInstallation(t *testing.T) {
	for _, check := range []bool{false, true} {
		t.Run(fmt.Sprint(check), func(t *testing.T) {
			f := newUpgradeFixture(t)
			if check {
				f.change(t, true, true)
			}
			if err := f.w.upgrade(context.Background(), upgradeOptions{Bundle: f.bundle.root + string(os.PathSeparator), Check: check}); err != nil {
				t.Fatal(err)
			}
			if f.result(t) != f.saved || len(f.commands) != 0 {
				t.Fatal("read-only upgrade changed installation")
			}
			for _, name := range []string{"setup.lock", "setup-before-upgrade.json"} {
				if _, err := os.Lstat(filepath.Join(f.w.o.State, name)); !os.IsNotExist(err) {
					t.Fatalf("read-only upgrade wrote %s", name)
				}
			}
			if check {
				if _, err := os.Stat(filepath.Join(f.w.o.State, "software", f.bundle.Beam.SHA256)); !os.IsNotExist(err) {
					t.Fatal("check installed software")
				}
			}
		})
	}
}
func TestUpgradeRPCOnlyPreservesConfigurationAndDoesNotRestartBeam(t *testing.T) {
	f := newUpgradeFixture(t)
	f.change(t, false, true)
	f.w.o.Yes = false
	f.w.c.nonInteractive = false
	f.w.c.input = bufio.NewReader(strings.NewReader("update\n"))
	var output bytes.Buffer
	f.w.c.out = &output
	incomingBuild := digest([]byte("new RPC"))[:12]
	if err := writeJSON(filepath.Join(filepath.Dir(f.bundle.root), "grid-shell-wizard.json"), map[string]string{"rpcBuild": incomingBuild}); err != nil {
		t.Fatal(err)
	}
	if err := f.w.upgrade(context.Background(), upgradeOptions{Bundle: f.bundle.root}); err != nil {
		t.Fatal(err)
	}
	installedBuild, err := executableHash(f.saved.RPC)
	if err != nil {
		t.Fatal(err)
	}
	if want := "Grid Shell: build (" + installedBuild[:12] + ") → build (" + incomingBuild + ")"; !strings.Contains(output.String(), want) ||
		strings.Contains(output.String(), "Continue to Back up") {
		t.Fatalf("upgrade preview: %s", output.String())
	}
	expected := f.saved
	expected.RPC = filepath.Join(f.w.o.State, "software", f.bundle.GridShell.SHA256, "rpc")
	if f.result(t) != expected || len(f.commands) != 0 {
		t.Fatalf("result: %+v commands: %v", f.result(t), f.commands)
	}
	var previous receipt
	if err := readJSON(filepath.Join(f.w.o.State, "setup-before-upgrade.json"), &previous); err != nil || previous != f.saved {
		t.Fatal("previous receipt lost", err)
	}
}
func TestUpgradeBeamUsesSavedLauncherAndKeepsPreviousSoftware(t *testing.T) {
	f := newUpgradeFixture(t)
	f.change(t, true, false)
	if err := f.w.upgrade(context.Background(), upgradeOptions{Bundle: f.bundle.root}); err != nil {
		t.Fatal(err)
	}
	expected := []string{f.saved.Beam + " --non-interactive down", f.result(t).Beam + " --non-interactive up"}
	if strings.Join(f.commands, "\n") != strings.Join(expected, "\n") {
		t.Fatalf("commands: %v", f.commands)
	}
	if err := executable(f.saved.Beam); err != nil {
		t.Fatal("previous Beam removed", err)
	}
}
func TestUpgradeAcceptsManagedJarRuntime(t *testing.T) {
	f := newUpgradeFixture(t)
	f.change(t, true, false)
	f.w.runtimeProbe = func(context.Context) (beamRuntime, error) {
		var r beamRuntime
		r.Process.PID = 42
		r.Runtime.ExecutablePath = filepath.Join(filepath.Dir(filepath.Dir(f.saved.Beam)), "lib", "somewear-beam.jar")
		return r, nil
	}
	if err := f.w.upgrade(context.Background(), upgradeOptions{Bundle: f.bundle.root}); err != nil {
		t.Fatal(err)
	}
	if len(f.commands) != 2 || !strings.HasSuffix(f.commands[0], " --non-interactive down") ||
		!strings.HasSuffix(f.commands[1], " --non-interactive up") {
		t.Fatalf("upgrade did not restart managed Beam: %v", f.commands)
	}
}
func TestUpgradeRejectsChangedContextBeforeBackupOrInstall(t *testing.T) {
	for _, part := range []string{"account", "workspace", "webhook"} {
		t.Run(part, func(t *testing.T) {
			f := newUpgradeFixture(t)
			f.change(t, true, true)
			switch part {
			case "account":
				f.account = "99"
			case "workspace":
				f.workspace = "99"
			case "webhook":
				f.webhook = webhookURL(9999)
			}
			f.w.o.Backup = true
			if err := f.w.upgrade(context.Background(), upgradeOptions{Bundle: f.bundle.root}); err == nil {
				t.Fatal("accepted changed context")
			}
			if f.result(t) != f.saved || len(f.commands) != 0 {
				t.Fatal("changed installation")
			}
			if _, err := os.Stat(f.w.o.State + "-backups"); !os.IsNotExist(err) {
				t.Fatal("backed up before context verification")
			}
			if _, err := os.Stat(filepath.Join(f.w.o.State, "software", f.bundle.Beam.SHA256)); !os.IsNotExist(err) {
				t.Fatal("installed before context verification")
			}
		})
	}
}
func TestUpgradeRejectsForeignBeam(t *testing.T) {
	for _, runtimePath := range []string{"/foreign/beam", "/foreign/software/other/lib/somewear-beam.jar"} {
		t.Run(runtimePath, func(t *testing.T) {
			f := newUpgradeFixture(t)
			f.change(t, true, false)
			f.w.runtimeProbe = func(context.Context) (beamRuntime, error) {
				var r beamRuntime
				r.Process.PID = 42
				r.Runtime.ExecutablePath = runtimePath
				return r, nil
			}
			if err := f.w.upgrade(context.Background(), upgradeOptions{Bundle: f.bundle.root}); err == nil || !strings.Contains(err.Error(), "differs") {
				t.Fatal("accepted foreign runtime", err)
			}
			if len(f.commands) != 0 || f.result(t) != f.saved {
				t.Fatal("stopped foreign Beam")
			}
		})
	}
}
func TestUpgradePostcheckFailurePreservesCompletedReceipt(t *testing.T) {
	f := newUpgradeFixture(t)
	f.change(t, true, false)
	f.w.run = func(_ context.Context, name string, args ...string) error {
		if args[len(args)-1] == "up" {
			f.webhook = webhookURL(9999)
		}
		return nil
	}
	if err := f.w.upgrade(context.Background(), upgradeOptions{Bundle: f.bundle.root}); err == nil {
		t.Fatal("accepted failed postcheck")
	}
	if f.result(t) != f.saved {
		t.Fatal("replaced receipt before verification")
	}
}
func TestUpgradeRemoteUsesOnlyItsExistingService(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("remote role requires Linux")
	}
	for _, foreign := range []bool{false, true} {
		t.Run(fmt.Sprint(foreign), func(t *testing.T) {
			f := newUpgradeFixture(t)
			home := t.TempDir()
			t.Setenv("HOME", home)
			f.saved.Role, f.saved.Phase = "remote", "remote-listening"
			if err := writeJSON(filepath.Join(f.w.o.State, "setup.json"), f.saved); err != nil {
				t.Fatal(err)
			}
			original := options{State: f.w.o.State, RPC: f.saved.RPC, Port: f.saved.Port}
			unit, _ := serviceUnit(original)
			if foreign {
				unit = []byte("a different service")
			}
			path := filepath.Join(home, ".config", "systemd", "user", serviceName)
			os.MkdirAll(filepath.Dir(path), 0700)
			os.WriteFile(path, unit, 0600)
			f.w.rpcRuntimeProbe = func(context.Context) (beamRuntime, error) {
				var r beamRuntime
				r.Process.PID = 43
				r.Runtime.ExecutablePath = f.saved.RPC
				return r, nil
			}
			f.w.cgroup = func(int) (string, error) { return "0::/user.slice/" + serviceName + "\n", nil }
			installed := false
			f.w.installRPC = func(context.Context, options, commandRunner) error { installed = true; return nil }
			f.change(t, false, true)
			err := f.w.upgrade(context.Background(), upgradeOptions{Bundle: f.bundle.root})
			if foreign {
				if err == nil || installed {
					t.Fatal("adopted foreign service", err)
				}
			} else if err != nil || !installed {
				t.Fatal("did not upgrade owned service", err)
			}
			if len(f.commands) != 0 {
				t.Fatal("RPC-only upgrade restarted Beam")
			}
		})
	}
}
func TestUpgradeDownloadVerifiesOuterRelease(t *testing.T) {
	for _, kind := range []string{"valid", "latest", "invalid-latest", "checksum", "link", "oversized-checksum"} {
		t.Run(kind, func(t *testing.T) {
			b, _ := nativeFixture(t)
			files := map[string]string{"grid-shell-wizard": "wizard"}
			for _, name := range []string{"install.json", "beam.tar.gz", "rpc.tar.gz"} {
				data, _ := os.ReadFile(filepath.Join(b.root, name))
				files["bundle/"+name] = string(data)
			}
			var extra *tar.Header
			if kind == "link" {
				extra = &tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/tmp"}
			}
			archive := nativeArchive(t, files, extra)
			checksum := digest(archive)
			if kind == "checksum" {
				checksum = strings.Repeat("a", 64)
			}
			if kind == "oversized-checksum" {
				checksum = strings.Repeat("a", 4097)
			}
			var pointerReads atomic.Int32
			latest := kind == "latest" || kind == "invalid-latest"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				expected := "/" + runtime.GOOS + "-" + runtime.GOARCH + ".tar.gz"
				if latest {
					expected = "/20261128T171201Z" + expected
					if r.URL.Path == "/latest/release.txt" {
						reads := pointerReads.Add(1)
						if kind == "invalid-latest" {
							fmt.Fprintln(w, "../20261128")
						} else if reads == 1 {
							fmt.Fprintln(w, "20261128T171201Z")
						} else {
							fmt.Fprintln(w, "20261129")
						}
						return
					}
				}
				switch r.URL.Path {
				case expected + ".sha256":
					fmt.Fprintln(w, checksum)
				case expected:
					w.Write(archive)
				default:
					t.Errorf("unexpected download %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			base := server.URL
			if latest {
				base += "/latest/"
			}
			downloaded, err := downloadUpgradeBundle(context.Background(), base, "operator")
			if downloaded.cleanup != nil {
				defer downloaded.cleanup()
			}
			root := downloaded.bundle
			if latest && pointerReads.Load() != 1 {
				t.Fatalf("read latest pointer %d times", pointerReads.Load())
			}
			if kind != "valid" && kind != "latest" {
				if err == nil {
					t.Fatal("accepted invalid outer release")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := readNativeBundle(root); err != nil {
				t.Fatal(err)
			}
		})
	}
}
func TestUpgradeDownloadURLAndConfiguration(t *testing.T) {
	for _, raw := range []string{"http://example.com", "http://8.8.8.8", "http://[::1]", "https://u:p@example.com", "https://example.com?q=1"} {
		if _, err := upgradeURL(raw); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	for _, raw := range []string{"https://example.com/releases", "http://127.0.0.1:1234", "http://10.1.2.3/releases", "http://172.16.1.2", "http://192.168.1.2"} {
		if _, err := upgradeURL(raw); err != nil {
			t.Fatalf("rejected %s: %v", raw, err)
		}
	}
	root := t.TempDir()
	exe := filepath.Join(root, "grid-shell-wizard")
	os.WriteFile(exe, []byte("wizard"), 0700)
	os.WriteFile(filepath.Join(root, "grid-shell-wizard.json"), []byte(`{"schemaVersion":1,"fileServer":"https://example.com/releases/"}`), 0600)
	server, err := configuredUpgradeServer(exe, "")
	if err != nil || server != "https://example.com/releases" {
		t.Fatal(server, err)
	}
	version, err := programVersionForExecutable(exe)
	if err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf(`{"schemaVersion":1,"fileServer":"https://example.com/releases/","wizardVersion":%q}`, version)
	if err := os.WriteFile(filepath.Join(root, "grid-shell-wizard.json"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := configuredUpgradeServer(exe, ""); err != nil {
		t.Fatalf("matching version rejected: %v", err)
	}
	if err := os.WriteFile(exe, []byte("different wizard"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := configuredUpgradeServer(exe, ""); err == nil || !strings.Contains(err.Error(), "version differs") {
		t.Fatalf("mismatched version accepted: %v", err)
	}
	client := upgradeClient()
	defer client.CloseIdleConnections()
	request, _ := http.NewRequest("GET", "http://127.0.0.1", nil)
	if err := client.CheckRedirect(request, []*http.Request{request}); err == nil {
		t.Fatal("allowed HTTP redirect")
	}
	if _, err := configuredUpgradeServer("/missing", "https://override.example/releases"); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeFollowsSignedHTTPSRedirect(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/latest/release.txt" {
			http.Redirect(w, r, "/release.txt?X-Goog-Signature=test-signature", http.StatusFound)
			return
		}
		if r.URL.Query().Get("X-Goog-Signature") != "test-signature" {
			t.Error("signed query was lost")
		}
		if r.Referer() != "" {
			t.Error("redirect forwarded a Referer")
		}
		fmt.Fprintln(w, "20261130")
	}))
	defer server.Close()
	client := upgradeClient()
	client.Transport = server.Client().Transport
	defer client.CloseIdleConnections()
	res, err := client.Get(server.URL + "/latest/release.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	contents, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != http.StatusOK || string(contents) != "20261130\n" {
		t.Fatalf("unexpected response: HTTP %d %q (%v)", res.StatusCode, contents, err)
	}
}
func TestUpgradeRequiresCompletedNativeReceipt(t *testing.T) {
	f := newUpgradeFixture(t)
	f.saved.Phase = "preparing"
	writeJSON(filepath.Join(f.w.o.State, "setup.json"), f.saved)
	if err := f.w.upgrade(context.Background(), upgradeOptions{Bundle: f.bundle.root}); err == nil {
		t.Fatal("accepted incomplete setup")
	}
	f.saved.Phase = "operator-configured"
	f.saved.Beam = "/legacy/beam"
	writeJSON(filepath.Join(f.w.o.State, "setup.json"), f.saved)
	if err := f.w.upgrade(context.Background(), upgradeOptions{Bundle: f.bundle.root}); err == nil {
		t.Fatal("adopted legacy installation")
	}
}
func TestUpgradeAfterUninstallPointsToSetup(t *testing.T) {
	f := newUpgradeFixture(t)
	for _, command := range []string{f.saved.Beam, f.saved.RPC} {
		if err := os.Remove(command); err != nil {
			t.Fatal(err)
		}
	}
	err := f.w.upgrade(context.Background(), upgradeOptions{})
	if err == nil || !strings.Contains(err.Error(), "run grid-shell-wizard setup") {
		t.Fatalf("missing reinstall guidance: %v", err)
	}
	if len(f.commands) != 0 {
		t.Fatalf("upgrade ran commands after uninstall: %v", f.commands)
	}
	for _, p := range []nativePackage{f.bundle.Beam, f.bundle.GridShell} {
		if err := os.RemoveAll(filepath.Join(f.w.o.State, "software", p.SHA256)); err != nil {
			t.Fatal(err)
		}
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	if err := executeUninstall(context.Background(), []string{"--yes"}, home, f.w.o.State, f.w.c); err != nil {
		t.Fatal(err)
	}
	var archived receipt
	if err := readJSON(filepath.Join(f.w.o.State, "setup-before-uninstall.json"), &archived); err != nil || archived != f.saved {
		t.Fatalf("uninstall did not preserve the receipt: %+v (%v)", archived, err)
	}
	if _, err := loadSetup(f.w.o.State); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("uninstall left the receipt active: %v", err)
	}
}

func TestUpgradeReceiptUnchangedOnInstallerFailure(t *testing.T) {
	f := newUpgradeFixture(t)
	f.change(t, true, false)
	f.w.run = func(context.Context, string, ...string) error { return errors.New("command failed") }
	if err := f.w.upgrade(context.Background(), upgradeOptions{Bundle: f.bundle.root}); err == nil {
		t.Fatal("ignored command failure")
	}
	if f.result(t) != f.saved {
		t.Fatal("replaced receipt on failure")
	}
}
