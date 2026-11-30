package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type beamRuntime struct {
	Runtime struct {
		ExecutablePath string `json:"executablePath"`
	} `json:"runtime"`
	Process struct {
		PID int `json:"pid"`
	} `json:"process"`
}
type serviceOwner struct {
	Unit           string `json:"unit"`
	FragmentPath   string `json:"fragmentPath"`
	ControlGroup   string `json:"controlGroup"`
	UnitFileState  string `json:"unitFileState"`
	PID            int    `json:"pid"`
	ExecutablePath string `json:"executablePath"`
}

var userServiceName = regexp.MustCompile(`^[A-Za-z0-9_.@-]+\.service$`)

func sameBeamRuntime(current, command string) bool {
	if current == command {
		return true
	}
	dir := filepath.Dir(command)
	if current == filepath.Join(dir, "beam.jar") || current == filepath.Join(dir, "somewear-beam.jar") {
		return true
	}
	return filepath.Base(command) == "beam" && filepath.Base(dir) == "bin" &&
		current == filepath.Join(filepath.Dir(dir), "lib", "somewear-beam.jar")
}
func (w *wizard) readCgroup(pid int) (string, error) {
	if pid <= 0 {
		return "", errors.New("Beam did not report a valid process ID")
	}
	if w.cgroup != nil {
		return w.cgroup(pid)
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	return string(data), err
}
func serviceForCgroup(data string) string {
	for _, line := range strings.Split(data, "\n") {
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 {
			continue
		}
		pieces := strings.Split(strings.TrimSuffix(parts[2], "/"), "/")
		for i := len(pieces) - 1; i >= 0; i-- {
			if userServiceName.MatchString(pieces[i]) {
				return pieces[i]
			}
		}
	}
	return ""
}
func groupContains(data, group string) bool {
	if group == "" || group == "/" {
		return false
	}
	for _, line := range strings.Split(data, "\n") {
		parts := strings.SplitN(line, ":", 3)
		if len(parts) == 3 && (parts[2] == group || strings.HasPrefix(parts[2], group+"/")) {
			return true
		}
	}
	return false
}
func (w *wizard) prepareBeamHandoff(ctx context.Context, proposed string) error {
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var auth struct {
		State string `json:"state"`
	}
	if err := w.api.request(probe, "GET", "/api/auth/state", nil, &auth); err != nil {
		return nil
	}
	var current beamRuntime
	if err := w.task("Inspecting existing Beam…", "Running Beam verified", func() error {
		var err error
		current, err = w.runningBeam(ctx)
		return err
	}); err != nil {
		return err
	}
	if sameBeamRuntime(current.Runtime.ExecutablePath, proposed) {
		return nil
	}
	data, err := w.readCgroup(current.Process.PID)
	if err != nil {
		return errors.New("another Beam installation is running; stop it through its owning service before retrying. No Beam service was stopped")
	}
	unit := serviceForCgroup(data)
	if unit == "" {
		return errors.New("could not identify the running Beam supervisor; stop it through its owning service before retrying")
	}
	if w.o.ReplaceService != "" && w.o.ReplaceService != unit {
		return errors.New("--replace-beam-service does not own the running Beam process")
	}
	if w.o.SkipBackup {
		return errors.New("replacing an existing Beam service requires a backup; remove --skip-backup")
	}
	properties, err := w.output(ctx, "systemctl", "--user", "show", unit, "--property=FragmentPath", "--property=ControlGroup", "--property=ActiveState", "--property=UnitFileState")
	if err != nil {
		return errors.New("running Beam is not managed by this user's systemd; use its owning installer to stop it before retrying")
	}
	values := map[string]string{}
	for _, line := range strings.Split(string(properties), "\n") {
		pair := strings.SplitN(line, "=", 2)
		if len(pair) == 2 {
			values[pair[0]] = pair[1]
		}
	}
	if values["ActiveState"] != "active" || !groupContains(data, values["ControlGroup"]) || !filepath.IsAbs(values["FragmentPath"]) {
		return errors.New("the selected service does not match the active Beam process")
	}
	owner := &serviceOwner{unit, values["FragmentPath"], values["ControlGroup"], values["UnitFileState"], current.Process.PID, current.Runtime.ExecutablePath}
	if _, err := os.ReadFile(owner.FragmentPath); err != nil {
		return fmt.Errorf("cannot back up the existing Beam service unit: %w", err)
	}
	printSection(w.c.out, "Existing Beam service", unit, "Old installation files will be kept for rollback.")
	if w.o.ReplaceService == "" {
		if w.c.nonInteractive {
			return fmt.Errorf("use --replace-beam-service %s to explicitly back up and replace that supervisor", unit)
		}
		if err := w.c.confirm("Back up and replace this service with standalone Beam?", false); err != nil {
			return err
		}
	}
	w.handoff = owner
	w.o.Backup = true
	return writeJSON(filepath.Join(w.o.State, "previous-beam-service.json"), owner)
}
func (w *wizard) replaceBeamService(ctx context.Context) error {
	owner := w.handoff
	current, err := w.runningBeam(ctx)
	if err != nil {
		return err
	}
	if current.Process.PID != owner.PID || current.Runtime.ExecutablePath != owner.ExecutablePath {
		return errors.New("Beam changed during setup; supervisor replacement stopped before making changes")
	}
	data, err := w.readCgroup(owner.PID)
	if err != nil {
		return err
	}
	if !groupContains(data, owner.ControlGroup) || serviceForCgroup(data) != owner.Unit {
		return errors.New("Beam no longer belongs to the approved supervisor")
	}
	printSection(w.c.out, "Replace Beam service", "Stopping: "+owner.Unit)
	if err := w.run(ctx, "systemctl", "--user", "disable", "--now", owner.Unit); err != nil {
		return err
	}
	if err := waitBeamStopped(ctx, w.api, 10*time.Second, 100*time.Millisecond); err != nil {
		return fmt.Errorf("%s was asked to stop but Beam's API is still listening; inspect that service before retrying: %w", owner.Unit, err)
	}
	return nil
}
func waitBeamStopped(ctx context.Context, api *localAPI, limit, poll time.Duration) error {
	u, err := url.Parse(api.base)
	if err != nil {
		return err
	}
	if _, err := strconv.Atoi(u.Port()); err != nil {
		return errors.New("Beam API port is invalid")
	}
	wait, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return waitFor(wait, poll, func() (bool, error) {
		conn, err := (&net.Dialer{}).DialContext(wait, "tcp", u.Host)
		if err == nil {
			conn.Close()
			return false, nil
		}
		if errors.Is(err, syscall.ECONNREFUSED) {
			return true, nil
		}
		return false, err
	})
}
