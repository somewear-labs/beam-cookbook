package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/term"

	rpcpb "somewear/rpc/proto"
)

func runShell(args []string) {
	fs := flag.NewFlagSet("shell", flag.ExitOnError)
	fs.SetOutput(os.Stdout)
	listenAddress := fs.String("listen-address", "0.0.0.0", "Webhook bind address; use 127.0.0.1 for local Beam")
	webhookPort := fs.Int("webhook-port", 8080, "Port to receive webhook responses on")
	targetUser := fs.Int64("target-user", 0, "Target Beam user account ID")
	timeout := fs.Duration("timeout", 30*time.Second, "How long to wait for a response")
	discoveryTimeout := fs.Duration("discovery-timeout", 5*time.Second, "How long to collect discovery responses")
	responseJitter := fs.Duration("response-jitter", 750*time.Millisecond, "Maximum discovery response jitter")
	beamURL := fs.String("beam-url", defaultBeamURL, "Beam API URL for sending commands")
	fileTimeout := fs.Duration("file-timeout", 3*time.Minute, "Wait for script file transfer receipt")
	scriptTimeout := fs.Duration("script-timeout", 120*time.Second, "Maximum staged script runtime (1s to 5m)")
	channels := fs.String("channels", "", "Comma-separated channels: radio, cellular, satellite, lan (default: Beam selection)")
	delivery := fs.String("delivery", "auto", "Delivery strategy: auto, reliable, best-effort")
	diagnostics := fs.Bool("diagnostics", false, "Show request and timing diagnostics")
	fs.Parse(args)
	policy, err := parseTransportPolicy(*channels, *delivery)
	if err != nil {
		fmt.Fprintln(os.Stderr, "shell:", err)
		return
	}
	send := gridSender(policy)
	if *fileTimeout <= 0 || *scriptTimeout < time.Second || *scriptTimeout > 5*time.Minute || *timeout <= 0 {
		fmt.Fprintln(os.Stderr, "shell: invalid timeout")
		return
	}
	interactive := term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
	workspaceID, err := activeWorkspaceID(*beamURL)
	if err != nil {
		fmt.Fprintln(os.Stderr, "shell:", err)
		return
	}

	localUserID := fetchSourceUserID(*beamURL)
	var nextID atomic.Uint32
	nextID.Store(randomRequestID())
	var pendingID atomic.Uint32
	var expectedSource atomic.Int64
	responses := make(chan inboundEnvelope, 64)
	files := make(chan receivedFileNotice, 64)

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 2*1024*1024))
		for _, notice := range parseReceivedFiles(body, workspaceID, expectedSource.Load()) {
			fmt.Printf("\nFile available: %s (%d bytes) — %s\n", notice.Filename, notice.SizeBytes, notice.FilePath)
			select {
			case files <- notice:
			default:
			}
		}
		w.WriteHeader(http.StatusOK)
		for _, inbound := range parseWebhookEnvelopes(body) {
			if !inbound.grid || inbound.workspaceID != workspaceID {
				continue
			}
			env := inbound.envelope
			if env.TargetUserId != 0 && env.TargetUserId != localUserID {
				continue
			}
			if env.GetResponse() != nil && env.RequestId == pendingID.Load() &&
				(expectedSource.Load() == 0 || inbound.sourceUserID == expectedSource.Load()) {
				select {
				case responses <- inbound:
				default:
				}
			}
		}
	})

	go func() {
		if err := http.ListenAndServe(net.JoinHostPort(*listenAddress, fmt.Sprint(*webhookPort)), mux); err != nil {
			fmt.Fprintln(os.Stderr, "webhook server error:", err)
			os.Exit(1)
		}
	}()

	fmt.Printf("Somewear remote shell — Beam active workspace %d, webhook :%d\n", workspaceID, *webhookPort)
	selectedUser := *targetUser
	if selectedUser == 0 {
		if *discoveryTimeout <= 0 {
			fmt.Fprintln(os.Stderr, "shell: --discovery-timeout must be greater than zero")
			return
		}
		if *responseJitter < 0 || *responseJitter > maxDiscoveryJitter {
			fmt.Fprintf(os.Stderr, "shell: --response-jitter must be between 0 and %s\n", maxDiscoveryJitter)
			return
		}

		discoveryID := randomRequestID()
		pendingID.Store(discoveryID)
		if err := sendDiscoveryProbe(*beamURL, workspaceID, *responseJitter, discoveryID, send); err != nil {
			pendingID.Store(0)
			fmt.Fprintln(os.Stderr, "shell: discovery failed:", err)
			return
		}
		if !interactive {
			fmt.Printf("Discovering targets for %s...\n", discoveryTimeout.String())
		}
		discoveryStarted := time.Now()
		stopDiscovery := startShellProgress(os.Stdout, interactive, "discovering")
		discovered := collectDiscoveryResponses(discoveryID, *discoveryTimeout, responses)
		stopDiscovery()
		shellDiagnostic(os.Stderr, *diagnostics, interactive, "discovery request %d · %d replies · %s", discoveryID, len(discovered), time.Since(discoveryStarted).Round(time.Millisecond))
		pendingID.Store(0)

		selectable := selectableShellTargets(discovered)
		if len(selectable) == 0 {
			fmt.Println("No compatible Grid Remote Shell targets found.")
			return
		}
		selected, ok, err := selectTarget(selectable, os.Stdin, os.Stdout)
		if err != nil {
			fmt.Fprintln(os.Stderr, "shell:", err)
			return
		}
		if !ok {
			fmt.Println("Selection cancelled.")
			return
		}
		selectedUser = selected.accountID
		fmt.Printf("Selected %s (account %d).\n\n", selected.response.GetHostname(), selectedUser)
	}
	if selectedUser <= 0 {
		fmt.Fprintln(os.Stderr, "shell: target account must be greater than zero")
		return
	}
	expectedSource.Store(selectedUser)

	if interactive {
		fmt.Println("Ctrl-C or 'exit' to quit.")
	}
	fmt.Println()

	doConnect(*beamURL, workspaceID, selectedUser, *timeout, &nextID, &pendingID, responses, interactive, *diagnostics, send)
	scripts := &scriptShell{beamURL: *beamURL, workspace: workspaceID, target: selectedUser, timeout: *timeout,
		fileTimeout: *fileTimeout, scriptTimeout: *scriptTimeout, nextID: &nextID, pendingID: &pendingID,
		responses: responses, files: files, stdout: os.Stdout, stderr: os.Stderr, send: send}
	slashCommands := shellSlashCommands{
		script:      scripts.handle,
		diagnostics: diagnostics,
		stdout:      os.Stdout,
		stderr:      os.Stderr,
		ping: func() {
			doPing(*beamURL, workspaceID, selectedUser, *timeout, &nextID, &pendingID, responses, os.Stdout, os.Stderr, send)
		},
	}

	scanner := bufio.NewScanner(os.Stdin)
	for {
		if interactive {
			fmt.Print("> ")
		}
		if !scanner.Scan() {
			fmt.Println()
			break
		}
		command := strings.TrimSpace(scanner.Text())
		if command == "" {
			continue
		}
		if strings.EqualFold(command, "exit") || strings.EqualFold(command, "quit") {
			break
		}
		if slashCommands.handle(command) {
			continue
		}

		id := nextID.Add(1)
		pendingID.Store(id)

		env := &rpcpb.Envelope{
			RequestId: id,
			Payload: &rpcpb.Envelope_Request{
				Request: &rpcpb.RpcRequest{
					Method: &rpcpb.RpcRequest_Exec{
						Exec: &rpcpb.ExecRequest{Command: command},
					},
				},
			},
		}

		b64, err := marshalEnvelope(env)
		if err != nil {
			fmt.Fprintln(os.Stderr, "[encode error]", err)
			continue
		}
		if err := send(*beamURL, workspaceID, selectedUser, b64); err != nil {
			fmt.Fprintln(os.Stderr, "[send error]", err)
			continue
		}
		shellDiagnostic(os.Stderr, *diagnostics, interactive, "request %d sent to account %d · timeout %s", id, selectedUser, *timeout)

		start := time.Now()
		stopProgress := startShellProgress(os.Stdout, interactive, "waiting")

		select {
		case resp := <-responses:
			stopProgress()
			elapsed := time.Since(start)
			shellDiagnostic(os.Stderr, *diagnostics, interactive, "request %d replied in %s · source %d · datagram %s", id, elapsed.Round(time.Millisecond), resp.sourceUserID, resp.datagramID)
			printResponse(resp.envelope)
		case <-time.After(*timeout):
			stopProgress()
			shellDiagnostic(os.Stderr, *diagnostics, interactive, "request %d timed out after %s", id, time.Since(start).Round(time.Millisecond))
			fmt.Printf("[no response after %s]\n", *timeout)
		}
		// Clear pendingID so Beam webhook retries between commands don't
		// queue a stale response for the next command's select.
		pendingID.Store(0)
	}
}

func sendDiscoveryProbe(beamURL string, workspace int, responseJitter time.Duration, requestID uint32, senders ...envelopeSender) error {
	env := &rpcpb.Envelope{
		RequestId: requestID,
		Payload: &rpcpb.Envelope_Request{Request: &rpcpb.RpcRequest{
			Method: &rpcpb.RpcRequest_Discover{Discover: &rpcpb.DiscoverRequest{
				ResponseJitterMs: uint32(responseJitter.Milliseconds()),
			}},
		}},
	}
	b64, err := marshalEnvelope(env)
	if err != nil {
		return fmt.Errorf("encode probe: %w", err)
	}
	if err := selectedSender(senders)(beamURL, workspace, 0, b64); err != nil {
		return fmt.Errorf("send probe: %w", err)
	}
	return nil
}

func selectableShellTargets(discovered map[int64]discoveredTarget) []discoveredTarget {
	compatible := make(map[int64]discoveredTarget)
	for accountID, target := range discovered {
		resp := target.response
		if accountID > 0 && resp.GetProtocolVersion() == discoveryProtocolVersion && resp.GetCapabilities()&capabilityShell != 0 {
			compatible[accountID] = target
		}
	}
	return sortedDiscoveredTargets(compatible)
}

const (
	colorReset  = "\033[0m"
	colorBold   = "\033[1m"
	colorCyan   = "\033[36m"
	colorGreen  = "\033[32m"
	colorYellow = "\033[33m"
	colorDim    = "\033[2m"
	colorBlue   = "\033[34m"
)

func doConnect(beamURL string, workspace int, targetUserID int64, timeout time.Duration, nextID, pendingID *atomic.Uint32, responses chan inboundEnvelope, interactive, diagnostics bool, senders ...envelopeSender) {
	id := nextID.Add(1)
	pendingID.Store(id)
	defer pendingID.Store(0)

	env := &rpcpb.Envelope{
		RequestId: id,
		Payload: &rpcpb.Envelope_Request{
			Request: &rpcpb.RpcRequest{
				Method: &rpcpb.RpcRequest_Connect{
					Connect: &rpcpb.ConnectRequest{},
				},
			},
		},
	}
	b64, err := marshalEnvelope(env)
	if err != nil {
		fmt.Fprintln(os.Stderr, "[connect encode error]", err)
		return
	}
	if err := selectedSender(senders)(beamURL, workspace, targetUserID, b64); err != nil {
		fmt.Fprintln(os.Stderr, "[connect send error]", err)
		return
	}
	shellDiagnostic(os.Stderr, diagnostics, interactive, "connect request %d sent to account %d · timeout %s", id, targetUserID, timeout)

	started := time.Now()
	stopProgress := startShellProgress(os.Stdout, interactive, "connecting")

	select {
	case resp := <-responses:
		stopProgress()
		shellDiagnostic(os.Stderr, diagnostics, interactive, "connect request %d replied in %s · source %d · datagram %s", id, time.Since(started).Round(time.Millisecond), resp.sourceUserID, resp.datagramID)
		if c := resp.envelope.GetResponse().GetConnect(); c != nil {
			printConnectBanner(c)
		}
	case <-time.After(timeout):
		stopProgress()
		shellDiagnostic(os.Stderr, diagnostics, interactive, "connect request %d timed out after %s", id, time.Since(started).Round(time.Millisecond))
		fmt.Printf("%s[no response — is the server running?]%s\n\n", colorYellow, colorReset)
	}
}

func printConnectBanner(c *rpcpb.ConnectResponse) {
	sep := fmt.Sprintf("  %s·%s  ", colorDim, colorReset)

	// line 1: hostname + IPs
	fmt.Printf("  %shost%s  %s%s%s", colorDim, colorReset, colorBold, c.Hostname, colorReset)
	for _, ip := range c.IpAddresses {
		fmt.Printf("%s%s%s%s", sep, colorGreen, ip, colorReset)
	}
	fmt.Println()

	// line 2: arch + cpu
	var chips []string
	if c.Arch != "" {
		chips = append(chips, fmt.Sprintf("%s%s%s", colorBlue, c.Arch, colorReset))
	}
	if c.CpuModel != "" {
		chips = append(chips, fmt.Sprintf("%s%s%s", colorDim, c.CpuModel, colorReset))
	}
	if c.CpuCount > 0 {
		chips = append(chips, fmt.Sprintf("%s%d cores%s", colorDim, c.CpuCount, colorReset))
	}
	if len(chips) > 0 {
		fmt.Printf("  %s", strings.Join(chips, sep))
		fmt.Println()
	}

	fmt.Println()
}

func printResponse(env *rpcpb.Envelope) {
	switch r := env.GetResponse().Result.(type) {
	case *rpcpb.RpcResponse_Exec:
		exec := r.Exec
		fmt.Print(exec.Output)
		if !strings.HasSuffix(exec.Output, "\n") {
			fmt.Println()
		}
		if exec.Truncated {
			fmt.Println("  [output truncated]")
		}
		if exec.ExitCode != 0 {
			fmt.Printf("  [exit %d]\n", exec.ExitCode)
		}
	case *rpcpb.RpcResponse_Error:
		fmt.Fprintf(os.Stderr, "[rpc error] %s\n", r.Error.Message)
	}
}
