package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

var ansiEscape = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)
var usbLockRow = regexp.MustCompile(`(?m)USB Locked[^a-zA-Z\n]*(true|false)[ \t│|]*$`)
var macDFUPortRow = regexp.MustCompile(`"IOCalloutDevice" = "(/dev/cu\.usbmodem[^"]+)"`)
var macNormalPortRow = regexp.MustCompile(`"IODialinDevice" = "(/dev/tty\.usbmodem[^"]+)"`)
var macNormalSerialRow = regexp.MustCompile(`"USB Serial Number" = "([A-Za-z0-9]+)"`)
var usbDeviceRow = regexp.MustCompile(`(?m)^\+-o `)
var errNormalUSBNotReady = errors.New("normal USB Node has not appeared")
var errWrongNode = errors.New("attached Node does not match the selected serial")

func (w *wizard) inspectSelectedNode(ctx context.Context) (attachedNode, error) {
	nodes, err := w.attachedNodes(ctx)
	if err != nil {
		return attachedNode{}, err
	}
	if len(nodes) == 1 && nodes[0].Serial != "" && w.o.Serial != "" && nodes[0].Serial != w.o.Serial {
		return attachedNode{}, fmt.Errorf("%w: expected %s, found %s", errWrongNode, w.o.Serial, nodes[0].Serial)
	}
	if len(nodes) != 1 || nodes[0].Serial == "" {
		return attachedNode{}, errors.New("expected only the selected Node; check its power, cable, and serial")
	}
	return nodes[0], nil
}

func (w *wizard) nodeUSBLocked(ctx context.Context, node attachedNode) (bool, error) {
	if node.USBLocked != nil {
		return *node.USBLocked, nil
	}
	report, err := w.output(ctx, w.o.Beam, "device", "info")
	if err != nil {
		return false, err
	}
	text := ansiEscape.ReplaceAllString(string(report), "")
	rows := usbLockRow.FindAllStringSubmatch(text, -1)
	if !strings.Contains(text, node.Serial) || len(rows) != 1 {
		return false, errors.New("cannot confirm USB lock from Beam's device report; use a Beam build that reports USB Locked")
	}
	return rows[0][1] == "true", nil
}

func (w *wizard) stopDeviceBeam(ctx context.Context) error {
	return w.task("Stopping Beam…", "Beam stopped; USB released", func() error {
		if err := w.run(ctx, w.o.Beam, "--non-interactive", "down"); err != nil {
			return err
		}
		wait := w.waitStopped
		if wait == nil {
			wait = func(ctx context.Context) error {
				return waitBeamStopped(ctx, w.api, 10*time.Second, 100*time.Millisecond)
			}
		}
		if err := wait(ctx); err != nil {
			return fmt.Errorf("could not confirm Beam stopped; no device update was started: %w", err)
		}
		w.beamPaused = true
		return nil
	})
}

func (w *wizard) beamAutoConnectDelay(ctx context.Context) (string, bool, error) {
	data, err := w.output(ctx, w.o.Beam, "config", "get", "device-auto-connect-delay")
	if err != nil {
		return "", false, err
	}
	value := strings.TrimSpace(ansiEscape.ReplaceAllString(string(data), ""))
	if value == "Property 'device-auto-connect-delay' not found" {
		return "", false, nil
	}
	if _, err := strconv.ParseUint(value, 10, 64); err != nil {
		return "", false, fmt.Errorf("cannot read Beam auto-connect delay: %q", value)
	}
	return value, true, nil
}

func (w *wizard) restoreBeamAutoConnect(ctx context.Context) error {
	return w.task("Restoring Beam auto-connect setting…", "Saved auto-connect setting restored for the next Beam start", func() error {
		var err error
		if w.autoConnectOriginal == nil {
			err = w.run(ctx, w.o.Beam, "--non-interactive", "config", "remove", "device-auto-connect-delay")
		} else if *w.autoConnectOriginal != "0" {
			err = w.run(ctx, w.o.Beam, "--non-interactive", "config", "set", "device-auto-connect-delay="+*w.autoConnectOriginal)
		}
		if err != nil {
			return err
		}
		current, present, err := w.beamAutoConnectDelay(ctx)
		if err != nil {
			return err
		}
		if w.autoConnectOriginal == nil && present || w.autoConnectOriginal != nil && (!present || current != *w.autoConnectOriginal) {
			return errors.New("Beam auto-connect setting did not return to its saved value")
		}
		w.autoConnectManaged = false
		return nil
	})
}

const maintainConnectionSetting = "maintain-device-connection"

var automaticDeviceSettings = []string{
	"device-auto-connect-delay",
	"disable-automatic-registration",
	"apply-workspace-settings-to-device",
	maintainConnectionSetting,
}

func (w *wizard) beamAutomaticConfig(ctx context.Context) (map[string]string, error) {
	if w.readBeamConfig != nil {
		return w.readBeamConfig(ctx)
	}
	data, err := exec.CommandContext(ctx, w.o.Beam, "config", "get").Output()
	if err != nil {
		return nil, fmt.Errorf("read Beam configuration: %w", err)
	}
	values := make(map[string]string)
	for _, line := range strings.Split(string(data), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(ansiEscape.ReplaceAllString(line, "")), "=")
		if !ok {
			continue
		}
		for _, wanted := range automaticDeviceSettings {
			if key == wanted {
				values[key] = strings.TrimSpace(value)
			}
		}
	}
	return values, nil
}

func (w *wizard) disableBeamAutomaticActions(ctx context.Context) error {
	return w.task("Disabling automatic Node actions…", "Beam auto-connect, auto-registration, and automatic settings disabled", func() error {
		values, err := w.beamAutomaticConfig(ctx)
		if err != nil {
			return err
		}
		if value, present := values[automaticDeviceSettings[0]]; present {
			if _, err := strconv.ParseUint(value, 10, 64); err != nil {
				return fmt.Errorf("cannot read Beam auto-connect delay: %q", value)
			}
			w.autoConnectOriginal = &value
		}
		if value, present := values[automaticDeviceSettings[1]]; present {
			if value != "true" && value != "false" {
				return fmt.Errorf("cannot read Beam automatic registration setting: %q", value)
			}
			w.autoRegisterOriginal = &value
		}
		if value, present := values[automaticDeviceSettings[2]]; present {
			if value != "true" && value != "false" {
				return fmt.Errorf("cannot read Beam automatic settings option: %q", value)
			}
			w.autoSettingsOriginal = &value
		}
		w.autoMaintainOriginal = values[maintainConnectionSetting]
		w.autoConnectManaged = true
		w.autoRegisterManaged = true
		w.autoSettingsManaged = true
		if err := w.run(ctx, w.o.Beam, "--non-interactive", "config", "set",
			"device-auto-connect-delay=0",
			"disable-automatic-registration=true",
			"apply-workspace-settings-to-device=false"); err != nil {
			return err
		}
		current, err := w.beamAutomaticConfig(ctx)
		if err != nil {
			return err
		}
		if current[automaticDeviceSettings[0]] != "0" || current[automaticDeviceSettings[1]] != "true" || current[automaticDeviceSettings[2]] != "false" {
			return errors.New("Beam did not save disabled automatic Node settings")
		}
		return nil
	})
}

func (w *wizard) enableBeamAutomaticActions(ctx context.Context, account string) error {
	return w.task("Enabling automatic Node actions…", "Continuous reconnect, auto-registration, and workspace settings enabled", func() (err error) {
		defer func() {
			if err == nil || w.autoMaintainOriginal == "true" {
				return
			}
			restoreCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			args := []string{"remove", maintainConnectionSetting}
			if w.autoMaintainOriginal != "" {
				args = []string{"set", maintainConnectionSetting + "=" + w.autoMaintainOriginal}
			}
			if restoreErr := w.run(restoreCtx, w.o.Beam, append([]string{"--non-interactive", "config"}, args...)...); restoreErr != nil {
				err = errors.Join(err, fmt.Errorf("restore Beam continuous reconnect: %w", restoreErr))
				return
			}
			current, restoreErr := w.beamAutomaticConfig(restoreCtx)
			if restoreErr != nil {
				err = errors.Join(err, fmt.Errorf("verify restored Beam continuous reconnect: %w", restoreErr))
			} else if current[maintainConnectionSetting] != w.autoMaintainOriginal {
				err = errors.Join(err, errors.New("Beam continuous reconnect did not return to its saved value"))
			}
		}()
		if err := w.run(ctx, w.o.Beam, "--non-interactive", "config", "set",
			"device-auto-connect-delay=5000",
			"disable-automatic-registration=false",
			"apply-workspace-settings-to-device=true",
			maintainConnectionSetting+"=true"); err != nil {
			return err
		}
		current, err := w.beamAutomaticConfig(ctx)
		if err != nil {
			return err
		}
		if current[automaticDeviceSettings[0]] != "5000" || current[automaticDeviceSettings[1]] != "false" || current[automaticDeviceSettings[2]] != "true" || current[maintainConnectionSetting] != "true" {
			return errors.New("Beam did not enable automatic Node settings")
		}
		if err := w.stopDeviceBeam(ctx); err != nil {
			return err
		}
		if err := w.startDeviceBeam(ctx, account); err != nil {
			return err
		}
		w.autoConnectManaged = false
		w.autoRegisterManaged = false
		w.autoSettingsManaged = false
		return nil
	})
}

func (w *wizard) beamAutoRegistration(ctx context.Context) (string, bool, error) {
	data, err := w.output(ctx, w.o.Beam, "config", "get", "disable-automatic-registration")
	if err != nil {
		return "", false, err
	}
	value := strings.TrimSpace(ansiEscape.ReplaceAllString(string(data), ""))
	if value == "Property 'disable-automatic-registration' not found" {
		return "", false, nil
	}
	if value != "true" && value != "false" {
		return "", false, fmt.Errorf("cannot read Beam automatic registration setting: %q", value)
	}
	return value, true, nil
}

func (w *wizard) restoreBeamAutoRegistration(ctx context.Context) error {
	return w.task("Restoring Beam auto-registration setting…", "Saved auto-registration setting restored for the next Beam start", func() error {
		var err error
		if w.autoRegisterOriginal == nil {
			err = w.run(ctx, w.o.Beam, "--non-interactive", "config", "remove", "disable-automatic-registration")
		} else if *w.autoRegisterOriginal != "true" {
			err = w.run(ctx, w.o.Beam, "--non-interactive", "config", "set", "disable-automatic-registration="+*w.autoRegisterOriginal)
		}
		if err != nil {
			return err
		}
		current, present, err := w.beamAutoRegistration(ctx)
		if err != nil {
			return err
		}
		if w.autoRegisterOriginal == nil && present || w.autoRegisterOriginal != nil && (!present || current != *w.autoRegisterOriginal) {
			return errors.New("Beam auto-registration setting did not return to its saved value")
		}
		w.autoRegisterManaged = false
		return nil
	})
}

func (w *wizard) beamAutoSettings(ctx context.Context) (string, bool, error) {
	data, err := w.output(ctx, w.o.Beam, "config", "get", "apply-workspace-settings-to-device")
	if err != nil {
		return "", false, err
	}
	value := strings.TrimSpace(ansiEscape.ReplaceAllString(string(data), ""))
	if value == "Property 'apply-workspace-settings-to-device' not found" {
		return "", false, nil
	}
	if value != "true" && value != "false" {
		return "", false, fmt.Errorf("cannot read Beam automatic settings option: %q", value)
	}
	return value, true, nil
}

func (w *wizard) requireManualBeamSettings(ctx context.Context) error {
	help, err := w.output(ctx, w.o.Beam, "--help")
	if err != nil {
		return err
	}
	if !strings.Contains(string(help), "--no-apply-workspace-settings-to-device") {
		return errors.New("this Beam build lacks automatic workspace settings controls; install the Beam build bundled with the wizard")
	}
	return nil
}

func (w *wizard) enableBeamAutoSettingsForProvision(ctx context.Context) error {
	return w.task("Enabling workspace settings for provisioning…", "Workspace settings enabled for final apply", func() error {
		if err := w.run(ctx, w.o.Beam, "--non-interactive", "config", "set", "apply-workspace-settings-to-device=true"); err != nil {
			return err
		}
		value, present, err := w.beamAutoSettings(ctx)
		if err != nil {
			return err
		}
		if !present || value != "true" {
			return errors.New("Beam did not save enabled workspace settings")
		}
		return nil
	})
}

func (w *wizard) restoreBeamAutoSettings(ctx context.Context) error {
	return w.task("Restoring Beam automatic settings…", "Saved automatic settings restored for the next Beam start", func() error {
		var err error
		if w.autoSettingsOriginal == nil {
			err = w.run(ctx, w.o.Beam, "--non-interactive", "config", "remove", "apply-workspace-settings-to-device")
		} else if *w.autoSettingsOriginal != "false" {
			err = w.run(ctx, w.o.Beam, "--non-interactive", "config", "set", "apply-workspace-settings-to-device="+*w.autoSettingsOriginal)
		}
		if err != nil {
			return err
		}
		current, present, err := w.beamAutoSettings(ctx)
		if err != nil {
			return err
		}
		if w.autoSettingsOriginal == nil && present || w.autoSettingsOriginal != nil && (!present || current != *w.autoSettingsOriginal) {
			return errors.New("Beam automatic settings option did not return to its saved value")
		}
		w.autoSettingsManaged = false
		return nil
	})
}

func (w *wizard) startDeviceBeam(ctx context.Context, account string) error {
	return w.task("Checking Beam readiness…", "Beam ready", func() error {

		probe, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := w.assertContext(probe, account)
		cancel()
		if err != nil || w.beamPaused {
			if err := w.run(ctx, w.o.Beam, "--non-interactive", "up"); err != nil {
				return err
			}
		}
		if err := w.waitContext(ctx, account); err != nil {
			return err
		}
		w.beamPaused = false
		return w.api.checkWebhook(ctx, w.o.Port)
	})
}

func (w *wizard) waitSelectedNode(ctx context.Context) (attachedNode, error) {
	ready, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	var node attachedNode
	var last error
	err := w.task("Reading Node firmware and hardware…", "Node details ready", func() error {
		return waitFor(ready, time.Second, func() (bool, error) {
			node, last = w.inspectSelectedNode(ready)
			if errors.Is(last, errWrongNode) {
				return false, last
			}
			if last == nil && (node.Hardware == "" || node.Firmware == "" || node.NetworkFirmware == "") {
				last = errors.New("USB port is present, but the Node has not answered firmware and hardware requests")
			}
			return last == nil, nil
		})
	})
	if err != nil {
		return node, fmt.Errorf("Node did not provide live details; check power and USB connection: %v: %w", last, err)
	}
	return node, nil
}

func soleDFUDevice(serial string) error {
	_, err := soleDFUPort(serial)
	return err
}

func soleDFUPort(serial string) (string, error) {
	_, err := newtmgrPath()
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "darwin" {
		report, err := exec.Command("ioreg", "-r", "-c", "IOUSBHostDevice", "-l", "-w", "0").Output()
		if err != nil {
			return "", fmt.Errorf("could not inspect macOS USB devices: %w", err)
		}
		port, err := macRecoveryPort(string(report))
		if err != nil {
			return "", err
		}
		if _, err := os.Stat(port); err != nil {
			return "", fmt.Errorf("Somewear recovery port %s is unavailable: %w", port, err)
		}
		return port, nil
	}
	if runtime.GOOS != "linux" {
		return "", errors.New("automatic DFU requires Linux or macOS")
	}
	paths, err := filepath.Glob("/dev/serial/by-id/usb-Somewear*")
	if err != nil {
		return "", err
	}
	if len(paths) != 1 || !strings.Contains(strings.ToLower(filepath.Base(paths[0])), "recovery") {
		return "", errors.New("DFU requires exactly one Somewear Node in USB recovery mode")
	}
	return filepath.EvalSymlinks(paths[0])
}

func newtmgrPath() (string, error) {
	if wizardPath, err := os.Executable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(wizardPath); err == nil {
			bundled := filepath.Join(filepath.Dir(resolved), "bundle", "dependencies", "newtmgr-"+runtime.GOOS+"-"+runtime.GOARCH)
			if executable(bundled) == nil {
				return bundled, nil
			}
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	for _, path := range []string{filepath.Join(home, "bin", "newtmgr"), filepath.Join(home, ".local", "bin", "newtmgr"), "/usr/local/bin/newtmgr"} {
		if executable(path) == nil {
			return path, nil
		}
	}
	return "", errors.New("DFU requires newtmgr in ~/bin or /usr/local/bin")
}

func (w *wizard) selectedNewtmgr() (string, error) {
	if w.newtmgrBinary != "" {
		return w.newtmgrBinary, nil
	}
	return newtmgrPath()
}

func (w *wizard) selectedDFUPort() (string, error) {
	if w.checkDFUDevice != nil {
		return w.dfuPort, w.checkDFUDevice(w.o.Serial)
	}
	return soleDFUPort(w.o.Serial)
}

func macRecoveryPort(report string) (string, error) {
	somewear := 0
	var recovery string
	for _, device := range usbDeviceRow.Split(report, -1) {
		if !strings.Contains(device, `"kUSBVendorString" = "Somewear"`) {
			continue
		}
		somewear++
		if strings.Contains(device, `"kUSBProductString" = "SWL-2 (recovery)"`) {
			ports := macDFUPortRow.FindAllStringSubmatch(device, -1)
			if len(ports) == 1 {
				recovery = ports[0][1]
			}
		}
	}
	if somewear != 1 || recovery == "" {
		return "", errors.New("DFU requires exactly one Somewear Node in USB recovery mode with one serial port")
	}
	return recovery, nil
}

func macNormalUSBPort(report, expected string) (string, string, error) {
	somewear := 0
	var serial, port string
	for _, device := range usbDeviceRow.Split(report, -1) {
		if !strings.Contains(device, `"kUSBVendorString" = "Somewear"`) {
			continue
		}
		somewear++
		if strings.Contains(device, `"kUSBProductString" = "SWL-2 (recovery)"`) {
			continue
		}
		if !strings.Contains(device, `"kUSBProductString" = "SWL-2"`) {
			continue
		}
		serialRow := macNormalSerialRow.FindStringSubmatch(device)
		portRow := macNormalPortRow.FindStringSubmatch(device)
		if serialRow == nil || portRow == nil {
			continue
		}
		serial, port = serialRow[1], portRow[1]
	}
	if somewear > 1 {
		return "", "", errors.New("attach exactly one Somewear Node for DFU and USB lock")
	}
	if serial == "" || port == "" {
		return "", "", errNormalUSBNotReady
	}
	if expected != "" && serial != expected {
		return "", "", fmt.Errorf("the only attached Node is %s, expected %s", serial, expected)
	}
	return serial, port, nil
}

func waitNormalUSBPort(ctx context.Context, expected string) (string, string, error) {
	ready, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var serial, port string
	if err := waitFor(ready, time.Second, func() (bool, error) {
		var err error
		switch runtime.GOOS {
		case "darwin":
			var report []byte
			report, err = exec.CommandContext(ready, "ioreg", "-r", "-c", "IOUSBHostDevice", "-l", "-w", "0").Output()
			if err == nil {
				serial, port, err = macNormalUSBPort(string(report), expected)
			}
		case "linux":
			serial, port, err = linuxNormalUSBPort(expected)
		default:
			return false, errors.New("automatic DFU recovery requires Linux or macOS")
		}
		if errors.Is(err, errNormalUSBNotReady) {
			return false, nil
		}
		return err == nil, err
	}); err != nil {
		return "", "", fmt.Errorf("Node did not return in normal USB mode after DFU: %w", err)
	}
	return serial, port, nil
}

func linuxNormalUSBPort(expected string) (string, string, error) {
	paths, err := filepath.Glob("/dev/serial/by-id/usb-Somewear*")
	if err != nil {
		return "", "", err
	}
	if len(paths) == 0 {
		return "", "", errNormalUSBNotReady
	}
	if len(paths) != 1 {
		return "", "", errors.New("attach exactly one Somewear Node for DFU and USB lock")
	}
	if strings.Contains(strings.ToLower(filepath.Base(paths[0])), "recovery") {
		return "", "", errNormalUSBNotReady
	}
	report, err := exec.Command("udevadm", "info", "--query=property", "--name", paths[0]).Output()
	if err != nil {
		return "", "", fmt.Errorf("could not read Node USB serial: %w", err)
	}
	var serial string
	for _, line := range strings.Split(string(report), "\n") {
		if strings.HasPrefix(line, "ID_SERIAL_SHORT=") {
			serial = strings.TrimPrefix(line, "ID_SERIAL_SHORT=")
			break
		}
	}
	if serial == "" {
		return "", "", errors.New("normal USB Node did not report a serial")
	}
	if expected != "" && serial != expected {
		return "", "", fmt.Errorf("the only attached Node is %s, expected %s", serial, expected)
	}
	port, err := filepath.EvalSymlinks(paths[0])
	return serial, port, err
}

func (w *wizard) selectedNormalUSBPort(ctx context.Context) (string, string, error) {
	if w.normalUSBPort != nil {
		return w.normalUSBPort(ctx, w.o.Serial)
	}
	return waitNormalUSBPort(ctx, w.o.Serial)
}

func (w *wizard) lockNodeBeforeBeam(ctx context.Context) error {
	if !w.beamPaused {
		return errors.New("Beam must be stopped before USB lock")
	}
	serial, port, err := w.selectedNormalUSBPort(ctx)
	if err != nil {
		return err
	}
	if w.o.Serial != "" && serial != w.o.Serial {
		return fmt.Errorf("attached Node %s differs from selected serial %s", serial, w.o.Serial)
	}
	w.o.Serial = serial
	w.o.USBPort = port
	if w.resumeNode != nil && w.resumeNode.Phase == "usb-lock-requested" {
		w.lockedBeforeBeam = true
		w.emit("USB lock was requested in the prior run; skipping a repeated reboot")
		return nil
	}
	if err := w.c.confirm("Apply USB lock to Node "+serial+" before Beam starts? It will reboot.", w.o.Yes); err != nil {
		return err
	}
	if err := w.task("Applying USB lock while Beam is down…", "USB lock requested", func() error {
		return w.run(ctx, w.o.Beam, "device", "apply-usb-lock", "--serial", serial)
	}); err != nil {
		return err
	}
	if err := w.task("Waiting for USB lock reboot…", "USB lock reboot settled", func() error {
		if w.waitUSBLock != nil {
			return w.waitUSBLock(ctx)
		}
		timer := time.NewTimer(8 * time.Second)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
		returnedSerial, returnedPort, err := w.selectedNormalUSBPort(ctx)
		if err != nil {
			return fmt.Errorf("Node did not return on normal USB after lock: %w", err)
		}
		if returnedSerial != serial {
			return fmt.Errorf("USB Node changed after lock: expected %s, found %s", serial, returnedSerial)
		}
		w.o.USBPort = returnedPort
		return nil
	}); err != nil {
		return err
	}
	w.lockedBeforeBeam = true
	if w.resumeNode != nil && w.resumeNode.Phase == "dfu-complete" {
		progress := *w.resumeNode
		progress.Phase = "usb-lock-requested"
		if err := writeJSON(filepath.Join(w.o.State, "node-progress.json"), progress); err != nil {
			return err
		}
		w.resumeNode = &progress
	}
	return nil
}

func (w *wizard) flashStartingFirmware(ctx context.Context, account string) error {
	if w.o.FirmwareManifest == "" {
		return nil
	}
	firmware, err := w.selectedNodeFirmware()
	if err != nil {
		return err
	}
	lines := []string{"Manifest hardware: " + firmware.Hardware, "Application target: " + firmware.Application.Version}
	if firmware.Network.File != "" {
		lines = append(lines, "Network target: "+firmware.Network.Version)
	}
	if w.o.Serial != "" {
		lines = append([]string{"Expected Node: " + w.o.Serial}, lines...)
	}
	printSection(w.c.out, "Firmware update", lines...)
	if err := w.c.confirm("Flash the listed firmware to the only attached Somewear Node in recovery mode?", w.o.Yes); err != nil {
		return err
	}
	port, err := w.selectedDFUPort()
	if err != nil {
		return err
	}
	newtmgr, err := w.selectedNewtmgr()
	if err != nil {
		return err
	}
	if !w.beamPaused {
		if err := w.stopDeviceBeam(ctx); err != nil {
			return err
		}
	}
	updates := []struct {
		name    string
		image   firmwareImage
		network bool
	}{{"Application", firmware.Application, false}}
	if firmware.Network.File != "" {
		updates = append(updates, struct {
			name    string
			image   firmwareImage
			network bool
		}{"Network", firmware.Network, true})
	}
	for _, update := range updates {
		if err := update.image.verify(); err != nil {
			return err
		}
		args := []string{"--conntype", "serial", "--connstring", port + ",mtu=4096", "image", "upload", update.image.path}
		if update.network {
			args = append(args, "-n", "3")
		}
		var output []byte
		err = w.task("Updating "+update.name+" firmware…", update.name+" firmware updated", func() error {
			var commandErr error
			output, commandErr = w.output(ctx, newtmgr, args...)
			return commandErr
		})
		if err != nil {
			return fmt.Errorf("%s DFU failed (log: %s): %w", update.name, w.saveDFULog(update.name, output), err)
		}
		if _, err := w.writeDFULog(update.name, output); err != nil {
			return err
		}
	}
	if firmware.Network.File != "" {
		if err := w.task("Waiting for network image to settle…", "Network image ready to reboot", func() error {
			if w.waitNetworkDFU != nil {
				return w.waitNetworkDFU(ctx)
			}
			timer := time.NewTimer(20 * time.Second)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-timer.C:
				return nil
			}
		}); err != nil {
			return err
		}
	}
	var resetOutput []byte
	if err := w.task("Resetting Node after firmware uploads…", "Node reset requested", func() error {
		var commandErr error
		resetOutput, commandErr = w.output(ctx, newtmgr, "--conntype", "serial", "--connstring", port, "reset")
		return commandErr
	}); err != nil {
		return fmt.Errorf("DFU uploads completed, but Node reset failed (log: %s): %w", w.saveDFULog("reset", resetOutput), err)
	}
	if _, err := w.writeDFULog("reset", resetOutput); err != nil {
		return err
	}
	serial, normalPort, err := w.selectedNormalUSBPort(ctx)
	if err != nil {
		return err
	}
	w.o.Serial = serial
	w.o.USBPort = normalPort
	if w.dfuOnly {
		w.firmwareUpdated = true
		return nil
	}
	if err := w.saveNodeProgress(account, firmware, "dfu-complete"); err != nil {
		return err
	}
	if !w.c.nonInteractive {
		printSection(w.c.out, "After DFU", "Shut off the Node now and keep USB connected. Leave it off until the wizard asks you to turn it on.")
		if err := w.c.confirm("Confirm the Node is off and connected by USB", false); err != nil {
			return err
		}
	}
	if err := w.task("Requesting USB lock before Beam starts…", "USB lock requested", func() error {
		return w.run(ctx, w.o.Beam, "device", "apply-usb-lock", "--serial", w.o.Serial)
	}); err != nil {
		return fmt.Errorf("firmware updated, but USB lock failed before Beam restart: %w", err)
	}
	if err := w.task("Waiting for USB lock reboot…", "USB lock reboot settled", func() error {
		if w.waitUSBLock != nil {
			return w.waitUSBLock(ctx)
		}
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}); err != nil {
		return err
	}
	w.firmwareUpdated = true
	if err := w.saveNodeProgress(account, firmware, "usb-lock-requested"); err != nil {
		return err
	}
	return nil
}

func (w *wizard) selectedNodeFirmware() (*nodeFirmware, error) {
	if w.dfuHardware == "" {
		return nil, errors.New("Node hardware must be identified before DFU")
	}
	manifest := w.o.FirmwareManifest
	if manifest == bundledFirmwareSelection {
		root, err := w.firmwareRootPath()
		if err != nil {
			return nil, err
		}
		manifest, err = bundledFirmwareManifest(root, w.dfuHardware)
		if err != nil {
			return nil, err
		}
	}
	manifest, err := filepath.Abs(manifest)
	if err != nil {
		return nil, err
	}
	firmware, err := loadNodeFirmware(manifest, hardwareFlavorValue(w.dfuHardware), w.o.State)
	if err != nil {
		return nil, fmt.Errorf("firmware manifest is invalid: %w", err)
	}
	w.o.FirmwareManifest = manifest
	return firmware, nil
}

func (w *wizard) prepareNode(ctx context.Context, account string) error {
	if !w.o.KeepFirmware && w.o.FirmwareManifest == "" {
		return errors.New("Node preparation requires --firmware-manifest or --keep-firmware")
	}
	if err := w.step(1, 9, "Inspect Node"); err != nil {
		return err
	}
	node, err := w.inspectSelectedNode(ctx)
	if err != nil {
		return err
	}
	if node.Hardware == "" || node.Firmware == "" || node.NetworkFirmware == "" {
		return errors.New("Node did not report hardware and both firmware versions; wait for discovery and retry")
	}
	if w.firmwareUpdated && node.Hardware != hardwareFlavorValue(w.dfuHardware) {
		return errors.New("Node hardware differs from the flavor selected before DFU")
	}
	selectedHardware := node.Hardware
	printStatus(w.c.out, "Serial: "+node.Serial)
	printStatus(w.c.out, "Hardware: "+node.Hardware)
	printStatus(w.c.out, "Application: "+node.Firmware)
	printStatus(w.c.out, "Network: "+node.NetworkFirmware)
	port := w.o.USBPort
	if node.ConnectedUSBPort != nil && node.ConnectedUSBPort.Path != "" {
		if port != "" && port != node.ConnectedUSBPort.Path {
			return errors.New("--usb-port differs from the selected Node's command port")
		}
		port = node.ConnectedUSBPort.Path
	}
	if port == "" {
		port, err = w.c.ask("Node USB command port (--usb-port)")
		if err != nil {
			return err
		}
	}
	if !filepath.IsAbs(port) || strings.ContainsAny(port, "\r\n") {
		return errors.New("USB command port must be an absolute device path")
	}
	w.o.USBPort = port
	var firmware *nodeFirmware
	if w.o.FirmwareManifest != "" {
		w.o.FirmwareManifest, err = filepath.Abs(w.o.FirmwareManifest)
		if err != nil {
			return err
		}
		firmware, err = loadNodeFirmware(w.o.FirmwareManifest, node.Hardware, w.o.State)
		if err != nil {
			return err
		}
	}
	if err := w.step(2, 9, "Configure USB connection"); err != nil {
		return err
	}
	printStatus(w.c.out, "USB port: "+port)
	if w.autoConnectManaged {
		w.emit("Beam auto-connect paused; using the selected USB port explicitly")
	} else {
		help, helpErr := w.output(ctx, w.o.Beam, "config", "reset-defaults", "--help")
		if helpErr == nil && containsFlag(help, "--usb-port") && containsFlag(help, "--restart-beam") && containsFlag(help, "--type") {
			if err := w.run(ctx, w.o.Beam, "--non-interactive", "config", "reset-defaults", "--type", "grid", "--usb-port", port, "--restart-beam"); err != nil {
				return err
			}
		} else {
			w.emit("Grid preset unavailable in this Beam build; using an explicit USB connection")
		}
	}
	if err := w.waitContext(ctx, account); err != nil {
		return err
	}
	if err := w.api.checkWebhook(ctx, w.o.Port); err != nil {
		return err
	}
	node, err = w.waitSelectedNode(ctx)
	if err != nil {
		return err
	}
	if err := w.assertContext(ctx, account); err != nil {
		return err
	}
	if node.Hardware != selectedHardware {
		return errors.New("Node hardware changed after host configuration; preparation stopped")
	}
	if err := w.step(3, 9, "Firmware"); err != nil {
		return err
	}
	if firmware != nil && (node.Firmware != firmware.Application.Version || firmware.Network.File != "" && node.NetworkFirmware != firmware.Network.Version) {
		return errors.New("firmware readback differs from the selected release; provisioning stopped")
	}
	if w.firmwareUpdated {
		w.emit("Firmware updated and verified")
	} else {
		w.emit("Keeping installed firmware")
	}
	if node.Hardware != selectedHardware {
		return errors.New("Node hardware changed after firmware update; USB preparation stopped")
	}
	prepared := node
	w.preparedNode = &prepared
	if err := w.step(4, 9, "Check USB lock"); err != nil {
		return err
	}
	node, err = w.inspectSelectedNode(ctx)
	if err != nil {
		return err
	}
	locked, err := w.nodeUSBLocked(ctx, node)
	if err != nil {
		return err
	}
	if !locked || node.Settings.Mode != "LineIn" {
		if w.lockedBeforeBeam || w.firmwareUpdated {
			return errors.New("USB lock was requested before Beam started but not confirmed; stop and inspect the Node before retrying")
		}
		if err := w.c.confirm("Apply USB lock to the selected Node? It will reboot.", w.o.Yes); err != nil {
			return err
		}
		if err := w.stopDeviceBeam(ctx); err != nil {
			return err
		}
		if err := w.task("Applying USB lock…", "USB lock applied", func() error { return w.run(ctx, w.o.Beam, "device", "apply-usb-lock", "--serial", w.o.Serial) }); err != nil {
			return err
		}
	} else {
		w.emit("Already locked in USB mode; no reboot needed")
	}
	if err := w.step(5, 9, "Restart Beam"); err != nil {
		return err
	}
	if err := w.startDeviceBeam(ctx, account); err != nil {
		return err
	}
	if err := w.step(6, 9, "Connect USB"); err != nil {
		return err
	}
	if err := w.assertNode(ctx); err != nil {
		if err := w.task("Connecting Node over USB…", "USB connection requested", func() error {
			if err := w.run(ctx, w.o.Beam, "device", "connect", "--usb", port); err != nil {
				var network networkState
				if probeErr := w.api.request(ctx, "GET", "/api/device/network", nil, &network); probeErr == nil && network.ConnectionState == "Connected" && network.Serial == w.o.Serial {
					return nil
				}
				return err
			}
			return nil
		}); err != nil {
			return err
		}
	}
	rediscovered, err := w.waitSelectedNode(ctx)
	if err != nil {
		return err
	}
	if rediscovered.ConnectedUSBPort != nil && rediscovered.ConnectedUSBPort.Path != "" {
		port = rediscovered.ConnectedUSBPort.Path
	}
	if err := w.step(7, 9, "Power on and verify Node"); err != nil {
		return err
	}
	if err := w.assertNode(ctx); err == nil {
		w.emit("Node already powered on and answering over USB")
	} else {
		if !w.c.nonInteractive {
			printSection(w.c.out, "Power on Node", "Use the Node power button to turn it on if it is off. Keep USB connected. The wizard will check the live USB response after you continue.")
			if err := w.c.confirm("Continue with live Node power check", false); err != nil {
				return err
			}
		}
		if err := w.task("Waiting for powered-on Node over USB…", "Node powered on and answering over USB", func() error {
			return w.waitPoweredNode(ctx, port, 45*time.Second)
		}); err != nil {
			return err
		}
	}
	if err := w.verifyPreparedNode(ctx); err != nil {
		return err
	}
	return w.assertContext(ctx, account)
}

func (w *wizard) waitPoweredNode(ctx context.Context, port string, timeout time.Duration) error {
	ready, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var last error
	var lastConnect time.Time
	err := waitFor(ready, time.Second, func() (bool, error) {
		last = w.assertNode(ready)
		if last == nil {
			return true, nil
		}
		var network networkState
		if err := w.api.request(ready, "GET", "/api/device/network", nil, &network); err == nil && network.ConnectionState != "Connected" && time.Since(lastConnect) >= 3*time.Second {
			lastConnect = time.Now()
			if err := w.run(ready, w.o.Beam, "device", "connect", "--usb", port); err != nil {
				last = fmt.Errorf("USB reconnect failed: %w", err)
			}
		}
		return false, nil
	})
	if err != nil {
		return fmt.Errorf("%v: %w", last, err)
	}
	return nil
}

func (w *wizard) verifyPreparedNode(ctx context.Context) error {
	node, err := w.inspectSelectedNode(ctx)
	if err != nil {
		return err
	}
	locked, err := w.nodeUSBLocked(ctx, node)
	if err != nil {
		return err
	}
	if w.preparedNode != nil && (node.Hardware != w.preparedNode.Hardware || node.Firmware != w.preparedNode.Firmware || node.NetworkFirmware != w.preparedNode.NetworkFirmware) {
		return errors.New("Node hardware or firmware changed during preparation; provisioning stopped")
	}
	if !locked || node.Settings.Mode != "LineIn" {
		return errors.New("Node has not confirmed USB lock and USB mode; provisioning stopped")
	}
	return nil
}
