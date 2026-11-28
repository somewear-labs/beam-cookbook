package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	rpcpb "somewear/rpc/proto"
)

func TestTransportPolicyRejectsUnsupportedSelections(t *testing.T) {
	for _, tc := range []struct{ channels, delivery string }{
		{"radio,radio", "auto"}, {"radio,", "auto"}, {"bogus", "auto"}, {"radio", "fast"},
	} {
		if _, err := parseTransportPolicy(tc.channels, tc.delivery); err == nil {
			t.Errorf("accepted %+v", tc)
		}
	}
	if err := validateTransportPolicy(nil); err == nil {
		t.Error("accepted missing policy")
	}
}

func TestGridSenderUsesDeclaredTransportAndAddress(t *testing.T) {
	policy, err := parseTransportPolicy("radio", "best-effort")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/datagrams" {
			t.Errorf("path = %s", r.URL.Path)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(body["channels"]) != "[Radio]" || body["deliveryStrategy"] != "BestEffort" || body["targetUserId"] != "390731" || body["compression"] != "Zstd" {
			t.Errorf("incorrect transport/address: %v", body)
		}
		env, err := unmarshalEnvelope(body["data"].(string))
		if err != nil {
			t.Fatal(err)
		}
		if env.GetTransportPolicy().GetDeliveryStrategy() != "BestEffort" || env.Namespace != EnvelopeNamespace {
			t.Error("policy/namespace not carried")
		}
	}))
	defer server.Close()
	payload, _ := marshalEnvelope(&rpcpb.Envelope{RequestId: 4})
	if err := gridSender(policy)(server.URL, 75605, 390731, payload); err != nil {
		t.Fatal(err)
	}
}

func TestGridResponsesHonorRequestPolicy(t *testing.T) {
	requests := []*rpcpb.RpcRequest{
		{Method: &rpcpb.RpcRequest_Connect{Connect: &rpcpb.ConnectRequest{}}},
		{Method: &rpcpb.RpcRequest_Ping{Ping: &rpcpb.PingRequest{}}},
		{Method: &rpcpb.RpcRequest_Exec{Exec: &rpcpb.ExecRequest{Command: "printf ok"}}},
		{},
		{Method: &rpcpb.RpcRequest_ScriptStage{ScriptStage: &rpcpb.ScriptStageRequest{}}},
	}
	for i, req := range requests {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			sent := false
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sent = true
				if r.URL.Path != "/api/datagrams" {
					t.Errorf("path = %s", r.URL.Path)
				}
				var body map[string]any
				json.NewDecoder(r.Body).Decode(&body)
				if fmt.Sprint(body["channels"]) != "[Radio]" || body["deliveryStrategy"] != "BestEffort" || body["targetUserId"] != "383682" || body["compression"] != "Zstd" {
					t.Errorf("response changed policy: %v", body)
				}
				correlation, _ := body["inResponseTo"].(map[string]any)
				if correlation["sourceUserId"] != "383682" {
					t.Error("missing datagram correlation")
				}
			}))
			defer server.Close()
			s := &rpcServer{beamURL: server.URL, workspaceID: 75605, cwd: t.TempDir(), maxResponse: 128, scriptRoot: t.TempDir()}
			policy, _ := parseTransportPolicy("radio", "best-effort")
			s.handleRequest(&rpcpb.Envelope{RequestId: 3, Payload: &rpcpb.Envelope_Request{Request: req}}, 383682, time.Now(), time.Now(), responseRoute{policy: policy, datagramID: json.RawMessage(`{"sourceUserId":"383682","timestamp":"2026-10-16T16:00:00Z"}`)})
			if !sent {
				t.Error("response not sent")
			}
		})
	}
}

func TestGridDiscoveryHonorsPolicy(t *testing.T) {
	sent := make(chan bool, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		sent <- r.URL.Path == "/api/datagrams" && body["deliveryStrategy"] == "BestEffort" && fmt.Sprint(body["channels"]) == "[Radio]"
	}))
	defer server.Close()
	s := &rpcServer{beamURL: server.URL, workspaceID: 75605, discoveries: make(map[discoveryKey]time.Time)}
	policy, _ := parseTransportPolicy("radio", "best-effort")
	s.handleRequest(&rpcpb.Envelope{RequestId: 8, Payload: &rpcpb.Envelope_Request{Request: &rpcpb.RpcRequest{Method: &rpcpb.RpcRequest_Discover{Discover: &rpcpb.DiscoverRequest{}}}}}, 383682, time.Now(), time.Now(), responseRoute{policy: policy})
	select {
	case ok := <-sent:
		if !ok {
			t.Error("discovery changed policy")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no discovery response")
	}
}

func gridWebhook(t *testing.T, env *rpcpb.Envelope, account, workspace, datagramSender string) []byte {
	t.Helper()
	payload, err := marshalEnvelope(env)
	if err != nil {
		t.Fatal(err)
	}
	return []byte(fmt.Sprintf(`{"payloads":[{"account":{"id":%q,"workspaceId":%q},"events":[{"type":"GridDatagram","data":%q,"datagramId":{"sourceUserId":%q,"timestamp":"2026-10-16T16:00:00Z"},"timestamp":"2026-10-16T16:00:00Z"}]}]}`, account, workspace, payload, datagramSender))
}

func TestGridWebhookRequiresAuthenticatedSenderAndNamespace(t *testing.T) {
	env := &rpcpb.Envelope{RequestId: 8}
	if got := parseWebhookEnvelopes(gridWebhook(t, env, "383682", "75605", "383682")); len(got) != 1 || !got[0].grid || got[0].workspaceID != 75605 {
		t.Fatalf("valid webhook: %+v", got)
	}
	env.SourceUserId = 999
	if got := parseWebhookEnvelopes(gridWebhook(t, env, "383682", "75605", "383682")); len(got) != 0 {
		t.Error("trusted embedded sender")
	}
	env.SourceUserId = 0
	if got := parseWebhookEnvelopes(gridWebhook(t, env, "383682", "75605", "999")); len(got) != 0 {
		t.Error("accepted inconsistent metadata sender")
	}
	body := gridWebhook(t, env, "383682", "75605", "383682")
	conflict := []byte(strings.Replace(string(body), `"account":`, `"senderUserAccountId":999,"senderId":"999","account":`, 1))
	if got := parseWebhookEnvelopes(conflict); len(got) != 1 || got[0].sourceUserID != 383682 {
		t.Error("legacy metadata overrode authenticated account")
	}
	body = []byte(strings.ReplaceAll(string(body), `"type":"GridDatagram"`, `"type":"Other"`))
	if len(parseWebhookEnvelopes(body)) != 0 {
		t.Error("accepted unrelated event")
	}
}

func TestGridServerRejectsMissingPolicyAndWrongWorkspace(t *testing.T) {
	for _, workspace := range []string{"75605", "other"} {
		sent := false
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { sent = true }))
		s := &rpcServer{beamURL: endpoint.URL, workspaceID: 75605}
		env := &rpcpb.Envelope{Payload: &rpcpb.Envelope_Request{Request: &rpcpb.RpcRequest{Method: &rpcpb.RpcRequest_Ping{Ping: &rpcpb.PingRequest{}}}}}
		if workspace != "75605" {
			env.TransportPolicy, _ = parseTransportPolicy("radio", "best-effort")
		}
		body := gridWebhook(t, env, "383682", workspace, "383682")
		s.handleWebhook(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(body))))
		endpoint.Close()
		if sent {
			t.Error("invalid request elicited response")
		}
	}
}

func TestConcurrentGridCallersKeepIndependentResponsePolicies(t *testing.T) {
	received := make(chan map[string]any, 2)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		received <- body
	}))
	defer endpoint.Close()
	s := &rpcServer{beamURL: endpoint.URL, workspaceID: 75605}
	for _, tc := range []struct{ account, channel, delivery string }{{"383682", "Radio", "BestEffort"}, {"390732", "Cellular", "Reliable"}} {
		policy := &rpcpb.TransportPolicy{Channels: []string{tc.channel}, DeliveryStrategy: tc.delivery}
		env := &rpcpb.Envelope{RequestId: 5, TransportPolicy: policy, Payload: &rpcpb.Envelope_Request{Request: &rpcpb.RpcRequest{Method: &rpcpb.RpcRequest_Ping{Ping: &rpcpb.PingRequest{}}}}}
		body := gridWebhook(t, env, tc.account, "75605", tc.account)
		go s.handleWebhook(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(body))))
	}
	for i := 0; i < 2; i++ {
		select {
		case body := <-received:
			if body["targetUserId"] == "383682" {
				if fmt.Sprint(body["channels"]) != "[Radio]" || body["deliveryStrategy"] != "BestEffort" {
					t.Error("radio caller policy changed")
				}
			} else if body["targetUserId"] == "390732" {
				if fmt.Sprint(body["channels"]) != "[Cellular]" || body["deliveryStrategy"] != "Reliable" {
					t.Error("cellular caller policy changed")
				}
			} else {
				t.Errorf("unexpected target %v", body["targetUserId"])
			}
		case <-time.After(5 * time.Second):
			t.Fatal("response timeout")
		}
	}
}

func TestGridDefaultLeavesChannelSelectionToBeam(t *testing.T) {
	policy, err := parseTransportPolicy("", "auto")
	if err != nil {
		t.Fatal(err)
	}
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if _, exists := body["channels"]; exists {
			t.Error("unselected channels became explicit")
		}
		if _, exists := body["targetUserId"]; exists {
			t.Error("broadcast became unicast")
		}
		if body["deliveryStrategy"] != "Auto" {
			t.Error("default strategy changed")
		}
	}))
	defer endpoint.Close()
	payload, _ := marshalEnvelope(&rpcpb.Envelope{RequestId: 9})
	if err := gridSender(policy)(endpoint.URL, 75605, 0, payload); err != nil {
		t.Fatal(err)
	}
}
