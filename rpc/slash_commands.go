package main

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"time"

	rpcpb "somewear/rpc/proto"
)

type shellSlashCommands struct {
	stdout      io.Writer
	stderr      io.Writer
	ping        func()
	script      func(string)
	diagnostics *bool
}

func (c shellSlashCommands) handle(command string) bool {
	if !strings.HasPrefix(command, "/") {
		return false
	}

	name, arguments, _ := strings.Cut(command, " ")
	arguments = strings.TrimSpace(arguments)
	switch strings.ToLower(name) {
	case "/help":
		if arguments != "" {
			fmt.Fprintln(c.stderr, "usage: /help")
			return true
		}
		fmt.Fprintln(c.stdout, "Grid Remote Shell commands:")
		fmt.Fprintln(c.stdout, "  /ping                Measure a Grid round trip to the selected target")
		fmt.Fprintln(c.stdout, "  /script stage|execute|output   Stage scripts, run them, retrieve results")
		fmt.Fprintln(c.stdout, "  /diagnostics [on|off]  Toggle request and timing details")
		fmt.Fprintln(c.stdout, "  /help                Show this help")
		fmt.Fprintln(c.stdout, "  exit, quit           Close the shell")
	case "/script":
		if c.script != nil {
			c.script(arguments)
		}
	case "/ping":
		if arguments != "" {
			fmt.Fprintln(c.stderr, "usage: /ping")
			return true
		}
		if c.ping != nil {
			c.ping()
		}
	case "/diagnostics":
		if c.diagnostics == nil {
			fmt.Fprintln(c.stderr, "diagnostics unavailable")
			return true
		}
		switch arguments {
		case "":
			*c.diagnostics = !*c.diagnostics
		case "on":
			*c.diagnostics = true
		case "off":
			*c.diagnostics = false
		default:
			fmt.Fprintln(c.stderr, "usage: /diagnostics [on|off]")
			return true
		}
		if *c.diagnostics {
			fmt.Fprintln(c.stdout, "Diagnostics on.")
		} else {
			fmt.Fprintln(c.stdout, "Diagnostics off.")
		}
	default:
		fmt.Fprintf(c.stderr, "unknown Grid Remote Shell command: %s (try /help)\n", name)
	}
	return true
}

func doPing(
	beamURL string,
	workspace int,
	targetUserID int64,
	timeout time.Duration,
	nextID, pendingID *atomic.Uint32,
	responses <-chan inboundEnvelope,
	stdout, stderr io.Writer,
	send func(string, int, int64, string) error,
) bool {
	id := nextID.Add(1)
	pendingID.Store(id)
	defer pendingID.Store(0)

	startedAt := time.Now()
	envelope := &rpcpb.Envelope{
		RequestId: id,
		Payload: &rpcpb.Envelope_Request{
			Request: &rpcpb.RpcRequest{
				Method: &rpcpb.RpcRequest_Ping{Ping: &rpcpb.PingRequest{
					ClientSendUnixMillis: startedAt.UnixMilli(),
				}},
			},
		},
	}
	payload, err := marshalEnvelope(envelope)
	if err != nil {
		fmt.Fprintln(stderr, "[ping encode error]", err)
		return false
	}
	if err := send(beamURL, workspace, targetUserID, payload); err != nil {
		fmt.Fprintln(stderr, "[ping send error]", err)
		return false
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case inbound := <-responses:
			if inbound.envelope.GetRequestId() != id {
				continue
			}
			response := inbound.envelope.GetResponse()
			if ping := response.GetPing(); ping != nil {
				receivedAt := inbound.receivedAt
				if receivedAt.IsZero() {
					receivedAt = time.Now()
				}
				clientSentAt := time.UnixMilli(startedAt.UnixMilli())
				clientReceivedAt := time.UnixMilli(receivedAt.UnixMilli())
				targetReceivedAt := time.UnixMilli(ping.GetTargetReceiveUnixMillis())
				targetSentAt := time.UnixMilli(ping.GetTargetSendUnixMillis())
				if ping.GetTargetReceiveUnixMillis() <= 0 || ping.GetTargetSendUnixMillis() <= 0 || targetSentAt.Before(targetReceivedAt) {
					fmt.Fprintln(stderr, "[ping error] target returned invalid timestamps")
					return false
				}
				timings := calculateGridPingTimings(clientSentAt, targetReceivedAt, targetSentAt, clientReceivedAt)

				fmt.Fprintf(stdout, "Grid ping account %d\n", targetUserID)
				fmt.Fprintf(stdout, "  client → target  wall %s · computed %s\n", formatPingDuration(timings.clientToTargetWall), formatPingDuration(timings.clientToTargetComputed))
				fmt.Fprintf(stdout, "  target → client  wall %s · computed %s\n", formatPingDuration(timings.targetToClientWall), formatPingDuration(timings.targetToClientComputed))
				fmt.Fprintf(stdout, "  round trip       wall %s · computed %s\n", formatPingDuration(timings.roundTripWall), formatPingDuration(timings.roundTripComputed))
				fmt.Fprintf(stdout, "  clock offset     %s (%s)\n", formatSignedPingDuration(timings.clockOffset), clockOffsetDirection(timings.clockOffset))
				requestPackageSentAt := time.Unix(ping.GetClientPackageSendUnixSeconds(), 0)
				if inbound.grid {
					fmt.Fprintf(stdout, "  datagrams        request %s · response %s\n", inbound.inResponseTo, inbound.datagramID)
				} else if ping.GetClientPackageSendUnixSeconds() > 0 && ping.GetClientAccountId() > 0 && !inbound.packageSentAt.IsZero() {
					fmt.Fprintf(
						stdout,
						"  datagrams        request %s · response %s\n",
						ipv4DatagramID(requestPackageSentAt, ping.GetClientAccountId()),
						ipv4DatagramID(inbound.packageSentAt, targetUserID),
					)
				}
				return true
			}
			if rpcError := response.GetError(); rpcError != nil {
				fmt.Fprintln(stderr, "[ping error]", rpcError.GetMessage())
				return false
			}
		case <-timer.C:
			fmt.Fprintf(stderr, "[ping timeout after %s]\n", timeout)
			return false
		}
	}
}

func ipv4DatagramID(timestamp time.Time, sourceAccountID int64) string {
	buffer := make([]byte, 0, 16)
	timestampBytes := make([]byte, 4)
	binary.BigEndian.PutUint32(timestampBytes, uint32(timestamp.Unix()))
	buffer = append(buffer, timestampBytes...)
	buffer = append(buffer, byte(55)) // PackageType.IPv4Datagram

	var varint [10]byte
	n := binary.PutUvarint(varint[:], uint64(sourceAccountID))
	buffer = append(buffer, varint[:n]...)
	n = binary.PutUvarint(varint[:], 0) // datagram_sequence
	buffer = append(buffer, varint[:n]...)
	return hex.EncodeToString(buffer)
}

type gridPingTimings struct {
	clientToTargetWall     time.Duration
	targetToClientWall     time.Duration
	roundTripWall          time.Duration
	clientToTargetComputed time.Duration
	targetToClientComputed time.Duration
	roundTripComputed      time.Duration
	clockOffset            time.Duration
}

func calculateGridPingTimings(clientSentAt, targetReceivedAt, targetSentAt, clientReceivedAt time.Time) gridPingTimings {
	clientToTargetWall := targetReceivedAt.Sub(clientSentAt)
	targetToClientWall := clientReceivedAt.Sub(targetSentAt)
	roundTripWall := clientReceivedAt.Sub(clientSentAt)
	targetProcessing := targetSentAt.Sub(targetReceivedAt)
	roundTripComputed := roundTripWall - targetProcessing
	clockOffset := (clientToTargetWall - targetToClientWall) / 2

	return gridPingTimings{
		clientToTargetWall:     clientToTargetWall,
		targetToClientWall:     targetToClientWall,
		roundTripWall:          roundTripWall,
		clientToTargetComputed: clientToTargetWall - clockOffset,
		targetToClientComputed: targetToClientWall + clockOffset,
		roundTripComputed:      roundTripComputed,
		clockOffset:            clockOffset,
	}
}

func formatPingDuration(duration time.Duration) string {
	return duration.Round(500 * time.Microsecond).String()
}

func formatSignedPingDuration(duration time.Duration) string {
	formatted := formatPingDuration(duration)
	if duration > 0 {
		return "+" + formatted
	}
	return formatted
}

func clockOffsetDirection(offset time.Duration) string {
	switch {
	case offset > 0:
		return "target ahead"
	case offset < 0:
		return "target behind"
	default:
		return "clocks aligned"
	}
}
