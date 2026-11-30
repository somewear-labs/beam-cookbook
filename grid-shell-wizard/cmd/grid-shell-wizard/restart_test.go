package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWebhookRestartDisconnect(t *testing.T) {
	for _, tc := range []struct {
		name   string
		ready  bool
		status int
	}{
		{name: "EOF then ready", ready: true},
		{name: "EOF stays pending"},
		{name: "HTTP rejection", ready: true, status: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var restarted atomic.Bool
			var checks atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/api/properties" && r.Method == http.MethodGet:
					pending := true
					if restarted.Load() {
						checks.Add(1)
						pending = !tc.ready
					}
					fmt.Fprintf(w, `{"properties":[{"key":"webhook-address","value":"http://127.0.0.1:8080","liveValue":"http://127.0.0.1:8080","pendingRestart":%t}]}`, pending)
				case r.URL.Path == "/api/properties" && r.Method == http.MethodPost:
					w.WriteHeader(http.StatusOK)
				case r.URL.Path == "/api/restart":
					restarted.Store(true)
					if tc.status != 0 {
						w.WriteHeader(tc.status)
						return
					}
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					conn.Close()
				default:
					t.Errorf("unexpected request: %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			api, _ := newAPI(server.URL)
			state, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(state, 0700); err != nil {
				t.Fatal(err)
			}
			wizard := wizard{o: options{State: state, Port: 8080}, api: api, emit: func(string) {}}
			ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
			defer cancel()
			err = wizard.configureWebhook(ctx)
			switch {
			case tc.status != 0:
				if err == nil || !strings.Contains(err.Error(), "HTTP 403") || checks.Load() != 0 {
					t.Fatalf("expected immediate HTTP rejection, got %v (%d readiness checks)", err, checks.Load())
				}
			case tc.ready:
				if err != nil || checks.Load() == 0 {
					t.Fatalf("expected verified readiness, got %v", err)
				}
			default:
				if !errors.Is(err, context.DeadlineExceeded) || checks.Load() == 0 {
					t.Fatalf("expected readiness timeout, got %v", err)
				}
			}
		})
	}
}
