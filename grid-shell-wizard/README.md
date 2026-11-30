# Grid Remote Shell Setup

A Go setup wizard for an operator computer and Linux remote
computer. The file-server bootstrap installs the wizard on PATH; the wizard
then installs Beam and the Grid shell utility (RPC), enrolls or retains each
computer's Beam Integration identity and activates its workspace. Remote setup
starts an RPC user service. A Node is optional and adds radio; no TVPN is required.

## Install and run

```sh
FILE_SERVER=https://YOUR_FILE_SERVER/grid-shell
curl -fsSL "$FILE_SERVER/install.sh" | sh -s -- setup \
  --file-server "$FILE_SERVER" --role operator
```

On the Linux remote computer, use `--role remote`. The bootstrap selects the
platform release, resumes downloads, verifies SHA-256, installs
`~/.local/bin/grid-shell-wizard`, and hands the terminal to Go setup. Beam and
RPC are installed from verified native archives into private version directories.
The wizard locates `bundle/install.json` beside its real executable, so it does
not ask for a sensor-bundle directory or a manifest digest.

Use `--install-only` to stop after installing the wizard. Then run:

```sh
export PATH="$HOME/.local/bin:$PATH"
grid-shell-wizard setup --role operator
grid-shell
```

Run `grid-shell-wizard` by itself in a terminal to choose a command from the
menu. Use explicit subcommands in scripts. Without a terminal, the bare
command prints help.

See [GETTING_STARTED.md](GETTING_STARTED.md) for provisioning, backups, and the
radio check; [bootstrap/README.md](bootstrap/README.md) covers file-server
packaging and local-only testing.

This is an initial implementation. Tests cover a temporary file server,
bootstrap PATH installation and terminal handoff, package verification, and
mocked provisioning. Real Node provisioning and the radio round trip still
require bench validation.

## Upgrade an existing setup

After completing native bundle setup, run:

```sh
grid-shell-wizard upgrade --check
grid-shell-wizard upgrade
# Apply without prompts; back up by default:
grid-shell-wizard upgrade --yes
```

`update` is an alias for `upgrade`. The installed wizard reads `fileServer`
from `grid-shell-wizard.json` beside its real executable, downloads the matching
platform archive and checksum, and verifies the software packages. A direct
upgrade updates the managed wizard launchers after any Beam and RPC changes
pass verification. Override the
server with `--file-server URL`, or supply an extracted native `--bundle DIR`
for offline upgrades. `--check` reports changes without modifying installation
state or services. Matching package checksums make upgrades a no-op.

To upgrade from an older wizard that lacks self-update support:

```sh
curl -fsSL "$FILE_SERVER/install.sh" | sh -s -- upgrade \
  --file-server "$FILE_SERVER" --role operator
```

Use `--role remote` on the Linux remote host. Bootstrap `update` also aliases
`upgrade`; flags after `--` go to the new wizard, for example `-- --yes`.
An explicit `--bundle` upgrades Beam and RPC from that bundle.

## Uninstall

```sh
grid-shell-wizard uninstall --dry-run
grid-shell-wizard uninstall
```

Run as the user who installed Grid Shell. The wizard checks the saved setup
and service ownership before stopping or removing managed services and
software. A non-interactive uninstall requires `--yes`.

- `--wizard-only` removes the wizard, its command links, and its downloads.
- `--purge` also removes the local Grid Shell setup receipt, provisioning
  records, and wizard logs. Beam credentials and data, installation backups,
  cloud identities, and Node settings are preserved.

For a bundled installation, uninstall keeps the active release and leaves
`grid-shell-reinstall` on PATH. Run it to restore the launchers and start setup
from the retained bundle without downloading software. Beam sign-in can still
require connectivity. After a wizard-only uninstall the script restores the
launchers. `--purge` removes both the shortcut and the retained release.

The three steps check the completed receipt and live account/workspace/webhook,
back up and install changed software, then verify the saved configuration.
Upgrades preserve role, identity, workspace, webhook, Node serial, firmware
selection, and radio verification. They do not enroll, switch workspaces, or
provision a Node. Beam restarts only when its package changes, using the saved
launcher after verifying its running process. Remote RPC changes update only
the wizard's own `grid-shell-rpc.service`; other services require inspection.

Guided upgrades offer a backup by default; `--yes` accepts the default backup.
Use `--backup` or `--skip-backup` explicitly, `--state DIR` for another completed
setup, and `--non-interactive --yes` for scripts. `--wait-timeout` bounds the
whole upgrade. Existing software directories and `setup-before-upgrade.json`
are retained. A failed postcheck preserves the previous `setup.json`; services
may already have changed. Inspect the retained files and backup for manual
recovery; upgrades do not provide automatic rollback.

## Backup option

Guided setup offers a backup before installing packages or changing Beam/Node
configuration. Request it explicitly with `setup --backup`, or use
`--skip-backup` to decline the offer. Fully non-interactive setup requires an
explicit `--backup` if a snapshot is wanted.

A standalone backup does not start setup:

```sh
grid-shell-wizard backup
```

Backups are private `.tar.gz` files under
`~/.local/share/somewear/grid-shell-backups`. They include discovered Beam/RPC
commands, native Beam package files when identifiable, actual Beam property
files when accessible, existing shell state, the remote user service unit, and
checksummed source-path metadata with restoration guidance. They may contain
credentials; keep them local/private.

This is a file snapshot. It does not snapshot Beam's live database or roll back
backend identities, workspace membership, or Node firmware/settings. Originals
are copied rather than moved or reset. Failed snapshots stop setup before its
installation/configuration changes and do not leave a completed archive.

Guided mode presents one numbered step at a time. Press Enter to advance or `q`
to stop at a checkpoint. Terminal prompts use Huh selectors and confirmations. Use arrows or `j/k`,
Enter to select, and `q` to cancel a selector. Role, workspace, and firmware
choices are selectable lists. Bubbles provides an inline progress spinner;
completed tasks replace it with a checkmark and a completed-action label.
Output is left-aligned with one numbered step heading at a time. Redirected output stays plain
text. `--yes` and `--non-interactive` skip the pacing checkpoints; device safety
checks still run. Commands run during setup save diagnostic output privately to
`last-command.log` in the state directory.

Wizard runs write private logs in `~/.somewear/grid-shell/log/`.
`wizard-output.log` records readable terminal output;
`wizard-diagnostic.log` records task
timings, command results and stderr, and Beam API status and timing. Both rotate
at 5 MiB and keep three older files. The curl downloader writes
`wizard-bootstrap.log` there. Failed wizard runs print both log paths.
Diagnostic entries include PID, UTC time, level (`DEBUG`, `INFO`, or `ERROR`),
component, and message, matching the other Somewear code logs. Messages use
`function: message; param=value` for searchable operation details.

## Build and prepare a release

`cmd/grid-shell-wizard/VERSION` is the wizard's semantic version. Bump it when
preparing a release for GCP. Local file server builds keep the same version
and use the executable hash to identify each build. Both the bootstrap and
the built-in updater recognize a changed executable at the same version.

`grid-shell-wizard version` (also `--version` or `-v`)
prints the wizard version and the installed Beam version. `grid-shell -v`
prints the shell launcher version and the installed RPC build. The launcher
displays its version as `0.0.1 (0123456789ab)`. Release metadata records the
same 12-digit hash as SemVer build metadata. Package download checks still
use the full SHA-256.

```sh
cd grid-shell-wizard
go build -o bin/grid-shell-wizard ./cmd/grid-shell-wizard
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build \
  -o bin/grid-shell-wizard-linux-arm64 ./cmd/grid-shell-wizard
```

Build a platform-matched RPC from the sibling `rpc/` source as well: the wizard
requires its `--listen-address` option. Old checked-in RPC binaries may predate
that option. Beam must support the current GridDatagram API. Confirmed Node provisioning
support is needed only when adding radio.

`release.py` creates the bootstrap-compatible archives, checksum sidecars,
`install.json`, wizard, native Beam/RPC packages, and provisioning guides. It
preserves the sensor bundle's manual provisioning recipe as
`BEAM_PROVISIONING.md` and includes `REMOTE_SHELL.md` and `RPC_README.md`.
For the streaming RPC build, add `--seismograph /path/to/seismograph` with a
simulator built for the same OS and architecture. It installs beside RPC so
the remote `/seismograph` command can find it.

```sh
python3 release.py \
  --wizard bin/grid-shell-wizard-linux-arm64 \
  --beam-package /path/to/native-beam-linux-arm64.tar.gz \
  --rpc /path/to/rpc-linux-arm64 \
  --os linux --arch arm64 \
  --file-server https://YOUR_FILE_SERVER/grid-shell \
  --output-dir /path/to/grid-shell-release
```

Add `--firmware-manifest /path/to/firmware.json` to include hardware-matched
Node images, checksums, and expected versions in the verified release.

This assembles supplied binaries; it does not build them, certify their CPU
architecture, or publish them. Supply `--beam-command` when Beam's archive
executable is not `bin/beam`. Native archives reject links and special files.

## Existing installs and sensor bundles

An installed Beam/RPC pair can still be used explicitly:

```sh
grid-shell-wizard setup --role operator \
  --beam /absolute/path/to/beam --rpc /absolute/path/to/rpc \
  --workspace WORKSPACE_ID --serial NODE_SERIAL --backup
```

The wizard discovers Beam on PATH by default. The existing `package.py` and
`--bundle SENSOR_DIRECTORY --manifest-sha256 TRUSTED_DIGEST` path remain
available for legacy sensor bundles. That path uses the sensor bundle's JAR
installer, rather than the native file-server release. Verify the publisher's
outer ZIP before trusting an extracted manifest digest.

Run as the host user, without sudo. Remote setup requires Linux with a working
user systemd session; operators support Linux and macOS. Beam and RPC share the
same user's state and received mission-package files.

## Identity and provisioning contract

Each host uses its own Beam Integration and workspace account. Enrollment uses
Beam's existing browser-ticket start/status APIs; a pending approval is resumed.
An existing credential with failed/unknown auth state is left for the operator
to resolve. The wizard never reads or copies the operator's API key to the remote.
This uses the generic enrollment primitive underlying UXS provisioning without
calling UXS claim, pairing, Horizon, or TVPN APIs. Membership selected during
enrollment is not a backend-enforced credential scope ceiling.

Optional Node provisioning (`provision-node` or `setup --provision-node`) uses
live Beam readback to verify the Node and registration when available. For a
keep-firmware run on a Beam build without `/api/device/provision-status`, it
checks the selected USB serial, Beam connection, and LineIn settings, then
accepts a provisioning response that reports registration for the requested
workspace without explicitly reporting failure. This fallback cannot confirm
firmware versions, the USB lock flag, or mesh key application. A subsequent
retry may repeat the registration request. DFU provisioning retains its stricter
firmware readback checks.
This wizard does not build or update the Gradle composite.

Shell setup completes without a Node. If one is attached, interactive setup
offers radio provisioning; `--skip-node` skips discovery. `provision-node` adds
radio later without reinstalling or restarting the shell. Non-interactive shell
setup requires `--yes` and `--workspace`; a serial is required only when
explicitly requesting non-interactive radio provisioning. The device flow follows
an ordered sequence: stop Beam, update firmware if requested, apply USB lock
while Beam is down, restart/rediscover, inspect, confirm the live
connection, provision, and verify. Scripts must select `--keep-firmware` or
`--firmware-manifest`. See [the device walkthrough](GETTING_STARTED.md#5-add-radio-later-optional)
for the manifest format and recovery. Automatic firmware selection reads the
hardware flavor in normal USB mode, then asks the user to enter recovery with
Beam down. `dfu-node` performs firmware-only updates
without the provisioning-status API; `dfu-node --check` verifies hardware and
firmware selection without flashing. An explicit `--hardware-flavor` supports
recovery-only updates when the board flavor is known. DFU requires a single
Somewear recovery port on Linux or macOS and an installed `newtmgr`. Both images upload
before one reset. After DFU, confirm the Node is off before USB lock. The wizard
waits for live firmware details and verifies locked USB mode before provisioning.
Failed DFU leaves Beam stopped; the shell installation is retained, and
transport resumes when Beam is ready again.
A completed DFU reset saves a private checkpoint so a retry validates the
selected Node and continues without uploading firmware again.
A failed request may have changed registration; there is no device rollback.

## Readiness and recovery

Rerun setup with the same state to reread current Beam state and retain its
identity. When a different Beam installation is already running, Linux setup identifies
its actual user systemd supervisor using the API process ID and process cgroup.
If `/api/system` is unavailable on an older or trimmed Java runtime, Linux
setup identifies the process owning Beam's loopback listener using `ss` and
`/proc`. It requires exactly one visible owner, resolves its executable or
Java JAR, and applies the same supervisor and process-revalidation checks.

It asks before replacing that service; non-interactive replacement requires
`--replace-beam-service UNIT`. Replacement always backs up the unit and records
its original enabled state before stopping/disabling it. It waits at most ten
seconds for the API listener to close, rather than assuming `beam down` stopped
an unrelated supervisor. The old installation files remain in place. Remote setup can similarly replace
an existing user service owning the RPC port with
`--replace-rpc-service grid-rpc.service`. It backs up the old unit and executable,
revalidates the listener and cgroup, then disables/stops that service before
switching Beam. The new wizard-managed `grid-shell-rpc.service` starts after
Beam readiness checks. A different process owner or a listener that stays open
stops the migration. `previous-rpc-service.json` records the rollback owner. Other
service managers require stopping Beam through its own installer first.

Standalone Beam uses its own normal configuration paths and may need new
Integration enrollment; replacement does not copy the UXS credential. A matching
already-running package (including its JAR wrapper) is reused. A failure leaves
the last completed file/service state for inspection.

The wizard updates its own generated RPC unit when the bundled RPC package
changes. It recognizes only the exact generated configuration for this state
directory and an existing RPC package under its `software/` directory; customized
units and other setup directories require inspection. RPC package archives are
reproducible, so unchanged RPC binaries retain the same package checksum.

`setup.json` contains the role, workspace/account, Node serial, commands and
webhook port. `webhook-before.json` preserves the first previous destination.
These are not a full transaction journal or uninstaller. A changed identity or
workspace on an existing receipt requires deliberate inspection or a separate
state directory. Use `provision-node --serial` to select and confirm a new radio
Node after shell setup.

Remote completion means the RPC user service is running with a local webhook.
Operator completion means the shell launcher is configured. Neither claims a
verified radio link. `connect` checks the saved account/workspace and webhook, then opens the shell
with Beam's transport selection. No Node is required. Use `--channels` and
`--delivery` for explicit policies; only radio-only selection requires a Node.
Use `/ping` to verify the selected target. Restart RPC after changing the active workspace.
RPC runs as the normal host user and binds the webhook to loopback. It retains
the existing Grid workspace/account command authority; it does not add an SSH
server or per-operator allowlist.

Use `grid-shell` for normal connections. It retains the saved identity, workspace,
and webhook checks. Use `grid-rpc` for the underlying RPC commands, for example
`grid-rpc --version` or `grid-rpc shell --help`. Both resolve the installed RPC
from the saved setup, so upgrades select the current package automatically.
`grid-rpc --state /path/to/state ...` selects a separate setup.
