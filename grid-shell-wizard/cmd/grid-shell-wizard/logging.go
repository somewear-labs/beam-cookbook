package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/x/ansi"
)

const wizardLogLimit = 5 << 20

type rotatingLog struct {
	mu   sync.Mutex
	path string
	file *os.File
	size int64
}

func openRotatingLog(path string) (*rotatingLog, error) {
	log := &rotatingLog{path: path}
	if err := log.open(); err != nil {
		return nil, err
	}
	return log, nil
}

func (l *rotatingLog) open() error {
	if info, err := os.Lstat(l.path); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("wizard log is not a regular file: %s", l.path)
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	file, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return err
	}
	if err := file.Chmod(0600); err != nil {
		file.Close()
		return err
	}
	l.file, l.size = file, info.Size()
	return nil
}

func (l *rotatingLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.size+int64(len(p)) > wizardLogLimit {
		if err := l.rotate(); err != nil {
			return 0, err
		}
	}
	n, err := l.file.Write(p)
	l.size += int64(n)
	return n, err
}

func (l *rotatingLog) rotate() error {
	if err := l.file.Close(); err != nil {
		return err
	}
	for index := 3; index >= 1; index-- {
		old := fmt.Sprintf("%s.%d", l.path, index-1)
		if index == 1 {
			old = l.path
		}
		newPath := fmt.Sprintf("%s.%d", l.path, index)
		if index == 3 {
			if err := os.Remove(newPath); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		if err := os.Rename(old, newPath); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return l.open()
}

func (l *rotatingLog) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.file.Close()
}

type runLogs struct {
	output     *rotatingLog
	diagnostic *rotatingLog
}

func openRunLogs(home string) (*runLogs, error) {
	dir := filepath.Join(home, ".somewear", "grid-shell", "log")
	if err := privateDir(dir); err != nil {
		return nil, err
	}
	output, err := openRotatingLog(filepath.Join(dir, "wizard-output.log"))
	if err != nil {
		return nil, err
	}
	diagnostic, err := openRotatingLog(filepath.Join(dir, "wizard-diagnostic.log"))
	if err != nil {
		output.Close()
		return nil, err
	}
	return &runLogs{output: output, diagnostic: diagnostic}, nil
}

func (l *runLogs) Close() {
	l.output.Close()
	l.diagnostic.Close()
}

func (l *runLogs) record(level, component, message string) {
	if l == nil {
		return
	}
	fmt.Fprint(l.diagnostic, diagnosticLine(level, component, message))
}

func diagnosticLine(level, component, message string) string {
	message = strings.ReplaceAll(strings.TrimSpace(message), "\n", " | ")
	return fmt.Sprintf("%6d | %s [wizard] %-5s %-14s - %s\n", os.Getpid(), time.Now().UTC().Format("2006-01-02 15:04:05.000Z"), level, component, message)
}

type runLogsKey struct{}

func withRunLogs(ctx context.Context, logs *runLogs) context.Context {
	return context.WithValue(ctx, runLogsKey{}, logs)
}

func runLogsFromContext(ctx context.Context) *runLogs {
	logs, _ := ctx.Value(runLogsKey{}).(*runLogs)
	return logs
}

func diagnosticRecord(ctx context.Context, level, component, message string) {
	if logs := runLogsFromContext(ctx); logs != nil {
		logs.record(level, component, message)
	}
}

type recordedOutput struct {
	mu      sync.Mutex
	target  *os.File
	log     *rotatingLog
	pending []byte
}

func (r *recordedOutput) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n, err := r.target.Write(p)
	if n == 0 || bytes.IndexByte(p[:n], '\r') >= 0 || bytes.IndexByte(p[:n], '\x1b') >= 0 && bytes.IndexByte(p[:n], '\n') < 0 {
		return n, err
	}
	clean := ansi.Strip(string(p[:n]))
	for index := 0; index < len(clean); index++ {
		value := clean[index]
		if value == '\n' {
			r.flushLine()
			continue
		}
		if value < 32 && value != '\t' {
			continue
		}
		if len(r.pending) < 4096 {
			r.pending = append(r.pending, value)
		}
	}
	return n, err
}

func (r *recordedOutput) flushLine() {
	line := strings.TrimSpace(string(r.pending))
	r.pending = r.pending[:0]
	if line != "" {
		fmt.Fprintf(r.log, "%s %s\n", time.Now().UTC().Format(time.RFC3339Nano), line)
	}
}

func (r *recordedOutput) Flush() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.flushLine()
}

func (r *recordedOutput) Read(p []byte) (int, error) { return r.target.Read(p) }
func (r *recordedOutput) Close() error               { return nil }
func (r *recordedOutput) Fd() uintptr                { return r.target.Fd() }

func runLoggedWizard(ctx context.Context, program string, args []string, in io.Reader, out, errOut *os.File) int {
	if filepath.Base(program) != "grid-shell-wizard" || len(args) > 0 && (args[0] == "version" || args[0] == "--version" || args[0] == "help" || args[0] == "--help" || args[0] == "-h") {
		if err := executeEntrypoint(ctx, program, args, in, out); err != nil && !errors.Is(err, flag.ErrHelp) {
			printSection(errOut, "Unable to continue", err.Error())
			return 1
		}
		return 0
	}
	home, err := os.UserHomeDir()
	if err != nil {
		printSection(errOut, "Unable to continue", err.Error())
		return 1
	}
	logs, err := openRunLogs(home)
	if err != nil {
		printSection(errOut, "Unable to continue", err.Error())
		return 1
	}
	defer logs.Close()
	stdout := &recordedOutput{target: out, log: logs.output}
	stderr := &recordedOutput{target: errOut, log: logs.output}
	defer stdout.Flush()
	defer stderr.Flush()
	ctx = withRunLogs(ctx, logs)
	command := "menu"
	if len(args) > 0 {
		command = args[0]
	}
	version, _ := programVersion()
	logs.record("INFO", "Wizard", "runLoggedWizard: start; command="+command+"; wizardVersion="+version)
	if err := executeEntrypoint(ctx, program, args, in, stdout); err != nil && !errors.Is(err, flag.ErrHelp) {
		logs.record("ERROR", "Wizard", "runLoggedWizard: failed; command="+command+"; error="+err.Error())
		printSection(stderr, "Unable to continue", err.Error())
		printSection(stderr, "Logs", logs.output.path, logs.diagnostic.path)
		return 1
	}
	logs.record("INFO", "Wizard", "runLoggedWizard: complete; command="+command)
	return 0
}
