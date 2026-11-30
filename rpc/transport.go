package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"

	rpcpb "somewear/rpc/proto"
)

type envelopeSender func(string, int, int64, string) error

type responseRoute struct {
	policy     *rpcpb.TransportPolicy
	datagramID json.RawMessage
}

func parseTransportPolicy(channels, delivery string) (*rpcpb.TransportPolicy, error) {
	policy := &rpcpb.TransportPolicy{}
	if channels != "" {
		for _, value := range strings.Split(channels, ",") {
			switch strings.ToLower(strings.TrimSpace(value)) {
			case "radio":
				policy.Channels = append(policy.Channels, "Radio")
			case "cellular":
				policy.Channels = append(policy.Channels, "Cellular")
			case "lan":
				policy.Channels = append(policy.Channels, "LAN")
			case "satellite":
				policy.Channels = append(policy.Channels, "Satellite")
			default:
				return nil, fmt.Errorf("unknown channel %q (use radio, cellular, satellite, lan)", value)
			}
		}
	}
	switch strings.ToLower(delivery) {
	case "auto":
		policy.DeliveryStrategy = "Auto"
	case "reliable":
		policy.DeliveryStrategy = "Reliable"
	case "best-effort":
		policy.DeliveryStrategy = "BestEffort"
	default:
		return nil, fmt.Errorf("unknown delivery strategy %q", delivery)
	}
	return policy, validateTransportPolicy(policy)
}

func validateTransportPolicy(policy *rpcpb.TransportPolicy) error {
	if policy == nil {
		return fmt.Errorf("Grid RPC request requires transport policy")
	}
	switch policy.DeliveryStrategy {
	case "Auto", "Reliable", "BestEffort":
	default:
		return fmt.Errorf("unsupported delivery strategy %q", policy.DeliveryStrategy)
	}
	seen := map[string]bool{}
	for _, channel := range policy.Channels {
		switch channel {
		case "Radio", "Cellular", "Satellite", "LAN":
		default:
			return fmt.Errorf("unsupported channel %q", channel)
		}
		if seen[channel] {
			return fmt.Errorf("duplicate channel %q", channel)
		}
		seen[channel] = true
	}
	return nil
}

func gridSender(policy *rpcpb.TransportPolicy) envelopeSender {
	return func(beamURL string, workspace int, target int64, payload string) error {
		envelope, err := unmarshalEnvelope(payload)
		if err != nil {
			return err
		}
		envelope.TransportPolicy = policy
		payload, err = marshalEnvelope(envelope)
		if err != nil {
			return err
		}
		return sendGridDatagram(beamURL, target, payload, responseRoute{policy: policy})
	}
}

func sendGridDatagram(beamURL string, target int64, payload string, route responseRoute) error {
	if err := validateTransportPolicy(route.policy); err != nil {
		return err
	}
	request := map[string]any{"data": payload, "deliveryStrategy": route.policy.DeliveryStrategy, "compression": "Zstd"}
	if target != 0 {
		request["targetUserId"] = strconv.FormatInt(target, 10)
	}
	if len(route.policy.Channels) > 0 {
		request["channels"] = route.policy.Channels
	}
	if len(route.datagramID) > 0 {
		request["inResponseTo"] = route.datagramID
	}
	body, err := json.Marshal(request)
	if err != nil {
		return err
	}
	response, err := beamHTTPClient.Post(strings.TrimRight(beamURL, "/")+"/api/datagrams", "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode >= 300 {
		detail, _ := io.ReadAll(io.LimitReader(response.Body, 512))
		return fmt.Errorf("GridDatagram HTTP %d: %s", response.StatusCode, strings.TrimSpace(string(detail)))
	}
	return nil
}

func (s *rpcServer) sendResponse(target int64, payload string, routes ...responseRoute) error {
	if len(routes) == 0 {
		return sendIPv4To(s.beamURL, s.workspaceID, target, payload)
	}
	return sendGridDatagram(s.beamURL, target, payload, routes[0])
}

func selectedSender(senders []envelopeSender) envelopeSender {
	if len(senders) > 0 && senders[0] != nil {
		return senders[0]
	}
	return sendIPv4To
}
