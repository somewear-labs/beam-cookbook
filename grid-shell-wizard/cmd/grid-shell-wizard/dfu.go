package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"path/filepath"
	"time"
)

func executeDFU(ctx context.Context, args []string, home string, c *console) error {
	f := flag.NewFlagSet("dfu-node", flag.ContinueOnError)
	f.SetOutput(c.out)
	state := f.String("state", filepath.Join(home, ".local", "share", "somewear", "grid-shell", "dfu"), "Private DFU logs and staged firmware")
	beam := f.String("beam", defaultBeam(home), "Installed Beam launcher")
	serial := f.String("serial", "", "Expected attached Node serial")
	var device deviceOptions
	f.StringVar(&device.USBPort, "usb-port", "", "Node command port; defaults to the discovered USB port")
	f.StringVar(&device.FirmwareManifest, "firmware-manifest", "", "Hardware-matched firmware JSON with versions and SHA256 checksums")
	f.StringVar(&device.HardwareFlavor, "hardware-flavor", "", "Known Node hardware for recovery-only DFU: pc01, pc02, or pc04")
	check := f.Bool("check", false, "Identify Node and verify matching firmware without entering recovery")
	verifyOnly := f.Bool("verify-only", false, "Verify the installed firmware after DFU without uploading again; requires --serial and --hardware-flavor")
	yes := f.Bool("yes", false, "Confirm the firmware upload without prompting")
	nonInteractive := f.Bool("non-interactive", false, "Require flags instead of prompts")
	wait := f.Duration("wait-timeout", 15*time.Minute, "Maximum DFU time")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || *wait <= 0 {
		return errors.New("unexpected arguments or invalid wait timeout")
	}
	if err := validateHardwareFlavor(device); err != nil {
		return err
	}
	if *check && device.HardwareFlavor != "" {
		return errors.New("--check requires live hardware detection; omit --hardware-flavor")
	}
	if *check && *verifyOnly {
		return errors.New("choose either --check or --verify-only")
	}
	if *verifyOnly && (*serial == "" || device.HardwareFlavor == "") {
		return errors.New("--verify-only requires --serial and --hardware-flavor")
	}
	if *nonInteractive && !*check && device.HardwareFlavor == "" {
		return errors.New("automatic hardware detection needs an interactive recovery handoff; use --hardware-flavor when starting in recovery")
	}
	if device.FirmwareManifest == "" {
		root, err := installedFirmwareRoot()
		if err != nil {
			return err
		}
		available, err := bundledFirmwareAvailable(root)
		if err != nil {
			return err
		}
		if !available {
			return errors.New("no installed firmware catalog; supply --firmware-manifest")
		}
		device.FirmwareManifest = bundledFirmwareSelection
	}
	absolute, err := filepath.Abs(*state)
	if err != nil {
		return err
	}
	if err := privateDir(absolute); err != nil {
		return err
	}
	unlock, err := lockState(absolute)
	if err != nil {
		return err
	}
	defer unlock()
	if err := executable(*beam); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, *wait)
	defer cancel()
	c.ctx = ctx
	c.nonInteractive = *nonInteractive
	api, _ := newAPI("http://127.0.0.1:9091")
	w := wizard{
		o:   options{deviceOptions: device, Beam: *beam, State: absolute, Serial: *serial, Yes: *yes},
		api: api, c: c, dfuOnly: true,
		run: func(ctx context.Context, name string, args ...string) error {
			return runWizardCommand(ctx, absolute, name, args...)
		},
		output: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return captureWizardCommand(ctx, absolute, name, args...)
		},
		emit: func(phase string) { printStatus(c.out, phase) },
	}
	printSection(c.out, "Node DFU", "Firmware: "+device.FirmwareManifest)
	if *verifyOnly {
		w.dfuHardware = device.HardwareFlavor
		firmware, err := w.selectedNodeFirmware()
		if err != nil {
			return err
		}
		if err := w.verifyDFUOnly(ctx, firmware); err != nil {
			return err
		}
		printSuccess(c.out, fmt.Sprintf("Node %s firmware verified; no firmware uploaded", w.o.Serial))
		return nil
	}
	if err := w.stopDeviceBeam(ctx); err != nil {
		return err
	}
	if err := w.confirmStartingState(); err != nil {
		return err
	}
	if err := w.prepareDFU(ctx, ""); err != nil {
		return err
	}
	firmware, err := w.selectedNodeFirmware()
	if err != nil {
		return err
	}
	printSection(c.out, "Firmware selected", "Hardware: "+firmware.Hardware, "Application: "+firmware.Application.Version, "Network: "+firmware.Network.Version)
	if *check {
		if err := w.stopDeviceBeam(ctx); err != nil {
			return err
		}
		printSuccess(c.out, "DFU preflight passed; no firmware uploaded")
		return nil
	}
	if err := w.enterDFURecovery(ctx); err != nil {
		return err
	}
	if err := w.flashStartingFirmware(ctx, ""); err != nil {
		return err
	}
	if err := w.verifyDFUOnly(ctx, firmware); err != nil {
		return err
	}
	printSuccess(c.out, fmt.Sprintf("Node %s firmware verified", w.o.Serial))
	return nil
}

func (w *wizard) verifyDFUOnly(ctx context.Context, firmware *nodeFirmware) error {
	if err := w.task("Restarting Beam for DFU verification…", "Beam ready", func() error {
		return w.run(ctx, w.o.Beam, "--non-interactive", "up")
	}); err != nil {
		return err
	}
	w.beamPaused = false
	nodes, err := w.attachedNodes(ctx)
	if err != nil {
		return err
	}
	if len(nodes) == 0 {
		connect := []string{"device", "connect"}
		if w.o.USBPort != "" {
			connect = append(connect, "--usb", w.o.USBPort)
		}
		if err := w.run(ctx, w.o.Beam, connect...); err != nil {
			return err
		}
	} else if len(nodes) != 1 || nodes[0].Serial != w.o.Serial {
		return fmt.Errorf("expected only Node %s after DFU; found %d USB Nodes", w.o.Serial, len(nodes))
	}
	if !w.c.nonInteractive {
		printSection(w.c.out, "Power on Node", "Use the Node power button to turn it on if it is off. Keep USB connected. The wizard will check the live USB response after you continue.")
		if err := w.c.confirm("Continue with live Node power check", false); err != nil {
			return err
		}
	}
	node, err := w.waitSelectedNode(ctx)
	if err != nil {
		return fmt.Errorf("live firmware verification is pending; do not repeat DFU solely for this readback failure: %w", err)
	}
	if node.Hardware != firmware.Hardware || node.Firmware != firmware.Application.Version || firmware.Network.File != "" && node.NetworkFirmware != firmware.Network.Version {
		return fmt.Errorf("DFU readback differs from target: hardware=%s application=%s network=%s", node.Hardware, node.Firmware, node.NetworkFirmware)
	}
	return nil
}
