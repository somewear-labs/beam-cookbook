package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"

	rpcpb "somewear/rpc/proto"
)

type stagedScript struct {
	ScriptID   string `json:"scriptId"`
	Entrypoint string `json:"entrypoint"`
	Hash       string `json:"sha256"`
}
type scriptRun struct {
	RunID          string    `json:"runId"`
	ScriptID       string    `json:"scriptId"`
	ScriptSHA256   string    `json:"scriptSha256"`
	Entrypoint     string    `json:"entrypoint"`
	Arguments      []string  `json:"arguments"`
	TimeoutSeconds uint32    `json:"timeoutSeconds"`
	StartedAt      time.Time `json:"startedAt"`
	FinishedAt     time.Time `json:"finishedAt"`
	ExitCode       int       `json:"exitCode"`
	TimedOut       bool      `json:"timedOut"`
}

func bundleHash(entries []scriptEntry) string {
	sorted := append([]scriptEntry(nil), entries...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	var b []byte
	for _, e := range sorted {
		b = append(b, []byte(fmt.Sprintf("%d:%s:%d:", len(e.Name), e.Name, len(e.Data)))...)
		b = append(b, e.Data...)
	}
	return scriptHash(b)
}
func (s *rpcServer) scriptFolder(sender int64) (string, error) {
	if sender <= 0 {
		return "", fmt.Errorf("script requests require a sender account")
	}
	active, err := activeWorkspaceID(s.beamURL)
	if err != nil {
		return "", err
	}
	if active != s.workspaceID {
		return "", fmt.Errorf("active workspace changed; restart RPC server")
	}
	local := fetchUserIDFromAccountEndpoint(s.beamURL)
	if local <= 0 {
		return "", fmt.Errorf("Beam has no active local account")
	}
	root := s.scriptRoot
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		root = filepath.Join(home, ".local", "share", "somewear", "rpc-scripts")
	}
	return filepath.Join(root, strconv.Itoa(active), fmt.Sprint(local), fmt.Sprint(sender)), nil
}
func writeScriptJSON(name string, value any) error {
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return os.WriteFile(name, b, 0600)
}
func readScriptJSON(name string, value any) error {
	b, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, value)
}

func (s *rpcServer) stageScript(sender int64, req *rpcpb.ScriptStageRequest) (*rpcpb.ScriptStageResponse, error) {
	if !validScriptID(req.PackageId) || !validScriptPath(req.Entrypoint) || len(req.Sha256) != 64 {
		return nil, fmt.Errorf("invalid script stage request")
	}
	root, err := s.scriptFolder(sender)
	if err != nil {
		return nil, err
	}
	var received []receivedArchive
	if err = beamScriptJSON(s.beamURL, "/api/mission-packages", &received); err != nil {
		return nil, err
	}
	var archive *receivedArchive
	for i := range received {
		a := &received[i]
		if a.PackageID == req.PackageId && a.SourceUserID == sender && a.WorkspaceID == s.workspaceID {
			archive = a
			break
		}
	}
	if archive == nil {
		return nil, fmt.Errorf("script archive not received")
	}
	b, err := receiveScriptArchive(archive.FilePath)
	if err != nil {
		return nil, err
	}
	if scriptHash(b) != archive.ArchiveSha256 {
		return nil, fmt.Errorf("stored archive checksum mismatch")
	}
	entries, err := readScriptEntries(b)
	if err != nil {
		return nil, err
	}
	if bundleHash(entries) != req.Sha256 {
		return nil, fmt.Errorf("script checksum mismatch")
	}
	found := false
	for _, e := range entries {
		if e.Name == req.Entrypoint {
			found = true
		}
	}
	if !found {
		return nil, fmt.Errorf("entrypoint missing")
	}
	folder := filepath.Join(root, "scripts", req.PackageId)
	var old stagedScript
	if readScriptJSON(filepath.Join(folder, "stage.json"), &old) == nil {
		if old.Hash != req.Sha256 || old.Entrypoint != req.Entrypoint {
			return nil, fmt.Errorf("script ID already has different content")
		}
		stored, _, err := localScriptBundle(filepath.Join(folder, "files"), old.Entrypoint)
		if err != nil || old.ScriptID != req.PackageId || bundleHash(stored) != req.Sha256 {
			return nil, fmt.Errorf("staged script checksum mismatch")
		}
		return &rpcpb.ScriptStageResponse{ScriptId: old.ScriptID}, nil
	}
	parent := filepath.Dir(folder)
	if err = os.MkdirAll(parent, 0700); err != nil {
		return nil, err
	}
	temporary, err := os.MkdirTemp(parent, ".stage-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(temporary)
	for _, e := range entries {
		name := filepath.Join(temporary, "files", filepath.FromSlash(e.Name))
		if err = os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			return nil, err
		}
		if err = os.WriteFile(name, e.Data, 0600); err != nil {
			return nil, err
		}
	}
	if err = writeScriptJSON(filepath.Join(temporary, "stage.json"), stagedScript{req.PackageId, req.Entrypoint, req.Sha256}); err != nil {
		return nil, err
	}
	if err = os.Rename(temporary, folder); err != nil {
		return nil, err
	}
	return &rpcpb.ScriptStageResponse{ScriptId: req.PackageId}, nil
}

type boundedScriptWriter struct {
	writer    io.Writer
	remaining int
	mu        sync.Mutex
}

func (w *boundedScriptWriter) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(b)
	if len(b) > w.remaining {
		b = b[:w.remaining]
	}
	if len(b) > 0 {
		written, err := w.writer.Write(b)
		w.remaining -= written
		if err != nil {
			return written, err
		}
	}
	return n, nil
}

func (s *rpcServer) executeScript(sender int64, req *rpcpb.ScriptExecuteRequest) (*rpcpb.ScriptExecuteResponse, error) {
	if !validScriptID(req.ScriptId) || !validScriptID(req.RunId) || len(req.Sha256) != 64 || !validScriptPath(req.Entrypoint) || len(req.Arguments) > 32 || req.TimeoutSeconds == 0 || req.TimeoutSeconds > 300 {
		return nil, fmt.Errorf("invalid execution request")
	}
	for _, arg := range req.Arguments {
		if len(arg) > 1024 {
			return nil, fmt.Errorf("argument too long")
		}
	}
	root, err := s.scriptFolder(sender)
	if err != nil {
		return nil, err
	}
	stageFolder := filepath.Join(root, "scripts", req.ScriptId)
	var stage stagedScript
	if err = readScriptJSON(filepath.Join(stageFolder, "stage.json"), &stage); err != nil {
		return nil, fmt.Errorf("script not staged: %w", err)
	}
	entries, _, err := localScriptBundle(filepath.Join(stageFolder, "files"), stage.Entrypoint)
	if err != nil {
		return nil, err
	}
	if stage.ScriptID != req.ScriptId || stage.Entrypoint != req.Entrypoint || stage.Hash != req.Sha256 || bundleHash(entries) != req.Sha256 {
		return nil, fmt.Errorf("staged script checksum mismatch")
	}
	id := req.RunId
	folder := filepath.Join(root, "runs", id)
	var previous scriptRun
	if readScriptJSON(filepath.Join(folder, "complete.json"), &previous) == nil {
		if previous.ScriptID != req.ScriptId || previous.ScriptSHA256 != req.Sha256 || previous.Entrypoint != req.Entrypoint || previous.TimeoutSeconds != req.TimeoutSeconds || !slices.Equal(previous.Arguments, req.Arguments) {
			return nil, fmt.Errorf("run ID belongs to a different script")
		}
		return &rpcpb.ScriptExecuteResponse{RunId: id, ExitCode: int32(previous.ExitCode), TimedOut: previous.TimedOut}, nil
	}
	if _, err := os.Stat(folder); err == nil {
		return nil, fmt.Errorf("run already started; request its output when complete")
	}
	output := filepath.Join(folder, "output")
	work := filepath.Join(folder, "work")
	if err = os.MkdirAll(output, 0700); err != nil {
		return nil, err
	}
	for _, e := range entries {
		name := filepath.Join(work, filepath.FromSlash(e.Name))
		if err = os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			return nil, err
		}
		if err = os.WriteFile(name, e.Data, 0600); err != nil {
			return nil, err
		}
	}
	stdout, err := os.Create(filepath.Join(output, "stdout.txt"))
	if err != nil {
		return nil, err
	}
	defer stdout.Close()
	stderr, err := os.Create(filepath.Join(output, "stderr.txt"))
	if err != nil {
		return nil, err
	}
	defer stderr.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(req.TimeoutSeconds)*time.Second)
	defer cancel()
	args := append([]string{filepath.Join(work, filepath.FromSlash(stage.Entrypoint))}, req.Arguments...)
	command := exec.CommandContext(ctx, "bash", args...)
	configureScriptProcess(command)
	command.Dir = work
	command.Env = append(os.Environ(), "SCRIPT_OUTPUT_DIR="+output, "SCRIPT_RUN_ID="+id, "SCRIPT_ID="+stage.ScriptID)
	command.Stdout = &boundedScriptWriter{writer: stdout, remaining: 512 * 1024}
	command.Stderr = &boundedScriptWriter{writer: stderr, remaining: 512 * 1024}
	command.WaitDelay = time.Second
	run := scriptRun{RunID: id, ScriptID: stage.ScriptID, ScriptSHA256: req.Sha256, Entrypoint: req.Entrypoint, Arguments: req.Arguments, TimeoutSeconds: req.TimeoutSeconds, StartedAt: time.Now().UTC()}
	err = command.Run()
	if err != nil {
		run.ExitCode = 1
		if exit, ok := err.(*exec.ExitError); ok {
			run.ExitCode = exit.ExitCode()
		}
	}
	run.TimedOut = ctx.Err() != nil
	run.FinishedAt = time.Now().UTC()
	if err = writeScriptJSON(filepath.Join(output, "run.json"), run); err != nil {
		return nil, err
	}
	if err = writeScriptJSON(filepath.Join(folder, "complete.json"), run); err != nil {
		return nil, err
	}
	return &rpcpb.ScriptExecuteResponse{RunId: id, ExitCode: int32(run.ExitCode), TimedOut: run.TimedOut}, nil
}
func (s *rpcServer) outputScript(sender int64, req *rpcpb.ScriptOutputRequest) (*rpcpb.ScriptOutputResponse, error) {
	if !validScriptID(req.RunId) {
		return nil, fmt.Errorf("invalid run ID")
	}
	root, err := s.scriptFolder(sender)
	if err != nil {
		return nil, err
	}
	folder := filepath.Join(root, "runs", req.RunId)
	var run scriptRun
	if err = readScriptJSON(filepath.Join(folder, "complete.json"), &run); err != nil {
		return nil, fmt.Errorf("completed run not found: %w", err)
	}
	entries, _, err := localScriptBundle(filepath.Join(folder, "output"), "run.json")
	if err != nil {
		return nil, err
	}
	for i := range entries {
		entries[i].Name = "runs/" + req.RunId + "/" + entries[i].Name
	}
	id, err := newScriptID()
	if err != nil {
		return nil, err
	}
	archive, err := scriptArchive(id, entries)
	if err != nil {
		return nil, err
	}
	accepted, err := sendScriptArchive(s.beamURL, sender, archive)
	if err != nil {
		return nil, err
	}
	return &rpcpb.ScriptOutputResponse{RunId: req.RunId, PackageId: accepted.PackageID}, nil
}
func (s *rpcServer) handleScript(reqID uint32, sender int64, request *rpcpb.RpcRequest, routes ...responseRoute) {
	s.scriptMu.Lock()
	defer s.scriptMu.Unlock()
	response := &rpcpb.RpcResponse{}
	var err error
	switch req := request.Method.(type) {
	case *rpcpb.RpcRequest_ScriptStage:
		var result *rpcpb.ScriptStageResponse
		result, err = s.stageScript(sender, req.ScriptStage)
		response.Result = &rpcpb.RpcResponse_ScriptStage{ScriptStage: result}
	case *rpcpb.RpcRequest_ScriptExecute:
		var result *rpcpb.ScriptExecuteResponse
		result, err = s.executeScript(sender, req.ScriptExecute)
		response.Result = &rpcpb.RpcResponse_ScriptExecute{ScriptExecute: result}
	case *rpcpb.RpcRequest_ScriptOutput:
		var result *rpcpb.ScriptOutputResponse
		result, err = s.outputScript(sender, req.ScriptOutput)
		response.Result = &rpcpb.RpcResponse_ScriptOutput{ScriptOutput: result}
	}
	if err != nil {
		s.sendError(reqID, sender, err.Error(), routes...)
		return
	}
	env := &rpcpb.Envelope{RequestId: reqID, Payload: &rpcpb.Envelope_Response{Response: response}}
	payload, err := marshalEnvelope(env)
	if err != nil {
		return
	}
	if err = s.sendResponse(sender, payload, routes...); err != nil {
		fmt.Println("script response:", err)
	}
}
