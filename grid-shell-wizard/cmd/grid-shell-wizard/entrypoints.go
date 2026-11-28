package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type shellConnector func(context.Context, string, connectOptions, commandRunner) error

const rpcUsage = `Usage: grid-rpc [--state DIR] COMMAND [arguments...]

Commands: version, server, nmap, shell, send

Uses the RPC executable saved by grid-shell-wizard setup.
--state DIR selects a different setup state directory.
Use grid-rpc COMMAND --help for command options.
`

func executeEntrypoint(ctx context.Context, program string, args []string, in io.Reader, out io.Writer) error {
	return executeEntrypointWithRunners(ctx, program, args, in, out, connectSelected, runCommand)
}

func executeEntrypointWithRunners(ctx context.Context, program string, args []string, in io.Reader, out io.Writer, connect shellConnector, run commandRunner) error {
	name := filepath.Base(program)
	if name != "grid-shell" && name != "grid-rpc" {
		return execute(ctx, args, in, out)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	state := filepath.Join(home, ".local", "share", "somewear", "grid-shell")
	if name == "grid-shell" {
		return executeShell(ctx, name, args, state, out, connect, run)
	}
	state, args, err = rpcState(args, state)
	if err != nil {
		return err
	}
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
		fmt.Fprint(out, rpcUsage)
		return nil
	}
	saved, err := loadSetup(state)
	if err != nil {
		return err
	}
	if saved.RPC == "" {
		return errors.New("setup is missing the RPC executable; rerun grid-shell-wizard setup")
	}
	return run(ctx, saved.RPC, args...)
}

func executeShell(ctx context.Context, name string, args []string, defaultState string, out io.Writer, connect shellConnector, run commandRunner) error {
	if len(args) == 1 && args[0] == "version" {
		args = []string{"--version"}
	}
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	f.SetOutput(out)
	state := f.String("state", defaultState, "Setup state directory")
	version := f.Bool("version", false, "Print the launcher and installed RPC versions")
	f.BoolVar(version, "v", false, "Alias for --version")
	var selection connectOptions
	f.StringVar(&selection.Channels, "channels", "", "Optional channels: radio, cellular, satellite, lan; default is Beam selection")
	f.StringVar(&selection.Delivery, "delivery", "", "Optional delivery: auto, reliable, best-effort; default is RPC auto")
	f.DurationVar(&selection.Timeout, "timeout", 3*time.Minute, "Command response timeout")
	f.BoolVar(&selection.Diagnostics, "diagnostics", false, "Show shell request and timing diagnostics")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	if *version {
		current, err := programVersion()
		if err != nil {
			return err
		}
		fmt.Fprintln(out, "grid-shell", displayProgramVersion(current))
		rpcVersion := "unavailable"
		if saved, err := loadSetup(*state); err == nil && saved.RPC != "" {
			rpcVersion = strings.TrimPrefix(executableVersion(ctx, saved.RPC), "rpc ")
			if rpcVersion == "unknown" || rpcVersion == "unavailable" {
				if hash, err := executableHash(saved.RPC); err == nil {
					rpcVersion = "build (" + hash[:12] + ")"
				}
			}
		}
		fmt.Fprintln(out, "grid-rpc", rpcVersion)
		return nil
	}
	return connect(ctx, *state, selection, run)
}

func rpcState(args []string, defaultState string) (string, []string, error) {
	if len(args) == 0 {
		return defaultState, args, nil
	}
	if args[0] == "--state" {
		if len(args) < 2 || args[1] == "" || strings.HasPrefix(args[1], "--") {
			return "", nil, errors.New("--state requires a setup state directory")
		}
		return args[1], args[2:], nil
	}
	if state, ok := strings.CutPrefix(args[0], "--state="); ok {
		if state == "" {
			return "", nil, errors.New("--state requires a setup state directory")
		}
		return state, args[1:], nil
	}
	return defaultState, args, nil
}
