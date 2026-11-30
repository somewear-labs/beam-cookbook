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
	"runtime"
	"strconv"
	"strings"
)

var listenerPID = regexp.MustCompile(`pid=([0-9]+)`)

func (w *wizard) runningBeam(ctx context.Context) (beamRuntime, error) {
	var current beamRuntime
	apiErr := w.api.request(ctx, "GET", "/api/system", nil, &current)
	if apiErr == nil && current.Process.PID > 0 && filepath.IsAbs(current.Runtime.ExecutablePath) {
		return current, nil
	}
	if apiErr == nil {
		apiErr = errors.New("Beam system info omitted its process or executable path")
	}
	probe := w.runtimeProbe
	if probe == nil {
		probe = func(ctx context.Context) (beamRuntime, error) {
			if runtime.GOOS != "linux" {
				return beamRuntime{}, errors.New("local listener verification requires Linux")
			}
			return listenerRuntime(ctx, w.api.base, "/proc", w.output)
		}
	}
	current, err := probe(ctx)
	if err == nil && (current.Process.PID <= 0 || !filepath.IsAbs(current.Runtime.ExecutablePath)) {
		err = errors.New("local probe omitted its process or executable path")
	}
	if err != nil {
		return beamRuntime{}, fmt.Errorf("cannot verify the running Beam process (%v; local check: %v). Stop Beam through its owning service and rerun setup. No service was stopped", apiErr, err)
	}
	return current, nil
}

func listenerRuntime(ctx context.Context, base, procRoot string, output func(context.Context, string, ...string) ([]byte, error)) (beamRuntime, error) {
	var result beamRuntime
	origin, err := url.Parse(base)
	if err != nil {
		return result, err
	}
	port := origin.Port()
	if port == "" {
		return result, errors.New("listener port is missing")
	}
	data, err := output(ctx, "ss", "--listening", "--tcp", "--numeric", "--processes", "--no-header", "sport = :"+port)
	if err != nil {
		return result, fmt.Errorf("inspect the local listener with ss: %w", err)
	}
	pid, err := beamListenerPID(string(data), net.ParseIP(origin.Hostname()), port)
	if err != nil {
		return result, err
	}
	processDir := filepath.Join(procRoot, strconv.Itoa(pid))
	executable, err := os.Readlink(filepath.Join(processDir, "exe"))
	if err != nil {
		return result, fmt.Errorf("read listener executable: %w", err)
	}
	if !filepath.IsAbs(executable) {
		return result, errors.New("listener executable path is not absolute")
	}
	if filepath.Base(executable) == "java" {
		data, err := os.ReadFile(filepath.Join(processDir, "cmdline"))
		if err != nil {
			return result, fmt.Errorf("read Java listener arguments: %w", err)
		}
		args := strings.Split(string(data), "\x00")
		jar := ""
		for index, arg := range args {
			if arg == "-jar" && index+1 < len(args) {
				if jar != "" {
					return result, errors.New("Java listener has ambiguous JAR arguments")
				}
				jar = args[index+1]
			}
		}
		if jar == "" {
			return result, errors.New("Java listener did not identify a JAR")
		}
		if !filepath.IsAbs(jar) {
			cwd, err := os.Readlink(filepath.Join(processDir, "cwd"))
			if err != nil {
				return result, err
			}
			jar = filepath.Join(cwd, jar)
		}
		executable, err = filepath.EvalSymlinks(jar)
		if err != nil {
			return result, fmt.Errorf("resolve Java listener JAR: %w", err)
		}
	}
	info, err := os.Stat(executable)
	if err != nil || !info.Mode().IsRegular() {
		return result, errors.New("listener artifact is unavailable or not a regular file")
	}
	result.Process.PID = pid
	result.Runtime.ExecutablePath = executable
	return result, nil
}

func beamListenerPID(table string, host net.IP, port string) (int, error) {
	pids := map[int]bool{}
	matched := false
	for _, line := range strings.Split(table, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 || fields[0] != "LISTEN" {
			continue
		}
		local := fields[3]
		split := strings.LastIndexByte(local, ':')
		if split < 0 || local[split+1:] != port {
			continue
		}
		address := strings.Trim(local[:split], "[]")
		ip := net.ParseIP(address)
		if address != "*" && (ip == nil || (!ip.IsUnspecified() && !ip.Equal(host))) {
			continue
		}
		matched = true
		owners := listenerPID.FindAllStringSubmatch(line, -1)
		if len(owners) == 0 {
			return 0, errors.New("listener owner is hidden; rerun as the user who runs Beam")
		}
		for _, owner := range owners {
			pid, err := strconv.Atoi(owner[1])
			if err != nil || pid <= 0 {
				return 0, errors.New("listener reported an invalid process ID")
			}
			pids[pid] = true
		}
	}
	if !matched || len(pids) != 1 {
		return 0, errors.New("could not identify exactly one process owning the local listener")
	}
	for pid := range pids {
		return pid, nil
	}
	return 0, errors.New("listener process is unavailable")
}
