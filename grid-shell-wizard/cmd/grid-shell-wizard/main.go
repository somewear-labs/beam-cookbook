package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/charmbracelet/huh"
	"github.com/charmbracelet/x/term"
)

const usage = `Grid Remote Shell Setup

  grid-shell [--channels radio] [--delivery auto|reliable|best-effort]
  grid-rpc [--state DIR] [RPC arguments...]

Setup and management:
  grid-shell-wizard version | --version | -v
  grid-shell-wizard setup --role remote
  grid-shell-wizard setup --role operator --backup
  grid-shell-wizard setup --role operator --beam /path/to/beam --rpc /path/to/rpc
  grid-shell-wizard upgrade [--check] [--yes]
  grid-shell-wizard uninstall [--dry-run] [--wizard-only | --purge] [--yes]
  grid-shell-wizard connect
  grid-shell-wizard dfu-node [--serial NODE_SERIAL] [--check]
  grid-shell-wizard provision-node [--serial NODE_SERIAL]
  grid-shell-wizard backup

Run without arguments to open the interactive menu. Each computer needs its own
Beam identity in the same workspace. A Node is optional and adds radio transport.

Remote: Linux with a user systemd session.
Operator: Linux or macOS.

Use setup --help for options. See GETTING_STARTED.md for the provisioning
recipe, backup option, optional firmware/USB preparation, and radio verification.
`

type deviceOptions struct {
	USBPort          string
	FirmwareManifest string
	HardwareFlavor   string
	KeepFirmware     bool
}

func deviceFlags(f *flag.FlagSet, o *deviceOptions) {
	f.StringVar(&o.USBPort, "usb-port", "", "Node command port; defaults to the discovered USB port")
	f.StringVar(&o.FirmwareManifest, "firmware-manifest", "", "Hardware-matched firmware JSON with versions and SHA256 checksums")
	f.StringVar(&o.HardwareFlavor, "hardware-flavor", "", "Known Node hardware for recovery-only DFU: pc01, pc02, or pc04")
	f.BoolVar(&o.KeepFirmware, "keep-firmware", false, "Explicitly retain the inspected Node firmware")
}

type options struct {
	deviceOptions
	Role, Bundle, ManifestSHA, Beam, RPC, State, Workspace, Serial, ReplaceService, ReplaceRPCService      string
	Port                                                                                                   int
	NonInteractive, Yes, AutoProgress, ReplaceWebhook, DryRun, Backup, SkipBackup, SkipNode, ProvisionNode bool
	Wait                                                                                                   time.Duration
}
type receipt struct {
	FirmwareManifest string `json:"firmwareManifest,omitempty"`
	SchemaVersion    int    `json:"schemaVersion"`
	Role             string `json:"role"`
	Beam             string `json:"beam"`
	RPC              string `json:"rpc"`
	Workspace        string `json:"workspaceId"`
	Serial           string `json:"serial,omitempty"`
	Account          string `json:"accountId"`
	Port             int    `json:"webhookPort"`
	Phase            string `json:"phase"`
	RadioVerified    bool   `json:"radioVerified"`
}
type console struct {
	terminalInput  *os.File
	ctx            context.Context
	input          *bufio.Reader
	out            io.Writer
	nonInteractive bool
}

func (c *console) ask(label string) (string, error) {
	if c.nonInteractive {
		return "", fmt.Errorf("%s: supply the required flag in non-interactive mode", label)
	}
	if c.formsEnabled() {
		var value string
		fmt.Fprintln(c.out)
		if err := c.form(huh.NewInput().Title(label).Prompt("> ").Value(&value)); err != nil {
			return "", fmt.Errorf("input cancelled: %w", err)
		}
		return strings.TrimSpace(value), nil
	}
	fmt.Fprintln(c.out)
	printWrapped(c.out, label, "")
	fmt.Fprint(c.out, "> ")
	text, err := c.input.ReadString('\n')
	if !terminalOutput(c.out) {
		fmt.Fprintln(c.out)
	}
	if err != nil {
		return "", fmt.Errorf("input cancelled: %w", err)
	}
	return strings.TrimSpace(text), nil
}
func (c *console) context() context.Context {
	if c.ctx != nil {
		return c.ctx
	}
	return context.Background()
}

func (c *console) yesNo(label string, defaultYes bool) (bool, error) {
	if c.nonInteractive {
		return false, fmt.Errorf("%s: supply the required flag in non-interactive mode", label)
	}
	if c.formsEnabled() {
		value := defaultYes
		fmt.Fprintln(c.out)
		err := c.binaryForm(label, "Yes", "No", &value, huh.NewDefaultKeyMap())
		if err != nil {
			return false, fmt.Errorf("input cancelled: %w", err)
		}
		return value, nil
	}
	choices := " [y/N]"
	if defaultYes {
		choices = " [Y/n]"
	}
	answer, err := c.ask(label + choices)
	if err != nil {
		return false, err
	}
	switch strings.ToLower(answer) {
	case "":
		return defaultYes, nil
	case "y", "yes":
		return true, nil
	case "n", "no":
		return false, nil
	default:
		return false, errors.New("answer yes or no")
	}
}

func (c *console) yesSkip(label string) (bool, error) {
	if c.nonInteractive {
		return false, fmt.Errorf("%s: supply the required flag in non-interactive mode", label)
	}
	if c.formsEnabled() {
		update := false
		fmt.Fprintln(c.out)
		if err := c.binaryForm(label, "Yes", "Skip", &update, huh.NewDefaultKeyMap()); err != nil {
			return false, fmt.Errorf("input cancelled: %w", err)
		}
		return update, nil
	}
	answer, err := c.ask(label + " [y/S]")
	if err != nil {
		return false, err
	}
	switch strings.ToLower(answer) {
	case "y", "yes":
		return true, nil
	case "", "s", "skip", "n", "no":
		return false, nil
	default:
		return false, errors.New("answer yes or skip")
	}
}

func (c *console) confirm(label string, yes bool) error {
	if yes {
		return nil
	}
	confirmed, err := c.yesNo(label, false)
	if err != nil {
		return err
	}
	if !confirmed {
		return errors.New("setup cancelled")
	}
	return nil
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(runLoggedWizard(ctx, os.Args[0], os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
func execute(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	defaultState := filepath.Join(home, ".local", "share", "somewear", "grid-shell")
	c := &console{input: bufio.NewReader(in), out: out, ctx: ctx}
	if file, ok := in.(*os.File); ok && term.IsTerminal(file.Fd()) {
		c.terminalInput = file
	}
	if len(args) == 0 {
		if !c.formsEnabled() {
			fmt.Fprint(out, usage)
			return nil
		}
		selection, err := c.choose("Grid Shell Wizard", []choice{
			{"Set up Grid Shell (operator or remote)", "setup"},
			{"Connect to a remote shell", "connect"},
			{"Provision a Node", "provision-node"},
			{"Upgrade Beam and Grid Shell", "upgrade"},
			{"Back up this installation", "backup"},
			{"Uninstall", "uninstall"},
			{"Show versions", "version"},
			{"Help", "help"},
			{"Exit", "exit"},
		}, "setup")
		if errors.Is(err, huh.ErrUserAborted) || selection == "exit" {
			return nil
		}
		if err != nil {
			return err
		}
		diagnosticRecord(ctx, "INFO", "Wizard", "execute: selected menu command; command="+selection)
		args = []string{selection}
	}
	if args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(out, usage)
		return nil
	}
	if args[0] == "version" || args[0] == "--version" || args[0] == "-v" {
		if len(args) != 1 {
			return errors.New("version does not take arguments")
		}
		version, err := programVersion()
		if err != nil {
			return err
		}
		fmt.Fprintln(out, "grid-shell-wizard", displayProgramVersion(version))
		fmt.Fprintln(out, "Beam", installedBeamVersion(ctx, home, defaultState))
		return nil
	}
	if args[0] == "upgrade" || args[0] == "update" {
		return executeUpgrade(ctx, args[1:], defaultState, c)
	}
	if args[0] == "uninstall" {
		return executeUninstall(ctx, args[1:], home, defaultState, c)
	}
	if args[0] == "backup" {
		f := flag.NewFlagSet("backup", flag.ContinueOnError)
		f.SetOutput(out)
		state := f.String("state", defaultState, "Existing shell setup state directory")
		beam := f.String("beam", "", "Beam launcher to back up; defaults to the saved setup")
		rpc := f.String("rpc", "", "RPC command to back up; defaults to the saved setup")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		if saved, err := loadSetup(*state); err == nil {
			if *beam == "" {
				*beam = saved.Beam
			}
			if *rpc == "" {
				*rpc = saved.RPC
			}
		}
		if *beam == "" {
			*beam = defaultBeam(home)
		}
		if *rpc == "" {
			*rpc = filepath.Join(home, ".local", "bin", "rpc")
		}
		api, _ := newAPI("http://127.0.0.1:9091")
		path, err := backupInstallation(ctx, *state, *beam, *rpc, home, api)
		if err != nil {
			return err
		}
		printSection(out, "Backup saved", path)
		return nil
	}
	if args[0] == "dfu-node" {
		return executeDFU(ctx, args[1:], home, c)
	}
	if args[0] == "provision-node" {
		f := flag.NewFlagSet("provision-node", flag.ContinueOnError)
		f.SetOutput(out)
		state := f.String("state", defaultState, "Completed shell setup state directory")
		serial := f.String("serial", "", "Expected attached Node serial")
		var device deviceOptions
		deviceFlags(f, &device)
		yes := f.Bool("yes", false, "Authorize provisioning the selected Node")
		autoProgress := f.Bool("auto-progress", true, "Continue between steps automatically; use --auto-progress=false to pause")
		nonInteractive := f.Bool("non-interactive", false, "Require flags instead of prompts")
		wait := f.Duration("wait-timeout", 15*time.Minute, "Maximum device preparation and provisioning time")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		if *wait <= 0 {
			return errors.New("wait-timeout must be positive")
		}
		if device.KeepFirmware && device.FirmwareManifest != "" {
			return errors.New("choose --keep-firmware or --firmware-manifest")
		}
		if err := validateHardwareFlavor(device); err != nil {
			return err
		}
		if *nonInteractive && (!*yes || *serial == "") {
			return errors.New("non-interactive Node provisioning requires --yes and --serial")
		}
		c.nonInteractive = *nonInteractive
		absolute, err := filepath.Abs(*state)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(ctx, *wait)
		defer cancel()
		c.ctx = ctx
		return provisionSavedNode(ctx, absolute, *serial, *yes, *autoProgress, device, c)
	}
	if args[0] == "connect" {
		return executeShell(ctx, "connect", args[1:], defaultState, out, connectSelected, runCommand)
	}
	if args[0] != "setup" {
		return errors.New("unknown command; use --help")
	}
	f := flag.NewFlagSet("setup", flag.ContinueOnError)
	f.SetOutput(out)
	var o options
	deviceFlags(f, &o.deviceOptions)
	f.StringVar(&o.Role, "role", "", "operator or remote")
	f.StringVar(&o.Bundle, "bundle", "", "Installation bundle; defaults beside the installed wizard")
	f.StringVar(&o.ManifestSHA, "manifest-sha256", "", "Trusted SHA256 of the bundle's SHA256SUMS file")
	f.StringVar(&o.Beam, "beam", defaultBeam(home), "Installed Beam launcher; ignored when installing a bundle")
	f.StringVar(&o.RPC, "rpc", "", "Installed RPC binary; otherwise use the verified bundle's platform binary")
	f.StringVar(&o.State, "state", defaultState, "Private setup state directory")
	f.StringVar(&o.Workspace, "workspace", "", "Workspace ID; otherwise retain active workspace or prompt")
	f.StringVar(&o.Serial, "serial", "", "Expected Node serial; supplying it requests optional radio provisioning")
	f.IntVar(&o.Port, "webhook-port", 0, "Webhook port; defaults to remote 8081 or operator 8080")
	f.BoolVar(&o.SkipNode, "skip-node", false, "Finish shell setup without scanning or provisioning a Node")
	f.BoolVar(&o.ProvisionNode, "provision-node", false, "Also provision an attached Node for radio")
	f.BoolVar(&o.NonInteractive, "non-interactive", false, "Require flags instead of prompts; browser approval may still be needed")
	f.BoolVar(&o.Yes, "yes", false, "Authorize setup and provisioning of the explicitly selected serial/workspace")
	f.BoolVar(&o.AutoProgress, "auto-progress", true, "Continue between steps automatically; use --auto-progress=false to pause")
	f.BoolVar(&o.ReplaceWebhook, "replace-webhook", false, "Replace another Beam webhook destination")
	f.StringVar(&o.ReplaceRPCService, "replace-rpc-service", "", "Explicit user systemd service owning the remote webhook port to back up and replace")
	f.StringVar(&o.ReplaceService, "replace-beam-service", "", "Explicit user systemd service to back up and replace with standalone Beam")
	f.BoolVar(&o.Backup, "backup", false, "Back up existing installation/configuration before changes")
	f.BoolVar(&o.SkipBackup, "skip-backup", false, "Skip the guided backup offer")
	f.BoolVar(&o.DryRun, "dry-run", false, "Check local artifacts and print the plan without changing files or services")
	f.DurationVar(&o.Wait, "wait-timeout", 15*time.Minute, "Overall setup timeout, including browser approval")
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	c.nonInteractive = o.NonInteractive
	if o.Role == "" {
		value, err := c.choose("Which computer are you setting up?", []choice{
			{"Operator — connect to a remote shell", "operator"},
			{"Remote — accept shell connections", "remote"},
			{"Cancel", "cancel"},
		}, "operator")
		if errors.Is(err, huh.ErrUserAborted) || value == "cancel" {
			return nil
		}
		if err != nil {
			return err
		}
		o.Role = value
	}
	if o.Role != "operator" && o.Role != "remote" {
		return errors.New("role must be operator or remote")
	}
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		return errors.New("setup supports Linux and macOS")
	}
	if o.Role == "remote" && runtime.GOOS != "linux" {
		return errors.New("persistent remote setup currently requires Linux/systemd")
	}
	if os.Geteuid() == 0 {
		return errors.New("run as the host user, without sudo; Beam and RPC must share that user's identity and files")
	}
	if o.Port == 0 {
		o.Port = 8080
		if o.Role == "remote" {
			o.Port = 8081
		}
	}
	if o.Port < 1024 || o.Port > 65535 || o.Port == 9091 {
		return errors.New("choose an unprivileged webhook port different from Beam's API port 9091")
	}
	if o.Wait <= 0 {
		return errors.New("wait-timeout must be positive")
	}
	if o.NonInteractive && (!o.Yes || o.Workspace == "") && !o.DryRun {
		return errors.New("non-interactive setup requires --yes and --workspace")
	}
	if o.KeepFirmware && o.FirmwareManifest != "" {
		return errors.New("choose --keep-firmware or --firmware-manifest")
	}
	if err := validateHardwareFlavor(o.deviceOptions); err != nil {
		return err
	}
	if o.SkipNode && (o.ProvisionNode || o.Serial != "" || o.USBPort != "" || o.FirmwareManifest != "" || o.KeepFirmware) {
		return errors.New("--skip-node cannot be combined with --provision-node or --serial")
	}
	if o.NonInteractive && o.ProvisionNode && o.Serial == "" && !o.DryRun {
		return errors.New("non-interactive Node provisioning requires --serial")
	}
	if o.Backup && o.SkipBackup {
		return errors.New("choose --backup or --skip-backup")
	}
	useExisting := false
	f.Visit(func(value *flag.Flag) {
		if value.Name == "beam" || value.Name == "rpc" {
			useExisting = true
		}
	})
	if o.Bundle == "" && !useExisting {
		executable, err := os.Executable()
		if err != nil {
			return err
		}
		candidate, err := installedBundle(executable)
		if err != nil {
			return err
		}
		o.Bundle = candidate
	}
	if o.Bundle == "" && !o.NonInteractive {
		if _, err := os.Stat(o.Beam); os.IsNotExist(err) {
			value, err := c.ask("Extracted sensor bundle directory")
			if err != nil {
				return err
			}
			if value == "" {
				return errors.New("provide a sensor bundle or an installed Beam launcher")
			}
			o.Bundle = value
		}
	}
	if o.Bundle != "" && o.ManifestSHA == "" && !o.NonInteractive && !isNativeBundle(o.Bundle) {
		value, err := c.ask("Trusted SHA-256 of the bundle's SHA256SUMS file")
		if err != nil {
			return err
		}
		o.ManifestSHA = value
	}
	if o.Bundle == "" && o.ManifestSHA != "" {
		return errors.New("--manifest-sha256 requires --bundle")
	}
	if o.Bundle == "" && o.RPC == "" {
		if path, err := exec.LookPath("rpc"); err == nil {
			o.RPC = path
		} else {
			o.RPC = filepath.Join(home, ".local", "bin", "rpc")
		}
	}
	for _, p := range []*string{&o.State, &o.Beam, &o.RPC, &o.Bundle, &o.FirmwareManifest} {
		if *p != "" {
			value, err := filepath.Abs(*p)
			if err != nil {
				return err
			}
			*p = value
		}
	}
	ctx, cancel := context.WithTimeout(ctx, o.Wait)
	defer cancel()
	api, _ := newAPI("http://127.0.0.1:9091")
	c.ctx = ctx
	w := wizard{o: o, api: api, c: c, run: func(ctx context.Context, name string, args ...string) error {
		return runWizardCommand(ctx, o.State, name, args...)
	}, output: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return captureWizardCommand(ctx, o.State, name, args...)
	}, emit: func(phase string) { printStatus(out, phase) }}
	return w.setup(ctx)
}

type commandRunner func(context.Context, string, ...string) error

func captureWizardCommand(ctx context.Context, state, name string, args ...string) ([]byte, error) {
	started := time.Now()
	label := filepath.Base(name)
	if len(args) > 0 {
		label += " " + strings.Join(args[:min(len(args), 3)], " ")
	}
	diagnosticRecord(ctx, "DEBUG", "Command", "captureWizardCommand: start; command="+label)
	command := exec.CommandContext(ctx, name, args...)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	level := "DEBUG"
	result := "complete"
	if err != nil {
		level = "ERROR"
		result = "failed"
	}
	message := fmt.Sprintf("captureWizardCommand: %s; command=%s; duration=%s; stdoutBytes=%d; stderrBytes=%d", result, label, time.Since(started).Truncate(time.Millisecond), len(output), stderr.Len())
	if err != nil {
		message += "; error=" + err.Error()
	}
	diagnosticRecord(ctx, level, "Command", message)
	if stderr.Len() > 0 {
		detail := stderr.String()
		if len(detail) > 4096 {
			detail = detail[:4096]
		}
		diagnosticRecord(ctx, level, "Command", "captureWizardCommand: stderr; command="+label+"; text="+detail)
	}
	log := filepath.Join(state, "last-command.log")
	contents := append(append([]byte(nil), output...), stderr.Bytes()...)
	if logErr := atomicWrite(log, contents, 0600); logErr != nil {
		return nil, fmt.Errorf("save command output: %w", logErr)
	}
	if err != nil {
		return output, fmt.Errorf("%s failed; details: %s: %w", filepath.Base(name), log, err)
	}
	return output, nil
}

func runWizardCommand(ctx context.Context, state, name string, args ...string) error {
	_, err := captureWizardCommand(ctx, state, name, args...)
	return err
}

func runCommand(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s failed: %w", filepath.Base(name), err)
	}
	return nil
}
func captureCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stderr = os.Stderr
	data, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s failed: %w", filepath.Base(name), err)
	}
	return data, nil
}

type connectOptions struct {
	Channels, Delivery string
	Timeout            time.Duration
	Diagnostics        bool
}

func connect(ctx context.Context, state string, run commandRunner) error {
	return connectSelected(ctx, state, connectOptions{Timeout: 3 * time.Minute}, run)
}
func connectSelected(ctx context.Context, state string, selection connectOptions, run commandRunner) error {
	saved, err := loadSetup(state)
	if err != nil {
		return err
	}
	api, _ := newAPI("http://127.0.0.1:9091")
	return connectWithAPI(ctx, saved, api, selection, run)
}
func connectWithAPI(ctx context.Context, saved receipt, api *localAPI, selection connectOptions, run commandRunner) error {
	if saved.Role != "operator" || saved.Phase != "operator-configured" {
		return errors.New("complete operator setup first")
	}
	if selection.Timeout <= 0 {
		return errors.New("timeout must be positive")
	}
	if selection.Channels != "" {
		for _, channel := range strings.Split(selection.Channels, ",") {
			switch strings.TrimSpace(channel) {
			case "radio", "cellular", "satellite", "lan":
			default:
				return errors.New("channels must be radio, cellular, satellite, or lan")
			}
		}
	}
	switch selection.Delivery {
	case "", "auto", "reliable", "best-effort":
	default:
		return errors.New("delivery must be auto, reliable, or best-effort")
	}
	var current workspaceList
	if err := api.request(ctx, "GET", "/api/workspaces", nil, &current); err != nil {
		return err
	}
	if current.Active != saved.Workspace {
		return errors.New("Beam workspace changed; rerun setup before connecting")
	}
	account, err := api.account(ctx)
	if err != nil {
		return err
	}
	if account != saved.Account {
		return errors.New("Beam identity changed; rerun setup before connecting")
	}
	if err := api.checkWebhook(ctx, saved.Port); err != nil {
		return err
	}
	if strings.TrimSpace(selection.Channels) == "radio" {
		var network networkState
		if err := api.request(ctx, "GET", "/api/device/network", nil, &network); err != nil {
			return err
		}
		if network.ConnectionState != "Connected" || network.Serial == "" || (saved.Serial != "" && network.Serial != saved.Serial) {
			return errors.New("radio-only connections require the intended Node; connect it or omit --channels radio to use Beam's available transports")
		}
	}
	args := []string{"shell", "--listen-address", "127.0.0.1", "--webhook-port", strconv.Itoa(saved.Port), "--timeout", selection.Timeout.String()}
	if selection.Channels != "" {
		args = append(args, "--channels", selection.Channels)
	}
	if selection.Delivery != "" {
		args = append(args, "--delivery", selection.Delivery)
	}
	if selection.Diagnostics {
		args = append(args, "--diagnostics")
	}
	return run(ctx, saved.RPC, args...)
}

func defaultBeam(home string) string {
	if path, err := exec.LookPath("beam"); err == nil {
		return path
	}
	return filepath.Join(home, ".local", "bin", "beam")
}
func isNativeBundle(path string) bool {
	info, err := os.Stat(filepath.Join(path, "install.json"))
	return err == nil && info.Mode().IsRegular()
}

func installedBundle(executable string) (string, error) {
	executable, err := filepath.EvalSymlinks(executable)
	if err != nil {
		return "", err
	}
	candidate := filepath.Join(filepath.Dir(executable), "bundle")
	if isNativeBundle(candidate) {
		return candidate, nil
	}
	return "", nil
}
