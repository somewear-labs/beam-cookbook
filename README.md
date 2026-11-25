# Beam Cookbook

Practical tools and examples for building on top of the [Somewear](https://somewearlabs.com) Beam daemon.

## Recipes

### [`install-kit/`](./install-kit) — Install Beam and provision a Node

Follow the [getting-started guide](./install-kit/GETTING_STARTED.md) to install
Beam, sign in, connect over USB, and provision a Node.

### [`grid-shell-wizard/`](./grid-shell-wizard) — Set up a Grid remote shell

Install the wizard from a file server to install Beam and RPC, enroll each
host's Integration, and optionally provision a Node for radio. See its
[README](./grid-shell-wizard/README.md) for compatibility and packaging.

### [`rpc/`](./rpc) — Remote Shell over GridDatagram

A lightweight remote shell that lets you execute commands on a remote machine over the Somewear network (satellite or WiFi). Commands and responses travel as protobuf-serialized `Envelope` messages through Beam's GridDatagram API.

**Supported platforms**

| OS | Architecture | Binary |
|----|-------------|--------|
| Linux | ARM64 / aarch64 | [`rpc/bin/rpc_linux_arm64`](./rpc/bin/rpc_linux_arm64) |
| Linux | x86\_64 | [`rpc/bin/rpc_linux_amd64`](./rpc/bin/rpc_linux_amd64) |
| macOS | Apple Silicon (ARM64) | [`rpc/bin/rpc_darwin_arm64`](./rpc/bin/rpc_darwin_arm64) |
| macOS | Intel (x86\_64) | [`rpc/bin/rpc_darwin_amd64`](./rpc/bin/rpc_darwin_amd64) |

See [`rpc/`](./rpc) for full documentation and build-from-source instructions.
