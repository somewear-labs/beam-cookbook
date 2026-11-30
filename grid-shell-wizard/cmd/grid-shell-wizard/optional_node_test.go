package main

import (
	"bufio"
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

func noNodeFixture(t *testing.T) (*wizard, *[]string) {
	t.Helper()
	w, calls := fixture(t, false)
	w.o.Serial = ""
	original := w.output
	w.output = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == w.o.Beam {
			return []byte("[]"), nil
		}
		return original(ctx, name, args...)
	}
	return w, calls
}
func TestOperatorSetupSucceedsWithoutNode(t *testing.T) {
	w, calls := noNodeFixture(t)
	if err := w.setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	saved, err := loadSetup(w.o.State)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Phase != "operator-configured" || saved.Serial != "" {
		t.Fatalf("bad receipt: %+v", saved)
	}
	for _, call := range *calls {
		if strings.Contains(call, "/api/device/") {
			t.Fatalf("Node API called for shell-only setup: %s", call)
		}
	}
}
func TestRemoteServiceStartsWithoutNode(t *testing.T) {
	w, calls := noNodeFixture(t)
	w.o.Role = "remote"
	installed := false
	w.installRPC = func(context.Context, options, commandRunner) error { installed = true; return nil }
	if err := w.setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	saved, err := loadSetup(w.o.State)
	if err != nil {
		t.Fatal(err)
	}
	if !installed || saved.Phase != "remote-listening" || saved.Serial != "" {
		t.Fatalf("remote service not ready: %+v", saved)
	}
	for _, call := range *calls {
		if strings.Contains(call, "/api/device/") {
			t.Fatalf("Node API called: %s", call)
		}
	}
}
func TestSkipNodeDoesNotScanOrRequireSerial(t *testing.T) {
	w, calls := noNodeFixture(t)
	w.o.SkipNode = true
	original := w.output
	w.output = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == w.o.Beam {
			t.Fatal("scanned when --skip-node was selected")
		}
		return original(ctx, name, args...)
	}
	if err := w.setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, call := range *calls {
		if strings.Contains(call, "/api/device/") {
			t.Fatalf("Node API called: %s", call)
		}
	}
}
func TestNodeScanFailureDoesNotUndoShellSetup(t *testing.T) {
	w, _ := noNodeFixture(t)
	original := w.output
	w.output = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == w.o.Beam {
			return nil, errors.New("USB scanner unavailable")
		}
		return original(ctx, name, args...)
	}
	if err := w.setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSetup(w.o.State); err != nil {
		t.Fatal("lost usable shell receipt", err)
	}
}
func TestNonInteractiveSetupDoesNotProvisionUnexpectedAttachedNode(t *testing.T) {
	w, calls := fixture(t, false)
	w.o.Serial = ""
	if err := w.setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, call := range *calls {
		if call == "POST /api/device/provision" {
			t.Fatal("provisioned an attached Node without an explicit request")
		}
	}
}
func TestDecliningOptionalNodeKeepsShellReady(t *testing.T) {
	w, calls := fixture(t, false)
	w.o.Serial = ""
	w.c.nonInteractive = false
	w.o.SkipBackup = true
	w.c.input = bufio.NewReader(strings.NewReader("n\n"))
	if err := w.setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, call := range *calls {
		if call == "POST /api/device/provision" {
			t.Fatal("provisioned declined Node")
		}
	}
	if _, err := loadSetup(w.o.State); err != nil {
		t.Fatal(err)
	}
}
func TestNodeCanBeProvisionedAfterShellOnlySetup(t *testing.T) {
	w, calls := noNodeFixture(t)
	if err := w.setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	saved, err := loadSetup(w.o.State)
	if err != nil {
		t.Fatal(err)
	}
	autoConnectDelay := "5000"
	autoRegister := "false"
	autoSettings := "true"
	maintainConnection := ""
	w.readBeamConfig = func(context.Context) (map[string]string, error) {
		return map[string]string{
			"device-auto-connect-delay":          autoConnectDelay,
			"disable-automatic-registration":     autoRegister,
			"apply-workspace-settings-to-device": autoSettings,
			maintainConnectionSetting:            maintainConnection,
		}, nil
	}
	originalRun := w.run
	w.run = func(ctx context.Context, name string, args ...string) error {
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
			return originalRun(ctx, name, args...)
		}
		if strings.HasPrefix(command, "--non-interactive config set device-auto-connect-delay=") {
			autoConnectDelay = strings.TrimPrefix(command, "--non-interactive config set device-auto-connect-delay=")
		}
		if strings.HasPrefix(command, "--non-interactive config set disable-automatic-registration=") {
			autoRegister = strings.TrimPrefix(command, "--non-interactive config set disable-automatic-registration=")
		}
		if strings.HasPrefix(command, "--non-interactive config set apply-workspace-settings-to-device=") {
			autoSettings = strings.TrimPrefix(command, "--non-interactive config set apply-workspace-settings-to-device=")
		}
		return originalRun(ctx, name, args...)
	}
	w.output = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if strings.Join(args, " ") == "config get device-auto-connect-delay" {
			return []byte(autoConnectDelay), nil
		}
		if strings.Join(args, " ") == "config get disable-automatic-registration" {
			return []byte(autoRegister), nil
		}
		if strings.Join(args, " ") == "config get apply-workspace-settings-to-device" {
			return []byte(autoSettings), nil
		}
		if strings.Join(args, " ") == "--help" {
			return []byte("--no-apply-workspace-settings-to-device"), nil
		}
		if len(args) > 1 && args[0] == "config" {
			return []byte("--usb-port --restart-beam --type"), nil
		}
		return []byte(`[{"serial":"NODE1","hardwareFlavor":"HardwareFlavorPC02","firmwareVersion":"3.30.0","networkFirmwareVersion":"3.30.0","usbLocked":true,"settings":{"connectionMode":"LineIn"}}]`), nil
	}
	w.o.Serial = "NODE1"
	if err := w.provisionNode(context.Background(), &saved); err != nil {
		t.Fatal(err)
	}
	reread, err := loadSetup(w.o.State)
	if err != nil {
		t.Fatal(err)
	}
	if reread.Serial != "NODE1" || reread.Phase != "operator-configured" {
		t.Fatalf("bad radio update: %+v", reread)
	}
	count := 0
	for _, call := range *calls {
		if call == "POST /api/device/provision" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("provisioning count %d", count)
	}
}
func TestExplicitProvisioningWithoutNodeLeavesShellReady(t *testing.T) {
	w, _ := noNodeFixture(t)
	w.o.ProvisionNode = true
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := w.setup(ctx); err == nil || !strings.Contains(err.Error(), "shell setup is complete") {
		t.Fatalf("unexpected result: %v", err)
	}
	if _, err := loadSetup(w.o.State); err != nil {
		t.Fatal(err)
	}
}
func connectFixture(t *testing.T) (receipt, *localAPI, *[]string) {
	t.Helper()
	calls := []string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.URL.Path)
		switch r.URL.Path {
		case "/api/workspaces":
			io.WriteString(w, `{"activeWorkspaceId":"7"}`)
		case "/api/account/user-id":
			io.WriteString(w, `{"userId":42}`)
		case "/api/properties":
			io.WriteString(w, `{"properties":[{"key":"webhook-address","value":"http://127.0.0.1:8080"}]}`)
		case "/api/device/network":
			io.WriteString(w, `{"serial":null,"connectionState":"Disconnected"}`)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(server.Close)
	api, _ := newAPI(server.URL)
	return receipt{SchemaVersion: 1, Role: "operator", RPC: "rpc", Workspace: "7", Account: "42", Port: 8080, Phase: "operator-configured"}, api, &calls
}
func TestConnectWithoutNodeUsesBeamDefaultTransports(t *testing.T) {
	saved, api, calls := connectFixture(t)
	saved.Serial = "PREVIOUS_NODE"
	launched := false
	err := connectWithAPI(context.Background(), saved, api, connectOptions{Timeout: 3 * time.Minute}, func(ctx context.Context, name string, args ...string) error {
		launched = true
		if name != "rpc" {
			t.Fatal(name)
		}
		for _, arg := range args {
			if arg == "--channels" || arg == "--delivery" || arg == "--diagnostics" {
				t.Fatal("overrode Beam transport defaults")
			}
		}
		return nil
	})
	if err != nil || !launched {
		t.Fatalf("shell not launched: %v", err)
	}
	for _, call := range *calls {
		if strings.Contains(call, "/device/") {
			t.Fatal("required previous Node for default transport")
		}
	}
}
func TestExplicitCellularTransportNeedsNoNode(t *testing.T) {
	saved, api, calls := connectFixture(t)
	var launched []string
	err := connectWithAPI(context.Background(), saved, api, connectOptions{Channels: "cellular", Delivery: "reliable", Timeout: time.Minute, Diagnostics: true}, func(ctx context.Context, name string, args ...string) error { launched = args; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(launched, " "), "--channels cellular --delivery reliable --diagnostics") {
		t.Fatal(launched)
	}
	for _, call := range *calls {
		if strings.Contains(call, "/device/") {
			t.Fatal("required Node for cellular")
		}
	}
}
func TestExplicitRadioWithoutNodeIsActionable(t *testing.T) {
	saved, api, _ := connectFixture(t)
	err := connectWithAPI(context.Background(), saved, api, connectOptions{Channels: "radio", Timeout: time.Minute}, func(context.Context, string, ...string) error { t.Fatal("launched radio without Node"); return nil })
	if err == nil || !strings.Contains(err.Error(), "omit --channels radio") {
		t.Fatalf("unexpected error: %v", err)
	}
}
func TestWebhookRestartDoesNotWaitForNode(t *testing.T) {
	posted := false
	restarted := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/properties" && r.Method == "GET":
			port := 7777
			if posted {
				port = 8080
			}
			fmt.Fprintf(w, `{"properties":[{"key":"webhook-address","value":"http://127.0.0.1:%d"}]}`, port)
		case r.URL.Path == "/api/properties" && r.Method == "POST":
			posted = true
		case r.URL.Path == "/api/restart":
			restarted = true
		default:
			t.Errorf("unexpected Node wait request: %s", r.URL.Path)
			w.WriteHeader(500)
		}
	}))
	defer server.Close()
	api, _ := newAPI(server.URL)
	state, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	os.Chmod(state, 0700)
	w := wizard{o: options{State: state, Port: 8080, ReplaceWebhook: true}, api: api, emit: func(string) {}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := w.configureWebhook(ctx); err != nil {
		t.Fatal(err)
	}
	if !posted || !restarted {
		t.Fatal("webhook not applied")
	}
}
