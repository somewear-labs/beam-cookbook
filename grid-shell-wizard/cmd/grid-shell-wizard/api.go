package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type localAPI struct {
	base   string
	client *http.Client
}

type apiStatusError struct {
	path string
	code int
}

func (err apiStatusError) Error() string {
	return fmt.Sprintf("Beam %s returned HTTP %d", err.path, err.code)
}

func newAPI(base string) (*localAPI, error) {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("expected a loopback HTTP origin")
	}
	ip := net.ParseIP(u.Hostname())
	if ip == nil || !ip.IsLoopback() {
		return nil, errors.New("Beam setup API must use a loopback IP address")
	}
	return &localAPI{base, &http.Client{Timeout: 2 * time.Minute, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}
func (a *localAPI) request(ctx context.Context, method, path string, body, result any) (requestErr error) {
	started := time.Now()
	status := 0
	defer func() {
		level := "DEBUG"
		result := "complete"
		if requestErr != nil {
			level = "ERROR"
			result = "failed"
		}
		message := fmt.Sprintf("request: %s; method=%s; path=%s; status=%d; duration=%s", result, method, path, status, time.Since(started).Truncate(time.Millisecond))
		if requestErr != nil {
			message += "; error=" + requestErr.Error()
		}
		diagnosticRecord(ctx, level, "BeamAPI", message)
	}()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return fmt.Errorf("Beam %s unavailable: %w", path, err)
	}
	defer resp.Body.Close()
	status = resp.StatusCode
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return apiStatusError{path: path, code: resp.StatusCode}
	}
	if result == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(result)
}
func (a *localAPI) account(ctx context.Context) (string, error) {
	var value struct {
		UserID json.Number `json:"userId"`
	}
	if err := a.request(ctx, "GET", "/api/account/user-id", nil, &value); err != nil {
		return "", err
	}
	id, err := strconv.ParseInt(value.UserID.String(), 10, 64)
	if err != nil || id <= 0 {
		return "", errors.New("Beam has no active workspace account")
	}
	return value.UserID.String(), nil
}

type workspaceList struct {
	Workspaces []struct {
		ID   string `json:"workspaceId"`
		Name string `json:"name"`
	} `json:"workspaces"`
	Active string `json:"activeWorkspaceId"`
}
type networkState struct {
	Serial           string `json:"serial"`
	ConnectionState  string `json:"connectionState"`
	WorkspaceDevices []struct {
		Serial        string `json:"serial"`
		UserAccountID string `json:"userAccountId"`
	} `json:"workspaceDevices"`
}
type property struct {
	Key            string  `json:"key"`
	Value          string  `json:"value"`
	LiveValue      *string `json:"liveValue"`
	PendingRestart bool    `json:"pendingRestart"`
}
type properties struct {
	Properties      []property `json:"properties"`
	RequiresRestart bool       `json:"requiresRestart"`
}

func (p properties) webhook() (saved, live string, pending bool) {
	for _, v := range p.Properties {
		if v.Key == "webhook-address" {
			saved = v.Value
			live = saved
			if v.LiveValue != nil {
				live = *v.LiveValue
			}
			pending = v.PendingRestart
		}
	}
	return
}
func webhookURL(port int) string { return fmt.Sprintf("http://127.0.0.1:%d", port) }
func sameWebhook(value string, port int) bool {
	u, err := url.Parse(value)
	return err == nil && u.Scheme == "http" && u.User == nil && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost") && u.Port() == strconv.Itoa(port) && (u.Path == "" || u.Path == "/") && u.RawQuery == "" && u.Fragment == ""
}
func (a *localAPI) checkWebhook(ctx context.Context, port int) error {
	var p properties
	if err := a.request(ctx, "GET", "/api/properties", nil, &p); err != nil {
		return err
	}
	saved, live, pending := p.webhook()
	if pending || !sameWebhook(saved, port) || !sameWebhook(live, port) {
		return errors.New("Beam webhook differs from this installation; rerun setup")
	}
	return nil
}
func waitFor(ctx context.Context, poll time.Duration, check func() (bool, error)) error {
	for {
		ok, err := check()
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
		timer := time.NewTimer(poll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
func validateApproval(value string) error {
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(value, "\r\n") {
		return errors.New("Beam returned an invalid browser approval URL")
	}
	return nil
}
