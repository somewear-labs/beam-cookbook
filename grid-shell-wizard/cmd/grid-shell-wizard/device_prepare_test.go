package main

import (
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
	"strings"
	"testing"
	"time"
)

type deviceFlow struct {
	node               attachedNode
	account            string
	stopped            bool
	events             []string
	fail               string
	wrongReadback      bool
	preset             bool
	autoConnect        string
	autoRegister       string
	autoSettings       string
	maintainConnection string
}

func deviceFlowFixture(t *testing.T) (*wizard, *deviceFlow, *[]string) {
	t.Helper()
	w, calls := fixture(t, false)
	locked := false
	flow := &deviceFlow{node: attachedNode{Serial: "NODE1", Hardware: "HardwareFlavorPC02", Firmware: "old-app", NetworkFirmware: "old-net", USBLocked: &locked}, account: "42", preset: true, autoConnect: "5000", autoRegister: "false", autoSettings: "true"}
	flow.node.ConnectedUSBPort = &struct {
		Path string `json:"systemPortPath"`
	}{Path: "/dev/ttyACM0"}
	flow.node.Settings.Mode = "Bluetooth"
	w.readBeamConfig = func(context.Context) (map[string]string, error) {
		config := make(map[string]string)
		if flow.autoConnect != "" {
			config["device-auto-connect-delay"] = flow.autoConnect
		}
		if flow.autoRegister != "" {
			config["disable-automatic-registration"] = flow.autoRegister
		}
		if flow.autoSettings != "" {
			config["apply-workspace-settings-to-device"] = flow.autoSettings
		}
		if flow.maintainConnection != "" {
			config[maintainConnectionSetting] = flow.maintainConnection
		}
		return config, nil
	}
	w.o.KeepFirmware = true
	w.dfuHardware = "pc02"
	w.normalUSBPort = func(context.Context, string) (string, string, error) { return "NODE1", "/dev/ttyACM0", nil }
	w.newtmgrBinary = "newtmgr"
	w.dfuPort = "/dev/ttyACM0"
	w.waitNetworkDFU = func(context.Context) error { return nil }
	w.waitUSBLock = func(context.Context) error { return nil }
	w.run = func(_ context.Context, _ string, args ...string) error {
		command := strings.Join(args, " ")
		flow.events = append(flow.events, command)
		if flow.fail == command {
			return errors.New("injected failure")
		}
		switch {
		case command == "--non-interactive down":
			flow.stopped = true
		case command == "--non-interactive up":
			flow.stopped = false
		case len(args) > 3 && args[0] == "--non-interactive" && args[1] == "config" && args[2] == "set":
			for _, setting := range args[3:] {
				key, value, ok := strings.Cut(setting, "=")
				if !ok {
					t.Fatalf("invalid config setting: %s", setting)
				}
				switch key {
				case "device-auto-connect-delay":
					if value == "0" && !flow.stopped {
						t.Fatal("disabled auto-connect while Beam was running")
					}
					flow.autoConnect = value
				case "disable-automatic-registration":
					if value == "true" && !flow.stopped {
						t.Fatal("disabled auto-registration while Beam was running")
					}
					flow.autoRegister = value
				case "apply-workspace-settings-to-device":
					if value == "false" && !flow.stopped {
						t.Fatal("disabled automatic settings while Beam was running")
					}
					flow.autoSettings = value
				case maintainConnectionSetting:
					flow.maintainConnection = value
				default:
					t.Fatalf("unexpected config setting: %s", setting)
				}
			}
		case command == "--non-interactive config remove device-auto-connect-delay":
			flow.autoConnect = ""
		case command == "--non-interactive config remove disable-automatic-registration":
			flow.autoRegister = ""
		case command == "--non-interactive config remove apply-workspace-settings-to-device":
			flow.autoSettings = ""
		case command == "--non-interactive config remove "+maintainConnectionSetting:
			flow.maintainConnection = ""
		case strings.Contains(command, "apply-usb-lock"):
			if !flow.stopped {
				t.Fatal("USB lock while Beam running")
			}
			if flow.fail == "lock not applied" {
				return nil
			}
			value := true
			flow.node.USBLocked = &value
			flow.node.Settings.Mode = "LineIn"
		}
		return nil
	}
	w.output = func(_ context.Context, name string, args ...string) ([]byte, error) {
		command := strings.Join(args, " ")
		flow.events = append(flow.events, command)
		if name == "newtmgr" && strings.Contains(command, " image upload ") {
			if !flow.stopped {
				t.Fatal("DFU while Beam running")
			}
			network := strings.HasSuffix(command, " -n 3")
			if flow.fail == "--firmware" && !network || flow.fail == "--network-firmware" && network {
				return []byte("upload failed"), errors.New("injected DFU failure")
			}
			if !flow.wrongReadback {
				if network {
					flow.node.NetworkFirmware = "new-net"
				} else {
					flow.node.Firmware = "new-app"
				}
			}
			return []byte("Done"), nil
		}
		if name == "newtmgr" && strings.HasSuffix(command, " reset") {
			if flow.fail == "newtmgr reset" {
				return []byte("reset failed"), errors.New("injected reset failure")
			}
			return []byte("Done"), nil
		}
		if command == "config reset-defaults --help" {
			if flow.preset {
				return []byte("--usb-port --restart-beam --type"), nil
			}
			return []byte("Commands: get set remove"), nil
		}
		if command == "config get device-auto-connect-delay" {
			if flow.autoConnect == "" {
				return []byte("Property 'device-auto-connect-delay' not found"), nil
			}
			return []byte(flow.autoConnect), nil
		}
		if command == "config get disable-automatic-registration" {
			if flow.autoRegister == "" {
				return []byte("Property 'disable-automatic-registration' not found"), nil
			}
			return []byte(flow.autoRegister), nil
		}
		if command == "config get apply-workspace-settings-to-device" {
			if flow.autoSettings == "" {
				return []byte("Property 'apply-workspace-settings-to-device' not found"), nil
			}
			return []byte(flow.autoSettings), nil
		}
		if command == "--help" {
			return []byte("--no-apply-workspace-settings-to-device"), nil
		}
		if command == "device info --json" {
			if flow.stopped {
				t.Fatal("discovery while Beam stopped")
			}
			return json.Marshal([]attachedNode{flow.node})
		}
		if command == "device info" {
			return []byte("Serial | " + flow.node.Serial + "\nUSB Locked | true\nAccount Id | " + flow.account + "\n"), nil
		}
		if command == "device info --json" {
			return json.Marshal([]struct {
				Serial string `json:"serial"`
			}{{Serial: flow.node.Serial}})
		}
		t.Fatalf("unexpected command: %s", command)
		return nil, nil
	}
	w.waitStopped = func(context.Context) error {
		flow.events = append(flow.events, "confirmed stopped")
		if flow.fail == "stop confirmation" {
			return errors.New("still listening")
		}
		if !flow.stopped {
			t.Fatal("stop not requested")
		}
		return nil
	}
	w.checkDFUDevice = func(serial string) error {
		if serial != "NODE1" {
			t.Fatal("wrong DFU serial")
		}
		if flow.fail == "DFU device" {
			return errors.New("multiple USB devices")
		}
		return nil
	}
	w.manualRecovery = func() error { return nil }
	return w, flow, calls
}

func TestKeepFirmwareUsesLiveReadbackWhenProvisionStatusIsMissing(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	posts := 0
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, request *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/api/auth/state":
			io.WriteString(rw, `{"state":"SignedIn","hasApiKey":true}`)
		case "/api/account/user-id":
			io.WriteString(rw, `{"userId":42}`)
		case "/api/workspaces":
			io.WriteString(rw, `{"activeWorkspaceId":"7","workspaces":[{"workspaceId":"7","name":"Field"}]}`)
		case "/api/properties":
			io.WriteString(rw, `{"properties":[{"key":"webhook-address","value":"http://127.0.0.1:`+fmt.Sprint(w.o.Port)+`"}]}`)
		case "/api/device/provision-status":
			rw.WriteHeader(http.StatusNotFound)
		case "/api/device/network":
			io.WriteString(rw, `{"serial":"NODE1","connectionState":"Connected"}`)
		case "/api/device/daemon-settings":
			io.WriteString(rw, `{"results":[{"success":true,"deviceSerial":"NODE1","settings":{"connectionMode":"LineIn"}}]}`)
		case "/api/device/provision":
			posts++
			io.WriteString(rw, `{"success":true,"registered":true,"meshKeysApplied":true,"workspaceSettingsSynced":true,"workspaceSettingsApplied":true,"workspaceId":"7"}`)
		default:
			rw.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	api, err := newAPI(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	w.api = api
	var saved receipt
	saved.Account = "42"
	saved.Workspace = "7"
	saved.Role = "operator"
	saved.Beam = w.o.Beam
	saved.RPC = w.o.RPC
	saved.Port = w.o.Port
	saved.Phase = "operator-configured"
	saved.SchemaVersion = 1
	if err := w.provisionNode(context.Background(), &saved); err != nil {
		t.Fatal(err)
	}
	if posts != 2 || saved.Serial != "NODE1" {
		t.Fatalf("posts=%d saved serial=%q", posts, saved.Serial)
	}
	accountChecked := false
	for _, event := range flow.events {
		if event == "device info" {
			accountChecked = true
		}
	}
	if !accountChecked {
		t.Fatal("Node account was not checked after registration")
	}
}

func TestLegacyProvisionUsesLiveUSBWhenDetailedInfoIsUnavailable(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	flow.node.Hardware = ""
	flow.node.Firmware = ""
	flow.node.NetworkFirmware = ""
	flow.node.USBLocked = nil
	transport := w.api.client.Transport
	w.api.client.Transport = testRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/api/device/provision-status" {
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Request: request}, nil
		}
		return transport.RoundTrip(request)
	})
	if err := w.provisionNode(context.Background(), &receipt{Account: "42", Workspace: "7", Phase: "operator-configured"}); err != nil {
		t.Fatal(err)
	}
}

func TestProvisionControlsAndEnablesAutomaticDeviceActions(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	if err := w.provisionNode(context.Background(), &receipt{Account: "42", Workspace: "7", Phase: "operator-configured"}); err != nil {
		t.Fatal(err)
	}
	events := strings.Join(flow.events, "\n")
	stopped := strings.Index(events, "--non-interactive down")
	disabled := strings.Index(events, "--non-interactive config set device-auto-connect-delay=0")
	registrationDisabled := strings.Index(events, "disable-automatic-registration=true")
	settingsDisabled := strings.Index(events, "apply-workspace-settings-to-device=false")
	started := strings.Index(events, "--non-interactive up")
	connectEnabled := strings.LastIndex(events, "--non-interactive config set device-auto-connect-delay=5000")
	registrationEnabled := strings.LastIndex(events, "disable-automatic-registration=false")
	settingsEnabled := strings.LastIndex(events, "apply-workspace-settings-to-device=true")
	maintainEnabled := strings.LastIndex(events, maintainConnectionSetting+"=true")
	restarted := strings.LastIndex(events, "--non-interactive up")
	if stopped < 0 || disabled < stopped || registrationDisabled < disabled || settingsDisabled < registrationDisabled || started < settingsDisabled || connectEnabled < started || registrationEnabled < connectEnabled || settingsEnabled < registrationEnabled || maintainEnabled < settingsEnabled || restarted < maintainEnabled {
		t.Fatalf("automatic device action sequence is wrong: %s", events)
	}
	if flow.autoConnect != "5000" || flow.autoRegister != "false" || flow.autoSettings != "true" || flow.maintainConnection != "true" || strings.Contains(events, "config reset-defaults") {
		t.Fatalf("automatic device actions were not enabled: %s", events)
	}
}

func TestProvisionRestoresContinuousReconnectAfterFinalRestartFails(t *testing.T) {
	for _, original := range []string{"", "false"} {
		t.Run("original="+original, func(t *testing.T) {
			w, flow, _ := deviceFlowFixture(t)
			flow.maintainConnection = original
			run := w.run
			w.run = func(ctx context.Context, name string, args ...string) error {
				if flow.maintainConnection == "true" && strings.Join(args, " ") == "--non-interactive up" {
					return errors.New("injected final restart failure")
				}
				return run(ctx, name, args...)
			}
			err := w.provisionNode(context.Background(), &receipt{Account: "42", Workspace: "7", Phase: "operator-configured"})
			if err == nil || !strings.Contains(err.Error(), "injected final restart failure") {
				t.Fatalf("expected final restart failure, got %v", err)
			}
			if flow.maintainConnection != original {
				t.Fatalf("continuous reconnect is %q, want %q", flow.maintainConnection, original)
			}
		})
	}
}

func TestLiveReadbackReconnects(t *testing.T) {
	w, _, _ := deviceFlowFixture(t)
	reconnected := false
	transport := w.api.client.Transport
	w.api.client.Transport = testRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/api/device/connect" {
			reconnected = true
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("Device is connected")), Request: request}, nil
		}
		if request.URL.Path == "/api/device/network" && !reconnected {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"connectionState":"Disconnected","serial":""}`)), Request: request}, nil
		}
		return transport.RoundTrip(request)
	})
	if err := w.waitLiveNodeReadback(context.Background(), 3*time.Second); err != nil {
		t.Fatal(err)
	}
	if !reconnected {
		t.Fatal("selected Node was not reconnected")
	}
}

func TestProvisionRequiresBeamManualWorkspaceSettingsSupportBeforeStopping(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	originalOutput := w.output
	w.output = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if strings.Join(args, " ") == "--help" {
			return []byte("Beam without PLAT-308"), nil
		}
		return originalOutput(ctx, name, args...)
	}
	err := w.provisionNode(context.Background(), &receipt{Account: "42", Workspace: "7", Phase: "operator-configured"})
	if err == nil || !strings.Contains(err.Error(), "automatic workspace settings controls") {
		t.Fatalf("expected unsupported Beam error, got %v", err)
	}
	if flow.stopped || strings.Contains(strings.Join(flow.events, "\n"), "--non-interactive down") {
		t.Fatal("stopped Beam before checking manual settings support")
	}
}

func TestProvisionReconnectsAfterPowerOnWithAutoConnectDisabled(t *testing.T) {
	w, _, _ := deviceFlowFixture(t)
	connects := 0
	originalOutput := w.output
	w.output = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if strings.Join(args, " ") == "device info --json" && connects < 2 {
			t.Fatal("requested detailed Node Info before live USB connection settled")
		}
		return originalOutput(ctx, name, args...)
	}
	originalRun := w.run
	w.run = func(ctx context.Context, name string, args ...string) error {
		if strings.Join(args, " ") == "device connect --usb /dev/ttyACM0" {
			connects++
		}
		return originalRun(ctx, name, args...)
	}
	transport := w.api.client.Transport
	w.api.client.Transport = testRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/api/device/connect" {
			connects++
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("Device is connected")), Request: request}, nil
		}
		if request.URL.Path == "/api/device/network" && connects < 2 {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"serial":"NODE1","connectionState":"Disconnected"}`)), Request: request}, nil
		}
		return transport.RoundTrip(request)
	})
	if err := w.provisionNode(context.Background(), &receipt{Account: "42", Workspace: "7", Phase: "operator-configured"}); err != nil {
		t.Fatal(err)
	}
	if connects < 2 {
		t.Fatalf("expected explicit reconnect after power-on, got %d connects", connects)
	}
}

func TestLockedUSBWaitReopensConnectedPortWithoutSerial(t *testing.T) {
	w, _, _ := deviceFlowFixture(t)
	reconnected := false
	disconnected := false
	transport := w.api.client.Transport
	w.api.client.Transport = testRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/api/device/disconnect" {
			disconnected = true
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("Device is disconnected")), Request: request}, nil
		}
		if request.URL.Path == "/api/device/connect" {
			reconnected = true
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("Device is connected")), Request: request}, nil
		}
		if request.URL.Path == "/api/device/network" && !reconnected {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"serial":null,"connectionState":"Connected"}`)), Request: request}, nil
		}
		return transport.RoundTrip(request)
	})
	if err := w.waitLockedUSBResponse(context.Background(), 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if !disconnected || !reconnected {
		t.Fatalf("stale USB link was not reopened: disconnect=%t connect=%t", disconnected, reconnected)
	}
}

func TestWizardRequestsConsentBeforeUSBConnectCanPowerNode(t *testing.T) {
	w, _, _ := deviceFlowFixture(t)
	w.c.nonInteractive = false
	w.c.input = bufio.NewReader(strings.NewReader("y\ny\ny\n"))
	var output bytes.Buffer
	w.c.out = &output
	originalRun := w.run
	connectedAfterPrompt := false
	w.run = func(ctx context.Context, name string, args ...string) error {
		if strings.Join(args, " ") == "device connect --usb /dev/ttyACM0" {
			connectedAfterPrompt = strings.Contains(output.String(), "Start USB connection")
		}
		return originalRun(ctx, name, args...)
	}
	if err := w.provisionNode(context.Background(), &receipt{Account: "42", Workspace: "7", Phase: "operator-configured"}); err != nil {
		t.Fatal(err)
	}
	if !connectedAfterPrompt {
		t.Fatal("wizard connected USB before the operator saw the power-on warning")
	}
}

func TestProvisionRestoresBeamAutoConnectAfterFailure(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	flow.fail = "device apply-usb-lock --serial NODE1"
	if err := w.provisionNode(context.Background(), &receipt{Account: "42", Workspace: "7", Phase: "operator-configured"}); err == nil {
		t.Fatal("expected USB lock failure")
	}
	if flow.autoConnect != "5000" || !flow.stopped {
		t.Fatalf("failed run left Beam running or changed auto-connect: %+v", flow)
	}
}

func TestProvisionEnablesAutoConnectWhenSettingAbsent(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	flow.autoConnect = ""
	if err := w.provisionNode(context.Background(), &receipt{Account: "42", Workspace: "7", Phase: "operator-configured"}); err != nil {
		t.Fatal(err)
	}
	if flow.autoConnect != "5000" || !strings.Contains(strings.Join(flow.events, "\n"), "--non-interactive config set device-auto-connect-delay=5000") {
		t.Fatalf("auto-connect was not enabled: %v", flow.events)
	}
}

func TestProvisionEnablesPreviouslyDisabledAutomaticActions(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	flow.autoConnect = "0"
	flow.autoRegister = "true"
	flow.autoSettings = "false"
	if err := w.provisionNode(context.Background(), &receipt{Account: "42", Workspace: "7", Phase: "operator-configured"}); err != nil {
		t.Fatal(err)
	}
	if flow.autoConnect != "5000" || flow.autoRegister != "false" || flow.autoSettings != "true" {
		t.Fatalf("successful provisioning left automatic actions disabled: %+v", flow)
	}
}

func TestLiveNodeReadbackRejectsDifferentUSBSerial(t *testing.T) {
	w, _, _ := deviceFlowFixture(t)
	w.o.Serial = "OTHER"
	if err := w.liveNodeReadback(context.Background()); !errors.Is(err, errWrongNode) {
		t.Fatalf("expected wrong Node error, got %v", err)
	}
}

func firmwareManifestFixture(t *testing.T, w *wizard) string {
	t.Helper()
	dir := t.TempDir()
	plan := nodeFirmware{SchemaVersion: 1, Hardware: "HardwareFlavorPC02"}
	for i, image := range []*firmwareImage{&plan.Application, &plan.Network} {
		image.File = []string{"pc02-app_update.bin", "pc02-net_core_app_update.bin"}[i]
		image.Version = []string{"new-app", "new-net"}[i]
		data := []byte(image.File)
		image.SHA256 = digest(data)
		if err := os.WriteFile(filepath.Join(dir, image.File), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "firmware.json")
	data, _ := json.Marshal(plan)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	w.o.KeepFirmware = false
	w.o.FirmwareManifest = path
	return path
}

func TestMacRecoveryPortRequiresOneSomewearRecoveryDevice(t *testing.T) {
	recovery := `+-o SWL-2 (recovery)@00100000
  |   "kUSBVendorString" = "Somewear"
  |   "kUSBProductString" = "SWL-2 (recovery)"
  |   +-o IOSerialBSDClient
  |       "IOCalloutDevice" = "/dev/cu.usbmodem101"
`
	for _, tc := range []struct {
		name, report, want string
		fails              bool
	}{
		{"single recovery", recovery, "/dev/cu.usbmodem101", false},
		{"normal mode", strings.ReplaceAll(recovery, "SWL-2 (recovery)", "SWL-2"), "", true},
		{"second Node", recovery + `+-o SWL-2@00200000
  |   "kUSBVendorString" = "Somewear"
  |   "kUSBProductString" = "SWL-2"
`, "", true},
		{"missing port", strings.ReplaceAll(recovery, `  |       "IOCalloutDevice" = "/dev/cu.usbmodem101"`, ""), "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			port, err := macRecoveryPort(tc.report)
			if port != tc.want || (err != nil) != tc.fails {
				t.Fatalf("port=%q error=%v", port, err)
			}
		})
	}
}

func TestMacNormalUSBPortDiscoversSingleNodeSerial(t *testing.T) {
	normal := `+-o SWL-2@00100000
  |   "kUSBVendorString" = "Somewear"
  |   "kUSBProductString" = "SWL-2"
  |   "USB Serial Number" = "NGBCCFYC8563"
  |   +-o IOSerialBSDClient
  |       "IODialinDevice" = "/dev/tty.usbmodemNGBCCFYC85631"
`
	serial, port, err := macNormalUSBPort(normal, "")
	if err != nil || serial != "NGBCCFYC8563" || port != "/dev/tty.usbmodemNGBCCFYC85631" {
		t.Fatalf("serial=%q port=%q error=%v", serial, port, err)
	}
	if _, _, err := macNormalUSBPort(normal, "OTHER"); err == nil || !strings.Contains(err.Error(), "expected OTHER") {
		t.Fatalf("expected selected-serial mismatch, got %v", err)
	}
	if _, _, err := macNormalUSBPort(normal+normal, ""); err == nil || !strings.Contains(err.Error(), "exactly one") {
		t.Fatalf("accepted multiple Nodes: %v", err)
	}
}

func TestNodePreparationOrdersDFUUSBLockAndProvisioning(t *testing.T) {
	w, flow, calls := deviceFlowFixture(t)
	firmwareManifestFixture(t, w)
	saved := receipt{Account: "42", Workspace: "7", Phase: "operator-configured"}
	if err := w.provisionNode(context.Background(), &saved); err != nil {
		t.Fatal(err)
	}
	events := strings.Join(flow.events, "\n")
	previous := -1
	for _, step := range []string{"--non-interactive down", "confirmed stopped", "pc02-app_update.bin", "pc02-net_core_app_update.bin", "--connstring /dev/ttyACM0 reset", "device apply-usb-lock --serial NODE1", "--non-interactive up", "--non-interactive config"} {
		at := strings.Index(events[previous+1:], step)
		if at < 0 {
			t.Fatalf("missing or out-of-order %s:\n%s", step, events)
		}
		previous += 1 + at
	}
	if info := strings.LastIndex(events, "device info --json"); info < strings.Index(events, "device apply-usb-lock --serial NODE1") {
		t.Fatalf("post-DFU Node discovery ran before USB lock: %s", events)
	}
	count := 0
	for _, call := range *calls {
		if call == "POST /api/device/provision" {
			count++
		}
	}
	if count != 1 || saved.Serial != "NODE1" || saved.RadioVerified {
		t.Fatalf("invalid provisioning result: count=%d receipt=%+v", count, saved)
	}
}

func TestInvalidFirmwareManifestStopsBeforeDFU(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	w.o.KeepFirmware = false
	w.o.FirmwareManifest = filepath.Join(t.TempDir(), "app_update.bin")
	if err := os.WriteFile(w.o.FirmwareManifest, []byte("firmware image"), 0600); err != nil {
		t.Fatal(err)
	}
	err := w.provisionNode(context.Background(), &receipt{Account: "42", Workspace: "7", Phase: "operator-configured"})
	if err == nil || !strings.Contains(err.Error(), "firmware manifest is invalid") {
		t.Fatalf("expected manifest validation, got %v", err)
	}
	if flow.stopped || strings.Contains(strings.Join(flow.events, "\n"), " image upload ") {
		t.Fatalf("invalid manifest reached DFU: %v", flow.events)
	}
}

func TestDFUKeepsRecoveryThroughBothImages(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	firmwareManifestFixture(t, w)
	var output bytes.Buffer
	w.c.out = &output
	if err := w.provisionNode(context.Background(), &receipt{Account: "42", Workspace: "7", Phase: "operator-configured"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), "Put it back in USB recovery") {
		t.Fatalf("wizard asked to leave recovery between uploads: %s", output.String())
	}
	if count := strings.Count(strings.Join(flow.events, "\n"), "--connstring /dev/ttyACM0 reset"); count != 1 {
		t.Fatalf("expected one reset after both uploads, got %d: %v", count, flow.events)
	}
}

func TestDFURequiresUSBLockReadback(t *testing.T) {
	w, flow, calls := deviceFlowFixture(t)
	firmwareManifestFixture(t, w)
	flow.fail = "lock not applied"
	err := w.provisionNode(context.Background(), &receipt{Account: "42", Workspace: "7", Phase: "operator-configured"})
	if err == nil || !strings.Contains(err.Error(), "not confirmed") {
		t.Fatalf("expected unconfirmed USB lock, got %v", err)
	}
	for _, call := range *calls {
		if call == "POST /api/device/provision" {
			t.Fatal("provisioned without USB lock readback")
		}
	}
}

func TestKeepFirmwareStopsWhenPrestartUSBLockIsUnconfirmed(t *testing.T) {
	w, flow, calls := deviceFlowFixture(t)
	flow.fail = "lock not applied"
	err := w.provisionNode(context.Background(), &receipt{Account: "42", Workspace: "7", Phase: "operator-configured"})
	if err == nil || !strings.Contains(err.Error(), "not confirmed") {
		t.Fatalf("expected prestart USB lock failure, got %v", err)
	}
	if strings.Count(strings.Join(flow.events, "\n"), "device apply-usb-lock --serial NODE1") != 1 {
		t.Fatalf("USB lock was retried after Beam started: %v", flow.events)
	}
	for _, call := range *calls {
		if call == "POST /api/device/provision" {
			t.Fatal("provisioned without USB lock readback")
		}
	}
}

func TestDFUPausesForPowerOffBeforeUSBLock(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	firmwareManifestFixture(t, w)
	w.o.Yes = false
	w.o.AutoProgress = true
	w.c.nonInteractive = false
	w.c.input = bufio.NewReader(strings.NewReader("y\ny\ny\n"))
	var output bytes.Buffer
	w.c.out = &output
	if err := w.flashStartingFirmware(context.Background(), "42"); err != nil {
		t.Fatal(err)
	}
	shown := output.String()
	if !strings.Contains(shown, "After DFU") || !strings.Contains(shown, "Shut off the Node now") || !strings.Contains(shown, "Leave it off") {
		t.Fatalf("missing post-DFU power-off confirmation: %s", shown)
	}
	if !strings.Contains(strings.Join(flow.events, "\n"), "device apply-usb-lock --serial NODE1") {
		t.Fatal("USB lock was not requested after power-off confirmation")
	}
}

func TestNodeDiscoveryWaitsForLiveFirmwareDetails(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	flow.node.Hardware = ""
	flow.node.Firmware = ""
	flow.node.NetworkFirmware = ""
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := w.waitSelectedNode(ctx)
	if err == nil || !strings.Contains(err.Error(), "USB port is present") {
		t.Fatalf("accepted serial-only discovery: %v", err)
	}
}

func TestDFUDiscoversNormalSerialAfterFlash(t *testing.T) {
	w, _, _ := deviceFlowFixture(t)
	firmwareManifestFixture(t, w)
	w.o.Serial = ""
	w.checkDFUDevice = func(serial string) error {
		if serial != "" && serial != "NODE1" {
			t.Fatalf("unexpected DFU serial %q", serial)
		}
		return nil
	}
	saved := receipt{Account: "42", Workspace: "7", Phase: "operator-configured"}
	if err := w.provisionNode(context.Background(), &saved); err != nil {
		t.Fatal(err)
	}
	if w.o.Serial != "NODE1" || saved.Serial != "NODE1" {
		t.Fatalf("normal USB serial was not selected: option=%q receipt=%q", w.o.Serial, saved.Serial)
	}
}

func TestApplicationOnlyManifestLeavesNetworkFirmwareInstalled(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	root := t.TempDir()
	image := []byte("application image")
	if err := os.WriteFile(filepath.Join(root, "app_update.bin"), image, 0600); err != nil {
		t.Fatal(err)
	}
	manifest := nodeFirmware{SchemaVersion: 1, Hardware: "HardwareFlavorPC02", Application: firmwareImage{File: "app_update.bin", SHA256: digest(image), Version: "new-app"}}
	data, _ := json.Marshal(manifest)
	w.o.FirmwareManifest = filepath.Join(root, "wizard-firmware.json")
	w.o.KeepFirmware = false
	if err := os.WriteFile(w.o.FirmwareManifest, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := w.provisionNode(context.Background(), &receipt{Account: "42", Workspace: "7", Phase: "operator-configured"}); err != nil {
		t.Fatal(err)
	}
	if flow.node.Firmware != "new-app" || flow.node.NetworkFirmware != "old-net" {
		t.Fatalf("unexpected firmware state: %+v", flow.node)
	}
	if strings.Contains(strings.Join(flow.events, "\n"), " -n 3") {
		t.Fatalf("network image was flashed with app-only manifest: %v", flow.events)
	}
}

func TestProvisionWaitsForNodeDiscoveryAfterBeamReady(t *testing.T) {
	w, _, _ := deviceFlowFixture(t)
	original := w.output
	reads := 0
	w.output = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if strings.Join(args, " ") == "device info --json" {
			reads++
			if reads == 1 {
				return []byte("[]"), nil
			}
		}
		return original(ctx, name, args...)
	}
	saved := receipt{Account: "42", Workspace: "7", Phase: "operator-configured"}
	if err := w.provisionNode(context.Background(), &saved); err != nil {
		t.Fatal(err)
	}
	if reads < 2 || saved.Serial != "NODE1" {
		t.Fatalf("Node was not discovered after Beam became ready: reads=%d serial=%q", reads, saved.Serial)
	}
}

type testRoundTripper func(*http.Request) (*http.Response, error)

func (roundTrip testRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return roundTrip(request)
}

func TestPostConnectionPowerOffStopsInStepSevenEvenWithCachedNodeInfo(t *testing.T) {
	w, _, calls := deviceFlowFixture(t)
	var output bytes.Buffer
	w.c.out = &output
	transport := w.api.client.Transport
	w.api.client.Transport = testRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/api/device/network" {
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"serial":"NODE1","connectionState":"Disconnected"}`)),
				Request:    request,
			}, nil
		}
		return transport.RoundTrip(request)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := w.prepareNode(ctx, "42"); err == nil || !strings.Contains(err.Error(), "not the daemon-connected Node") {
		t.Fatalf("expected powered-off USB failure, got %v", err)
	}
	if !strings.Contains(output.String(), "Step 7 of 9: Power on and verify Node") || strings.Contains(output.String(), "Step 8 of 9") {
		t.Fatal("powered-off Node passed the Step 7 live USB check")
	}
	for _, call := range *calls {
		if call == "POST /api/device/provision" {
			t.Fatal("provisioned a powered-off Node")
		}
	}
}

func TestStandbyNodeDoesNotPassLivePowerCheck(t *testing.T) {
	w, _, calls := deviceFlowFixture(t)
	transport := w.api.client.Transport
	w.api.client.Transport = testRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/api/device/provision-status" {
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"connected":true,"serial":"NODE1","powerStatus":"PowerStatusDeepSleep","accountId":"42","workspaceId":"7","meshKeysApplied":true,"settingsReadable":true}`)),
				Request:    request,
			}, nil
		}
		return transport.RoundTrip(request)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := w.provisionNode(ctx, &receipt{Account: "42", Workspace: "7", Phase: "operator-configured"}); err == nil {
		t.Fatal("standby Node passed the live power check")
	}
	for _, call := range *calls {
		if call == "POST /api/device/provision" {
			t.Fatal("provisioned a Node in standby")
		}
	}
}

func TestBeamWithoutProvisionStatusUsesLegacyReadback(t *testing.T) {
	w, _, calls := deviceFlowFixture(t)
	transport := w.api.client.Transport
	w.api.client.Transport = testRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/api/device/provision-status" {
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Request: request}, nil
		}
		return transport.RoundTrip(request)
	})
	err := w.provisionNode(context.Background(), &receipt{Account: "42", Workspace: "7", Phase: "operator-configured"})
	if err != nil {
		t.Fatal(err)
	}
	provisioned := false
	for _, call := range *calls {
		if call == "POST /api/device/provision" {
			provisioned = true
		}
	}
	if !provisioned {
		t.Fatal("did not provision through Beam's supported API")
	}
}

func TestLegacyProvisionRetriesIncompleteWorkspaceSettings(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	posts := 0
	var notices []string
	w.emit = func(message string) { notices = append(notices, message) }
	transport := w.api.client.Transport
	w.api.client.Transport = testRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/api/device/provision-status" {
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Request: request}, nil
		}
		if request.URL.Path == "/api/device/provision" {
			posts++
			wantSetting := "false"
			if posts > 1 {
				wantSetting = "true"
			}
			if flow.autoConnect != "0" || flow.autoRegister != "true" || flow.autoSettings != wantSetting {
				t.Fatalf("provision phase %d used auto-connect=%s auto-registration=%s auto-settings=%s", posts, flow.autoConnect, flow.autoRegister, flow.autoSettings)
			}
			body := `{"success":false,"registered":true,"meshKeysApplied":true,"workspaceSettingsSynced":false,"workspaceSettingsApplied":false,"workspaceId":"7"}`
			if posts == 2 {
				body = `{"success":true,"registered":true,"meshKeysApplied":true,"workspaceSettingsSynced":true,"workspaceSettingsApplied":true,"workspaceId":"7"}`
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
		}
		return transport.RoundTrip(request)
	})
	if err := w.provisionNode(context.Background(), &receipt{Account: "42", Workspace: "7", Phase: "operator-configured"}); err != nil {
		t.Fatal(err)
	}
	if posts != 2 {
		t.Fatalf("posts=%d notices=%v", posts, notices)
	}
}

func TestLegacyProvisionReportsIncompleteTasksAfterRetry(t *testing.T) {
	w, _, _ := deviceFlowFixture(t)
	posts := 0
	transport := w.api.client.Transport
	w.api.client.Transport = testRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/api/device/provision-status" {
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Request: request}, nil
		}
		if request.URL.Path == "/api/device/provision" {
			posts++
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"success":false,"registered":true,"meshKeysApplied":true,"workspaceSettingsSynced":false,"workspaceSettingsApplied":false,"workspaceId":"7"}`)), Request: request}, nil
		}
		return transport.RoundTrip(request)
	})
	err := w.provisionNode(context.Background(), &receipt{Account: "42", Workspace: "7", Phase: "operator-configured"})
	if err == nil || !strings.Contains(err.Error(), "registration was accepted") || !strings.Contains(err.Error(), "workspace sync=failed") {
		t.Fatalf("expected incomplete settings error, got %v", err)
	}
	if posts != 3 {
		t.Fatalf("expected one bounded settings retry, got %d posts", posts)
	}
}

func TestLegacyProvisionDoesNotAcceptStaleAccount(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	flow.account = "99"
	transport := w.api.client.Transport
	w.api.client.Transport = testRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/api/device/provision-status" {
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Request: request}, nil
		}
		return transport.RoundTrip(request)
	})
	err := w.provisionNode(context.Background(), &receipt{Account: "42", Workspace: "7", Phase: "operator-configured"})
	if err == nil || !strings.Contains(err.Error(), "account readback is unconfirmed") {
		t.Fatalf("expected unconfirmed account readback, got %v", err)
	}
	if !strings.Contains(strings.Join(flow.events, "\n"), "device connect --usb /dev/ttyACM0") {
		t.Fatal("did not reconnect after stale account readback")
	}
}

func TestLegacyProvisionRefreshesStaleAccount(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	flow.account = "99"
	posted := false
	originalRun := w.run
	w.run = func(ctx context.Context, name string, args ...string) error {
		if posted && strings.Join(args, " ") == "--non-interactive up" {
			flow.account = "42"
		}
		return originalRun(ctx, name, args...)
	}
	transport := w.api.client.Transport
	w.api.client.Transport = testRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/api/device/provision-status" {
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Request: request}, nil
		}
		if request.URL.Path == "/api/device/provision" {
			posted = true
		}
		return transport.RoundTrip(request)
	})
	if err := w.provisionNode(context.Background(), &receipt{Account: "42", Workspace: "7", Phase: "operator-configured"}); err != nil {
		t.Fatal(err)
	}
	if flow.account != "42" {
		t.Fatal("did not confirm refreshed Node account")
	}
}

func TestLegacyProvisionRefreshesAccountAfterUSBReconnect(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	flow.account = "99"
	posted := false
	restarted := false
	originalRun := w.run
	w.run = func(ctx context.Context, name string, args ...string) error {
		command := strings.Join(args, " ")
		if posted && command == "device connect --usb /dev/ttyACM0" {
			flow.account = "42"
		}
		if posted && command == "--non-interactive up" {
			restarted = true
		}
		return originalRun(ctx, name, args...)
	}
	transport := w.api.client.Transport
	w.api.client.Transport = testRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/api/device/provision-status" {
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Request: request}, nil
		}
		if request.URL.Path == "/api/device/provision" {
			posted = true
		}
		return transport.RoundTrip(request)
	})
	if err := w.provisionNode(context.Background(), &receipt{Account: "42", Workspace: "7", Phase: "operator-configured"}); err != nil {
		t.Fatal(err)
	}
	if !restarted || flow.account != "42" {
		t.Fatalf("missing settings-stage Beam restart or account readback: restart=%t account=%s", restarted, flow.account)
	}
}

func TestUnreadableOutboundQueueWarnsAfterProvision(t *testing.T) {
	w, _, _ := deviceFlowFixture(t)
	var notices []string
	w.emit = func(message string) { notices = append(notices, message) }
	transport := w.api.client.Transport
	w.api.client.Transport = testRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/api/queue" {
			return &http.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader("")), Request: request}, nil
		}
		return transport.RoundTrip(request)
	})
	w.checkOutboundQueue(context.Background())
	if len(notices) != 1 || !strings.Contains(notices[0], "outbound queue is unreadable") {
		t.Fatalf("missing queue warning: %v", notices)
	}
}

func TestLegacyProvisionReadbackRejectsWrongAccount(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	locked := true
	flow.node.USBLocked = &locked
	flow.node.Settings.Mode = "LineIn"
	flow.account = "99"
	w.o.Serial = "NODE1"
	transport := w.api.client.Transport
	w.api.client.Transport = testRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/api/device/provision-status" {
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Request: request}, nil
		}
		return transport.RoundTrip(request)
	})
	if w.legacyProvisionReadback(context.Background(), &receipt{Account: "42", Workspace: "7"}) {
		t.Fatal("accepted Node registration to a different account")
	}
}

func TestLegacyProvisionReadbackRejectsSwappedDeviceInfo(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	flow.node.Serial = "PREVIOUS"
	flow.node.Settings.Mode = "LineIn"
	w.o.Serial = "NODE1"
	if w.legacyProvisionReadback(context.Background(), &receipt{Account: "42", Workspace: "7"}) {
		t.Fatal("accepted a matching account from a different tracked Node")
	}
}

func TestLegacyProvisionReadbackUsesWorkspaceRecordWhenDeviceInfoIsStale(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	flow.node.Settings.Mode = "LineIn"
	flow.account = "0"
	w.o.Serial = "NODE1"
	transport := w.api.client.Transport
	w.api.client.Transport = testRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/api/device/network" {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"serial":"NODE1","connectionState":"Connected","workspaceDevices":[{"serial":"NODE1","userAccountId":"42"}]}`)), Request: request}, nil
		}
		return transport.RoundTrip(request)
	})
	if !w.legacyProvisionReadback(context.Background(), &receipt{Account: "42", Workspace: "7"}) {
		t.Fatal("rejected live USB Node with matching backend workspace account")
	}
}

func TestPowerCheckRetriesTransientStandby(t *testing.T) {
	w, _, _ := deviceFlowFixture(t)
	transport := w.api.client.Transport
	reads := 0
	w.api.client.Transport = testRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/api/device/provision-status" {
			reads++
			power := "PowerStatusDeepSleep"
			if reads > 1 {
				power = "PowerStatusOn"
			}
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"powerStatus":"` + power + `"}`)),
				Request:    request,
			}, nil
		}
		return transport.RoundTrip(request)
	})
	if err := w.waitPoweredNode(context.Background(), "/dev/ttyACM0", 3*time.Second); err != nil {
		t.Fatal(err)
	}
	if reads < 2 {
		t.Fatal("did not retry after standby")
	}
}

func TestPowerCheckUsesLegacyUSBInfoWhenStatusAPIMissing(t *testing.T) {
	w, _, _ := deviceFlowFixture(t)
	transport := w.api.client.Transport
	w.api.client.Transport = testRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/api/device/provision-status" {
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Request: request}, nil
		}
		return transport.RoundTrip(request)
	})
	start := time.Now()
	if err := w.waitPoweredNode(context.Background(), "/dev/ttyACM0", 3*time.Second); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("delayed a valid USB Info readback")
	}
}

func TestNodeWaitsForPowerAfterUSBLockAndConnection(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	powered := false
	originalRun := w.run
	w.run = func(ctx context.Context, name string, args ...string) error {
		command := strings.Join(args, " ")
		if strings.Contains(command, "apply-usb-lock") {
			powered = false
		}
		if command == "--non-interactive up" {
			powered = true
		}
		return originalRun(ctx, name, args...)
	}
	var output bytes.Buffer
	w.c.out = &output
	transport := w.api.client.Transport
	w.api.client.Transport = testRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/api/device/provision-status" && !powered {
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"connected":true,"serial":"NODE1","powerStatus":"PowerStatusDeepSleep","accountId":"0","workspaceId":"0","settingsReadable":true}`)),
				Request:    request,
			}, nil
		}
		if request.URL.Path == "/api/device/network" && !powered {
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"serial":"NODE1","connectionState":"Disconnected"}`)),
				Request:    request,
			}, nil
		}
		return transport.RoundTrip(request)
	})
	saved := receipt{Account: "42", Workspace: "7", Phase: "operator-configured"}
	if err := w.provisionNode(context.Background(), &saved); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	lockRequested := strings.Index(text, "USB lock requested")
	ready := strings.Index(text, "Beam ready")
	connected := strings.Index(text, "USB connection requested")
	powerOn := strings.Index(text, "Selected Node answering over USB")
	inspect := strings.Index(text, "Step 1 of 9: Inspect Node")
	if lockRequested < 0 || ready < lockRequested || connected < ready || powerOn < connected || inspect < powerOn {
		t.Fatalf("Node was powered before USB lock and connection: %s", text)
	}
	if !powered || strings.Contains(strings.Join(flow.events, "\n"), "device on") {
		t.Fatalf("unexpected Beam power-on command: %v", flow.events)
	}
	events := strings.Join(flow.events, "\n")
	lock := strings.Index(events, "device apply-usb-lock --serial NODE1")
	up := strings.Index(events, "--non-interactive up")
	if lock < 0 || up < lock {
		t.Fatalf("Beam started before USB lock: %v", flow.events)
	}
}

func TestInteractiveNodePowerCheckpointIsManual(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	w.c.nonInteractive = false
	w.o.AutoProgress = true
	w.c.input = bufio.NewReader(strings.NewReader("y\ny\ny\n"))
	var output bytes.Buffer
	w.c.out = &output
	saved := receipt{Account: "42", Workspace: "7", Phase: "operator-configured"}
	if err := w.provisionNode(context.Background(), &saved); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Power on Node") || !strings.Contains(output.String(), "Confirm the Node is on with a blinking light") {
		t.Fatalf("manual power checkpoint missing: %s", output.String())
	}
	if strings.Contains(strings.Join(flow.events, "\n"), "device on") {
		t.Fatalf("wizard used ineffective Beam power command: %v", flow.events)
	}
}

func TestAutoConnectRaceAcceptsSelectedLockedNode(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	originalRun := w.run
	w.run = func(ctx context.Context, name string, args ...string) error {
		if strings.Join(args, " ") == "device connect --usb /dev/ttyACM0" {
			flow.events = append(flow.events, "auto-connect already connected")
			return errors.New("Device is already connected")
		}
		return originalRun(ctx, name, args...)
	}
	if err := w.provisionNode(context.Background(), &receipt{Account: "42", Workspace: "7", Phase: "operator-configured"}); err != nil {
		t.Fatal(err)
	}
}

func TestWaitPoweredNodeReconnectsAfterUSBReenumeration(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	connected := false
	originalRun := w.run
	w.run = func(ctx context.Context, name string, args ...string) error {
		if strings.Join(args, " ") == "device connect --usb /dev/ttyACM0" {
			connected = true
		}
		return originalRun(ctx, name, args...)
	}
	transport := w.api.client.Transport
	w.api.client.Transport = testRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/api/device/network" && !connected {
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"serial":"NODE1","connectionState":"Disconnected"}`)),
				Request:    request,
			}, nil
		}
		return transport.RoundTrip(request)
	})
	if err := w.waitPoweredNode(context.Background(), "/dev/ttyACM0", 3*time.Second); err != nil {
		t.Fatal(err)
	}
	if !connected {
		t.Fatalf("Node was not reconnected after power-on: events=%v", flow.events)
	}
}

func TestProvisionResumesConfirmedNodeWithoutRegisteringAgain(t *testing.T) {
	w, flow, calls := deviceFlowFixture(t)
	locked := true
	flow.node.USBLocked = &locked
	flow.node.Settings.Mode = "LineIn"
	transport := w.api.client.Transport
	w.api.client.Transport = testRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/api/device/provision-status" {
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"connected":true,"serial":"NODE1","powerStatus":"PowerStatusOn","accountId":"42","workspaceId":"7","meshKeysApplied":true,"settingsReadable":true}`)),
				Request:    request,
			}, nil
		}
		return transport.RoundTrip(request)
	})
	saved := receipt{Account: "42", Workspace: "7", Phase: "operator-configured"}
	if err := w.provisionNode(context.Background(), &saved); err != nil {
		t.Fatal(err)
	}
	for _, call := range *calls {
		if call == "POST /api/device/provision" {
			t.Fatal("registered a Node that already had confirmed provision status")
		}
	}
}

func TestProvisionReconnectsAfterRegistrationDropsUSB(t *testing.T) {
	w, _, calls := deviceFlowFixture(t)
	postSeen := false
	reconnected := false
	originalRun := w.run
	w.run = func(ctx context.Context, name string, args ...string) error {
		if postSeen && strings.Join(args, " ") == "device connect --usb /dev/ttyACM0" {
			reconnected = true
		}
		return originalRun(ctx, name, args...)
	}
	transport := w.api.client.Transport
	w.api.client.Transport = testRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/api/device/provision" {
			postSeen = true
		}
		if postSeen && !reconnected && request.URL.Path == "/api/device/provision-status" {
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"connected":false,"serial":null,"powerStatus":"PowerStatusNone","accountId":"0","workspaceId":"0","meshKeysApplied":false,"settingsReadable":false}`)),
				Request:    request,
			}, nil
		}
		return transport.RoundTrip(request)
	})
	saved := receipt{Account: "42", Workspace: "7", Phase: "operator-configured"}
	if err := w.provisionNode(context.Background(), &saved); err != nil {
		t.Fatal(err)
	}
	if !reconnected {
		t.Fatal("Node was not reconnected after registration")
	}
	posts := 0
	for _, call := range *calls {
		if call == "POST /api/device/provision" {
			posts++
		}
	}
	if posts != 1 {
		t.Fatalf("expected one registration request, got %d", posts)
	}
}

func TestProvisionTimeoutReportsUnconfirmedStatus(t *testing.T) {
	w, _, calls := deviceFlowFixture(t)
	postSeen := false
	transport := w.api.client.Transport
	w.api.client.Transport = testRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/api/device/provision" {
			postSeen = true
		}
		if postSeen && request.URL.Path == "/api/device/provision-status" {
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"connected":false,"serial":null,"powerStatus":"PowerStatusNone","accountId":"0","workspaceId":"0","meshKeysApplied":false,"settingsReadable":false}`)),
				Request:    request,
			}, nil
		}
		return transport.RoundTrip(request)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	err := w.provisionNode(ctx, &receipt{Account: "42", Workspace: "7", Phase: "operator-configured"})
	if err == nil || !strings.Contains(err.Error(), "registration was sent") || !strings.Contains(err.Error(), "connected=false") {
		t.Fatalf("expected actionable timeout after partial registration, got %v", err)
	}
	posts := 0
	for _, call := range *calls {
		if call == "POST /api/device/provision" {
			posts++
		}
	}
	if posts != 1 {
		t.Fatalf("expected one registration request, got %d", posts)
	}
}

func TestFirmwareChoicePrecedesOffStartingInstructions(t *testing.T) {
	w, _, _ := deviceFlowFixture(t)
	w.o.KeepFirmware = false
	w.c.nonInteractive = false
	w.c.input = bufio.NewReader(strings.NewReader("s\ny\ny\n"))
	var output bytes.Buffer
	w.c.out = &output
	if err := w.chooseNodeFirmware(); err != nil {
		t.Fatal(err)
	}
	if err := w.confirmStartingState(); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	choice := strings.Index(text, "Do you want to update Node firmware with DFU?")
	off := strings.Index(text, "Shut off the Node, then connect it by USB")
	if !w.o.KeepFirmware || choice < 0 || !strings.Contains(text, "[y/S]") || off < choice {
		t.Fatalf("firmware choice did not precede off starting state: %s", text)
	}
}

func TestFirmwareChoiceUsesInstalledBundleByDefault(t *testing.T) {
	w, _, _ := deviceFlowFixture(t)
	w.o.KeepFirmware = false
	w.c.nonInteractive = false
	w.c.input = bufio.NewReader(strings.NewReader("y\n"))
	if err := os.WriteFile(filepath.Join(w.firmwareRoot, "defaults.json"), []byte(`{"schemaVersion":1,"release":"3.30.0-rc","manifests":{"pc02":"3.30.0-rc/pc02/wizard-firmware.json"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := w.chooseNodeFirmware(); err != nil {
		t.Fatal(err)
	}
	if w.o.FirmwareManifest != bundledFirmwareSelection {
		t.Fatalf("bundled firmware was not selected: %q", w.o.FirmwareManifest)
	}
}

func TestKeepFirmwareOffersExitFromUSBRecovery(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	w.recoveryProbe = func() bool { return true }
	w.c.nonInteractive = false
	w.c.input = bufio.NewReader(strings.NewReader("y\n"))
	var output bytes.Buffer
	w.c.out = &output
	if err := w.preflightRecoveryMode(); err != nil {
		t.Fatal(err)
	}
	if !w.exitRecoveryRequested || len(flow.events) != 0 || !strings.Contains(output.String(), "Exit bootloader and continue without DFU?") {
		t.Fatalf("recovery exit was not offered before Beam changes: %s %v", output.String(), flow.events)
	}
	w.beamPaused = true
	flow.stopped = true
	if err := w.exitRecoveryIfRequested(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w.exitRecoveryRequested || w.o.Serial != "NODE1" || w.o.USBPort != "/dev/ttyACM0" {
		t.Fatalf("normal USB was not selected: serial=%s port=%s", w.o.Serial, w.o.USBPort)
	}
	if !strings.Contains(strings.Join(flow.events, "\n"), "--conntype serial --connstring /dev/ttyACM0 reset") {
		t.Fatalf("Node was not reset out of recovery: %v", flow.events)
	}
}

func TestKeepFirmwareCanLeaveRecoveryUntouched(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	w.recoveryProbe = func() bool { return true }
	w.c.nonInteractive = false
	w.c.input = bufio.NewReader(strings.NewReader("n\n"))
	err := w.preflightRecoveryMode()
	if err == nil || !strings.Contains(err.Error(), "remains in USB recovery") || w.exitRecoveryRequested || len(flow.events) != 0 {
		t.Fatalf("declined recovery exit changed device or Beam: %v %v", err, flow.events)
	}
}

func TestProvisionRejectsRecoveryBeforeChangingBeamSettings(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	w.o.KeepFirmware = false
	w.o.FirmwareManifest = bundledFirmwareSelection
	w.recoveryProbe = func() bool { return true }
	err := w.provisionNode(context.Background(), &receipt{Account: "42", Workspace: "7", Phase: "operator-configured"})
	if err == nil || !strings.Contains(err.Error(), "already in USB recovery") || !strings.Contains(err.Error(), "--hardware-flavor") {
		t.Fatalf("expected recovery-mode guidance, got %v", err)
	}
	if len(flow.events) != 0 {
		t.Fatalf("changed Beam before checking recovery mode: %v", flow.events)
	}
}

func TestDFUChoiceRequiresBootloaderStartingState(t *testing.T) {
	w, _, _ := deviceFlowFixture(t)
	w.o.KeepFirmware = false
	w.o.HardwareFlavor = "pc02"
	w.c.nonInteractive = false
	w.c.input = bufio.NewReader(strings.NewReader("y\n/tmp/firmware.json\ny\ny\n"))
	w.checkDFUDevice = func(string) error { return nil }
	var output bytes.Buffer
	w.c.out = &output
	if err := w.chooseNodeFirmware(); err != nil {
		t.Fatal(err)
	}
	if err := w.confirmStartingState(); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	choice := strings.Index(text, "Do you want to update Node firmware with DFU?")
	bootloader := strings.Index(text, "recovery/bootloader mode")
	if w.o.FirmwareManifest != "/tmp/firmware.json" || choice < 0 || bootloader < choice {
		t.Fatalf("DFU choice did not precede bootloader starting state: %s", text)
	}
}

func TestDFUAutoChoiceStartsWithOffNormalUSB(t *testing.T) {
	w, _, _ := deviceFlowFixture(t)
	w.o.KeepFirmware = false
	w.o.FirmwareManifest = bundledFirmwareSelection
	w.c.nonInteractive = false
	w.c.input = bufio.NewReader(strings.NewReader("y\n"))
	var output bytes.Buffer
	w.c.out = &output
	if err := w.confirmStartingState(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Shut off the Node, then connect it by USB") || strings.Contains(output.String(), "recovery/bootloader mode") {
		t.Fatalf("wrong automatic DFU starting state: %s", output.String())
	}
}

func TestDFUIdentifiesHardwareBeforeRecoveryAndUpload(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	firmwareManifestFixture(t, w)
	if err := w.provisionNode(context.Background(), &receipt{Account: "42", Workspace: "7", Phase: "operator-configured"}); err != nil {
		t.Fatal(err)
	}
	events := strings.Join(flow.events, "\n")
	info := strings.Index(events, "device info --json")
	upload := strings.Index(events, " image upload ")
	stop := -1
	if info >= 0 {
		if offset := strings.Index(events[info:], "confirmed stopped"); offset >= 0 {
			stop = info + offset
		}
	}
	if info < 0 || stop < info || upload < stop {
		t.Fatalf("DFU began before hardware identification: %s", events)
	}
}

func TestDFURejectsHardwareMismatchBeforeUpload(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	firmwareManifestFixture(t, w)
	flow.node.Hardware = "HardwareFlavorPC04"
	err := w.provisionNode(context.Background(), &receipt{Account: "42", Workspace: "7", Phase: "operator-configured"})
	if err == nil || !strings.Contains(err.Error(), "hardware") {
		t.Fatalf("expected hardware mismatch, got %v", err)
	}
	if strings.Contains(strings.Join(flow.events, "\n"), " image upload ") {
		t.Fatal("uploaded firmware with mismatched hardware")
	}
}

func TestHardwareFlavorSelectionRejectsUnknownAndConflictingValues(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  string
	}{
		{"HardwareFlavorPC02", "pc02"},
		{"HardwareFlavorPC04", "pc04"},
	} {
		got, err := hardwareFlavorName(tc.input)
		if err != nil || got != tc.want || hardwareFlavorValue(got) != tc.input {
			t.Fatalf("hardware mapping %q: %q, %v", tc.input, got, err)
		}
	}
	if _, err := hardwareFlavorName("HardwareFlavorFalconV0"); err == nil {
		t.Fatal("accepted unsupported hardware")
	}
	if err := validateHardwareFlavor(deviceOptions{HardwareFlavor: "pc04"}); err != nil {
		t.Fatal(err)
	}
	if err := validateHardwareFlavor(deviceOptions{HardwareFlavor: "pc04", KeepFirmware: true}); err == nil {
		t.Fatal("accepted a hardware override without DFU")
	}
}

func TestDFUOnlyVerifiesFirmwareWithoutUSBLockOrProvisioning(t *testing.T) {
	w, flow, calls := deviceFlowFixture(t)
	firmwareManifestFixture(t, w)
	w.dfuOnly = true
	firmware, err := w.selectedNodeFirmware()
	if err != nil {
		t.Fatal(err)
	}
	if err := w.flashStartingFirmware(context.Background(), "42"); err != nil {
		t.Fatal(err)
	}
	if err := w.verifyDFUOnly(context.Background(), firmware); err != nil {
		t.Fatal(err)
	}
	events := strings.Join(flow.events, "\n")
	if up, info := strings.LastIndex(events, "--non-interactive up"), strings.LastIndex(events, "device info --json"); up < 0 || info < up {
		t.Fatalf("Node Info read preceded Beam restart: %s", events)
	}
	if strings.Contains(events, "device on") {
		t.Fatalf("standalone DFU used ineffective Beam power command: %s", events)
	}
	for _, event := range flow.events {
		if strings.Contains(event, "apply-usb-lock") {
			t.Fatal("standalone DFU applied USB lock")
		}
	}
	for _, call := range *calls {
		if call == "POST /api/device/provision" || call == "GET /api/device/provision-status" {
			t.Fatalf("standalone DFU used provisioning API: %s", call)
		}
	}
}

func TestDFUVerifyOnlyRequiresKnownNodeAndHardware(t *testing.T) {
	for _, args := range [][]string{{"--verify-only"}, {"--verify-only", "--serial", "NODE1"}, {"--verify-only", "--hardware-flavor", "pc02"}} {
		err := executeDFU(context.Background(), args, t.TempDir(), &console{out: io.Discard})
		if err == nil || !strings.Contains(err.Error(), "--verify-only requires --serial and --hardware-flavor") {
			t.Fatalf("missing verify-only safety flags %v: %v", args, err)
		}
	}
}

func TestDevicePreparationFailureStopsLaterSteps(t *testing.T) {
	for _, failure := range []string{"--firmware", "--network-firmware", "newtmgr reset", "stop confirmation", "DFU device", "device apply-usb-lock --serial NODE1", "wrong firmware readback", "lock not applied"} {
		t.Run(failure, func(t *testing.T) {
			w, flow, calls := deviceFlowFixture(t)
			firmwareManifestFixture(t, w)
			flow.fail = failure
			flow.wrongReadback = failure == "wrong firmware readback"
			saved := receipt{Account: "42", Workspace: "7", Phase: "operator-configured"}
			if err := w.provisionNode(context.Background(), &saved); err == nil {
				t.Fatal("expected failure")
			}
			for _, call := range *calls {
				if call == "POST /api/device/provision" {
					t.Fatal("provisioned after failed preparation")
				}
			}
			events := strings.Join(flow.events, "\n")
			if failure == "--firmware" && strings.Contains(events, " -n 3") {
				t.Fatal("network DFU after failed application DFU")
			}
			if (failure == "--firmware" || failure == "--network-firmware" || failure == "newtmgr reset" || failure == "stop confirmation") && strings.Contains(events, "device apply-usb-lock") {
				t.Fatal("USB lock after failed DFU/stop")
			}
			if (failure == "--firmware" || failure == "--network-firmware" || failure == "newtmgr reset") && !flow.stopped {
				t.Fatal("restarted Beam after failed DFU")
			}
			if saved.Serial != "" {
				t.Fatal("recorded failed Node as provisioned")
			}
		})
	}
}

func TestPreparedNodeSkipsDFUAndUSBLock(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	locked := true
	flow.node.USBLocked = &locked
	flow.node.Settings.Mode = "LineIn"
	flow.preset = false
	if err := w.prepareNode(context.Background(), "42"); err != nil {
		t.Fatal(err)
	}
	events := strings.Join(flow.events, "\n")
	for _, forbidden := range []string{"update-firmware", "apply-usb-lock", "--non-interactive down", "--non-interactive config"} {
		if strings.Contains(events, forbidden) {
			t.Fatal("unnecessary device mutation:", forbidden)
		}
	}
}

func TestMatchingFirmwareSkipsDFUButPreparesUSB(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	firmwareManifestFixture(t, w)
	flow.node.Firmware, flow.node.NetworkFirmware = "new-app", "new-net"
	if err := w.prepareNode(context.Background(), "42"); err != nil {
		t.Fatal(err)
	}
	events := strings.Join(flow.events, "\n")
	if strings.Contains(events, "update-firmware") || !strings.Contains(events, "apply-usb-lock") {
		t.Fatalf("incorrect skip: %s", events)
	}
}

func TestNonInteractiveNodeRequiresFirmwareChoice(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	w.o.KeepFirmware = false
	if err := w.prepareNode(context.Background(), "42"); err == nil || !strings.Contains(err.Error(), "--keep-firmware") {
		t.Fatalf("got %v", err)
	}
	if flow.stopped {
		t.Fatal("stopped before firmware choice")
	}
}

func TestFirmwareManifestRejectsWrongHardwareAndChecksum(t *testing.T) {
	w, _, _ := deviceFlowFixture(t)
	path := firmwareManifestFixture(t, w)
	if _, err := loadNodeFirmware(path, "HardwareFlavorPC01", w.o.State); err == nil {
		t.Fatal("accepted wrong hardware")
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "pc02-app_update.bin"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadNodeFirmware(path, "HardwareFlavorPC02", w.o.State); err == nil {
		t.Fatal("accepted wrong checksum")
	}
}

func TestUSBLockReadbackFromBeamReport(t *testing.T) {
	w, flow, _ := deviceFlowFixture(t)
	flow.node.USBLocked = nil
	for _, tc := range []struct {
		report        string
		valid, locked bool
	}{
		{"Serial | NODE1\nUSB Locked | true", true, true},
		{"Serial │ NODE1\nUSB Locked │ false", true, false},
		{"Serial NODE1\nUSB Locked: unknown", false, false},
		{"Serial NODE2\nUSB Locked true", false, false},
		{"Serial NODE1\nUSB Locked true false", false, false},
	} {
		w.output = func(context.Context, string, ...string) ([]byte, error) { return []byte(tc.report), nil }
		locked, err := w.nodeUSBLocked(context.Background(), flow.node)
		if (err == nil) != tc.valid || locked != tc.locked {
			t.Fatalf("report %q: locked=%v error=%v", tc.report, locked, err)
		}
	}
}

func TestWrongNodeAfterExplicitUSBConnectNeverProvisions(t *testing.T) {
	w, flow, calls := deviceFlowFixture(t)
	original := w.run
	w.run = func(ctx context.Context, command string, args ...string) error {
		if err := original(ctx, command, args...); err != nil {
			return err
		}
		if strings.Join(args, " ") == "--non-interactive up" {
			flow.node.Serial = "OTHER"
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := w.provisionNode(ctx, &receipt{Account: "42", Workspace: "7"}); err == nil {
		t.Fatal("accepted different Node")
	}
	for _, call := range *calls {
		if call == "POST /api/device/provision" {
			t.Fatal("provisioned wrong Node")
		}
	}
}
