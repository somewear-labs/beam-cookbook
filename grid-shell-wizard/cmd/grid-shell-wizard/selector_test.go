package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestWorkspaceSelectorActivatesChosenID(t *testing.T) {
	for _, tc := range []struct {
		name, answer, flag, expected string
		cancelled                    bool
	}{
		{name: "choose second workspace", answer: "2\n", expected: "9"},
		{name: "explicit workspace skips prompt", flag: "9", expected: "9"},
		{name: "cancel before activation", answer: "3\n", cancelled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var activated atomic.Value
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/workspaces":
					io.WriteString(w, `{"activeWorkspaceId":"7","workspaces":[{"workspaceId":"7","name":"Field"},{"workspaceId":"9","name":"Lab"}]}`)
				case "/api/workspace/activate":
					var value struct {
						ID string `json:"workspaceId"`
					}
					if err := json.NewDecoder(r.Body).Decode(&value); err != nil {
						t.Error(err)
					}
					activated.Store(value.ID)
					io.WriteString(w, `{"success":true}`)
				default:
					t.Errorf("unexpected request: %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			api, _ := newAPI(server.URL)
			w := wizard{o: options{Workspace: tc.flag}, api: api, c: &console{out: io.Discard, input: bufio.NewReader(strings.NewReader(tc.answer))}, emit: func(string) {}}
			err := w.selectWorkspace(context.Background())
			if tc.cancelled {
				if !errors.Is(err, errWorkspaceSelectionCancelled) || activated.Load() != nil {
					t.Fatalf("cancelled selection activated a workspace: %v %v", activated.Load(), err)
				}
			} else if err != nil || activated.Load() != tc.expected || w.o.Workspace != tc.expected {
				t.Fatalf("activated=%v selected=%s error=%v", activated.Load(), w.o.Workspace, err)
			}
		})
	}
}

func TestRerunKeepsSavedWorkspaceWithoutPrompting(t *testing.T) {
	w, _ := fixture(t, false)
	w.o.Serial = ""
	w.o.SkipNode = true
	if err := w.setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	w.o.Workspace = ""
	w.o.SkipBackup = true
	w.c.nonInteractive = false
	w.c.input = bufio.NewReader(strings.NewReader(""))
	if err := w.setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w.o.Workspace != "7" {
		t.Fatal("saved workspace was lost")
	}
}
