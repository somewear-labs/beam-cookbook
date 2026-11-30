package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

type removal struct {
	description string
	apply       func(context.Context) error
}

func executeUninstall(ctx context.Context, args []string, home, state string, c *console) error {
	f := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	f.SetOutput(c.out)
	dryRun := f.Bool("dry-run", false, "Show what would be removed")
	wizardOnly := f.Bool("wizard-only", false, "Remove only the wizard, its aliases and downloads")
	purge := f.Bool("purge", false, "Also remove local Grid Shell setup state and logs")
	yes := f.Bool("yes", false, "Apply without confirmation")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || (*wizardOnly && *purge) {
		return errors.New("uninstall accepts --wizard-only or --purge, not both")
	}
	cache := filepath.Join(envOr("XDG_CACHE_HOME", filepath.Join(home, ".cache")), "grid-shell-wizard")
	releases := filepath.Join(envOr("XDG_DATA_HOME", filepath.Join(home, ".local", "share")), "grid-shell-wizard", "releases")
	reinstallPath := filepath.Join(home, ".local", "bin", "grid-shell-reinstall")
	plan := func() ([]removal, error) {
		var steps []removal
		if !*wizardOnly {
			var err error
			steps, err = softwareRemovals(ctx, home, state, c)
			if err != nil {
				return nil, err
			}
			if *purge {
				for _, name := range []string{"last-command.log", "node-progress.json", "previous-beam-service.json", "previous-rpc-service.json", "setup-before-upgrade.json", "setup-before-uninstall.json", "webhook-before.json", "setup.json"} {
					path := filepath.Join(state, name)
					if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
						steps = append(steps, removePath(path, false))
					}
				}
				logDir := filepath.Join(home, ".somewear", "grid-shell", "log")
				if err := safeUninstallPath(logDir); err != nil {
					return nil, err
				}
				for _, name := range []string{"wizard-bootstrap.log", "wizard-output.log", "wizard-diagnostic.log"} {
					for _, suffix := range []string{"", ".1", ".2", ".3"} {
						path := filepath.Join(logDir, name+suffix)
						if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
							steps = append(steps, removePath(path, false))
						}
					}
				}
			} else if step, err := archiveSetupForUninstall(state); err != nil {
				return nil, err
			} else if step != nil {
				steps = append(steps, *step)
			}
		}
		bootstrap, err := bootstrapRemovals(home, cache, releases, *wizardOnly, *purge, c)
		return append(steps, bootstrap...), err
	}
	steps, err := plan()
	if err != nil {
		return err
	}
	if len(steps) == 0 {
		fmt.Fprintln(c.out, "No managed installation found.")
	} else {
		printSection(c.out, "Uninstall plan")
		for _, step := range steps {
			fmt.Fprintln(c.out, step.description)
		}
	}
	if *purge {
		printSection(c.out, "Data", "Grid Shell setup records and wizard logs listed above will be removed.",
			"Beam credentials, databases, logs, and installation backups will be kept.")
	} else {
		printSection(c.out, "Data kept", "Grid Shell setup records and wizard logs will be kept.",
			"Beam credentials, databases, logs, and installation backups will be kept, even with --purge.",
			"To also remove Grid Shell setup records and wizard logs, run:",
			"grid-shell-wizard uninstall --purge")
	}
	if *dryRun || len(steps) == 0 {
		return nil
	}
	if !*yes {
		if c.terminalInput == nil {
			return errors.New("uninstall requires --yes outside an interactive terminal")
		}
		ok, err := c.yesNo("Apply this uninstall plan?", false)
		if err != nil || !ok {
			return err
		}
	}
	if err := safeUninstallPath(cache); err != nil {
		return err
	}
	if err := os.MkdirAll(cache, 0700); err != nil {
		return err
	}
	lock := filepath.Join(cache, "bootstrap.lock")
	if err := os.Mkdir(lock, 0700); err != nil {
		return fmt.Errorf("acquire installer lock: %w", err)
	}
	defer os.Remove(lock)
	if !*wizardOnly {
		if _, err := os.Lstat(state); err == nil {
			unlock, err := lockState(state)
			if err != nil {
				return err
			}
			defer unlock()
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	current, err := plan()
	if err != nil {
		return err
	}
	describe := func(items []removal) []string {
		names := make([]string, 0, len(items))
		for _, item := range items {
			names = append(names, item.description)
		}
		return names
	}
	if !slices.Equal(describe(steps), describe(current)) {
		return errors.New("installation changed after preview; rerun uninstall")
	}
	for _, step := range current {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := step.apply(ctx); err != nil {
			return fmt.Errorf("%s: %w. Remaining steps were skipped; retry with a new preview", step.description, err)
		}
		diagnosticRecord(ctx, "INFO", "Wizard", "executeUninstall: complete step; action="+step.description)
	}
	fmt.Fprintln(c.out, "Uninstall complete.")
	if !*purge && strings.HasPrefix(readReinstallScript(reinstallPath), reinstallScriptPrefix) {
		label := "Reinstall Beam and Grid Shell from the local bundle"
		if *wizardOnly {
			label = "Reinstall the wizard and its launchers"
		}
		printSection(c.out, label, "grid-shell-reinstall", reinstallPath)
	}
	return nil
}

func archiveSetupForUninstall(state string) (*removal, error) {
	path := filepath.Join(state, "setup.json")
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	archive := filepath.Join(state, "setup-before-uninstall.json")
	if info, err := os.Lstat(archive); err == nil && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("preserved existing archive path: %s", archive)
	} else if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	return &removal{"Archive the setup receipt to " + archive, func(context.Context) error {
		return os.Rename(path, archive)
	}}, nil
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func safeUninstallPath(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return fmt.Errorf("expected a clean absolute path: %s", path)
	}
	for current := path; current != filepath.Dir(current); current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err == nil && info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("preserved symlink in install path: %s", current)
		}
		if err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func removePath(path string, tree bool) removal {
	return removal{"Remove " + path, func(context.Context) error {
		if tree {
			if err := safeUninstallPath(path); err != nil {
				return err
			}
			return os.RemoveAll(path)
		}
		if err := safeUninstallPath(filepath.Dir(path)); err != nil {
			return err
		}
		if err := os.Remove(path); !os.IsNotExist(err) {
			return err
		}
		return nil
	}}
}

func bootstrapRemovals(home, cache, releases string, wizardOnly, purge bool, c *console) ([]removal, error) {
	bin := filepath.Join(home, ".local", "bin")
	for _, dir := range []string{bin, cache, releases} {
		if err := safeUninstallPath(dir); err != nil {
			return nil, err
		}
	}
	prefix := runtime.GOOS + "-" + runtime.GOARCH + "-"
	entries, err := os.ReadDir(releases)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	var steps, trees []removal
	managed := map[string]bool{}
	reinstallPath := filepath.Join(bin, "grid-shell-reinstall")
	existingScript := readReinstallScript(reinstallPath)
	launcher, _ := os.Readlink(filepath.Join(bin, "grid-shell-wizard"))
	var retained string
	for _, entry := range entries {
		hash, ok := strings.CutPrefix(entry.Name(), prefix)
		if !entry.IsDir() || !ok || !shaPattern.MatchString(hash) {
			continue
		}
		dir := filepath.Join(releases, entry.Name())
		marker, err := regularBundleFile(dir, ".grid-shell-wizard-install")
		if err != nil {
			continue
		}
		data, err := os.ReadFile(marker)
		if err == nil && strings.TrimSpace(string(data)) == hash {
			target := filepath.Join(dir, "grid-shell-wizard")
			managed[target] = true
			if !purge && (target == launcher || (launcher == "" &&
				(existingScript == reinstallScript(target, false) || existingScript == reinstallScript(target, true)))) {
				retained = target
			} else {
				trees = append(trees, removePath(dir, true))
			}
		}
	}
	if _, err := os.Lstat(reinstallPath); err == nil && !managedReinstallScript(reinstallPath) {
		if retained != "" {
			return nil, fmt.Errorf("existing command at %s blocks the offline reinstall shortcut", reinstallPath)
		}
		fmt.Fprintln(c.out, "Preserve unmanaged command", reinstallPath)
	} else if err != nil && !os.IsNotExist(err) {
		return nil, err
	} else if purge {
		if err == nil {
			steps = append(steps, removal{"Remove " + reinstallPath, func(ctx context.Context) error {
				if !managedReinstallScript(reinstallPath) {
					return errors.New("reinstall script changed")
				}
				return removePath(reinstallPath, false).apply(ctx)
			}})
		}
	} else if retained != "" && retained == launcher {
		if err := executable(retained); err != nil {
			return nil, err
		}
		for _, name := range []string{"bundle/install.json", "bundle/beam.tar.gz", "bundle/rpc.tar.gz"} {
			if _, err := regularBundleFile(filepath.Dir(retained), name); err != nil {
				return nil, fmt.Errorf("offline reinstall bundle is incomplete: %w", err)
			}
		}
		steps = append(steps, removal{"Keep the offline bundle at " + filepath.Dir(retained) + " and save " + reinstallPath, func(context.Context) error {
			return writeReinstallScript(reinstallPath, retained, wizardOnly)
		}})
	}
	for _, name := range []string{"grid-shell-wizard", "grid-shell", "grid-rpc"} {
		path := filepath.Join(bin, name)
		target, err := os.Readlink(path)
		if os.IsNotExist(err) {
			continue
		}
		if !managed[target] {
			fmt.Fprintln(c.out, "Preserve unmanaged command", path)
			continue
		}
		steps = append(steps, removal{"Remove " + path, func(ctx context.Context) error {
			current, err := os.Readlink(path)
			if err != nil || current != target {
				return fmt.Errorf("command link changed: %s", path)
			}
			return removePath(path, false).apply(ctx)
		}})
	}
	entries, err = os.ReadDir(cache)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, entry := range entries {
		hash, ok := strings.CutPrefix(entry.Name(), prefix)
		hash, archive := strings.CutSuffix(hash, ".tar.gz")
		if ok && archive && shaPattern.MatchString(hash) && entry.Type().IsRegular() {
			steps = append(steps, removePath(filepath.Join(cache, entry.Name()), false))
		}
	}
	return append(steps, trees...), nil
}

const reinstallScriptPrefix = "#!/bin/sh\nset -eu\ngrid_shell_reinstall_wizard="

func shellArgument(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func readReinstallScript(path string) string {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 8192 {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(data)
}

func managedReinstallScript(path string) bool {
	data := readReinstallScript(path)
	return strings.HasPrefix(data, reinstallScriptPrefix) ||
		strings.HasPrefix(data, "#!/bin/sh\nset -eu\ngrid_shell_reinstall_server=")
}

func writeReinstallScript(path, wizard string, wizardOnly bool) error {
	if err := safeUninstallPath(filepath.Dir(path)); err != nil {
		return err
	}
	if _, err := os.Lstat(path); err == nil && !managedReinstallScript(path) {
		return errors.New("reinstall command is already in use")
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	return atomicWrite(path, []byte(reinstallScript(wizard, wizardOnly)), 0700)
}

func reinstallScript(wizard string, wizardOnly bool) string {
	script := reinstallScriptPrefix + shellArgument(wizard) + "\n" + `wizard=$grid_shell_reinstall_wizard
release=${wizard%/*}
bundle=$release/bundle
hash=${release##*-}
if [ ! -x "$wizard" ] || [ "$(cat "$release/.grid-shell-wizard-install")" != "$hash" ] ||
   [ ! -f "$bundle/install.json" ] || [ ! -f "$bundle/beam.tar.gz" ] || [ ! -f "$bundle/rpc.tar.gz" ]; then
    printf '%s\n' 'The retained Grid Shell bundle is incomplete.' >&2
    exit 1
fi
bin=$HOME/.local/bin
cache=${XDG_CACHE_HOME:-$HOME/.cache}/grid-shell-wizard
mkdir -p "$cache"
lock=$cache/bootstrap.lock
mkdir "$lock" || exit 1
trap 'rmdir "$lock"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM HUP
for name in grid-shell-wizard grid-shell grid-rpc; do
    path=$bin/$name
    if [ -e "$path" ] || [ -L "$path" ]; then
        if [ ! -L "$path" ] || [ "$(readlink "$path")" != "$wizard" ]; then
            printf 'Existing command preserved: %s\n' "$path" >&2
            exit 1
        fi
    fi
done
for name in grid-shell-wizard grid-shell grid-rpc; do
    path=$bin/$name
    [ -L "$path" ] || ln -s "$wizard" "$path"
done
rmdir "$lock"
trap - EXIT INT TERM HUP
`
	if wizardOnly {
		return script + "printf '%s\\n' 'Grid Shell launchers restored.'\n"
	}
	return script + "exec \"$bin/grid-shell-wizard\" setup --bundle \"$bundle\" \"$@\"\n"
}

func softwareRemovals(ctx context.Context, home, state string, c *console) ([]removal, error) {
	if err := safeUninstallPath(state); err != nil {
		return nil, err
	}
	if _, err := os.Lstat(filepath.Join(state, "setup.json")); os.IsNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	saved, err := upgradeState(state)
	if err != nil {
		return nil, err
	}
	root := filepath.Join(state, "software")
	if err := safeUninstallPath(root); err != nil {
		return nil, err
	}
	var steps, packages []removal
	for _, command := range []string{saved.Beam, saved.RPC} {
		rel, err := filepath.Rel(root, command)
		if err != nil {
			return nil, err
		}
		hash, _, ok := strings.Cut(filepath.ToSlash(rel), "/")
		if !ok || !shaPattern.MatchString(hash) {
			fmt.Fprintln(c.out, "Preserve external software", command)
			continue
		}
		dir := filepath.Join(root, hash)
		if _, err := os.Lstat(dir); os.IsNotExist(err) {
			continue
		}
		if _, err := ownedUpgradePackage(state, command); err != nil {
			return nil, err
		}
		packages = append(packages, removePath(dir, true))
	}
	o := options{State: state, Role: saved.Role, Beam: saved.Beam, RPC: saved.RPC, Port: saved.Port}
	if saved.Role == "remote" {
		systemd := filepath.Join(home, ".config", "systemd", "user", serviceName)
		step, err := systemdRemoval(ctx, systemd, func(data []byte) bool {
			unit, err := serviceUnit(o)
			legacy, legacyErr := legacyServiceUnit(o)
			return err == nil && legacyErr == nil && (string(data) == string(unit) || string(data) == string(legacy))
		})
		if err != nil {
			return nil, err
		}
		steps = append(steps, step...)
	}
	if _, err := ownedUpgradePackage(state, saved.Beam); err == nil {
		beam, err := beamRemoval(ctx, home, saved.Beam)
		if err != nil {
			return nil, err
		}
		steps = append(steps, beam...)
		steps = append(steps, removal{"Verify Beam has stopped on 127.0.0.1:9091", func(ctx context.Context) error {
			api, err := newAPI("http://127.0.0.1:9091")
			if err != nil {
				return err
			}
			return waitBeamStopped(ctx, api, 10*time.Second, 100*time.Millisecond)
		}})
	}
	return append(steps, packages...), nil
}

func uninstallCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("%s %s: %w (%s)", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

func systemdRemoval(ctx context.Context, path string, owns func([]byte) bool) ([]removal, error) {
	label := filepath.Base(path)
	check := func(ctx context.Context) (bool, error) {
		if err := safeUninstallPath(path); err != nil {
			return false, err
		}
		if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
			return false, fmt.Errorf("preserved non-regular service file: %s", path)
		}
		data, err := os.ReadFile(path)
		if err != nil && !os.IsNotExist(err) {
			return false, err
		}
		if err == nil && !owns(data) {
			return false, fmt.Errorf("preserved modified service %s", path)
		}
		props, err := uninstallCommand(ctx, "systemctl", "--user", "show", "--property=FragmentPath,DropInPaths,NeedDaemonReload,LoadState,ActiveState", label)
		if err != nil {
			return false, err
		}
		values := map[string]string{}
		for _, line := range strings.Split(string(props), "\n") {
			key, value, ok := strings.Cut(line, "=")
			if ok {
				values[key] = value
			}
		}
		if data == nil && values["LoadState"] == "not-found" && values["ActiveState"] == "inactive" {
			return false, nil
		}
		if values["FragmentPath"] != path || values["DropInPaths"] != "" || (data != nil && values["NeedDaemonReload"] != "no") ||
			(data == nil && values["ActiveState"] != "inactive") {
			return false, fmt.Errorf("preserved service with a different loaded configuration: %s", label)
		}
		return true, nil
	}
	present, err := check(ctx)
	if err != nil || !present {
		return nil, err
	}
	return []removal{{"Disable and stop " + label + " and remove " + path, func(ctx context.Context) error {
		present, err := check(ctx)
		if err != nil || !present {
			return err
		}
		if _, err := os.Lstat(path); err == nil {
			if _, err := uninstallCommand(ctx, "systemctl", "--user", "disable", "--now", label); err != nil {
				return err
			}
			active, err := uninstallCommand(ctx, "systemctl", "--user", "show", "--property=ActiveState", "--value", label)
			if err != nil {
				return err
			}
			if strings.TrimSpace(string(active)) != "inactive" && strings.TrimSpace(string(active)) != "failed" {
				return fmt.Errorf("%s is still running", label)
			}
			if err := removePath(path, false).apply(ctx); err != nil {
				return err
			}
		}
		_, err = uninstallCommand(ctx, "systemctl", "--user", "daemon-reload")
		return err
	}}}, nil
}

func beamRemoval(ctx context.Context, home, beam string) ([]removal, error) {
	if runtime.GOOS == "linux" {
		path := filepath.Join(home, ".config", "systemd", "user", "somewear-beam.service")
		return systemdRemoval(ctx, path, func(data []byte) bool {
			var commands []string
			for _, line := range strings.Split(string(data), "\n") {
				if command, ok := strings.CutPrefix(strings.TrimSpace(line), "ExecStart="); ok {
					commands = append(commands, command)
				}
			}
			return slices.Equal(commands, []string{beam + " daemon start"})
		})
	}
	if runtime.GOOS != "darwin" {
		return nil, errors.New("managed Beam uninstall requires Linux or macOS")
	}
	const label = "com.somewear.beam"
	path := filepath.Join(home, "Library", "LaunchAgents", label+".plist")
	target := "gui/" + strconv.Itoa(os.Geteuid()) + "/" + label
	check := func(ctx context.Context) (present, loaded bool, err error) {
		if err := safeUninstallPath(path); err != nil {
			return false, false, err
		}
		_, statErr := os.Lstat(path)
		if statErr != nil && !os.IsNotExist(statErr) {
			return false, false, statErr
		}
		if statErr == nil {
			out, err := uninstallCommand(ctx, "plutil", "-convert", "json", "-o", "-", path)
			if err != nil {
				return false, false, err
			}
			var job struct {
				Label            string
				Program          string
				ProgramArguments []string
			}
			if err := json.Unmarshal(out, &job); err != nil || job.Label != label ||
				(job.Program != "" && job.Program != beam) || !slices.Equal(job.ProgramArguments, []string{beam, "daemon", "start"}) {
				return false, false, fmt.Errorf("preserved modified Beam service %s", path)
			}
		}
		out, err := uninstallCommand(ctx, "launchctl", "print", target)
		if err != nil {
			if strings.Contains(string(out), "Could not find service") {
				return statErr == nil, false, nil
			}
			return false, false, err
		}
		lines := strings.Split(string(out), "\n")
		hasProperty := func(property string) bool {
			return slices.ContainsFunc(lines, func(line string) bool { return strings.TrimSpace(line) == property })
		}
		if statErr != nil || !hasProperty("path = "+path) || !hasProperty("program = "+beam) {
			return false, false, errors.New("preserved Beam service with a different loaded configuration")
		}
		return true, true, nil
	}
	present, _, err := check(ctx)
	if err != nil || !present {
		return nil, err
	}
	return []removal{{"Stop " + label + " and remove " + path, func(ctx context.Context) error {
		present, loaded, err := check(ctx)
		if err != nil || !present {
			return err
		}
		if loaded {
			if _, err := uninstallCommand(ctx, "launchctl", "bootout", target); err != nil {
				return err
			}
		}
		return removePath(path, false).apply(ctx)
	}}}, nil
}
