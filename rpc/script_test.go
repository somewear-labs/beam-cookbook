package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	rpcpb "somewear/rpc/proto"
)

func TestScriptArguments(t *testing.T) {
	got, err := scriptArguments(`execute "a b" '' '$(touch nope)' escaped\ space`)
	if err != nil || fmt.Sprint(got) != fmt.Sprint([]string{"execute", "a b", "", "$(touch nope)", "escaped space"}) {
		t.Fatalf("args=%q err=%v", got, err)
	}
	for _, bad := range []string{`'unfinished`, `escape\`} {
		if _, err = scriptArguments(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}
func TestScriptArchiveRejectsUnsafeEntries(t *testing.T) {
	id, _ := newScriptID()
	for _, name := range []string{"../escape", "/absolute", "a/../b", "a\\b", "a\tbad", "MANIFEST/manifest.xml"} {
		if _, err := scriptArchive(id, []scriptEntry{{name, []byte("x")}}); err == nil {
			t.Fatalf("accepted %q", name)
		}
	}
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	entry, _ := w.Create("../escape")
	entry.Write([]byte("x"))
	w.Close()
	if _, err := readScriptEntries(b.Bytes()); err == nil {
		t.Fatal("accepted traversal ZIP")
	}
}
func TestScriptBundleHashIgnoresZipContainerAndEntryOrder(t *testing.T) {
	a := []scriptEntry{{"script.sh", []byte("echo hello")}, {"data.txt", []byte("data")}}
	b := []scriptEntry{a[1], a[0]}
	if bundleHash(a) != bundleHash(b) {
		t.Fatal("entry order changed hash")
	}
	id, _ := newScriptID()
	z, err := scriptArchive(id, a)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := readScriptEntries(z)
	if err != nil {
		t.Fatal(err)
	}
	if bundleHash(a) != bundleHash(decoded) {
		t.Fatal("archive round trip changed hash")
	}
	decoded[0].Data = []byte("changed")
	if bundleHash(a) == bundleHash(decoded) {
		t.Fatal("changed content not detected")
	}
}

func scriptFixture(t *testing.T, body string) (*rpcServer, *rpcpb.ScriptStageRequest, *[]byte) {
	t.Helper()
	id, _ := newScriptID()
	entries := []scriptEntry{{"script.sh", []byte(body)}}
	archive, err := scriptArchive(id, entries)
	if err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(t.TempDir(), "stage.zip")
	if err := os.WriteFile(archivePath, archive, 0600); err != nil {
		t.Fatal(err)
	}
	var sent []byte
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/workspaces":
			io.WriteString(w, `{"activeWorkspaceId":"7"}`)
		case r.URL.Path == "/api/account/user-id":
			io.WriteString(w, `{"userId":200}`)
		case r.URL.Path == "/api/mission-packages" && r.Method == http.MethodGet:
			json.NewEncoder(w).Encode([]receivedArchive{{PackageID: id, SourceUserID: 100, WorkspaceID: 7, ArchiveName: "stage.zip", FilePath: archivePath, ArchiveSha256: scriptHash(archive)}})
		case r.URL.Path == "/api/mission-packages" && r.Method == http.MethodPost:
			if r.URL.Query().Get("targetUserId") != "100" {
				t.Error("output sent to wrong target")
			}
			sent, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusAccepted)
			json.NewEncoder(w).Encode(packageAcceptance{PackageID: id, ParcelID: 42})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)
	return &rpcServer{workspaceID: 7, beamURL: api.URL, scriptRoot: t.TempDir()}, &rpcpb.ScriptStageRequest{PackageId: id, Sha256: bundleHash(entries), Entrypoint: "script.sh"}, &sent
}
func TestScriptStageExecuteAndOutputSurviveReconnect(t *testing.T) {
	server, request, sent := scriptFixture(t, `printf '%s' "$1"; printf 'error stream' >&2; printf 'report data' > "$SCRIPT_OUTPUT_DIR/report.txt"; exit 7`)
	staged, err := server.stageScript(100, request)
	if err != nil {
		t.Fatal(err)
	}
	if staged.ScriptId != request.PackageId {
		t.Fatal("wrong script ID")
	}
	root, err := server.scriptFolder(100)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(root, "runs")); !os.IsNotExist(err) {
		t.Fatal("staging executed a script")
	}
	if _, err = server.stageScript(101, request); err == nil {
		t.Fatal("other sender staged this archive")
	}
	changed := *request
	changed.Sha256 = strings.Repeat("0", 64)
	if _, err = server.stageScript(100, &changed); err == nil {
		t.Fatal("accepted checksum mismatch")
	}
	reconnected := &rpcServer{workspaceID: 7, beamURL: server.beamURL, scriptRoot: server.scriptRoot}
	runID, _ := newScriptID()
	execute := &rpcpb.ScriptExecuteRequest{ScriptId: staged.ScriptId, RunId: runID, Sha256: request.Sha256, Entrypoint: request.Entrypoint, Arguments: []string{"literal $(no shell expansion)"}, TimeoutSeconds: 5}
	run, err := reconnected.executeScript(100, execute)
	if err != nil {
		t.Fatal(err)
	}
	if run.RunId != runID || run.RunId == staged.ScriptId || run.ExitCode != 7 || run.TimedOut {
		t.Fatalf("run=%v", run)
	}
	repeated, err := reconnected.executeScript(100, execute)
	if err != nil || repeated.RunId != runID {
		t.Fatalf("replay=%v err=%v", repeated, err)
	}
	if _, err = reconnected.outputScript(101, &rpcpb.ScriptOutputRequest{RunId: runID}); err == nil {
		t.Fatal("other sender accessed run")
	}
	if _, err = reconnected.outputScript(100, &rpcpb.ScriptOutputRequest{RunId: runID}); err != nil {
		t.Fatal(err)
	}
	files, err := readScriptEntries(*sent)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string][]byte{}
	for _, f := range files {
		found[filepath.Base(f.Name)] = f.Data
	}
	if string(found["report.txt"]) != "report data" || string(found["stdout.txt"]) != "literal $(no shell expansion)" || string(found["stderr.txt"]) != "error stream" {
		t.Fatalf("wrong run output: %v", found)
	}
	var metadata scriptRun
	if err = json.Unmarshal(found["run.json"], &metadata); err != nil || metadata.RunID != runID || metadata.ExitCode != 7 {
		t.Fatalf("run metadata: %v %v", metadata, err)
	}
}
func TestScriptTimeoutAndModifiedStage(t *testing.T) {
	server, request, _ := scriptFixture(t, `sleep 30; echo should-not-run`)
	if _, err := server.stageScript(100, request); err != nil {
		t.Fatal(err)
	}
	id, _ := newScriptID()
	started := time.Now()
	run, err := server.executeScript(100, &rpcpb.ScriptExecuteRequest{ScriptId: request.PackageId, RunId: id, Sha256: request.Sha256, Entrypoint: request.Entrypoint, TimeoutSeconds: 1})
	if err != nil || !run.TimedOut || time.Since(started) > 5*time.Second {
		t.Fatalf("timeout result %v err=%v", run, err)
	}
	root, _ := server.scriptFolder(100)
	os.WriteFile(filepath.Join(root, "scripts", request.PackageId, "files", "script.sh"), []byte("echo modified"), 0600)
	if _, err = server.stageScript(100, request); err == nil {
		t.Fatal("confirmed modified staged files")
	}
	id, _ = newScriptID()
	if _, err = server.executeScript(100, &rpcpb.ScriptExecuteRequest{ScriptId: request.PackageId, RunId: id, Sha256: request.Sha256, Entrypoint: request.Entrypoint, TimeoutSeconds: 1}); err == nil {
		t.Fatal("executed changed staged script")
	}
}
func TestFileNoticesRequireSelectedSenderAndWorkspace(t *testing.T) {
	id, _ := newScriptID()
	body := []byte(fmt.Sprintf(`{"payloads":[{"account":{"id":"200","workspaceId":"7"},"events":[{"type":"FileReceived","fileId":%q,"filename":"results.zip","filePath":"/var/lib/somewear/results.zip","sizeBytes":100}]}]}`, id))
	if len(parseReceivedFiles(body, 7, 200)) != 1 {
		t.Fatal("missing file notice")
	}
	if len(parseReceivedFiles(body, 8, 200)) != 0 || len(parseReceivedFiles(body, 7, 201)) != 0 || len(parseReceivedFiles(body, 7, 0)) != 0 {
		t.Fatal("accepted another recipient context")
	}
}

func TestExecuteUsesCallerPinnedHashNotEditableRemoteMetadata(t *testing.T) {
	server, request, _ := scriptFixture(t, "echo original")
	if _, err := server.stageScript(100, request); err != nil {
		t.Fatal(err)
	}
	root, _ := server.scriptFolder(100)
	folder := filepath.Join(root, "scripts", request.PackageId)
	changed := []scriptEntry{{"script.sh", []byte("echo altered")}}
	os.WriteFile(filepath.Join(folder, "files", "script.sh"), changed[0].Data, 0600)
	if err := writeScriptJSON(filepath.Join(folder, "stage.json"), stagedScript{request.PackageId, request.Entrypoint, bundleHash(changed)}); err != nil {
		t.Fatal(err)
	}
	id, _ := newScriptID()
	_, err := server.executeScript(100, &rpcpb.ScriptExecuteRequest{ScriptId: request.PackageId, RunId: id, Sha256: request.Sha256, Entrypoint: request.Entrypoint, TimeoutSeconds: 1})
	if err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("tampered metadata accepted: %v", err)
	}
	if _, err = os.Stat(filepath.Join(root, "runs", id)); !os.IsNotExist(err) {
		t.Fatal("created run before validating pinned hash")
	}
}

func TestScriptReceiptsPersistAndRemainTargetScoped(t *testing.T) {
	server, request, _ := scriptFixture(t, "echo receipt")
	shell := &scriptShell{beamURL: server.beamURL, workspace: 7, target: 200, receiptRoot: t.TempDir()}
	record := stagedScript{request.PackageId, request.Entrypoint, request.Sha256}
	if err := shell.saveReceipt(record); err != nil {
		t.Fatal(err)
	}
	reconnected := *shell
	got, err := reconnected.receipt(request.PackageId)
	if err != nil || got != record {
		t.Fatalf("receipt=%v err=%v", got, err)
	}
	reconnected.target = 201
	if _, err = reconnected.receipt(request.PackageId); err == nil {
		t.Fatal("receipt shared across targets")
	}
	reconnected.target = 200
	reconnected.workspace = 8
	if _, err = reconnected.receipt(request.PackageId); err == nil {
		t.Fatal("receipt shared across workspaces")
	}
}

func TestStageConfirmsReceiverEvenWhenTransportCompletionFails(t *testing.T) {
	var responses = make(chan inboundEnvelope, 4)
	var stdout, stderr bytes.Buffer
	var acceptedID string
	var entries []scriptEntry
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/mission-packages":
			b, _ := io.ReadAll(r.Body)
			z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
			if err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			for _, f := range z.File {
				if f.Name == "MANIFEST/manifest.xml" {
					reader, _ := f.Open()
					data, _ := io.ReadAll(reader)
					reader.Close()
					acceptedID = strings.Split(strings.Split(string(data), `name="uid" value="`)[1], `"`)[0]
				}
			}
			entries, err = readScriptEntries(b)
			if err != nil {
				t.Error(err)
			}
			w.WriteHeader(http.StatusAccepted)
			json.NewEncoder(w).Encode(packageAcceptance{PackageID: acceptedID, ParcelID: 42})
		case strings.HasPrefix(r.URL.Path, "/api/mission-packages/transfers/"):
			io.WriteString(w, `{"deliveryOutcome":"Failed"}`)
		case r.URL.Path == "/api/account/user-id":
			io.WriteString(w, `{"userId":100}`)
		case r.URL.Path == "/api/package/ipv4/async":
			var body struct {
				IPv4 struct {
					Payload string `json:"payload"`
				} `json:"ipv4"`
			}
			json.NewDecoder(r.Body).Decode(&body)
			env, err := unmarshalEnvelope(body.IPv4.Payload)
			if err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			stage := env.GetRequest().GetScriptStage()
			if stage == nil || stage.PackageId != acceptedID || stage.Sha256 != bundleHash(entries) || stage.Entrypoint != "sample.sh" {
				t.Error("incorrect receiver verification")
			}
			responses <- inboundEnvelope{sourceUserID: 200, envelope: &rpcpb.Envelope{RequestId: env.RequestId, Payload: &rpcpb.Envelope_Response{Response: &rpcpb.RpcResponse{Result: &rpcpb.RpcResponse_ScriptStage{ScriptStage: &rpcpb.ScriptStageResponse{ScriptId: acceptedID}}}}}}
			w.WriteHeader(http.StatusAccepted)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	file := filepath.Join(t.TempDir(), "sample.sh")
	os.WriteFile(file, []byte("echo staged"), 0600)
	var nextID, pendingID atomic.Uint32
	shell := &scriptShell{beamURL: api.URL, workspace: 7, target: 200, timeout: time.Second, fileTimeout: time.Second, nextID: &nextID, pendingID: &pendingID, responses: responses, stdout: &stdout, stderr: &stderr, receiptRoot: t.TempDir()}
	if err := shell.stage(file, ""); err != nil {
		t.Fatal(err)
	}
	receipt, err := shell.receipt(acceptedID)
	if err != nil || receipt.Hash != bundleHash(entries) {
		t.Fatalf("receipt=%v err=%v", receipt, err)
	}
	if !strings.Contains(stdout.String(), "Script staged: "+acceptedID) {
		t.Fatal("missing confirmed script ID")
	}
	if !strings.Contains(stdout.String(), "Execute: /script execute "+acceptedID) {
		t.Fatal("missing execute command for confirmed script")
	}
}

func TestReceivedArchiveIsReadFromLocalFilesystem(t *testing.T) {
	name := filepath.Join(t.TempDir(), "received.zip")
	if err := os.WriteFile(name, []byte("local archive"), 0600); err != nil {
		t.Fatal(err)
	}
	b, err := receiveScriptArchive(name)
	if err != nil || string(b) != "local archive" {
		t.Fatalf("read=%q err=%v", b, err)
	}
	if _, err = receiveScriptArchive("relative.zip"); err == nil {
		t.Fatal("accepted relative file path")
	}
	if _, err = receiveScriptArchive(filepath.Dir(name)); err == nil {
		t.Fatal("accepted directory")
	}
	link := filepath.Join(filepath.Dir(name), "link.zip")
	if err = os.Symlink(name, link); err != nil {
		t.Fatal(err)
	}
	if _, err = receiveScriptArchive(link); err == nil {
		t.Fatal("accepted symlink")
	}
}
