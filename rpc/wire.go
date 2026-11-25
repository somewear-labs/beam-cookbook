package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	rpcpb "somewear/rpc/proto"

	"google.golang.org/protobuf/proto"
)

var beamHTTPClient = &http.Client{Timeout: 10 * time.Second}

const (
	defaultBeamURL     = "http://localhost:9091"
	defaultWorkspaceID = 39054

	// EnvelopeNamespace is stamped on every outbound Envelope and checked on every
	// inbound one. Any IPv4Datagram that doesn't carry this exact value is discarded
	// before dispatch, preventing accidental execution of non-RPC packets.
	EnvelopeNamespace = "swl.rpc.v1"
)

func activeWorkspaceID(beamURL string) (int, error) {
	resp, err := http.Get(strings.TrimRight(beamURL, "/") + "/api/workspaces")
	if err != nil {
		return 0, fmt.Errorf("query Beam workspaces: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= http.StatusMultipleChoices {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return 0, fmt.Errorf("query Beam workspaces: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var workspaces struct {
		ActiveWorkspaceID *string `json:"activeWorkspaceId"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&workspaces); err != nil {
		return 0, fmt.Errorf("decode Beam workspaces: %w", err)
	}
	if workspaces.ActiveWorkspaceID == nil || *workspaces.ActiveWorkspaceID == "" {
		return 0, fmt.Errorf("Beam has no active workspace; activate one with Beam before using Grid Remote Shell")
	}

	workspaceID, err := strconv.Atoi(*workspaces.ActiveWorkspaceID)
	if err != nil || workspaceID <= 0 {
		return 0, fmt.Errorf("Beam returned invalid active workspace ID %q", *workspaces.ActiveWorkspaceID)
	}
	return workspaceID, nil
}

func marshalEnvelope(env *rpcpb.Envelope) (string, error) {
	env.Namespace = EnvelopeNamespace
	b, err := proto.Marshal(env)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(b), nil
}

func unmarshalEnvelope(b64 string) (*rpcpb.Envelope, error) {
	b, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, err
	}
	var env rpcpb.Envelope
	if err := proto.Unmarshal(b, &env); err != nil {
		return nil, err
	}
	return &env, nil
}

func sendIPv4(beamURL string, workspaceID int, targetUserID int64, b64payload string) error {
	bodyMap := map[string]any{
		"ipv4":        map[string]any{"payload": b64payload},
		"collapseKey": 3,
	}
	if workspaceID != 0 {
		bodyMap["workspaceId"] = workspaceID
	}
	if targetUserID != 0 {
		bodyMap["targetUserId"] = targetUserID
	}
	body, _ := json.Marshal(bodyMap)
	resp, err := http.Post(beamURL+"/api/package/ipv4/async", "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

// fetchSourceUserID queries the local Beam daemon for the current user's
// workspace-scoped member ID. It tries three sources in order:
//  1. /api/account/user-id: direct query (available on Beam builds that include this endpoint)
//  2. outbound payloads: sourceUserId is our member ID
//  3. inbound payloads: targetUserId is our member ID (works on fresh installs
//     that have received at least one packet but never sent)
//
// Returns 0 if unavailable (e.g. daemon unreachable, not yet signed in).
func fetchSourceUserID(beamURL string) int64 {
	if id := fetchUserIDFromAccountEndpoint(beamURL); id != 0 {
		return id
	}
	if id := fetchUserIDFromPayloads(beamURL, "outbound", "sourceUserId"); id != 0 {
		return id
	}
	return fetchUserIDFromPayloads(beamURL, "inbound", "targetUserId")
}

func fetchUserIDFromAccountEndpoint(beamURL string) int64 {
	resp, err := beamHTTPClient.Get(beamURL + "/api/account/user-id")
	if err != nil || resp.StatusCode != http.StatusOK {
		return 0
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0
	}
	var result struct {
		UserID int64 `json:"userId"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return 0
	}
	return result.UserID
}

func fetchUserIDFromPayloads(beamURL, direction, field string) int64 {
	resp, err := beamHTTPClient.Get(beamURL + "/api/payloads?direction=" + direction + "&limit=1")
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0
	}
	var payloads []map[string]json.RawMessage
	if err := json.Unmarshal(body, &payloads); err != nil || len(payloads) == 0 {
		return 0
	}
	var id int64
	if err := json.Unmarshal(payloads[0][field], &id); err != nil {
		return 0
	}
	return id
}

// WebhookEnvelope pairs a decoded Envelope with the user ID of whoever sent it
// (0 if the packet came from a workspace broadcast rather than a direct user).
type WebhookEnvelope struct {
	Envelope      *rpcpb.Envelope
	SourceUserID  int64
	WorkspaceID   int
	Grid          bool
	DatagramID    json.RawMessage
	InResponseTo  json.RawMessage
	PackageSentAt time.Time
	ReceivedAt    time.Time
}

// inboundEnvelope carries the routing and timing metadata used by the shell and server.
type inboundEnvelope struct {
	envelope      *rpcpb.Envelope
	sourceUserID  int64
	workspaceID   int
	grid          bool
	datagramID    json.RawMessage
	inResponseTo  json.RawMessage
	packageSentAt time.Time
	receivedAt    time.Time
}

// parseWebhookEnvelopesWithSender extracts Envelope protos from a Beam webhook
// POST body and includes the sender's userAccountId when present.
func parseWebhookEnvelopesWithSender(body []byte) []*WebhookEnvelope {
	var data struct {
		Payloads []struct {
			// Legacy fields — not currently emitted by Beam but kept for compatibility.
			SenderUserAccountId int64  `json:"senderUserAccountId"`
			SenderId            string `json:"senderId"`
			// Beam emits the sender under account.id.
			Account struct {
				ID          string `json:"id"`
				WorkspaceID string `json:"workspaceId"`
			} `json:"account"`
			Events []struct {
				Type         string          `json:"type"`
				Payload      string          `json:"payload"`
				Data         string          `json:"data"`
				DatagramID   json.RawMessage `json:"datagramId"`
				InResponseTo json.RawMessage `json:"inResponseTo"`
				Timestamp    string          `json:"timestamp"`
			} `json:"events"`
		} `json:"payloads"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		return nil
	}

	var out []*WebhookEnvelope
	for _, p := range data.Payloads {
		var sourceUserID int64
		if p.Account.ID != "" {
			sourceUserID, _ = strconv.ParseInt(p.Account.ID, 10, 64)
		} else if p.SenderUserAccountId != 0 {
			sourceUserID = p.SenderUserAccountId
		} else if p.SenderId != "" {
			if id, err := strconv.ParseInt(p.SenderId, 10, 64); err == nil {
				sourceUserID = id
			}

		}

		for _, event := range p.Events {
			if event.Type != "Data" && event.Type != "GridDatagram" {
				continue
			}
			payload := event.Payload
			if event.Type == "GridDatagram" {
				var datagram struct {
					SourceUserID string `json:"sourceUserId"`
				}
				if json.Unmarshal(event.DatagramID, &datagram) != nil || datagram.SourceUserID != p.Account.ID {
					continue
				}
				if sourceUserID <= 0 || p.Account.ID == "" || len(event.DatagramID) == 0 {
					continue
				}
				payload = event.Data
			}
			env, err := unmarshalEnvelope(payload)
			if err != nil {
				fmt.Printf("  Could not decode envelope: %v\n", err)
				continue
			}
			if env.Namespace != EnvelopeNamespace {
				fmt.Printf("  Ignoring non-RPC IPv4Datagram (namespace=%q)\n", env.Namespace)
				continue
			}
			if event.Type == "GridDatagram" && env.SourceUserId != 0 && env.SourceUserId != sourceUserID {
				continue
			}
			workspaceID, _ := strconv.Atoi(p.Account.WorkspaceID)
			packageSentAt, _ := time.Parse(time.RFC3339Nano, event.Timestamp)
			out = append(out, &WebhookEnvelope{
				Envelope: env, SourceUserID: sourceUserID,
				WorkspaceID: workspaceID, Grid: event.Type == "GridDatagram", DatagramID: event.DatagramID, InResponseTo: event.InResponseTo,
				PackageSentAt: packageSentAt, ReceivedAt: time.Now(),
			})
		}
	}
	return out
}

// parseWebhookEnvelopes extracts decoded envelopes with sender and timing metadata.
func parseWebhookEnvelopes(body []byte) []inboundEnvelope {
	wes := parseWebhookEnvelopesWithSender(body)
	out := make([]inboundEnvelope, len(wes))
	for i, we := range wes {
		out[i] = inboundEnvelope{
			envelope: we.Envelope, sourceUserID: we.SourceUserID,
			workspaceID: we.WorkspaceID, grid: we.Grid, datagramID: we.DatagramID, inResponseTo: we.InResponseTo,
			packageSentAt: we.PackageSentAt, receivedAt: we.ReceivedAt,
		}
	}
	return out
}

// sendIPv4To sends an IPv4 datagram to a specific workspace member, or broadcasts
// to the workspace when targetUserID is zero.
func sendIPv4To(beamURL string, workspaceID int, targetUserID int64, b64payload string) error {
	return sendIPv4(beamURL, workspaceID, targetUserID, b64payload)
}
