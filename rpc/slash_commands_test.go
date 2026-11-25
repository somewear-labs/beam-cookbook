package main

import (
	"bytes"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	rpcpb "somewear/rpc/proto"
)

func TestShellSlashCommandsAreHandledLocally(t *testing.T) {
	var stdout, stderr bytes.Buffer
	pingCalls := 0
	commands := shellSlashCommands{
		stdout: &stdout,
		stderr: &stderr,
		ping:   func() { pingCalls++ },
	}

	if commands.handle("echo /ping") {
		t.Fatal("ordinary shell command was intercepted")
	}
	if !commands.handle("/ping") || pingCalls != 1 {
		t.Fatalf("/ping calls = %d", pingCalls)
	}
	if !commands.handle("/help") || !strings.Contains(stdout.String(), "/ping") {
		t.Fatalf("/help output = %q", stdout.String())
	}
	if !commands.handle("/unknown") || !strings.Contains(stderr.String(), "unknown Grid Remote Shell command") {
		t.Fatalf("unknown command output = %q", stderr.String())
	}
}

func TestDiagnosticsCanBeToggledInShell(t *testing.T) {
	var stdout, stderr bytes.Buffer
	enabled := false
	commands := shellSlashCommands{stdout: &stdout, stderr: &stderr, diagnostics: &enabled}
	for _, command := range []string{"/diagnostics on", "/diagnostics off", "/diagnostics"} {
		if !commands.handle(command) {
			t.Fatalf("%s was not handled", command)
		}
	}
	if !enabled || !strings.Contains(stdout.String(), "Diagnostics on.") || !strings.Contains(stdout.String(), "Diagnostics off.") {
		t.Fatalf("diagnostics = %t, output = %q", enabled, stdout.String())
	}
	commands.handle("/diagnostics invalid")
	if !enabled || !strings.Contains(stderr.String(), "usage: /diagnostics [on|off]") {
		t.Fatalf("invalid toggle changed setting: %t, %q", enabled, stderr.String())
	}
}

func TestDoPingReportsRoundTrip(t *testing.T) {
	requestSent := make(chan int64, 1)
	send := func(_ string, workspace int, targetUserID int64, payload string) error {
		if workspace != 7 || targetUserID != 99 {
			t.Errorf("send target = workspace %d, account %d", workspace, targetUserID)
		}
		envelope, err := unmarshalEnvelope(payload)
		if err != nil {
			t.Errorf("decode PingRequest: %v", err)
			return nil
		}
		ping := envelope.GetRequest().GetPing()
		if ping == nil {
			t.Error("send payload is not PingRequest")
			return nil
		}
		requestSent <- ping.GetClientSendUnixMillis()
		return nil
	}

	var nextID, pendingID atomic.Uint32
	nextID.Store(41)
	responses := make(chan inboundEnvelope, 1)
	go func() {
		clientSentAt := time.UnixMilli(<-requestSent)
		requestPackageSentAt := clientSentAt.Truncate(time.Second)
		responsePackageSentAt := clientSentAt.Add(12 * time.Millisecond).Truncate(time.Second)
		responses <- inboundEnvelope{envelope: &rpcpb.Envelope{
			RequestId: 42,
			Payload: &rpcpb.Envelope_Response{Response: &rpcpb.RpcResponse{
				Result: &rpcpb.RpcResponse_Ping{Ping: &rpcpb.PingResponse{
					TargetReceiveUnixMillis:      clientSentAt.Add(10 * time.Millisecond).UnixMilli(),
					TargetSendUnixMillis:         clientSentAt.Add(12 * time.Millisecond).UnixMilli(),
					ClientPackageSendUnixSeconds: requestPackageSentAt.Unix(),
					ClientAccountId:              88,
				}},
			}},
		}, packageSentAt: responsePackageSentAt, receivedAt: clientSentAt.Add(30 * time.Millisecond)}
	}()

	var stdout, stderr bytes.Buffer
	if !doPing("beam", 7, 99, time.Second, &nextID, &pendingID, responses, &stdout, &stderr, send) {
		t.Fatalf("doPing failed: %s", stderr.String())
	}
	if got := stdout.String(); !strings.Contains(got, "client → target  wall 10ms · computed 14ms") ||
		!strings.Contains(got, "target → client  wall 18ms · computed 14ms") ||
		!strings.Contains(got, "round trip       wall 30ms · computed 28ms") ||
		!strings.Contains(got, "clock offset     -4ms (target behind)") ||
		!strings.Contains(got, "datagrams        request ") ||
		!strings.Contains(got, " · response ") {
		t.Fatalf("doPing output = %q", got)
	}
	if got := pendingID.Load(); got != 0 {
		t.Fatalf("pending ID = %d", got)
	}
}

func TestIPv4DatagramIDMatchesGridEncoding(t *testing.T) {
	got := ipv4DatagramID(time.Unix(1_700_000_000, 0), 300)
	want := "6553f10037ac0200"
	if got != want {
		t.Fatalf("ipv4DatagramID() = %q, want %q", got, want)
	}
}

func TestCalculateGridPingTimings(t *testing.T) {
	clientSentAt := time.Unix(0, 0)
	timings := calculateGridPingTimings(
		clientSentAt,
		clientSentAt.Add(15*time.Millisecond),
		clientSentAt.Add(20*time.Millisecond),
		clientSentAt.Add(45*time.Millisecond),
	)

	if timings.clientToTargetWall != 15*time.Millisecond ||
		timings.targetToClientWall != 25*time.Millisecond ||
		timings.roundTripWall != 45*time.Millisecond ||
		timings.clientToTargetComputed != 20*time.Millisecond ||
		timings.targetToClientComputed != 20*time.Millisecond ||
		timings.roundTripComputed != 40*time.Millisecond ||
		timings.clockOffset != -5*time.Millisecond {
		t.Fatalf("timings = %+v", timings)
	}
}
