# rpc — Remote Shell over Somewear GridDatagrams

Execute shell commands over the Somewear Grid network. The shell sends protobuf `Envelope` messages through Beam's GridDatagram API and receives replies through its webhook.

## Architecture

<img width="3180" height="1827" alt="image" src="https://github.com/user-attachments/assets/898cf5a9-42f9-490e-81be-f276ca9f0e1e" />

## Wire format

Each shell GridDatagram carries a proto-serialized `Envelope`:

```proto
message Envelope {
  string namespace  = 1;  // must equal "swl.rpc.v1" — rejects non-RPC datagrams
  uint32 request_id = 2;  // correlates async responses to their originating request
  oneof payload {
    RpcRequest  request  = 3;
    RpcResponse response = 4;
  }
  int64 source_user_id = 5;
  int64 target_user_id = 6;
  TransportPolicy transport_policy = 7;
}
```

See [`proto/rpc.proto`](./proto/rpc.proto) for the full schema.

## Network setup

Both machines must be signed in to Beam and joined to the same active Somewear workspace. The shell uses Beam's active workspace. Inbound Grid RPC checks the webhook workspace, namespace, and sender account; the optional embedded sender never overrides Beam's account metadata.

### 1. Find and activate the workspace on each machine

```bash
# List available workspaces and their IDs
beam workspace list

# Activate the shared workspace (do this on both machines)
beam workspace activate --name "My Workspace"
# or by ID:
beam workspace activate --id 39054
```

The shell and server query the active workspace from Beam.

### 2. Configure Beam webhook on the remote machine

Beam must forward inbound GridDatagrams to `rpc server` via webhook. Choose any free port (e.g. 8081):

```bash
beam config set webhook-address http://localhost:8081
```

Then restart the Beam daemon if it is already running.

### 3. Configure Beam webhook on the local machine

The local Beam daemon must forward response packets to `rpc shell`. Use the same port you'll pass to `--webhook-port` (default 8080):

```bash
beam config set webhook-address http://localhost:8080
```

### 4. Start `rpc server` on the remote machine

```bash
./rpc server --port 8081
```

`--port` must match the webhook address you set in step 2.

### 5. Start `rpc shell` on the local machine

```bash
./rpc shell --webhook-port 8080
```

`--webhook-port` must match the webhook address you set in step 3.

---

## Usage

Print the commit hash baked into the binary:

```bash
./rpc --version
```

Build with `make build` or `make build-all` to inject the current Git commit.
Builds made directly with `go build` report `unknown`.

### Remote machine
```bash
./rpc server --port 8081
./rpc server --port 8081 --max-response 500
```

### Local machine — interactive shell
```bash
./rpc shell --webhook-port 8080
./rpc shell --webhook-port 8080 --timeout 30s
./rpc shell --webhook-port 8080 --diagnostics
```

Request IDs and timing details are hidden during ordinary commands. Use
`--diagnostics` to show them on stderr, or enter `/diagnostics on`,
`/diagnostics off`, or `/diagnostics` in the shell to change the setting.

### Select shell transports at launch

```bash
./rpc shell --channels radio --delivery best-effort
./rpc shell --target-user 390731 --channels radio --delivery best-effort --timeout 3m
```

`--channels` accepts a comma-separated list of `radio`, `cellular`, `satellite`,
and `lan`. Omit it to retain Beam's channel selection. `--delivery` accepts
`auto` (default), `reliable`, or `best-effort`.
Each request declares its policy; the target uses it for discovery, connect,
ping, command, error, and script-control replies. Invalid policies are discarded;
an unavailable selected transport does not trigger another-channel fallback.
Both RPC binaries and Beam daemons must support this GridDatagram API.
The legacy `send` and `nmap` commands retain IPv4 transport compatibility.

Best effort does not promise a 30-second expiry or delivery confirmation.
Ordinary commands are submitted once: a timeout leaves execution uncertain and
does not automatically replay the command. `/script` keeps its existing verified
stage retry and run-ID semantics. Script ZIPs and output ZIPs continue through
the radio-only mission-package path, independently of the control policy.
These flags do not change daemon-wide settings or other application traffic.

### Local machine — one-shot send
```bash
./rpc send --workspace 39054 "uptime"
./rpc send --workspace 39054 "df -h"
```

## Supported platforms

Pre-built binaries are in [`bin/`](./bin). Pick the one matching the target machine.

| OS | Architecture | Binary |
|----|-------------|--------|
| Linux | ARM64 / aarch64 | [`bin/rpc_linux_arm64`](./bin/rpc_linux_arm64) |
| Linux | x86\_64 | [`bin/rpc_linux_amd64`](./bin/rpc_linux_amd64) |
| macOS | Apple Silicon (ARM64) | [`bin/rpc_darwin_arm64`](./bin/rpc_darwin_arm64) |
| macOS | Intel (x86\_64) | [`bin/rpc_darwin_amd64`](./bin/rpc_darwin_amd64) |

The `rpc server` binary on the remote machine must match that machine's OS and CPU. Cross-compilation is handled entirely by the Go toolchain — no native cross-compiler required.

## Build from source

```bash
# macOS (auto-detects ARM64 or x86_64)
make build

# Linux ARM64 / aarch64 (e.g. Raspberry Pi, NVIDIA Jetson)
make build-linux

# Linux x86_64
GOARCH=amd64 make build-linux

# Push linux binary to remote over SSH
make push

# Regenerate protobuf bindings after editing proto/rpc.proto
make proto
```

Requires Go 1.22+ and (for `make proto`) `protoc` with `protoc-gen-go`.

## Default configuration

| Flag | Default | Description |
|------|---------|-------------|
| `--workspace` | `39054` | Somewear workspace ID |
| `--beam-url` | `http://localhost:9091` | Beam REST API |
| `--port` *(server)* | `9091` | Beam webhook port on remote |
| `--webhook-port` *(shell)* | `8080` | Local port for receiving responses |
| `--max-response` *(server)* | `200` | Stdout truncation limit in bytes |
| `--timeout` *(shell)* | `30s` | Response wait timeout |

## Publishing a release

Binaries live in `bin/` and are served from `gs://get-somewear-app/atakplugin/`. After building, upload and set public ACL:

```bash
# Build all platforms
make build                          # macOS (native arch)
GOARCH=amd64 make build-linux       # Linux x86_64 → bin/rpc_linux_amd64 (manual rename needed)
make build-linux                    # Linux ARM64  → bin/rpc_linux_arm64 (manual rename needed)

# Upload binaries
gsutil -m cp -a public-read \
  bin/rpc_darwin_arm64 \
  bin/rpc_darwin_amd64 \
  bin/rpc_linux_arm64 \
  bin/rpc_linux_amd64 \
  "gs://get-somewear-app/atakplugin/"

# Upload installer script
gsutil cp -a public-read install-rpc.sh "gs://get-somewear-app/atakplugin/install-rpc.sh"
```

Requires `gcloud auth login` with a Somewear GCP account. The public installer URL is:

```
https://get.somewear.app/atakplugin/install-rpc.sh
```

## Adding a new RPC method

1. Add request/response messages to `proto/rpc.proto`
2. Add a new `oneof` field to `RpcRequest.method` and `RpcResponse.result`
3. Run `make proto` to regenerate Go bindings
4. Add a handler in `server.go` (`handleRequest` switch)

## Scripts and output files over Grid

For a ready-to-stage Linux example, use [examples/ping-sweep.sh](examples/ping-sweep.sh).
It selects the default network interface (or accepts its name as one argument),
probes a directly connected private IPv4 subnet of /24 or smaller, and writes
`summary.txt`, `sweep.json`, and `responding-hosts.txt` into `SCRIPT_OUTPUT_DIR`.
It requires `ip`, `ping`, and Python 3, with no capture privileges needed.

The shell and remote `rpc server` must both be built with script support.
Regenerate the protobuf binding before building with `make proto` and then
`make build` on the build host.
Both Beam daemons need the mission-package API; the receiving Beam also needs
`FileReceived` webhook support. Configure the existing webhooks as above.
SSH or TVPN is not used by this workflow. Script bundles and result ZIPs use
Beam's radio-only package transfer path.

```text
/script stage ./ping-sweep.sh
Script staged: <script-id>

/script execute <script-id> --interface eth0
Run: <run-id> (exit 0, timed out: false)

/script output <run-id>
Run <run-id> output available: /absolute/path/to/received-results.zip
```

Stage a directory when a script needs other files:

```text
/script stage ../network-observer observe.sh
```

`stage` uploads the bundle and asks the remote RPC server to verify and save it,
retrying verification within the file timeout while the transfer completes.
Only the final `Script staged:` message confirms staging;
an API acceptance response is not confirmation. A missing transport completion
acknowledgement does not override receiver verification of the saved bytes.
The script ID is a UUID.
Staging never executes the entrypoint. The remote stores scripts and completed
runs in its private filesystem, scoped by workspace, local Beam account, and
requesting account. The IDs remain usable after reconnecting the shell or
restarting the RPC server.

`execute` runs the entrypoint with Bash in a fresh copy of its staged directory.
Arguments support single/double quotes and backslash escaping; the local shell
does not expand variables or substitutions in slash-command arguments. Each
invocation has a distinct run ID, printed before the request is sent so an
uncertain response can be investigated without blindly executing again. A
replayed request with the same run ID does not rerun a completed script.

The script can write returned files into `$SCRIPT_OUTPUT_DIR`; it also receives
`SCRIPT_RUN_ID` and `SCRIPT_ID`. Beam does not execute files merely because they
arrive. The run captures `stdout.txt`, `stderr.txt` and `run.json` (exit code,
script/run IDs and timestamps). Each log retains at most 512 KiB. Use a wrapper
for recipes that choose their own output directory:

```bash
#!/usr/bin/env bash
set -euo pipefail
bash "$(dirname "$0")/observe.sh" --interface eth0 \
  --capture-seconds 0 --output "$SCRIPT_OUTPUT_DIR/network"
```

The default execution limit is 120 seconds (`--script-timeout`, at most 5
minutes). On Linux and macOS a timed-out run kills its process group. Nonzero
exit and timeout results still have run IDs and can have their output retrieved.
A lost response does not establish whether execution finished; keep the printed
run ID and request its output. A second explicit `execute` starts a new run.

`output` is explicit: execution does not automatically transmit files. It sends
a ZIP with files under `runs/<run-id>/`, including `run.json`. The shell waits
for the matching saved-file event and prints the local ZIP filesystem path.
Later file notices are also announced while the shell remains open. Webhooks
are best effort; if a notice is missed, inspect `GET /api/mission-packages` or
request output again. `--file-timeout` defaults to 3 minutes.

Bundle/result limits are inherited from the shared package codec and native
fragment limit. A bundle may have at most 127 files, 2 MiB per file and 4 MiB
uncompressed in total; the encoded radio transfer limit is much smaller and
Beam may reject it. Prefer compact reports over raw PCAPs. Staged scripts and
run files are retained on the target; this recipe does not add automatic cleanup.

The staging shell saves a private local receipt containing the script ID,
entrypoint and SHA-256 of the complete bundle. `execute` requires that receipt
and sends its pinned hash and entrypoint. The target recomputes the hash over
all staged paths and bytes before copying them into the run, rather than
trusting only its editable metadata. A changed script, supporting file, or
entrypoint fails before execution. The run metadata records the expected hash.
Local receipts are scoped to the Beam URL, workspace, local account and target;
reconnect from the same host/account to reuse them. Another host must stage its
own verified copy. This is integrity checking over the existing Grid transport,
not digital signing or attestation of a compromised target machine.

Received ZIP bytes are opened directly from the local filesystem, not downloaded
from Beam's webserver. The metadata API and `FileReceived` event provide an
absolute `filePath`; no HTTP archive-download route is exposed. RPC and Beam
must share filesystem access (including any container volume mounts). The send
API still accepts a ZIP body to enqueue a transfer over Grid.
