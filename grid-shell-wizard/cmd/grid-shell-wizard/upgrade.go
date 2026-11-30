package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/charmbracelet/huh"
)

type upgradeOptions struct {
	Bundle, FileServer string
	Check              bool
}

func executeUpgrade(ctx context.Context, args []string, state string, c *console) error {
	f := flag.NewFlagSet("upgrade", flag.ContinueOnError)
	f.SetOutput(c.out)
	var o options
	var u upgradeOptions
	f.StringVar(&o.State, "state", state, "Completed shell setup state directory")
	f.StringVar(&u.Bundle, "bundle", "", "Verified native bundle directory; otherwise download the latest release")
	f.StringVar(&u.FileServer, "file-server", "", "Override the installed wizard's configured file server")
	f.BoolVar(&u.Check, "check", false, "Show software changes without changing the installation")
	f.BoolVar(&o.Yes, "yes", false, "Apply the software upgrade with the default backup")
	f.BoolVar(&o.Backup, "backup", false, "Back up installation and configuration before changes")
	f.BoolVar(&o.SkipBackup, "skip-backup", false, "Skip the installation backup")
	f.BoolVar(&o.NonInteractive, "non-interactive", false, "Require flags instead of prompts")
	f.DurationVar(&o.Wait, "wait-timeout", 15*time.Minute, "Overall upgrade timeout")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected upgrade arguments")
	}
	if o.Wait <= 0 {
		return errors.New("wait-timeout must be positive")
	}
	if o.Backup && o.SkipBackup {
		return errors.New("choose --backup or --skip-backup")
	}
	if u.Bundle != "" && u.FileServer != "" {
		return errors.New("choose --bundle or --file-server")
	}
	if o.NonInteractive && !o.Yes && !u.Check {
		return errors.New("non-interactive upgrade requires --yes")
	}
	if os.Geteuid() == 0 {
		return errors.New("run upgrades as the normal Beam user, without sudo")
	}
	var err error
	o.State, err = filepath.Abs(o.State)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, o.Wait)
	defer cancel()
	c.ctx, c.nonInteractive = ctx, o.NonInteractive
	api, _ := newAPI("http://127.0.0.1:9091")
	w := wizard{o: o, api: api, c: c, run: func(ctx context.Context, name string, args ...string) error {
		return runWizardCommand(ctx, o.State, name, args...)
	}, output: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return captureWizardCommand(ctx, o.State, name, args...)
	}}
	return w.upgrade(ctx, u)
}

func upgradeState(state string) (receipt, error) {
	var empty receipt
	for current := filepath.Clean(state); ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil {
			return empty, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return empty, errors.New("upgrade state path contains a symlink")
		}
		if current == filepath.Clean(state) {
			stat, ok := info.Sys().(*syscall.Stat_t)
			if !info.IsDir() || info.Mode().Perm()&0077 != 0 || !ok || stat.Uid != uint32(os.Geteuid()) {
				return empty, errors.New("upgrade state must be private and owned by the current user")
			}
		}
		if current == filepath.Dir(current) {
			break
		}
	}
	saved, err := loadSetup(state)
	if err != nil {
		return saved, fmt.Errorf("complete shell setup before upgrading: %w", err)
	}
	phase := "operator-configured"
	if saved.Role == "remote" {
		phase = "remote-listening"
	}
	if saved.Phase != phase || saved.Account == "" || saved.Workspace == "" || saved.Port < 1024 || saved.Port > 65535 || saved.Port == 9091 {
		return saved, errors.New("complete shell setup before upgrading")
	}
	return saved, nil
}

func ownedUpgradePackage(state, command string) (nativePackage, error) {
	var p nativePackage
	root := filepath.Join(state, "software")
	rel, err := filepath.Rel(root, command)
	if err != nil || !safeRelative(filepath.ToSlash(rel)) {
		return p, errors.New("upgrade requires software installed by this wizard; complete native bundle setup first")
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) < 2 || !shaPattern.MatchString(parts[0]) {
		return p, errors.New("saved software is not a managed native installation")
	}
	packageRoot := filepath.Join(root, parts[0])
	if _, err := regularBundleFile(root, filepath.ToSlash(rel)); err != nil {
		return p, err
	}
	if err := readJSON(filepath.Join(packageRoot, ".grid-shell-package.json"), &p); err != nil {
		return p, err
	}
	if p.SHA256 != parts[0] || p.Command != strings.Join(parts[1:], "/") || !safeRelative(p.Source) || !safeRelative(p.Command) {
		return p, errors.New("saved software package does not match its receipt")
	}
	if err := executable(command); err != nil {
		return p, err
	}
	return p, nil
}

func (w *wizard) upgradeContext(ctx context.Context, saved receipt) error {
	if err := w.assertContext(ctx, saved.Account); err != nil {
		return fmt.Errorf("upgrade requires the saved Beam identity and workspace: %w", err)
	}
	if err := w.api.checkWebhook(ctx, saved.Port); err != nil {
		return fmt.Errorf("upgrade requires the saved webhook: %w", err)
	}
	return nil
}

func (w *wizard) upgradeRPCOwner(ctx context.Context) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	path := filepath.Join(home, ".config", "systemd", "user", serviceName)
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("upgrade requires the wizard's existing remote shell service: %w", err)
	}
	if !info.Mode().IsRegular() {
		return errors.New("remote shell service must be a regular file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	expected, err := serviceUnit(w.o)
	if err != nil {
		return err
	}
	legacy, err := legacyServiceUnit(w.o)
	if err != nil {
		return err
	}
	if string(data) != string(expected) && string(data) != string(legacy) {
		return errors.New("remote shell service differs from the saved setup; upgrade will not adopt another service")
	}
	current, err := w.rpcRuntime(ctx)
	if err != nil {
		return err
	}
	if current.Runtime.ExecutablePath != w.o.RPC {
		return errors.New("remote shell listener differs from the saved setup")
	}
	group, err := w.readCgroup(current.Process.PID)
	if err != nil {
		return err
	}
	if serviceForCgroup(group) != serviceName {
		return errors.New("remote shell listener is not owned by the wizard's service")
	}
	return nil
}

func (w *wizard) upgrade(ctx context.Context, u upgradeOptions) error {
	w.o.AutoProgress = true
	printSection(w.c.out, "Grid Remote Shell", "Software upgrade")
	if err := w.step(1, 3, "Check existing setup and release"); err != nil {
		return err
	}
	saved, err := upgradeState(w.o.State)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errors.New("Grid Shell is not set up. To install Beam and Grid Shell, run grid-shell-wizard setup")
		}
		return err
	}
	w.o.Role, w.o.Beam, w.o.RPC, w.o.Workspace, w.o.Port = saved.Role, saved.Beam, saved.RPC, saved.Workspace, saved.Port
	if saved.Role == "remote" && runtime.GOOS != "linux" {
		return errors.New("remote upgrades require Linux/systemd")
	}
	oldBeam, err := ownedUpgradePackage(w.o.State, saved.Beam)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("the saved Beam installation is missing. To reinstall, run grid-shell-wizard setup --role %s", saved.Role)
		}
		return err
	}
	oldRPC, err := ownedUpgradePackage(w.o.State, saved.RPC)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("the saved Grid Shell installation is missing. To reinstall, run grid-shell-wizard setup --role %s", saved.Role)
		}
		return err
	}
	if err := w.upgradeContext(ctx, saved); err != nil {
		return err
	}
	root := u.Bundle
	var wizardUpdate *launcherUpdate
	if root == "" {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		server, err := configuredUpgradeServer(exe, u.FileServer)
		if err != nil {
			return err
		}
		var downloaded downloadedUpgrade
		err = w.task("Downloading upgrade files…", "Upgrade files downloaded", func() error {
			downloaded, err = downloadUpgradeBundle(ctx, server, saved.Role)
			return err
		})
		if err != nil {
			return err
		}
		defer downloaded.cleanup()
		root = downloaded.bundle
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		wizardUpdate, err = planLauncherUpdate(home, exe, downloaded)
		if err != nil {
			return err
		}
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return err
	}
	bundle, err := readNativeBundle(root)
	if err != nil {
		return err
	}
	beamChanged := oldBeam.SHA256 != bundle.Beam.SHA256 || oldBeam.Command != bundle.Beam.Command
	rpcChanged := oldRPC.SHA256 != bundle.GridShell.SHA256 || oldRPC.Command != bundle.GridShell.Command
	if !beamChanged && !rpcChanged && wizardUpdate == nil {
		printSuccess(w.c.out, "No updates available")
		return nil
	}
	var release struct {
		BeamVersion string `json:"beamVersion"`
		RPCBuild    string `json:"rpcBuild"`
	}
	if err := readJSON(filepath.Join(filepath.Dir(root), "grid-shell-wizard.json"), &release); err != nil {
		release.BeamVersion, release.RPCBuild = "", ""
	}
	changes := []string{}
	if wizardUpdate != nil {
		changes = append(changes, "Grid Shell Wizard: "+wizardUpdate.from+" → "+wizardUpdate.to)
	}
	if beamChanged {
		installed := beamVersionHash.ReplaceAllString(executableVersion(ctx, saved.Beam), " (${1})")
		if !previewBeamVersion.MatchString(installed) || !previewBeamVersion.MatchString(release.BeamVersion) {
			installed, release.BeamVersion = "", ""
		}
		changes = append(changes, upgradeChange("Beam", installed, release.BeamVersion, oldBeam, bundle.Beam))
	}
	if rpcChanged {
		installed, incoming := "", ""
		if digest, err := executableHash(saved.RPC); err == nil && shortBuildHash.MatchString(release.RPCBuild) {
			installed, incoming = "build ("+digest[:12]+")", "build ("+release.RPCBuild+")"
		}
		changes = append(changes, upgradeChange("Grid Shell", installed, incoming, oldRPC, bundle.GridShell))
	}
	printSection(w.c.out, "Available updates", changes...)
	if u.Check {
		return nil
	}
	if !w.o.Yes {
		action, err := w.c.choose("Apply these software updates?", []choice{
			{"Update", "update"},
			{"Cancel", "cancel"},
		}, "cancel")
		if err != nil && !errors.Is(err, huh.ErrUserAborted) {
			return err
		}
		if action != "update" {
			fmt.Fprintln(w.c.out, "Upgrade cancelled.")
			return nil
		}
	}
	if wizardUpdate != nil {
		var releaseLock func()
		if err := w.task("Preparing the wizard update…", "Wizard update verified", func() error {
			var err error
			releaseLock, err = wizardUpdate.stage(ctx)
			return err
		}); err != nil {
			if releaseLock != nil {
				releaseLock()
			}
			return err
		}
		defer releaseLock()
		bundle.root = filepath.Join(filepath.Dir(wizardUpdate.next), "bundle")
		if !beamChanged && !rpcChanged {
			if err := wizardUpdate.activate(); err != nil {
				return err
			}
			printSuccess(w.c.out, "Grid Shell Wizard updated")
			return nil
		}
	}
	unlock, err := lockState(w.o.State)
	if err != nil {
		return err
	}
	defer unlock()
	current, err := upgradeState(w.o.State)
	if err != nil {
		return err
	}
	if current != saved {
		return errors.New("setup receipt changed while checking the release; retry upgrade")
	}
	if err := w.upgradeContext(ctx, saved); err != nil {
		return err
	}
	if beamChanged {
		current, err := w.runningBeam(ctx)
		if err != nil {
			return err
		}
		if !sameBeamRuntime(current.Runtime.ExecutablePath, saved.Beam) {
			return errors.New("running Beam differs from the saved setup; no process was stopped")
		}
	}
	if rpcChanged && saved.Role == "remote" {
		if err := w.upgradeRPCOwner(ctx); err != nil {
			return err
		}
	}
	if err := w.step(2, 3, "Back up and install software"); err != nil {
		return err
	}
	if w.o.Yes && !w.o.SkipBackup {
		w.o.Backup = true
	}
	if err := w.offerBackup(ctx); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(w.o.State, "setup-before-upgrade.json"), saved); err != nil {
		return err
	}
	var beam, rpc string
	if err := w.task("Installing software updates…", "Software updates installed", func() error {
		beam, rpc, err = bundle.install(ctx, w.o.State)
		return err
	}); err != nil {
		return err
	}
	w.o.Beam, w.o.RPC = beam, rpc
	if err := w.rpcCompatible(ctx); err != nil {
		return err
	}
	if beamChanged {
		current, err := w.runningBeam(ctx)
		if err != nil {
			return err
		}
		if !sameBeamRuntime(current.Runtime.ExecutablePath, saved.Beam) {
			return errors.New("Beam changed before upgrade; no process was stopped")
		}
		if err := w.upgradeContext(ctx, saved); err != nil {
			return err
		}
		if err := w.run(ctx, saved.Beam, "--non-interactive", "down"); err != nil {
			return err
		}
		stopped := w.waitStopped
		if stopped == nil {
			stopped = func(ctx context.Context) error {
				return waitBeamStopped(ctx, w.api, 30*time.Second, 100*time.Millisecond)
			}
		}
		if err := stopped(ctx); err != nil {
			return err
		}
		if err := w.run(ctx, beam, "--non-interactive", "up"); err != nil {
			return err
		}
		if err := w.waitContext(ctx, saved.Account); err != nil {
			return err
		}
	}
	if err := w.upgradeContext(ctx, saved); err != nil {
		return err
	}
	if rpcChanged && saved.Role == "remote" {
		previous := w.o
		w.o.RPC = saved.RPC
		err := w.upgradeRPCOwner(ctx)
		w.o = previous
		if err != nil {
			return err
		}
		installer := w.installRPC
		if installer == nil {
			installer = installService
		}
		if err := w.task("Restarting remote shell service…", "Remote shell service restarted", func() error {
			return installer(ctx, w.o, w.run)
		}); err != nil {
			return err
		}
	}
	if err := w.step(3, 3, "Verify saved configuration"); err != nil {
		return err
	}
	if err := w.upgradeContext(ctx, saved); err != nil {
		return fmt.Errorf("software installed but verification failed; previous receipt and software retained: %w", err)
	}
	saved.Beam, saved.RPC = beam, rpc
	if err := writeJSON(filepath.Join(w.o.State, "setup.json"), saved); err != nil {
		return err
	}
	if wizardUpdate != nil {
		if err := wizardUpdate.activate(); err != nil {
			return fmt.Errorf("Beam and Grid Shell upgrade complete, but the wizard could not be updated: %w", err)
		}
		printSuccess(w.c.out, "Grid Shell Wizard updated")
	}
	printSuccess(w.c.out, "Upgrade complete")
	printSection(w.c.out, "Configuration preserved", "Identity, workspace, webhook, and optional Node settings retained.")
	return nil
}

var previewBeamVersion = regexp.MustCompile(`^[0-9][0-9A-Za-z.+-]{0,127} \([0-9a-fA-F]{7,12}\)$`)
var shortBuildHash = regexp.MustCompile(`^[0-9a-f]{12}$`)
var releaseIDPattern = regexp.MustCompile(`^[0-9]{8}(T[0-9]{6}Z)?$`)

func upgradeChange(label, installed, incoming string, old, next nativePackage) string {
	if installed == "" || incoming == "" || installed == incoming {
		installed, incoming = "package ("+old.SHA256[:12]+")", "package ("+next.SHA256[:12]+")"
	}
	return fmt.Sprintf("%s: %s → %s", label, installed, incoming)
}

func upgradeURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(raw, " \t\r\n") {
		return nil, errors.New("provide a file-server base URL without credentials, query, or fragment")
	}
	if u.Scheme == "https" {
		return u, nil
	}
	ip := net.ParseIP(u.Hostname())
	if u.Scheme != "http" || ip == nil || ip.To4() == nil || !(ip.IsLoopback() || ip.IsPrivate()) {
		return nil, errors.New("downloads require HTTPS, or HTTP on a private or loopback IPv4 address")
	}
	return u, nil
}
func configuredUpgradeServer(executable, override string) (string, error) {
	if override != "" {
		_, err := upgradeURL(override)
		return strings.TrimRight(override, "/"), err
	}
	executable, err := filepath.EvalSymlinks(executable)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(executable), "grid-shell-wizard.json"))
	if err != nil {
		return "", fmt.Errorf("read installed wizard configuration; use --file-server or --bundle: %w", err)
	}
	if len(data) > 65536 {
		return "", errors.New("wizard configuration is too large")
	}
	var config struct {
		FileServer    string `json:"fileServer"`
		WizardVersion string `json:"wizardVersion"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		return "", err
	}
	if config.WizardVersion != "" {
		hashLength := 12
		if _, hash, ok := strings.Cut(config.WizardVersion, "+sha256."); ok && shaPattern.MatchString(hash) {
			hashLength = 64
		}
		actual, err := versionForExecutable(executable, hashLength)
		if err != nil {
			return "", err
		}
		if actual != config.WizardVersion {
			return "", errors.New("installed wizard version differs from release metadata")
		}
	}
	_, err = upgradeURL(config.FileServer)
	return strings.TrimRight(config.FileServer, "/"), err
}
func upgradeClient() *http.Client {
	return &http.Client{Timeout: 10 * time.Minute, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many upgrade redirects")
		}
		if req.URL.Scheme != "https" {
			return errors.New("upgrade redirects require HTTPS")
		}
		if req.URL.Hostname() == "" || req.URL.User != nil || req.URL.Fragment != "" {
			return errors.New("invalid upgrade redirect URL")
		}
		req.Header.Del("Referer")
		return nil
	}}
}

type downloadedUpgrade struct {
	bundle, archive, checksum string
	cleanup                   func()
}

func downloadUpgradeBundle(ctx context.Context, server, role string) (downloadedUpgrade, error) {
	parsed, err := upgradeURL(server)
	if err != nil {
		return downloadedUpgrade{}, err
	}
	if role != "remote" && role != "operator" {
		return downloadedUpgrade{}, errors.New("invalid upgrade role")
	}
	client := upgradeClient()
	defer client.CloseIdleConnections()
	get := func(source string, limit int64, out io.Writer) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
		if err != nil {
			return err
		}
		res, err := client.Do(req)
		if err != nil {
			var requestErr *url.Error
			if errors.As(err, &requestErr) {
				return fmt.Errorf("upgrade download request: %w", requestErr.Err)
			}
			return err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("upgrade download: HTTP %d", res.StatusCode)
		}
		size, err := io.Copy(out, io.LimitReader(res.Body, limit+1))
		if err != nil {
			return err
		}
		if size > limit {
			return errors.New("upgrade download exceeds size limit")
		}
		return nil
	}
	base := strings.TrimRight(server, "/")
	if strings.HasSuffix(strings.TrimRight(parsed.EscapedPath(), "/"), "/latest") {
		var pointer strings.Builder
		if err := get(base+"/release.txt", 128, &pointer); err != nil {
			return downloadedUpgrade{}, fmt.Errorf("could not resolve the latest release: %w", err)
		}
		release := strings.TrimSuffix(pointer.String(), "\n")
		if !releaseIDPattern.MatchString(release) {
			return downloadedUpgrade{}, errors.New("invalid latest release ID")
		}
		base = strings.TrimSuffix(base, "/latest") + "/" + release
	}
	name := runtime.GOOS + "-" + runtime.GOARCH + ".tar.gz"
	source := base + "/" + name
	var checksum strings.Builder
	if err := get(source+".sha256", 4096, &checksum); err != nil {
		return downloadedUpgrade{}, err
	}
	fields := strings.Fields(checksum.String())
	if len(fields) == 0 || !shaPattern.MatchString(fields[0]) {
		return downloadedUpgrade{}, errors.New("invalid release checksum")
	}
	stage, err := os.MkdirTemp("", "grid-shell-upgrade-*")
	if err != nil {
		return downloadedUpgrade{}, err
	}
	cleanup := func() { os.RemoveAll(stage) }
	fail := func(err error) (downloadedUpgrade, error) { cleanup(); return downloadedUpgrade{}, err }
	archivePath := filepath.Join(stage, name)
	archive, err := os.OpenFile(archivePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fail(err)
	}
	err = get(source, 512<<20, archive)
	closeErr := archive.Close()
	if err != nil {
		return fail(err)
	}
	if closeErr != nil {
		return fail(closeErr)
	}
	extracted := filepath.Join(stage, "release")
	if err := os.Mkdir(extracted, 0700); err != nil {
		return fail(err)
	}
	outer := nativeBundle{root: stage}
	if err := outer.extract(nativePackage{Source: name, SHA256: fields[0], Command: "grid-shell-wizard"}, extracted); err != nil {
		return fail(err)
	}
	return downloadedUpgrade{bundle: filepath.Join(extracted, "bundle"), archive: archivePath, checksum: fields[0], cleanup: cleanup}, nil
}
