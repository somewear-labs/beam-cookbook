package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/charmbracelet/huh"
)

type wizard struct {
	rpcRuntimeProbe       func(context.Context) (beamRuntime, error)
	rpcHandoff            *serviceOwner
	runtimeProbe          func(context.Context) (beamRuntime, error)
	preparedNode          *attachedNode
	firmwareUpdated       bool
	exitRecoveryRequested bool
	dfuHardware           string
	dfuOnly               bool
	firmwareRoot          string
	newtmgrBinary         string
	dfuPort               string
	waitNetworkDFU        func(context.Context) error
	waitUSBLock           func(context.Context) error
	waitStopped           func(context.Context) error
	checkDFUDevice        func(string) error
	recoveryProbe         func() bool
	readBeamConfig        func(context.Context) (map[string]string, error)
	manualRecovery        func() error
	normalUSBPort         func(context.Context, string) (string, string, error)
	beamPaused            bool
	autoConnectManaged    bool
	autoConnectOriginal   *string
	autoMaintainOriginal  string
	autoRegisterManaged   bool
	autoRegisterOriginal  *string
	autoSettingsManaged   bool
	autoSettingsOriginal  *string
	lockedBeforeBeam      bool
	resumeNode            *nodeProgress
	o                     options
	api                   *localAPI
	c                     *console
	run                   commandRunner
	output                func(context.Context, string, ...string) ([]byte, error)
	emit                  func(string)
	handoff               *serviceOwner
	cgroup                func(int) (string, error)
	installRPC            func(context.Context, options, commandRunner) error
	sessionLog            io.Writer
}

func (w *wizard) setup(ctx context.Context) (setupErr error) {
	printSection(w.c.out, "Grid Remote Shell", map[string]string{"operator": "Operator setup", "remote": "Remote setup"}[w.o.Role])
	if err := w.step(1, 3, "Prepare software"); err != nil {
		return err
	}
	var bundle *verifiedBundle
	var native *nativeBundle
	var err error
	if err := w.task("Checking installation files…", "Installation files verified", func() error {
		if w.o.Bundle != "" {
			if isNativeBundle(w.o.Bundle) {
				native, err = readNativeBundle(w.o.Bundle)
				if err != nil {
					return err
				}
			} else {
				bundle, err = verifyBundle(w.o.Bundle, w.o.ManifestSHA)
				if err != nil {
					return err
				}
				if _, err = bundle.rpcBytes(); err != nil {
					return err
				}
			}
		} else {
			for _, path := range []string{w.o.Beam, w.o.RPC} {
				if err := executable(path); err != nil {
					return err
				}
			}
		}

		return nil
	}); err != nil {
		return err
	}
	if native != nil && native.FirmwareCatalog != "" {
		w.firmwareRoot = filepath.Join(native.root, "firmware")
	}
	if w.o.DryRun {
		printSection(w.c.out, "Setup plan", "Keep or create this host's Beam identity", "Select the workspace", "Configure webhook: "+webhookURL(w.o.Port))
		printSection(w.c.out, "Dry run complete", "No changes made.", "Node preparation: GETTING_STARTED.md")
		return nil
	}
	if err := privateDir(w.o.State); err != nil {
		return err
	}
	unlock, err := lockState(w.o.State)
	if err != nil {
		return err
	}
	defer unlock()
	logPath := ""
	if logs := runLogsFromContext(ctx); logs != nil {
		logPath = logs.diagnostic.path
	} else {
		logDir := filepath.Join(w.o.State, "logs")
		if err := privateDir(logDir); err != nil {
			return err
		}
		logFile, err := os.CreateTemp(logDir, "setup-*.log")
		if err != nil {
			return err
		}
		w.sessionLog = logFile
		defer logFile.Close()
		logPath = logFile.Name()
	}
	defer func() {
		if setupErr != nil {
			w.logEvent("ERROR", "setup: failed; error="+setupErr.Error())
		} else {
			w.logEvent("INFO", "setup: complete")
		}
	}()
	w.logEvent("INFO", "setup: start; role="+w.o.Role)
	w.logEvent("INFO", "step: entered; index=1; total=3; title=Prepare software")
	printSection(w.c.out, "Setup log", logPath)
	var previous receipt
	receiptPath := filepath.Join(w.o.State, "setup.json")
	if _, err := os.Lstat(receiptPath); err == nil {
		if err := readJSON(receiptPath, &previous); err != nil {
			return err
		}
		if previous.SchemaVersion != 1 || previous.Role != w.o.Role || (w.o.Workspace != "" && previous.Workspace != w.o.Workspace) || (previous.Serial != "" && w.o.Serial != "" && previous.Serial != w.o.Serial) {
			return errors.New("setup state belongs to a different role, workspace, or Node; inspect it or use a separate --state directory")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if w.o.Workspace == "" && previous.Workspace != "" {
		w.o.Workspace = previous.Workspace
	}

	if err := w.c.confirm("Install/configure this computer for Grid Remote Shell", w.o.Yes); err != nil {
		return err
	}
	proposedBeam := w.o.Beam
	if native != nil {
		proposedBeam = filepath.Join(w.o.State, "software", native.Beam.SHA256, filepath.FromSlash(native.Beam.Command))
	}
	if native != nil {
		if err := w.prepareBeamHandoff(ctx, proposedBeam); err != nil {
			return err
		}
	}
	if err := w.prepareRPCHandoff(ctx); err != nil {
		return err
	}
	if err := w.offerBackup(ctx); err != nil {
		return err
	}
	if err := w.task("Preparing Beam and Grid Shell…", "Beam and Grid Shell ready", func() error {
		if native != nil {
			w.o.Beam, w.o.RPC, err = native.install(ctx, w.o.State)
			if err != nil {
				return err
			}
		}
		if bundle != nil {
			w.o.Beam, w.o.RPC, err = bundle.install(ctx, w.o.State, w.run)
			if err != nil {
				return err
			}
		}
		return w.rpcCompatible(ctx)
	}); err != nil {
		return err
	}
	if err := w.step(2, 3, "Set up Beam"); err != nil {
		return err
	}
	if err := w.replaceRPCService(ctx); err != nil {
		return err
	}
	var auth struct {
		State     string `json:"state"`
		HasAPIKey bool   `json:"hasApiKey"`
	}
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	probeErr := w.api.request(probeCtx, "GET", "/api/auth/state", nil, &auth)
	cancel()
	if probeErr == nil && native != nil && w.handoff != nil {
		if err := w.replaceBeamService(ctx); err != nil {
			return err
		}
		probeErr = errors.New("Beam supervisor stopped for standalone setup")
	}
	if probeErr != nil {
		if err := w.task("Starting Beam…", "Beam started", func() error {
			if err := w.run(ctx, w.o.Beam, "--non-interactive", "up"); err != nil {
				return err
			}
			if err := waitFor(ctx, time.Second, func() (bool, error) {
				err := w.api.request(ctx, "GET", "/api/auth/state", nil, &auth)
				return err == nil, nil
			}); err != nil {
				return err
			}
			return nil
		}); err != nil {
			return err
		}
	}
	if err := w.enroll(ctx); err != nil {
		return err
	}
	if err := w.selectWorkspace(ctx); err != nil {
		if errors.Is(err, errWorkspaceSelectionCancelled) {
			printSection(w.c.out, "Setup cancelled", "Run grid-shell-wizard setup to continue later.")
			return nil
		}
		return err
	}
	account, err := w.api.account(ctx)
	if err != nil {
		return err
	}
	if previous.Account != "" && (previous.Account != account || previous.Workspace != w.o.Workspace) {
		return errors.New("Beam identity or workspace differs from the saved setup; inspect before reprovisioning")
	}
	if err := w.configureWebhook(ctx); err != nil {
		return err
	}
	if err := w.task("Checking identity and workspace…", "Identity and workspace verified", func() error { return w.waitContext(ctx, account) }); err != nil {
		return err
	}
	if err := w.step(3, 3, "Set up shell"); err != nil {
		return err
	}

	phase := "operator-configured"
	if w.o.Role == "remote" {
		installer := w.installRPC
		if installer == nil {
			installer = installService
		}
		if err := w.task("Starting remote shell service…", "Remote shell service started", func() error { return installer(ctx, w.o, w.run) }); err != nil {
			return err
		}
		phase = "remote-listening"
	} else {
		listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", w.o.Port))
		if err != nil {
			return fmt.Errorf("operator webhook port is occupied: %w", err)
		}
		listener.Close()
	}
	if native != nil && native.FirmwareManifest != "" && w.o.FirmwareManifest == "" && !w.o.KeepFirmware {
		w.o.FirmwareManifest = filepath.Join(native.root, filepath.FromSlash(native.FirmwareManifest))
	}
	saved := receipt{FirmwareManifest: w.o.FirmwareManifest, SchemaVersion: 1, Role: w.o.Role, Beam: w.o.Beam, RPC: w.o.RPC, Workspace: w.o.Workspace, Serial: previous.Serial, Account: account, Port: w.o.Port, Phase: phase}
	if err := writeJSON(filepath.Join(w.o.State, "setup.json"), saved); err != nil {
		return err
	}
	printSuccess(w.c.out, "Shell configured")
	prepareRadio := !w.o.SkipNode
	if prepareRadio && !w.o.Yes && !w.c.nonInteractive {
		answer, err := w.c.choose("Set up a Node for radio?", []choice{
			{"Set up a Node", "provision"},
			{"Finish setup", "finish"},
		}, "provision")
		if err != nil && !errors.Is(err, huh.ErrUserAborted) {
			return err
		}
		prepareRadio = answer == "provision"
	}
	if prepareRadio {
		printSection(w.c.out, "Optional Node setup")
		if err := w.optionalNode(ctx, &saved); err != nil {
			return fmt.Errorf("shell setup is complete; optional Node provisioning did not complete: %w", err)
		}
	}
	lines := []string{"Role: " + w.o.Role, "Workspace: " + saved.Workspace}
	if saved.Serial != "" {
		lines = append(lines, "Node: "+saved.Serial)
	}
	printSection(w.c.out, "Setup complete", lines...)
	if w.o.Role == "operator" {
		next := []string{"grid-shell", "Select the remote host, then enter /ping."}
		if saved.Serial != "" {
			next = append(next, "To verify radio only:", "grid-shell --channels radio")
		}
		printSection(w.c.out, "Next", next...)
	} else {
		printSection(w.c.out, "Next", "On your operator computer:", "grid-shell", "Select this remote host, then enter /ping.")
	}
	if saved.Serial == "" {
		printSection(w.c.out, "Add radio later (optional)", "grid-shell-wizard provision-node")
	}

	return nil
}
func confirmed(value *bool) bool { return value != nil && *value }
func (w *wizard) rpcCompatible(ctx context.Context) error {
	command := "shell"
	if w.o.Role == "remote" {
		command = "server"
	}
	data, err := w.output(ctx, w.o.RPC, command, "--help")
	if err != nil {
		return fmt.Errorf("check RPC compatibility: %w", err)
	}
	if !containsFlag(data, "-listen-address") {
		return errors.New("RPC binary lacks --listen-address; rebuild the cookbook RPC and refresh its bundled binary")
	}
	return nil
}
func containsFlag(data []byte, flag string) bool {
	return strings.Contains(string(data), flag)
}

func (w *wizard) enroll(ctx context.Context) error {
	var auth struct {
		State     string `json:"state"`
		HasAPIKey bool   `json:"hasApiKey"`
	}
	if err := w.api.request(ctx, "GET", "/api/auth/state", nil, &auth); err != nil {
		return err
	}
	if auth.State == "SignedIn" {
		w.emit("Identity: existing Beam identity")
		return nil
	}
	if auth.HasAPIKey || (auth.State != "SignedOut" && auth.State != "Unknown") {
		return errors.New("Beam has an existing credential or unknown auth state; resolve it in Beam before enrollment")
	}
	var status struct {
		State string `json:"state"`
		URL   string `json:"url"`
		Name  string `json:"apiClientName"`
	}
	if err := w.api.request(ctx, "GET", "/api/auth/sign-in/status", nil, &status); err != nil {
		return err
	}
	if status.State != "Pending" {
		var started struct {
			URL  string `json:"url"`
			Name string `json:"apiClientName"`
		}
		if err := w.api.request(ctx, "POST", "/api/auth/sign-in/start", nil, &started); err != nil {
			return err
		}
		status.URL = started.URL
		status.Name = started.Name
	}
	if err := validateApproval(status.URL); err != nil {
		return err
	}
	printSection(w.c.out, "Approve this computer",
		"", "OPEN THIS APPROVAL LINK IN YOUR BROWSER", "", status.URL, "",
		"Sign in as an organization admin and select the intended workspace.",
		"Setup will continue here after approval.")
	return w.task("Waiting for browser approval…", "Browser approval received", func() error {
		return waitFor(ctx, time.Second, func() (bool, error) {
			if err := w.api.request(ctx, "GET", "/api/auth/state", nil, &auth); err != nil {
				return false, err
			}
			if auth.State == "SignedIn" {
				return true, nil
			}
			if err := w.api.request(ctx, "GET", "/api/auth/sign-in/status", nil, &status); err != nil {
				return false, err
			}
			switch status.State {
			case "Expired", "Failed", "Idle":
				return false, errors.New("Integration enrollment stopped; rerun setup to resume or request a new approval")
			}
			return false, nil
		})
	})
}

var errWorkspaceSelectionCancelled = errors.New("workspace selection cancelled")

func (w *wizard) selectWorkspace(ctx context.Context) error {
	var list workspaceList
	if err := w.api.request(ctx, "GET", "/api/workspaces", nil, &list); err != nil {
		return err
	}
	selected := w.o.Workspace
	if selected == "" {
		selected = list.Active
	}
	if selected == "" || (w.o.Workspace == "" && !w.c.nonInteractive && !w.o.Yes) {
		if len(list.Workspaces) == 0 {
			return errors.New("no workspaces are available to this host's Integration; check its enrollment membership")
		}
		choices := make([]choice, len(list.Workspaces)+1)
		for index, space := range list.Workspaces {
			choices[index] = choice{space.Name + " (" + space.ID + ")", space.ID}
		}
		choices[len(list.Workspaces)] = choice{"Cancel", "cancel"}
		var err error
		selected, err = w.c.choose("Choose workspace", choices, selected)
		if selected == "cancel" || errors.Is(err, huh.ErrUserAborted) {
			return errWorkspaceSelectionCancelled
		}
		if err != nil {
			return err
		}
	}
	valid := false
	for _, space := range list.Workspaces {
		if space.ID == selected {
			valid = true
		}
	}
	if !valid {
		return errors.New("workspace is not available to this host's Integration; check its enrollment membership")
	}
	var activated struct {
		Success bool `json:"success"`
	}
	if err := w.api.request(ctx, "POST", "/api/workspace/activate", map[string]string{"workspaceId": selected}, &activated); err != nil {
		return err
	}
	if !activated.Success {
		return errors.New("workspace activation failed")
	}
	w.o.Workspace = selected
	for _, space := range list.Workspaces {
		if space.ID == selected {
			w.emit("Workspace: " + space.Name + " (" + selected + ")")
		}
	}
	return nil
}
func (w *wizard) assertContext(ctx context.Context, account string) error {
	var list workspaceList
	if err := w.api.request(ctx, "GET", "/api/workspaces", nil, &list); err != nil {
		return err
	}
	current, err := w.api.account(ctx)
	if err != nil {
		return err
	}
	if current != account || list.Active != w.o.Workspace {
		return errors.New("Beam identity or workspace changed during setup; rerun")
	}
	return nil
}
func (w *wizard) configureWebhook(ctx context.Context) error {
	var p properties
	if err := w.api.request(ctx, "GET", "/api/properties", nil, &p); err != nil {
		return err
	}
	saved, live, pending := p.webhook()
	if sameWebhook(saved, w.o.Port) && sameWebhook(live, w.o.Port) && !pending {
		return nil
	}
	conflict := (saved != "" && !sameWebhook(saved, w.o.Port)) || (live != "" && !sameWebhook(live, w.o.Port))
	if conflict && !w.o.ReplaceWebhook {
		if w.c.nonInteractive {
			return errors.New("another webhook consumer is configured; use --replace-webhook only if you intend to replace it")
		}
		if err := w.c.confirm("Replace Beam's existing webhook destination", false); err != nil {
			return err
		}
	}
	backup := filepath.Join(w.o.State, "webhook-before.json")
	if _, err := os.Lstat(backup); os.IsNotExist(err) {
		if err := writeJSON(backup, struct {
			Saved string `json:"saved"`
			Live  string `json:"live"`
		}{saved, live}); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if err := w.api.request(ctx, "POST", "/api/properties", map[string]any{"updates": map[string]string{"webhook-address": webhookURL(w.o.Port)}}, nil); err != nil {
		return err
	}
	return w.task("Applying shell connection settings…", "Shell connection settings applied", func() error {
		restartErr := w.api.request(ctx, "POST", "/api/restart", nil, nil)
		if restartErr != nil && !errors.Is(restartErr, io.EOF) && !errors.Is(restartErr, io.ErrUnexpectedEOF) && !errors.Is(restartErr, syscall.ECONNRESET) {
			return restartErr
		}
		ready, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		var readinessErr error
		if err := waitFor(ready, time.Second, func() (bool, error) {
			readinessErr = w.api.checkWebhook(ready, w.o.Port)
			return readinessErr == nil, nil
		}); err != nil {
			if restartErr != nil {
				return fmt.Errorf("Beam webhook did not become ready after restart (%v): %v: %w", restartErr, readinessErr, err)
			}
			return fmt.Errorf("Beam webhook did not become ready after restart: %v: %w", readinessErr, err)
		}
		return nil
	})
}
func executable(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return fmt.Errorf("not an executable: %s", path)
	}
	return nil
}

func (w *wizard) waitContext(ctx context.Context, account string) error {
	ready, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return waitFor(ready, time.Second, func() (bool, error) {
		var auth struct {
			State string `json:"state"`
		}
		if err := w.api.request(ready, "GET", "/api/auth/state", nil, &auth); err != nil || auth.State != "SignedIn" {
			return false, nil
		}
		var spaces workspaceList
		if err := w.api.request(ready, "GET", "/api/workspaces", nil, &spaces); err != nil {
			return false, nil
		}
		id, err := w.api.account(ready)
		if err != nil || spaces.Active == "" {
			return false, nil
		}
		if id != account || spaces.Active != w.o.Workspace {
			return false, errors.New("Beam identity or workspace changed during shell setup")
		}
		return true, nil
	})
}
