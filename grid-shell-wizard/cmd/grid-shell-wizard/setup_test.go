package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fixture(t *testing.T, unconfirmed bool) (*wizard, *[]string) {
	t.Helper()
	calls := []string{}
	provisioned := false
	var w *wizard
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		rw.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/auth/state":
			io.WriteString(rw, `{"state":"SignedIn","hasApiKey":true}`)
		case "/api/account/user-id":
			io.WriteString(rw, `{"userId":42}`)
		case "/api/workspaces":
			io.WriteString(rw, `{"activeWorkspaceId":"7","workspaces":[{"workspaceId":"7","name":"Field"}]}`)
		case "/api/workspace/activate":
			io.WriteString(rw, `{"success":true}`)
		case "/api/device/network":
			io.WriteString(rw, `{"serial":"NODE1","connectionState":"Connected"}`)
		case "/api/device/daemon-settings":
			io.WriteString(rw, `{"results":[{"success":true,"deviceSerial":"NODE1","settings":{"connectionMode":"LineIn"}}]}`)
		case "/api/properties":
			fmt.Fprintf(rw, `{"properties":[{"key":"webhook-address","value":"http://127.0.0.1:%d"}]}`, w.o.Port)
		case "/api/device/provision":
			if unconfirmed {
				io.WriteString(rw, `{"success":false,"registered":true,"meshKeysApplied":false,"workspaceId":"7"}`)
			} else {
				provisioned = true
				io.WriteString(rw, `{"success":true,"registered":true,"meshKeysApplied":true,"workspaceSettingsSynced":true,"workspaceSettingsApplied":true,"workspaceId":"7"}`)
			}
		case "/api/device/provision-status":
			if provisioned {
				io.WriteString(rw, `{"connected":true,"serial":"NODE1","powerStatus":"PowerStatusOn","accountId":"42","workspaceId":"7","meshKeysApplied":true,"settingsReadable":true}`)
			} else {
				io.WriteString(rw, `{"connected":true,"serial":"NODE1","powerStatus":"PowerStatusOn","accountId":"0","workspaceId":"0","meshKeysApplied":false,"settingsReadable":true}`)
			}
		default:
			rw.WriteHeader(404)
		}
	}))
	t.Cleanup(server.Close)
	api, err := newAPI(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	state, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(state, 0700); err != nil {
		t.Fatal(err)
	}
	beam := filepath.Join(state, "beam")
	rpc := filepath.Join(state, "rpc")
	for _, name := range []string{beam, rpc} {
		if err := os.WriteFile(name, []byte("binary"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	autoConnectDelay := "5000"
	autoRegister := "false"
	autoSettings := "true"
	maintainConnection := ""
	w = &wizard{o: options{deviceOptions: deviceOptions{KeepFirmware: true, USBPort: "/dev/ttyACM0"}, Role: "operator", Beam: beam, RPC: rpc, State: state, Workspace: "7", Serial: "NODE1", Port: port, Yes: true}, firmwareRoot: t.TempDir(), api: api, c: &console{input: bufio.NewReader(strings.NewReader("")), out: io.Discard, nonInteractive: true}, emit: func(string) {}, run: func(_ context.Context, _ string, args ...string) error {
		command := strings.Join(args, " ")
		if len(args) > 3 && args[0] == "--non-interactive" && args[1] == "config" && args[2] == "set" {
			for _, setting := range args[3:] {
				key, value, ok := strings.Cut(setting, "=")
				if !ok {
					t.Fatalf("invalid setting: %s", setting)
				}
				switch key {
				case "device-auto-connect-delay":
					autoConnectDelay = value
				case "disable-automatic-registration":
					autoRegister = value
				case "apply-workspace-settings-to-device":
					autoSettings = value
				case maintainConnectionSetting:
					maintainConnection = value
				default:
					t.Fatalf("unexpected setting: %s", setting)
				}
			}
			return nil
		}
		if strings.HasPrefix(command, "--non-interactive config set device-auto-connect-delay=") {
			autoConnectDelay = strings.TrimPrefix(command, "--non-interactive config set device-auto-connect-delay=")
			return nil
		}
		if command == "--non-interactive config remove device-auto-connect-delay" {
			autoConnectDelay = ""
			return nil
		}
		if strings.HasPrefix(command, "--non-interactive config set disable-automatic-registration=") {
			autoRegister = strings.TrimPrefix(command, "--non-interactive config set disable-automatic-registration=")
			return nil
		}
		if command == "--non-interactive config remove disable-automatic-registration" {
			autoRegister = ""
			return nil
		}
		if strings.HasPrefix(command, "--non-interactive config set apply-workspace-settings-to-device=") {
			autoSettings = strings.TrimPrefix(command, "--non-interactive config set apply-workspace-settings-to-device=")
			return nil
		}
		if command == "--non-interactive config remove apply-workspace-settings-to-device" {
			autoSettings = ""
			return nil
		}
		if len(args) > 2 && args[0] == "--non-interactive" && args[1] == "config" {
			return nil
		}
		if strings.Join(args, " ") == "--non-interactive down" || strings.Join(args, " ") == "--non-interactive up" || strings.HasPrefix(strings.Join(args, " "), "device ") {
			return nil
		}
		t.Fatal("unexpected process", args)
		return nil
	}, output: func(_ context.Context, name string, args ...string) ([]byte, error) {
		if strings.Join(args, " ") == "config get device-auto-connect-delay" {
			if autoConnectDelay == "" {
				return []byte("Property 'device-auto-connect-delay' not found"), nil
			}
			return []byte(autoConnectDelay), nil
		}
		if strings.Join(args, " ") == "config get disable-automatic-registration" {
			if autoRegister == "" {
				return []byte("Property 'disable-automatic-registration' not found"), nil
			}
			return []byte(autoRegister), nil
		}
		if strings.Join(args, " ") == "config get apply-workspace-settings-to-device" {
			if autoSettings == "" {
				return []byte("Property 'apply-workspace-settings-to-device' not found"), nil
			}
			return []byte(autoSettings), nil
		}
		if strings.Join(args, " ") == "--help" {
			return []byte("--no-apply-workspace-settings-to-device"), nil
		}
		if len(args) > 1 && args[0] == "config" {
			return []byte("--usb-port --restart-beam --type"), nil
		}
		if name == rpc {
			return []byte("-listen-address string"), nil
		}
		return []byte(`[{"serial":"NODE1","hardwareFlavor":"HardwareFlavorPC02","firmwareVersion":"3.30.0","networkFirmwareVersion":"3.30.0","usbLocked":true,"settings":{"connectionMode":"LineIn"}}]`), nil
	}, waitStopped: func(context.Context) error { return nil }, waitUSBLock: func(context.Context) error { return nil }, normalUSBPort: func(context.Context, string) (string, string, error) { return "NODE1", "/dev/ttyACM0", nil }}
	w.readBeamConfig = func(context.Context) (map[string]string, error) {
		values := make(map[string]string)
		if autoConnectDelay != "" {
			values["device-auto-connect-delay"] = autoConnectDelay
		}
		if autoRegister != "" {
			values["disable-automatic-registration"] = autoRegister
		}
		if autoSettings != "" {
			values["apply-workspace-settings-to-device"] = autoSettings
		}
		if maintainConnection != "" {
			values[maintainConnectionSetting] = maintainConnection
		}
		return values, nil
	}
	return w, &calls
}
func TestUnconfirmedNodeProvisioningPreservesShellSetup(t *testing.T) {
	w, calls := fixture(t, true)
	err := w.setup(context.Background())
	if err == nil || !strings.Contains(err.Error(), "unconfirmed") {
		t.Fatalf("got %v", err)
	}
	var saved receipt
	if err := readJSON(filepath.Join(w.o.State, "setup.json"), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Phase != "operator-configured" || saved.Serial != "" {
		t.Fatalf("shell receipt was lost or Node marked provisioned: %+v", saved)
	}
	found := false
	for _, call := range *calls {
		if call == "POST /api/device/provision" {
			found = true
		}
	}
	if !found {
		t.Fatal("did not attempt explicitly requested provisioning")
	}
}
func TestWrongNodeStopsBeforeProvisioning(t *testing.T) {
	w, calls := fixture(t, false)
	w.o.Serial = "OTHER"
	if err := w.setup(context.Background()); err == nil {
		t.Fatal("accepted wrong Node")
	}
	for _, call := range *calls {
		if call == "POST /api/device/provision" {
			t.Fatal("provisioned wrong Node")
		}
	}
}
func TestExistingIdentityIsNotReenrolled(t *testing.T) {
	w, calls := fixture(t, false)
	if err := w.enroll(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, call := range *calls {
		if strings.Contains(call, "sign-in") {
			t.Fatal("replaced existing identity")
		}
	}
}
func TestPendingEnrollmentResumesWithoutNewTicket(t *testing.T) {
	starts := 0
	polls := 0
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth/state":
			polls++
			if polls > 1 {
				io.WriteString(rw, `{"state":"SignedIn","hasApiKey":true}`)
			} else {
				io.WriteString(rw, `{"state":"SignedOut","hasApiKey":false}`)
			}
		case "/api/auth/sign-in/status":
			io.WriteString(rw, `{"state":"Pending","url":"https://somewear.app/approve","apiClientName":"remote"}`)
		case "/api/auth/sign-in/start":
			starts++
			rw.WriteHeader(500)
		}
	}))
	defer server.Close()
	api, _ := newAPI(server.URL)
	w := wizard{api: api, c: &console{out: io.Discard}, emit: func(string) {}}
	if err := w.enroll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if starts != 0 {
		t.Fatal("reissued pending ticket")
	}
}
func TestFreshBeamUnknownAuthStateCanStartEnrollment(t *testing.T) {
	starts := 0
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth/state":
			if starts == 0 {
				io.WriteString(rw, `{"state":"Unknown","hasApiKey":false}`)
			} else {
				io.WriteString(rw, `{"state":"SignedIn","hasApiKey":true}`)
			}
		case "/api/auth/sign-in/status":
			io.WriteString(rw, `{"state":"Idle"}`)
		case "/api/auth/sign-in/start":
			starts++
			io.WriteString(rw, `{"url":"https://somewear.app/approve","apiClientName":"remote"}`)
		}
	}))
	defer server.Close()
	api, _ := newAPI(server.URL)
	w := wizard{api: api, c: &console{out: io.Discard}, emit: func(string) {}}
	if err := w.enroll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if starts != 1 {
		t.Fatalf("started %d sign-ins, want one", starts)
	}
}
func TestInvalidExistingCredentialIsNotReplaced(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("unexpected mutation")
		}
		io.WriteString(rw, `{"state":"SignedOut","hasApiKey":true}`)
	}))
	defer server.Close()
	api, _ := newAPI(server.URL)
	w := wizard{api: api, c: &console{out: io.Discard}}
	if err := w.enroll(context.Background()); err == nil {
		t.Fatal("replaced invalid credential")
	}
}
func TestWebhookConflictDoesNotMutate(t *testing.T) {
	mutations := 0
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			mutations++
		}
		io.WriteString(rw, `{"properties":[{"key":"webhook-address","value":"http://127.0.0.1:7777"}]}`)
	}))
	defer server.Close()
	api, _ := newAPI(server.URL)
	w := wizard{o: options{Port: 8081}, api: api, c: &console{nonInteractive: true}}
	if err := w.configureWebhook(context.Background()); err == nil {
		t.Fatal("replaced another consumer")
	}
	if mutations != 0 {
		t.Fatal("mutated webhook")
	}
}
func TestDryRunDoesNotCreateStateOrCallBeam(t *testing.T) {
	w, _ := fixture(t, false)
	w.o.State = filepath.Join(w.o.State, "new-state")
	w.o.DryRun = true
	w.api = &localAPI{base: "invalid"}
	if err := w.setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(w.o.State); !os.IsNotExist(err) {
		t.Fatal("dry-run created state")
	}
}
func TestConnectRejectsWorkspaceChange(t *testing.T) {
	w, _ := fixture(t, false)
	if err := writeJSON(filepath.Join(w.o.State, "setup.json"), receipt{SchemaVersion: 1, Role: "remote", Phase: "remote-listening"}); err != nil {
		t.Fatal(err)
	}
	if err := connect(context.Background(), w.o.State, func(context.Context, string, ...string) error { t.Fatal("launched shell"); return nil }); err == nil {
		t.Fatal("accepted remote receipt")
	}
}
func TestAPIRejectsExternalOriginsAndRedirects(t *testing.T) {
	for _, base := range []string{"http://example.com", "http://localhost:9091", "http://127.0.0.1/path", "http://user@127.0.0.1"} {
		if _, err := newAPI(base); err == nil {
			t.Errorf("accepted %s", base)
		}
	}
	redirected := false
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected = true }))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { http.Redirect(rw, r, target.URL, 302) }))
	defer source.Close()
	api, _ := newAPI(source.URL)
	if err := api.request(context.Background(), "GET", "/api/auth/state", nil, nil); err == nil {
		t.Fatal("accepted redirect")
	}
	if redirected {
		t.Fatal("followed redirect")
	}
}
func TestReceiptAndStatePermissions(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(root, "state")
	if err := privateDir(state); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(state, "setup.json"), receipt{SchemaVersion: 1}); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(filepath.Join(state, "setup.json"))
	if info.Mode().Perm() != 0600 {
		t.Fatal("public receipt")
	}
	linked := filepath.Join(root, "link")
	if err := os.Symlink(state, linked); err != nil {
		t.Fatal(err)
	}
	if err := privateDir(linked); err == nil {
		t.Fatal("accepted symlink state")
	}
	unlock, err := lockState(state)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if other, err := lockState(state); err == nil {
		other()
		t.Fatal("allowed concurrent setup")
	}
}
func TestWaitCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := waitFor(ctx, time.Hour, func() (bool, error) { return false, nil }); err == nil {
		t.Fatal("ignored cancellation")
	}
}

func TestConfirmedOperatorSetupWritesUnverifiedReceipt(t *testing.T) {
	w, calls := fixture(t, false)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	w.o.Port = listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	w.o.Role = "operator"
	if err := w.setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	var saved receipt
	if err := readJSON(filepath.Join(w.o.State, "setup.json"), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Phase != "operator-configured" || saved.RadioVerified || saved.Serial != "NODE1" || saved.Account != "42" || saved.Workspace != "7" {
		t.Fatalf("bad receipt: %+v", saved)
	}
	provisioned := false
	for _, call := range *calls {
		if call == "POST /api/device/provision" {
			provisioned = true
		}
		if call == "POST /api/auth/sign-in/start" {
			t.Fatal("created another identity")
		}
	}
	if !provisioned {
		t.Fatal("skipped provisioning")
	}
}
