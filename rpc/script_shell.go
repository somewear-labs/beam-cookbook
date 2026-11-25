package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	rpcpb "somewear/rpc/proto"
)

var errScriptResponseTimeout = errors.New("no RPC response")

type scriptShell struct {
	send              envelopeSender
	receiptRoot       string
	beamURL           string
	workspace         int
	target            int64
	timeout           time.Duration
	fileTimeout       time.Duration
	scriptTimeout     time.Duration
	nextID, pendingID *atomic.Uint32
	responses         <-chan inboundEnvelope
	files             <-chan receivedFileNotice
	stdout, stderr    io.Writer
}

func (s *scriptShell) request(request *rpcpb.RpcRequest, timeout time.Duration) (*rpcpb.RpcResponse, error) {
	id := s.nextID.Add(1)
	s.pendingID.Store(id)
	defer s.pendingID.Store(0)
	envelope := &rpcpb.Envelope{RequestId: id, Payload: &rpcpb.Envelope_Request{Request: request}}
	payload, err := marshalEnvelope(envelope)
	if err != nil {
		return nil, err
	}
	if err = selectedSender([]envelopeSender{s.send})(s.beamURL, s.workspace, s.target, payload); err != nil {
		return nil, err
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case inbound := <-s.responses:
			if inbound.envelope.RequestId != id || inbound.sourceUserID != s.target {
				continue
			}
			response := inbound.envelope.GetResponse()
			if response == nil {
				continue
			}
			if failure := response.GetError(); failure != nil {
				return nil, fmt.Errorf("%s", failure.Message)
			}
			return response, nil
		case <-timer.C:
			return nil, fmt.Errorf("%w after %s", errScriptResponseTimeout, timeout)
		}
	}
}
func (s *scriptShell) handle(arguments string) {
	args, err := scriptArguments(arguments)
	if err != nil {
		fmt.Fprintln(s.stderr, "script:", err)
		return
	}
	if len(args) == 0 {
		s.usage()
		return
	}
	switch args[0] {
	case "stage":
		if len(args) < 2 || len(args) > 3 {
			s.usage()
			return
		}
		entrypoint := ""
		if len(args) == 3 {
			entrypoint = args[2]
		}
		err = s.stage(args[1], entrypoint)
	case "execute":
		if len(args) < 2 {
			s.usage()
			return
		}
		err = s.execute(args[1], args[2:])
	case "output":
		if len(args) != 2 {
			s.usage()
			return
		}
		err = s.output(args[1])
	default:
		s.usage()
		return
	}
	if err != nil {
		fmt.Fprintln(s.stderr, "script:", err)
	}
}
func (s *scriptShell) usage() {
	fmt.Fprintln(s.stdout, "/script stage <file-or-directory> [entrypoint]\n/script execute <script-id> [args...]\n/script output <run-id>")
}
func (s *scriptShell) stage(localPath, entrypoint string) error {
	entries, entrypoint, err := localScriptBundle(localPath, entrypoint)
	if err != nil {
		return err
	}
	id, err := newScriptID()
	if err != nil {
		return err
	}
	archive, err := scriptArchive(id, entries)
	if err != nil {
		return err
	}
	accepted, err := sendScriptArchive(s.beamURL, s.target, archive)
	if err != nil {
		return err
	}
	if accepted.PackageID != id {
		return fmt.Errorf("Beam returned a different package ID")
	}
	fmt.Fprintf(s.stdout, "Staging %s — waiting for remote receipt and verification...\n", id)
	deadline := time.Now().Add(s.fileTimeout)
	request := &rpcpb.RpcRequest{Method: &rpcpb.RpcRequest_ScriptStage{ScriptStage: &rpcpb.ScriptStageRequest{PackageId: id, Sha256: bundleHash(entries), Entrypoint: entrypoint}}}
	var lastError error
	for time.Now().Before(deadline) {
		wait := min(s.timeout, 10*time.Second, time.Until(deadline))
		response, err := s.request(request, wait)
		if err == nil {
			stage := response.GetScriptStage()
			if stage == nil || stage.ScriptId != id {
				return fmt.Errorf("invalid stage confirmation")
			}
			if err = s.saveReceipt(stagedScript{stage.ScriptId, entrypoint, bundleHash(entries)}); err != nil {
				return fmt.Errorf("remote stage confirmed but local receipt could not be saved: %w", err)
			}
			fmt.Fprintf(s.stdout, "Script staged: %s\nSHA-256: %s\nExecute: /script execute %s\n", stage.ScriptId, bundleHash(entries), stage.ScriptId)
			return nil
		}
		lastError = err
		if !errors.Is(err, errScriptResponseTimeout) && !strings.Contains(err.Error(), "script archive not received") {
			return err
		}
		if remaining := time.Until(deadline); remaining > 0 {
			time.Sleep(min(3*time.Second, remaining))
		}
	}
	return fmt.Errorf("remote script verification timed out for %s: %w", id, lastError)
}

func (s *scriptShell) execute(id string, args []string) error {
	if !validScriptID(id) {
		return fmt.Errorf("invalid script ID")
	}
	receipt, err := s.receipt(id)
	if err != nil {
		return fmt.Errorf("no trusted local staging receipt for %s: %w", id, err)
	}
	runID, err := newScriptID()
	if err != nil {
		return err
	}
	fmt.Fprintf(s.stdout, "Starting run %s...\n", runID)
	response, err := s.request(&rpcpb.RpcRequest{Method: &rpcpb.RpcRequest_ScriptExecute{ScriptExecute: &rpcpb.ScriptExecuteRequest{RunId: runID, ScriptId: id, Sha256: receipt.Hash, Entrypoint: receipt.Entrypoint, Arguments: args, TimeoutSeconds: uint32(s.scriptTimeout / time.Second)}}}, s.scriptTimeout+s.timeout)
	if err != nil {
		return err
	}
	run := response.GetScriptExecute()
	if run == nil || run.RunId != runID {
		return fmt.Errorf("invalid execution response")
	}
	fmt.Fprintf(s.stdout, "Run: %s (exit %d, timed out: %t)\nRetrieve with /script output %s\n", run.RunId, run.ExitCode, run.TimedOut, run.RunId)
	return nil
}
func (s *scriptShell) output(id string) error {
	if !validScriptID(id) {
		return fmt.Errorf("invalid run ID")
	}
	response, err := s.request(&rpcpb.RpcRequest{Method: &rpcpb.RpcRequest_ScriptOutput{ScriptOutput: &rpcpb.ScriptOutputRequest{RunId: id}}}, s.timeout)
	if err != nil {
		return err
	}
	out := response.GetScriptOutput()
	if out == nil || out.RunId != id || !validScriptID(out.PackageId) {
		return fmt.Errorf("invalid output response")
	}
	fmt.Fprintf(s.stdout, "Run %s output queued — waiting for saved file %s...\n", id, out.PackageId)
	timer := time.NewTimer(s.fileTimeout)
	defer timer.Stop()
	for {
		select {
		case notice := <-s.files:
			if notice.FileID == out.PackageId {
				fmt.Fprintf(s.stdout, "Run %s output available: %s\n", id, notice.FilePath)
				return nil
			}
		case <-timer.C:
			return fmt.Errorf("output receipt not confirmed; file %s may arrive later", out.PackageId)
		}
	}
}
func scriptArguments(input string) ([]string, error) {
	var args []string
	var current strings.Builder
	var quote rune
	escaped := false
	started := false
	for _, r := range input {
		if escaped {
			current.WriteRune(r)
			escaped = false
			started = true
			continue
		}
		if r == '\\' && quote != '\'' {
			escaped = true
			started = true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				current.WriteRune(r)
			}
			continue
		}
		if r == '\'' || r == '"' {
			quote = r
			started = true
			continue
		}
		if r == ' ' || r == '\t' {
			if started {
				args = append(args, current.String())
				current.Reset()
				started = false
			}
			continue
		}
		current.WriteRune(r)
		started = true
	}
	if quote != 0 || escaped {
		return nil, fmt.Errorf("unfinished quote or escape")
	}
	if started {
		args = append(args, current.String())
	}
	return args, nil
}

type receivedFileNotice struct {
	Type      string `json:"type"`
	FileID    string `json:"fileId"`
	Filename  string `json:"filename"`
	FilePath  string `json:"filePath"`
	SizeBytes int64  `json:"sizeBytes"`
}

func parseReceivedFiles(body []byte, workspace int, sender int64) []receivedFileNotice {
	if sender <= 0 {
		return nil
	}
	var hook struct {
		Payloads []struct {
			Account struct {
				ID          string `json:"id"`
				WorkspaceID string `json:"workspaceId"`
			} `json:"account"`
			Events []receivedFileNotice `json:"events"`
		} `json:"payloads"`
	}
	if json.Unmarshal(body, &hook) != nil {
		return nil
	}
	var files []receivedFileNotice
	for _, p := range hook.Payloads {
		if p.Account.ID != fmt.Sprint(sender) || p.Account.WorkspaceID != fmt.Sprint(workspace) {
			continue
		}
		for _, event := range p.Events {
			if event.Type == "FileReceived" && validScriptID(event.FileID) && filepath.IsAbs(event.FilePath) && !strings.ContainsAny(event.FilePath, "\r\n") {
				files = append(files, event)
			}
		}
	}
	return files
}

func (s *scriptShell) receiptPath(id string) (string, error) {
	if !validScriptID(id) {
		return "", fmt.Errorf("invalid script ID")
	}
	root := s.receiptRoot
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		root = filepath.Join(home, ".local", "share", "somewear", "rpc-script-receipts")
	}
	local := fetchUserIDFromAccountEndpoint(s.beamURL)
	if local <= 0 {
		return "", fmt.Errorf("no active Beam account")
	}
	scope := scriptHash([]byte(fmt.Sprintf("%s|%d|%d|%d", s.beamURL, s.workspace, local, s.target)))
	return filepath.Join(root, scope, id+".json"), nil
}
func (s *scriptShell) saveReceipt(receipt stagedScript) error {
	name, err := s.receiptPath(receipt.ScriptID)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		return err
	}
	return writeScriptJSON(name, receipt)
}
func (s *scriptShell) receipt(id string) (stagedScript, error) {
	var receipt stagedScript
	name, err := s.receiptPath(id)
	if err != nil {
		return receipt, err
	}
	err = readScriptJSON(name, &receipt)
	if err == nil && (receipt.ScriptID != id || len(receipt.Hash) != 64 || !validScriptPath(receipt.Entrypoint)) {
		err = fmt.Errorf("invalid staging receipt")
	}
	return receipt, err
}
