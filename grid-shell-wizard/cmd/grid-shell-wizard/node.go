package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type attachedNode struct {
	Serial           string `json:"serial"`
	Firmware         string `json:"firmwareVersion"`
	Hardware         string `json:"hardwareFlavor"`
	NetworkFirmware  string `json:"networkFirmwareVersion"`
	USBLocked        *bool  `json:"usbLocked"`
	ConnectedUSBPort *struct {
		Path string `json:"systemPortPath"`
	} `json:"connectedUsbPort"`
	Settings struct {
		Mode string `json:"connectionMode"`
	} `json:"settings"`
}

var accountIDRow = regexp.MustCompile(`(?m)Account Id[^0-9\n]*([0-9]+)[ \t│|]*$`)

func (w *wizard) attachedNodes(ctx context.Context) ([]attachedNode, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	data, err := w.output(ctx, w.o.Beam, "device", "info", "--json")
	if err != nil {
		return nil, err
	}
	var nodes []attachedNode
	if err := json.Unmarshal(data, &nodes); err != nil {
		return nil, fmt.Errorf("Beam device info is not JSON: %w", err)
	}
	return nodes, nil
}
func (w *wizard) selectNode(ctx context.Context) (string, error) {
	devices, err := w.attachedNodes(ctx)
	if err != nil {
		return "", err
	}
	if len(devices) != 1 || devices[0].Serial == "" {
		return "", errors.New("attach exactly one powered-on Node with a USB data cable to provision radio; the shell does not require it")
	}
	node := devices[0]
	if w.o.Serial != "" && node.Serial != w.o.Serial {
		return "", errors.New("attached Node does not match --serial")
	}
	return node.Serial, nil
}
func (w *wizard) assertNode(ctx context.Context) error {
	var network networkState
	if err := w.api.request(ctx, "GET", "/api/device/network", nil, &network); err != nil {
		return err
	}
	if network.Serial != w.o.Serial || network.ConnectionState != "Connected" {
		return errors.New("the selected Node is not the daemon-connected Node; check power/cable and connect it in Beam")
	}
	var response struct {
		Results []struct {
			Success  bool   `json:"success"`
			Serial   string `json:"deviceSerial"`
			Settings struct {
				Mode string `json:"connectionMode"`
			} `json:"settings"`
		} `json:"results"`
	}
	if err := w.api.request(ctx, "GET", "/api/device/daemon-settings", nil, &response); err != nil {
		return err
	}
	if len(response.Results) != 1 || !response.Results[0].Success || response.Results[0].Serial != w.o.Serial || response.Results[0].Settings.Mode != "LineIn" {
		return errors.New("could not read USB settings from the selected powered-on Node")
	}
	var power struct {
		PowerStatus string `json:"powerStatus"`
	}
	if err := w.api.request(ctx, "GET", "/api/device/provision-status", nil, &power); err != nil {
		if !missingProvisionStatus(err) {
			return err
		}
		return w.verifyLegacyLiveNode(ctx)
	}
	if power.PowerStatus != "PowerStatusOn" {
		return fmt.Errorf("the Node is not powered on (reported %s)", power.PowerStatus)
	}
	return nil
}

func (w *wizard) verifyLegacyLiveNode(ctx context.Context) error {
	node, err := w.inspectSelectedNode(ctx)
	if err != nil {
		return err
	}
	if node.Serial != w.o.Serial || node.ConnectedUSBPort == nil || node.ConnectedUSBPort.Path == "" || node.Hardware == "" || node.Firmware == "" {
		return errors.New("Node did not answer a live USB Info request")
	}
	return nil
}

func (w *wizard) optionalNode(ctx context.Context, saved *receipt) error {
	if w.o.SkipNode {
		w.emit("Skipped (--skip-node).")
		return nil
	}
	if w.o.ProvisionNode || w.o.Serial != "" {
		return w.provisionNode(ctx, saved)
	}
	nodes, err := w.attachedNodes(ctx)
	if err != nil {
		w.emit("Could not check for a Node. Continuing without radio.")
		return nil
	}
	if len(nodes) == 0 {
		w.emit("No Node attached. Continuing without radio.")
		return nil
	}
	if len(nodes) != 1 || nodes[0].Serial == "" {
		w.emit("Multiple or unidentified Nodes found. Attach one Node to provision radio.")
		return nil
	}
	if w.c.nonInteractive {
		w.emit("Skipped. To provision in non-interactive mode, use --provision-node --serial NODE_SERIAL.")
		return nil
	}
	provision, err := w.c.yesNo("Set up Node "+nodes[0].Serial+" for radio?", false)
	if err != nil {
		return err
	}
	if !provision {
		w.emit("Radio setup deferred.")
		return nil
	}
	w.o.Serial = nodes[0].Serial
	return w.provisionNode(ctx, saved)
}
func (w *wizard) provisionNode(ctx context.Context, saved *receipt) (provisionErr error) {
	printSection(w.c.out, "Node setup", "Workspace: "+saved.Workspace)
	if err := w.resumeNodePreparation(saved); err != nil {
		return err
	}
	if err := w.chooseNodeFirmware(); err != nil {
		return err
	}
	if err := w.preflightRecoveryMode(); err != nil {
		return err
	}
	if err := w.requireManualBeamSettings(ctx); err != nil {
		return err
	}
	if err := w.stopDeviceBeam(ctx); err != nil {
		return err
	}
	defer func() {
		if provisionErr == nil {
			finishCtx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			if err := w.enableBeamAutomaticActions(finishCtx, saved.Account); err == nil {
				cancel()
				return
			} else {
				provisionErr = fmt.Errorf("enable Beam automatic device actions: %w", err)
			}
			cancel()
		}
		if w.autoSettingsManaged {
			restoreCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			if err := w.restoreBeamAutoSettings(restoreCtx); err != nil {
				provisionErr = errors.Join(provisionErr, fmt.Errorf("restore Beam automatic settings: %w", err))
			}
			cancel()
		}
		if w.autoRegisterManaged {
			restoreCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			if err := w.restoreBeamAutoRegistration(restoreCtx); err != nil {
				provisionErr = errors.Join(provisionErr, fmt.Errorf("restore Beam auto-registration: %w", err))
			}
			cancel()
		}
		if !w.autoConnectManaged {
			return
		}
		restoreCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := w.restoreBeamAutoConnect(restoreCtx); err != nil {
			provisionErr = errors.Join(provisionErr, fmt.Errorf("restore Beam auto-connect: %w", err))
		}
	}()
	if err := w.disableBeamAutomaticActions(ctx); err != nil {
		return err
	}
	if err := w.exitRecoveryIfRequested(ctx); err != nil {
		return err
	}
	if err := w.confirmStartingState(); err != nil {
		return err
	}
	if w.o.FirmwareManifest != "" {
		if err := w.prepareDFU(ctx, saved.Account); err != nil {
			return err
		}
		if _, err := w.selectedNodeFirmware(); err != nil {
			return err
		}
		if err := w.enterDFURecovery(ctx); err != nil {
			return err
		}
	} else {
		if err := w.lockNodeBeforeBeam(ctx); err != nil {
			return err
		}
	}
	if err := w.flashStartingFirmware(ctx, saved.Account); err != nil {
		return err
	}
	if err := w.startDeviceBeam(ctx, saved.Account); err != nil {
		return err
	}
	if w.firmwareUpdated || w.lockedBeforeBeam {
		if err := w.task("Waiting for locked Node USB port…", "Locked Node USB port ready", func() error {
			serial, port, err := w.selectedNormalUSBPort(ctx)
			if err == nil {
				w.o.Serial = serial
				w.o.USBPort = port
			}
			return err
		}); err != nil {
			return err
		}
		if !w.c.nonInteractive {
			printSection(w.c.out, "Start USB connection", "Beam auto-connect is disabled. Continuing will explicitly connect to the selected Node and may power it on. Keep USB connected.")
			if err := w.c.confirm("Continue with selected Node USB connection", false); err != nil {
				return err
			}
		}
		if err := w.task("Connecting locked Node over USB…", "Locked Node USB connection requested", func() error {
			if err := w.run(ctx, w.o.Beam, "device", "connect", "--usb", w.o.USBPort); err != nil {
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
		if !w.c.nonInteractive {
			printSection(w.c.out, "Power on Node", "Press the Node power button if its light is solid or dark. Continue only when its light is blinking. Keep USB connected.")
			if err := w.c.confirm("Confirm the Node is on with a blinking light", false); err != nil {
				return err
			}
		}
		if err := w.task("Waiting for powered-on Node over USB…", "Selected Node answering over USB", func() error {
			return w.waitLockedUSBResponse(ctx, 45*time.Second)
		}); err != nil {
			return err
		}
	}
	if w.o.KeepFirmware && w.lockedBeforeBeam {
		_, err := w.readProvisionStatus(ctx)
		if missingProvisionStatus(err) {
			return w.provisionNodeWithLiveReadback(ctx, saved)
		}
		if err != nil {
			return err
		}
	}
	node, err := w.waitSelectedNode(ctx)
	if err != nil {
		return err
	}
	if w.resumeNode != nil && !w.resumeNode.matches(node) {
		return errors.New("Node does not match saved post-DFU hardware and firmware; resume stopped before provisioning")
	}
	if w.firmwareUpdated || w.lockedBeforeBeam {
		locked, err := w.nodeUSBLocked(ctx, node)
		if err != nil {
			return fmt.Errorf("cannot verify USB lock after DFU: %w", err)
		}
		if !locked || node.Settings.Mode != "LineIn" {
			return fmt.Errorf("USB lock was requested but not confirmed on Node %s (locked: %t, mode: %s); inspect Node power and USB state before provisioning", node.Serial, locked, node.Settings.Mode)
		}
		w.emit("USB lock verified from Node readback")
	}
	serial := node.Serial
	w.o.Serial = serial
	if err := w.c.confirm(fmt.Sprintf("Provision Node %s to this host's account %s in workspace %s", serial, saved.Account, saved.Workspace), w.o.Yes); err != nil {
		return err
	}
	if err := w.prepareNode(ctx, saved.Account); err != nil {
		if w.beamPaused {
			return fmt.Errorf("device preparation stopped; Beam remains stopped. Fix the reported problem and rerun provision-node: %w", err)
		}
		return fmt.Errorf("device preparation stopped before provisioning: %w", err)
	}
	if _, err := w.readProvisionStatus(ctx); missingProvisionStatus(err) {
		return w.provisionNodeWithLiveReadback(ctx, saved)
	} else if err != nil {
		return err
	}
	if err := w.step(8, 9, "Provision Node"); err != nil {
		return err
	}
	var result struct {
		Success         *bool  `json:"success"`
		Registered      bool   `json:"registered"`
		MeshKeysApplied *bool  `json:"meshKeysApplied"`
		Workspace       string `json:"workspaceId"`
	}
	if err := w.task("Provisioning Node…", "Node registration and mesh keys confirmed", func() error {
		confirmed, err := w.provisionStatus(ctx, saved)
		if err != nil {
			return err
		}
		if confirmed {
			return nil
		}
		if err := w.api.request(ctx, "POST", "/api/device/provision", map[string]string{"workspaceId": saved.Workspace}, &result); err != nil {
			return err
		}
		if result.Success == nil || !*result.Success || !result.Registered || result.MeshKeysApplied == nil || !*result.MeshKeysApplied || result.Workspace != saved.Workspace {
			return errors.New("Node provisioning failed or is unconfirmed; inspect reports before retrying. Registration may already have changed")
		}
		ready, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		var last nodeProvisionStatus
		var lastReconnect time.Time
		err = waitFor(ready, time.Second, func() (bool, error) {
			status, err := w.readProvisionStatus(ready)
			if missingProvisionStatus(err) {
				return w.legacyProvisionReadback(ready, saved), nil
			}
			if err != nil {
				return false, err
			}
			last = status
			if status.confirmed(w.o.Serial, saved) {
				return true, nil
			}
			if !status.Connected && time.Since(lastReconnect) >= 5*time.Second {
				lastReconnect = time.Now()
				if err := w.run(ready, w.o.Beam, "device", "connect", "--usb", w.o.USBPort); err != nil {
					return false, fmt.Errorf("Node registration was sent, but USB reconnect failed: %w", err)
				}
			}
			return false, nil
		})
		if err != nil {
			return fmt.Errorf("Node registration was sent, but confirmation did not complete (last status: %s): %w", last.summary(), err)
		}
		return nil
	}); err != nil {
		return err
	}
	if err := w.step(9, 9, "Verify Node"); err != nil {
		return err
	}
	if err := w.assertNode(ctx); err != nil {
		return err
	}
	if err := w.verifyPreparedNode(ctx); err != nil {
		return err
	}
	if err := w.assertContext(ctx, saved.Account); err != nil {
		return err
	}
	saved.FirmwareManifest = w.o.FirmwareManifest
	saved.Serial = serial
	saved.RadioVerified = false
	if err := writeJSON(filepath.Join(w.o.State, "setup.json"), saved); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(w.o.State, "node-progress.json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	w.checkOutboundQueue(ctx)
	printSuccess(w.c.out, "Node provisioned and verified")
	return nil
}

func (w *wizard) liveNodeReadback(ctx context.Context) error {
	serial, port, err := w.selectedNormalUSBPort(ctx)
	if err != nil {
		return err
	}
	if serial != w.o.Serial || port != w.o.USBPort {
		return fmt.Errorf("%w: USB Node changed during provisioning", errWrongNode)
	}
	var network networkState
	if err := w.api.request(ctx, "GET", "/api/device/network", nil, &network); err != nil {
		return err
	}
	if network.Serial != serial || network.ConnectionState != "Connected" {
		return errors.New("selected Node is not connected to Beam over USB")
	}
	var response struct {
		Results []struct {
			Success  bool   `json:"success"`
			Serial   string `json:"deviceSerial"`
			Settings struct {
				Mode string `json:"connectionMode"`
			} `json:"settings"`
		} `json:"results"`
	}
	if err := w.api.request(ctx, "GET", "/api/device/daemon-settings", nil, &response); err != nil {
		return err
	}
	if len(response.Results) != 1 || !response.Results[0].Success || response.Results[0].Serial != serial || response.Results[0].Settings.Mode != "LineIn" {
		return errors.New("selected Node did not report live USB settings in LineIn mode")
	}
	return nil
}

type legacyProvisionResult struct {
	Success         *bool  `json:"success"`
	Registered      bool   `json:"registered"`
	MeshKeysApplied *bool  `json:"meshKeysApplied"`
	Workspace       string `json:"workspaceId"`
	SettingsSynced  *bool  `json:"workspaceSettingsSynced"`
	SettingsApplied *bool  `json:"workspaceSettingsApplied"`
}

func (w *wizard) provisionNodeWithLiveReadback(ctx context.Context, saved *receipt) error {
	if err := w.task("Checking live Node USB connection…", "Selected Node connected with LineIn settings", func() error {
		return w.waitLiveNodeReadback(ctx, 30*time.Second)
	}); err != nil {
		return fmt.Errorf("Node did not provide live USB settings: %w", err)
	}
	if err := w.c.confirm(fmt.Sprintf("Provision Node %s to this host's account %s in workspace %s", w.o.Serial, saved.Account, saved.Workspace), w.o.Yes); err != nil {
		return err
	}
	var result legacyProvisionResult
	register := func() error {
		result = legacyProvisionResult{}
		if err := w.api.request(ctx, "POST", "/api/device/provision", map[string]string{"workspaceId": saved.Workspace}, &result); err != nil {
			return err
		}
		if !result.Registered || result.Workspace != saved.Workspace {
			return errors.New("Beam did not confirm registration to the selected workspace; inspect Node status before retrying")
		}
		return nil
	}
	if err := w.task("Provisioning Node…", "Beam accepted Node registration", register); err != nil {
		return err
	}
	if result.MeshKeysApplied == nil || !*result.MeshKeysApplied {
		w.emit("Registration accepted; waiting for the traffic key report before retrying")
		if err := w.task("Waiting for Node reports to settle…", "Node reports settled", func() error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(5 * time.Second):
				return w.waitLiveNodeReadback(ctx, 30*time.Second)
			}
		}); err != nil {
			return fmt.Errorf("registration was accepted, but the Node did not return before retry: %w", err)
		}
		if err := w.task("Retrying traffic key application…", "Traffic key retry accepted", register); err != nil {
			return err
		}
		if result.MeshKeysApplied == nil || !*result.MeshKeysApplied {
			return fmt.Errorf("registration was accepted, but the traffic key remains %s; inspect the Node before retrying", provisionFlag(result.MeshKeysApplied))
		}
	}
	if err := w.task("Checking Node USB connection after registration…", "Selected Node remains connected", func() error {
		return w.waitLiveNodeReadback(ctx, 45*time.Second)
	}); err != nil {
		return err
	}
	if err := w.verifyLegacyAccountReadback(ctx, saved); err != nil {
		return err
	}
	if err := w.enableBeamAutoSettingsForProvision(ctx); err != nil {
		return err
	}
	if err := w.stopDeviceBeam(ctx); err != nil {
		return err
	}
	if err := w.startDeviceBeam(ctx, saved.Account); err != nil {
		return err
	}
	if err := w.run(ctx, w.o.Beam, "device", "connect", "--usb", w.o.USBPort); err != nil {
		return fmt.Errorf("reconnect Node for workspace settings: %w", err)
	}
	if err := w.waitLiveNodeReadback(ctx, 45*time.Second); err != nil {
		return fmt.Errorf("Node did not return for workspace settings: %w", err)
	}
	if err := w.task("Applying workspace settings…", "Beam accepted workspace settings", register); err != nil {
		return err
	}
	complete := func() bool {
		return (result.Success == nil || *result.Success) &&
			(result.MeshKeysApplied == nil || *result.MeshKeysApplied) &&
			(result.SettingsSynced == nil || *result.SettingsSynced) &&
			(result.SettingsApplied == nil || *result.SettingsApplied)
	}
	if !complete() {
		w.emit(fmt.Sprintf("Registration accepted; Beam reported incomplete tasks: traffic key=%s, workspace sync=%s, settings apply=%s", provisionFlag(result.MeshKeysApplied), provisionFlag(result.SettingsSynced), provisionFlag(result.SettingsApplied)))
		if err := w.task("Waiting for Node reports to settle…", "Node reports settled", func() error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(5 * time.Second):
				return w.waitLiveNodeReadback(ctx, 30*time.Second)
			}
		}); err != nil {
			return fmt.Errorf("registration was accepted, but the Node did not return before retry: %w", err)
		}
		if err := w.task("Retrying incomplete Node setup…", "Beam accepted Node setup retry", register); err != nil {
			return err
		}
		if !complete() {
			return fmt.Errorf("registration was accepted, but Beam still reports incomplete setup: traffic key=%s, workspace sync=%s, settings apply=%s; inspect Beam and Node before retrying", provisionFlag(result.MeshKeysApplied), provisionFlag(result.SettingsSynced), provisionFlag(result.SettingsApplied))
		}
	}
	if err := w.task("Checking live workspace settings…", "Selected Node reports live workspace settings", func() error {
		return w.waitLiveNodeReadback(ctx, 45*time.Second)
	}); err != nil {
		return err
	}
	if err := w.assertContext(ctx, saved.Account); err != nil {
		return err
	}
	saved.FirmwareManifest = w.o.FirmwareManifest
	saved.Serial = w.o.Serial
	saved.RadioVerified = false
	if err := writeJSON(filepath.Join(w.o.State, "setup.json"), saved); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(w.o.State, "node-progress.json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	w.checkOutboundQueue(ctx)
	printSuccess(w.c.out, "Node registration and workspace settings verified")
	return nil
}

func (w *wizard) verifyLegacyAccountReadback(ctx context.Context, saved *receipt) error {
	readback := func() (bool, error) {
		var confirmed bool
		err := w.task("Reading Node account report…", "Node account report read", func() error {
			confirmed = w.legacyProvisionReadback(ctx, saved)
			return nil
		})
		return confirmed, err
	}
	confirmed, err := readback()
	if err != nil {
		return err
	}
	if !confirmed {
		w.emit("Node account report is stale; reconnecting USB for a fresh readback")
		if err := w.run(ctx, w.o.Beam, "device", "disconnect"); err != nil {
			return fmt.Errorf("disconnect Node after registration: %w", err)
		}
		if err := w.run(ctx, w.o.Beam, "device", "connect", "--usb", w.o.USBPort); err != nil {
			return fmt.Errorf("reconnect Node after registration: %w", err)
		}
		if err := w.waitLiveNodeReadback(ctx, 45*time.Second); err != nil {
			return fmt.Errorf("Node registration was accepted but USB readback did not recover: %w", err)
		}
	}
	confirmed, err = readback()
	if err != nil {
		return err
	}
	if !confirmed {
		w.emit("Node account report is still stale; restarting Beam for a fresh readback")
		if err := w.stopDeviceBeam(ctx); err != nil {
			return err
		}
		if err := w.startDeviceBeam(ctx, saved.Account); err != nil {
			return err
		}
		if err := w.run(ctx, w.o.Beam, "device", "connect", "--usb", w.o.USBPort); err != nil {
			return fmt.Errorf("reconnect Node after registration: %w", err)
		}
		if err := w.waitLiveNodeReadback(ctx, 45*time.Second); err != nil {
			return fmt.Errorf("Node registration was accepted but USB readback did not recover: %w", err)
		}
		confirmed, err = readback()
		if err != nil {
			return err
		}
		if !confirmed {
			return errors.New("Node registration was accepted but its account readback is unconfirmed after restarting Beam; inspect the Node before using radio")
		}
	}
	return nil
}

func provisionFlag(value *bool) string {
	if value == nil {
		return "unconfirmed"
	}
	if *value {
		return "complete"
	}
	return "failed"
}

func (w *wizard) checkOutboundQueue(ctx context.Context) {
	probe, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := w.api.request(probe, "GET", "/api/queue", nil, nil); err != nil {
		w.emit("Radio preflight: Beam outbound queue is unreadable (" + err.Error() + "); queued sends may stall. Inspect the Beam queue before testing radio.")
	}
}

func (w *wizard) waitLiveNodeReadback(ctx context.Context, timeout time.Duration) error {
	ready, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var last error
	var lastReconnect time.Time
	err := waitFor(ready, time.Second, func() (bool, error) {
		last = w.liveNodeReadback(ready)
		if errors.Is(last, errWrongNode) {
			return false, last
		}
		if last != nil && time.Since(lastReconnect) >= 3*time.Second {
			var network networkState
			if err := w.api.request(ready, "GET", "/api/device/network", nil, &network); err == nil && network.ConnectionState != "Connected" {
				serial, port, err := w.selectedNormalUSBPort(ready)
				if err == nil {
					if serial != w.o.Serial || port != w.o.USBPort {
						return false, fmt.Errorf("%w: USB Node changed during reconnect", errWrongNode)
					}
					lastReconnect = time.Now()
					_ = w.api.request(ready, "POST", "/api/device/connect", map[string]string{"port": port}, nil)
				}
			}
		}
		return last == nil, nil
	})
	if err != nil {
		return fmt.Errorf("%v: %w", last, err)
	}
	return nil
}

func (w *wizard) waitLockedUSBResponse(ctx context.Context, timeout time.Duration) error {
	ready, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var last error
	var lastConnect time.Time
	err := waitFor(ready, time.Second, func() (bool, error) {
		last = w.liveNodeReadback(ready)
		if last == nil || errors.Is(last, errWrongNode) {
			return last == nil, last
		}
		var network networkState
		if err := w.api.request(ready, "GET", "/api/device/network", nil, &network); err == nil {
			if network.ConnectionState == "Connected" && network.Serial != "" && network.Serial != w.o.Serial {
				return false, fmt.Errorf("%w: Beam connected to %s", errWrongNode, network.Serial)
			}
			if (network.ConnectionState != "Connected" || network.Serial == "" || network.Serial == w.o.Serial) && time.Since(lastConnect) >= 5*time.Second {
				lastConnect = time.Now()
				if network.ConnectionState == "Connected" {
					if err := w.api.request(ready, "POST", "/api/device/disconnect", nil, nil); err != nil {
						last = fmt.Errorf("USB disconnect failed: %w", err)
						return false, nil
					}
				}
				if err := w.api.request(ready, "POST", "/api/device/connect", map[string]string{"port": w.o.USBPort}, nil); err != nil {
					last = fmt.Errorf("USB reconnect failed: %w", err)
				}
			}
		}
		return false, nil
	})
	if err != nil {
		return fmt.Errorf("%v: %w", last, err)
	}
	return nil
}

func (w *wizard) chooseNodeFirmware() error {
	if w.o.KeepFirmware && w.o.FirmwareManifest != "" {
		return errors.New("choose --keep-firmware or --firmware-manifest")
	}
	if w.o.KeepFirmware || w.o.FirmwareManifest != "" {
		return nil
	}
	if w.c.nonInteractive {
		return errors.New("Node preparation requires --firmware-manifest or --keep-firmware")
	}
	update, err := w.c.yesSkip("Do you want to update Node firmware with DFU?")
	if err != nil {
		return err
	}
	if !update {
		w.o.KeepFirmware = true
		return nil
	}
	root, err := w.firmwareRootPath()
	if err != nil {
		return err
	}
	available, err := bundledFirmwareAvailable(root)
	if err != nil {
		return err
	}
	if available {
		w.o.FirmwareManifest = bundledFirmwareSelection
		w.emit("Using the firmware included with the Beam installation")
		return nil
	}
	manifest, err := w.c.ask("Firmware manifest path")
	if err != nil {
		return err
	}
	if manifest == "" {
		return errors.New("provide a firmware manifest path")
	}
	w.o.FirmwareManifest = manifest
	return nil
}

func (w *wizard) preflightRecoveryMode() error {
	if w.o.HardwareFlavor != "" {
		return nil
	}
	probe := w.recoveryProbe
	if probe == nil {
		probe = func() bool {
			_, err := soleDFUPort(w.o.Serial)
			return err == nil
		}
	}
	if !probe() {
		return nil
	}
	if w.o.FirmwareManifest != "" {
		return errors.New("Node is already in USB recovery; hardware cannot be identified there. Rerun with --hardware-flavor pc02 or pc04 only if its hardware is known, or reconnect it off in normal USB mode for inspection")
	}
	if w.c.nonInteractive {
		return errors.New("Node is in USB recovery; exit bootloader before non-interactive provisioning")
	}
	printSection(w.c.out, "USB recovery", "The Node is in bootloader mode, and firmware update was skipped.")
	exit, err := w.c.yesNo("Exit bootloader and continue without DFU?", true)
	if err != nil {
		return err
	}
	if !exit {
		return errors.New("Node remains in USB recovery; choose DFU or exit bootloader before provisioning")
	}
	w.exitRecoveryRequested = true
	return nil
}

func (w *wizard) exitRecoveryIfRequested(ctx context.Context) error {
	if !w.exitRecoveryRequested {
		return nil
	}
	if !w.beamPaused {
		return errors.New("Beam must be stopped before leaving USB recovery")
	}
	port, err := w.selectedDFUPort()
	if err != nil {
		return err
	}
	newtmgr, err := w.selectedNewtmgr()
	if err != nil {
		return err
	}
	if err := w.task("Resetting Node out of USB recovery…", "Node reset out of USB recovery", func() error {
		return w.run(ctx, newtmgr, "--conntype", "serial", "--connstring", port, "reset")
	}); err != nil {
		return err
	}
	if err := w.task("Waiting for normal Node USB port…", "Normal Node USB port ready", func() error {
		serial, port, err := w.selectedNormalUSBPort(ctx)
		if err == nil {
			w.o.Serial = serial
			w.o.USBPort = port
		}
		return err
	}); err != nil {
		return err
	}
	w.exitRecoveryRequested = false
	return nil
}

func (w *wizard) confirmStartingState() error {
	if w.c.nonInteractive {
		return nil
	}
	if w.o.FirmwareManifest != "" && w.o.HardwareFlavor != "" {
		printSection(w.c.out, "Starting state", "Connect the Node by USB in recovery/bootloader mode: unplug it, hold PRG, reconnect while holding for five seconds, then release.")
		if err := w.c.confirm("Confirm the Node is plugged in and in USB bootloader mode", false); err != nil {
			return err
		}
		if w.checkDFUDevice != nil {
			if err := w.checkDFUDevice(w.o.Serial); err != nil {
				return err
			}
		} else if err := soleDFUDevice(w.o.Serial); err != nil {
			return err
		}
		return nil
	}
	printSection(w.c.out, "Starting state", "Shut off the Node, then connect it by USB. Keep it off until the wizard asks you to turn it on.")
	return w.c.confirm("Confirm the Node is off and connected by USB", false)
}

func (w *wizard) prepareDFU(ctx context.Context, account string) error {
	if w.o.HardwareFlavor != "" {
		w.dfuHardware = w.o.HardwareFlavor
		printSection(w.c.out, "Hardware selection", "Operator selected: "+w.dfuHardware)
		return nil
	}
	if err := w.task("Starting Beam for USB inspection…", "Beam ready for USB inspection", func() error {
		if err := w.run(ctx, w.o.Beam, "--non-interactive", "up"); err != nil {
			return err
		}
		if account != "" {
			if err := w.waitContext(ctx, account); err != nil {
				return err
			}
		} else {
			ready, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			if err := waitFor(ready, time.Second, func() (bool, error) {
				return w.api.request(ready, "GET", "/api/auth/state", nil, nil) == nil, nil
			}); err != nil {
				return err
			}
		}
		w.beamPaused = false
		return nil
	}); err != nil {
		return err
	}
	serial, port, err := w.selectedNormalUSBPort(ctx)
	if err != nil {
		return err
	}
	w.o.Serial = serial
	w.o.USBPort = port
	nodes, err := w.attachedNodes(ctx)
	if err != nil {
		return err
	}
	if len(nodes) > 0 {
		if len(nodes) != 1 || nodes[0].Serial != serial || nodes[0].ConnectedUSBPort == nil || nodes[0].ConnectedUSBPort.Path != port {
			return errors.New("Beam is connected to a different or unverified Node; disconnect it before DFU")
		}
	} else {
		if err := w.task("Connecting Node over USB…", "Node USB connection requested", func() error {
			return w.run(ctx, w.o.Beam, "device", "connect", "--usb", port)
		}); err != nil {
			return err
		}
	}
	node, err := w.waitSelectedNode(ctx)
	if err != nil {
		return err
	}
	if node.Serial != serial {
		return errors.New("Node Info serial differs from the connected USB device")
	}
	if node.ConnectedUSBPort == nil || node.ConnectedUSBPort.Path != port {
		return errors.New("Node Info does not confirm the selected USB port")
	}
	w.dfuHardware, err = hardwareFlavorName(node.Hardware)
	if err != nil {
		return err
	}
	printSection(w.c.out, "Node identified", "Serial: "+serial, "Hardware: "+w.dfuHardware, "Application: "+node.Firmware)
	return nil
}

func (w *wizard) enterDFURecovery(ctx context.Context) error {
	if w.o.HardwareFlavor != "" {
		_, err := w.selectedDFUPort()
		return err
	}
	if err := w.stopDeviceBeam(ctx); err != nil {
		return err
	}
	printSection(w.c.out, "Enter USB recovery", "Beam is down. Unplug the Node, hold PRG, reconnect USB while holding for five seconds, then release.")
	if w.manualRecovery != nil {
		if err := w.manualRecovery(); err != nil {
			return err
		}
	} else {
		if w.c.nonInteractive {
			return errors.New("manual recovery requires an interactive handoff; use --hardware-flavor when starting in recovery")
		}
		if err := w.c.confirm("Confirm the Node is now in USB recovery mode", false); err != nil {
			return err
		}
	}
	return w.task("Waiting for Node recovery port…", "Node recovery port ready", func() error {
		if w.checkDFUDevice != nil {
			_, err := w.selectedDFUPort()
			return err
		}
		ready, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		return waitFor(ready, time.Second, func() (bool, error) {
			_, err := w.selectedDFUPort()
			return err == nil, nil
		})
	})
}

type nodeProvisionStatus struct {
	Connected        bool   `json:"connected"`
	Serial           string `json:"serial"`
	PowerStatus      string `json:"powerStatus"`
	Account          string `json:"accountId"`
	Workspace        string `json:"workspaceId"`
	MeshKeysApplied  bool   `json:"meshKeysApplied"`
	SettingsReadable bool   `json:"settingsReadable"`
}

func (status nodeProvisionStatus) confirmed(serial string, saved *receipt) bool {
	return status.Connected && status.Serial == serial && status.PowerStatus == "PowerStatusOn" && status.Account == saved.Account && status.Workspace == saved.Workspace && status.MeshKeysApplied && status.SettingsReadable
}

func (status nodeProvisionStatus) summary() string {
	return fmt.Sprintf("connected=%t serial=%s power=%s account=%s workspace=%s meshKeysApplied=%t settingsReadable=%t", status.Connected, status.Serial, status.PowerStatus, status.Account, status.Workspace, status.MeshKeysApplied, status.SettingsReadable)
}

func (w *wizard) readProvisionStatus(ctx context.Context) (nodeProvisionStatus, error) {
	var status nodeProvisionStatus
	err := w.api.request(ctx, "GET", "/api/device/provision-status", nil, &status)
	return status, err
}

func (w *wizard) provisionStatus(ctx context.Context, saved *receipt) (bool, error) {
	status, err := w.readProvisionStatus(ctx)
	if missingProvisionStatus(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return status.confirmed(w.o.Serial, saved), nil
}

func missingProvisionStatus(err error) bool {
	var status apiStatusError
	return errors.As(err, &status) && status.path == "/api/device/provision-status" && status.code == 404
}

func (w *wizard) legacyProvisionReadback(ctx context.Context, saved *receipt) bool {
	if w.liveNodeReadback(ctx) != nil {
		return false
	}
	report, err := w.output(ctx, w.o.Beam, "device", "info")
	if err == nil {
		clean := ansiEscape.ReplaceAllString(string(report), "")
		rows := accountIDRow.FindAllStringSubmatch(clean, -1)
		if strings.Contains(clean, w.o.Serial) && len(rows) == 1 && rows[0][1] == saved.Account {
			return true
		}
	}
	var network networkState
	if err := w.api.request(ctx, "GET", "/api/device/network", nil, &network); err != nil {
		return false
	}
	if network.Serial != w.o.Serial || network.ConnectionState != "Connected" {
		return false
	}
	matches := 0
	for _, device := range network.WorkspaceDevices {
		if device.Serial == w.o.Serial {
			matches++
			if device.UserAccountID != saved.Account {
				return false
			}
		}
	}
	return matches == 1
}
func loadSetup(state string) (receipt, error) {
	var saved receipt
	if err := readJSON(filepath.Join(state, "setup.json"), &saved); err != nil {
		return saved, err
	}
	if saved.SchemaVersion != 1 || (saved.Role != "operator" && saved.Role != "remote") || (saved.Phase != "operator-configured" && saved.Phase != "remote-listening") {
		return saved, errors.New("complete shell setup first")
	}
	return saved, nil
}
func provisionSavedNode(ctx context.Context, state, serial string, yes, autoProgress bool, device deviceOptions, c *console) error {
	if err := privateDir(state); err != nil {
		return err
	}
	unlock, err := lockState(state)
	if err != nil {
		return err
	}
	defer unlock()
	saved, err := loadSetup(state)
	if err != nil {
		return err
	}
	if err := executable(saved.Beam); err != nil {
		return err
	}
	if c.nonInteractive && device.FirmwareManifest == "" && !device.KeepFirmware {
		device.FirmwareManifest = saved.FirmwareManifest
	}
	api, _ := newAPI("http://127.0.0.1:9091")
	w := wizard{o: savedNodeOptions(saved, state, serial, yes, autoProgress, device), api: api, c: c, run: func(ctx context.Context, name string, args ...string) error {
		return runWizardCommand(ctx, state, name, args...)
	}, output: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return captureWizardCommand(ctx, state, name, args...)
	}, emit: func(text string) { printStatus(c.out, text) }}
	if err := w.provisionNode(ctx, &saved); err != nil {
		return err
	}
	printSection(c.out, "Node setup complete", "Test radio from the operator computer:", "grid-shell --channels radio", "Then enter /ping.")
	return nil
}

func savedNodeOptions(saved receipt, state, serial string, yes, autoProgress bool, device deviceOptions) options {
	return options{
		deviceOptions: device,
		Role:          saved.Role,
		Beam:          saved.Beam,
		RPC:           saved.RPC,
		State:         state,
		Workspace:     saved.Workspace,
		Serial:        serial,
		Port:          saved.Port,
		Yes:           yes,
		AutoProgress:  autoProgress,
	}
}
