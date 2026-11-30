# Set up a Grid remote shell

Prepare an operator computer and a Linux remote computer. Each computer uses
its own Beam Integration in the same workspace. A Node is optional: the shell
can use Beam's available network transports. Add a Node when you want radio.
First-time enrollment needs network access and organization-admin browser
approval.

## 1. Install the wizard

Use the supplied file-server address on the operator computer:

```sh
FILE_SERVER=https://YOUR_FILE_SERVER/grid-shell
curl -fsSL "$FILE_SERVER/install.sh" | sh -s -- setup \
  --file-server "$FILE_SERVER"
```

Run as your normal user, without sudo. The downloader installs the verified
wizard under `~/.local/bin`, updates PATH for future Bash/Zsh terminals, and
starts setup. Setup finds its installation files automatically and asks whether
this is the operator or remote computer. Pass `--role operator` or `--role remote`
to skip that choice.

To install the wizard first and run setup later:

```sh
curl -fsSL "$FILE_SERVER/install.sh" | sh -s -- setup \
  --file-server "$FILE_SERVER" --role operator --install-only
export PATH="$HOME/.local/bin:$PATH"
grid-shell-wizard setup --role operator
```

## 2. Set up the operator

Choose whether to back up the existing installation when prompted. The wizard
copies available configuration, commands, and shell state into a private archive
and prints its location. It installs Beam and RPC from verified packages.
To request the backup explicitly:

```sh
grid-shell-wizard setup --role operator --backup
```

Setup retains an authenticated Beam identity. Otherwise, open the displayed
approval link on any computer and approve this host's Integration. Select the
intended workspace during enrollment, then choose it in the wizard.

Each setup run writes private `wizard-output.log` and `wizard-diagnostic.log`
under `~/.somewear/grid-shell/log/` and prints the diagnostic log path. The latest
Beam/RPC command output is in `~/.local/share/somewear/grid-shell/last-command.log`.
Beam writes its own `~/.somewear/beam/log/output.log`; on Linux, use
`journalctl --user -u somewear-beam.service` for service startup failures.

Shell setup completes independently of Node provisioning. If no Node is
attached, the wizard reports that and finishes successfully. If a Node is found,
it offers optional radio provisioning; declining keeps the shell ready.
Use `--skip-node` to skip Node discovery entirely:

```sh
grid-shell-wizard setup --role operator --backup --skip-node
```

This installs the shell only. Run `grid-shell-wizard provision-node` on each
computer with a Node before attempting radio transport.

## 3. Set up the Linux remote computer

Use the same server, selecting the remote role:

```sh
FILE_SERVER=https://YOUR_FILE_SERVER/grid-shell
curl -fsSL "$FILE_SERVER/install.sh" | sh -s -- setup \
  --file-server "$FILE_SERVER" --role remote
```

Approve or retain this host's own Integration and select the same workspace.
Do not copy the operator's API key to this host. The wizard configures Beam's
webhook and starts `grid-shell-rpc.service` as a user service, even when no Node
is attached. The remote webhook defaults to 8081; operator replies use 8080.
It asks before replacing another Beam webhook consumer.

```sh
systemctl --user status grid-shell-rpc.service
journalctl --user -u grid-shell-rpc.service -n 50
```

A working user systemd session is required. Configure the host's user-service
and lingering policy separately for operation across logout/reboot; the wizard
does not change system-wide login policy.

If Orin already runs the UXS wizard's Beam service, setup asks before replacing
that supervisor. To request replacement explicitly:

```sh
grid-shell-wizard setup --role remote --backup --skip-node \
  --replace-beam-service YOUR_EXISTING_UXS_USER_SERVICE.service
```

Use the exact supervisor reported by the wizard. It verifies process ownership,
backs up the unit, then disables/stops it before starting standalone Beam.
Previous UXS files/credentials remain available for rollback and are not imported
into the new identity. Metadata is saved in `previous-beam-service.json`.
If the API remains open after ten seconds, setup stops with an actionable error.

## 4. Connect

On the operator:

```sh
grid-shell
```

Select the intended remote hostname/account. In the session:

```text
/ping
hostname
```

Request IDs and timing diagnostics are hidden by default. Use
`grid-shell --diagnostics` to show dim `[shell]` details on stderr. Within a
session, `/diagnostics on`, `/diagnostics off`, or `/diagnostics` changes this
setting. Errors, nonzero exit codes, and truncation notices remain visible.
Redirected output and terminals using `NO_COLOR` display diagnostics as plain text.

Default connections leave channel selection and delivery strategy to Beam/RPC.
They do not require or query a Node, even if a previous setup provisioned one.
Both hosts still need a working supported Grid transport. To select a transport
explicitly:

```sh
grid-shell --channels cellular --delivery reliable
grid-shell --channels radio --delivery reliable --timeout 3m
```

Radio-only connections require the intended connected Node. A timeout leaves
command execution uncertain; inspect before replaying commands that change
state. No SSH or TVPN is used for the Grid shell.

## 5. Add radio later (optional)

Connect one Node with a USB data cable, then run on each host where
you want radio:

```sh
grid-shell-wizard provision-node --serial NODE_SERIAL
```

The wizard uses the saved Beam identity and workspace. It runs these steps in
order when Beam can provide full Node readback and stops when a check fails. It advances between steps automatically by
default; use `--auto-progress=false` to pause at each step. Approval for device
changes remains explicit. After Beam restarts, confirm the Node is physically
on; the wizard then verifies its live USB connection.

If Beam exposes provisioning status and the Node already reports the saved
account, workspace, latest mesh key, USB lock, and readable USB settings, the
wizard records the confirmed result without registering it again. Otherwise, it first asks whether to do
DFU when no firmware option was supplied. If you skip DFU while the Node is
already in USB recovery, it offers to reset the Node into normal USB mode, then
asks you to shut it off with USB connected. Pass `--hardware-flavor pc02` or
`pc04` only when the hardware is known and the Node must start in recovery for DFU.
In the keep-firmware flow, the wizard stops Beam before asking you to shut off
the Node. It identifies the single normal USB port and applies USB lock while
Beam is down. Only then does it start Beam, connect USB, and ask you to power on
the Node for inspection. In the DFU flow, it reads the live hardware flavor over
USB, validates the matching manifest, stops Beam, and asks you to enter
recovery. It uploads application and optional
network images with `newtmgr` in the same recovery session, then resets the
Node once. It applies USB lock while Beam is stopped, restarts Beam, and asks you
to power on the locked Node for inspection. If `--serial` is omitted, it reads the normal USB
serial after DFU. An explicit `--serial` must match that readback.

Before Step 1, the keep-firmware flow stops Beam and applies USB lock to the
selected USB serial. The DFU flow also applies USB lock before restarting Beam.

1. Inspect the single attached Node: serial, hardware, application and network
   firmware, and USB command port. Use `--usb-port` if discovery omits the port.
2. Configure the selected USB connection explicitly. Beam auto-connect,
   auto-registration, and automatic workspace settings stay disabled during
   initial Node setup. This requires a Beam build with automatic workspace
   settings controls.
3. Check firmware versions against the supplied manifest. A DFU run has
   already flashed both images and applied USB lock before this step. Stop if
   hardware or either version differs from the manifest.
4. Read USB-lock state and confirm USB mode. A missing lock stops preparation;
   the preflight must have applied it before Beam started.
5. Restart Beam and confirm the service is ready.
6. Detect the selected USB port without opening it. Confirm before Beam connects
   explicitly; that connection may power the Node on. Then rediscover the Node.
7. If the Node remains off after the USB connection, use its power button.
   Keep USB connected.
   The wizard checks the live USB response after you continue. One progress indicator
   remains visible through USB reconnection and live verification,
   with elapsed time shown in an interactive terminal. The wizard confirms the
   Node reports power on, lock,
   USB mode, identity, workspace, and the daemon-connected serial before
   continuing. If USB reconnects slowly, it retries the USB connection.
   On Beam builds without the provisioning status API, it
   checks the selected Node through live USB connection and settings readback.
   If Beam reports a connected port without the Node serial, it releases and
   reopens that port before continuing.
8. Provision registration and traffic keys, then verify the Node's live
   registration, key report, and readable settings. A saved post-DFU checkpoint
   resumes without reflashing. Without the status API, the wizard requires a
   fresh successful provisioning response and checks the account through Beam.
9. Verify the same Node's hardware, firmware, lock, USB mode, and live settings.
   Radio delivery remains a separate end-to-end check.

For a keep-firmware run on a Beam build without `/api/device/provision-status`,
the wizard uses a shorter fallback after the USB lock: it verifies the sole USB
serial, a connected Beam session, and live LineIn settings; requests registration;
then checks the account on a fresh USB connection. If `beam device info` is
stale, it requires the selected live USB serial and a matching account in
Beam's workspace device record. This fallback does not directly read the
account from firmware. It enables workspace
settings and requests a final settings apply. It accepts Beam's response only
when the traffic key, workspace sync, and settings apply are reported complete.
This path cannot independently confirm firmware versions or the USB lock flag.
Run a radio delivery check before relying on the Node. A retry may repeat the
registration request.

The wizard first registers the Node and applies its traffic key while automatic
workspace settings are disabled. It verifies the account on a fresh USB
connection, then enables workspace settings, restarts Beam, and requests the
final settings apply. It retries incomplete reports once. A remaining mismatch
stops provisioning.
The wizard stops Beam before saving and disabling auto-connect,
auto-registration, and automatic workspace settings. It restores their saved
values after an error. On success, the wizard enables auto-connect, continuous
reconnect, auto-registration, and automatic workspace settings, then restarts Beam.
An unreadable Beam outbound queue is reported before the radio test. Back up and
inspect that queue before removing any pending records; the wizard does not clear it.
Provisioning registers the Node and applies workspace mesh keys. It does not
choose the radio frequency profile or verify delivery to a second Node; confirm
matching radio settings and run a delivery test before treating radio as ready.

Without a firmware manifest, guided setup asks whether to keep the inspected
versions. When DFU is selected, the wizard uses the Bond firmware installed
with the Beam bundle by default. Scripts must choose explicitly:

```sh
grid-shell-wizard provision-node --serial NODE_SERIAL --keep-firmware \
  --non-interactive --yes
```

To update firmware instead:

```sh
grid-shell-wizard provision-node \
  --firmware-manifest /path/to/firmware.json
```

To update firmware without Node registration or USB-lock changes, use
`dfu-node`. It needs no shell setup state or provisioning-status API:

```sh
grid-shell-wizard dfu-node --check
grid-shell-wizard dfu-node
grid-shell-wizard dfu-node --verify-only --serial NODE_SERIAL --hardware-flavor pc02
```

`--check` stops after reading the Node's serial and hardware flavor and
verifying the matching installed firmware manifest. The full command starts
with Beam down and the Node off on USB, reads its Info response, stops Beam,
asks you to enter recovery, uploads the application and network images, then
asks you to power on the Node and verifies their versions after reset. A known flavor can be supplied with
`--hardware-flavor pc02` or `--hardware-flavor pc04`; that route starts with
the Node already in recovery. The automatic path needs an interactive handoff
for the physical recovery step. Recovery USB identification alone cannot
distinguish PC02 from PC04.

If both uploads completed but live firmware readback failed, use `--verify-only`
with the serial and hardware flavor identified before DFU. It restarts Beam,
asks you to power on the Node, and retries readback without another upload.

The manifest names hardware-matched extracted `.bin` images, their SHA-256
checksums, and the exact version strings expected from `beam device info --json`.
The `network` field may be omitted for an application-only update:

```json
{
  "schemaVersion": 1,
  "hardwareFlavor": "HardwareFlavorPC02",
  "application": {
    "file": "pc02/pc02-app_update.bin",
    "sha256": "REPLACE_WITH_64_CHARACTER_SHA256",
    "version": "EXPECTED_APP_VERSION"
  },
  "network": {
    "file": "pc02/pc02-net_core_app_update.bin",
    "sha256": "REPLACE_WITH_64_CHARACTER_SHA256",
    "version": "EXPECTED_NETWORK_VERSION"
  }
}
```

Image paths are relative to the manifest. Both images are checked and privately
staged before stopping Beam. The publisher can bundle this manifest and its
images with `release.py --firmware-manifest /path/to/firmware.json`; the wizard
selects it automatically during setup and saves its location for later use.
Use `--keep-firmware` to retain the installed versions instead.

Automatic DFU requires `newtmgr` in `~/bin` or `/usr/local/bin`. On Linux, the
wizard checks for exactly one Somewear USB device under `/dev/serial/by-id`
matching the selected serial. On macOS, it requires exactly one Somewear USB
device in recovery mode with one `/dev/cu.usbmodem*` port. Recovery mode reports
a different serial than normal mode, so attach only the selected Node. The
application-only manifest leaves the installed network firmware in place.

The shell installation and receipt survive failed device preparation. Failed
DFU leaves Beam stopped and saves private logs as `dfu-application.log` and
`dfu-network.log` in the setup state directory. Fix the reported problem and
rerun `provision-node`; after a completed DFU reset, the wizard saves
`node-progress.json` and resumes with the installed firmware, then checks the
serial, hardware, and both versions before provisioning. If an older wizard
failed after DFU without saving this checkpoint, rerun with `--keep-firmware`.
There is no automatic
firmware or registration rollback. Beam restarts interrupt shell transport until
it is ready again; the shell service itself is not reinstalled or restarted.

During initial setup, `--provision-node --serial NODE_SERIAL` requests the same
ordered flow. A supplied `--serial` also requests it. Non-interactive device
setup requires `--serial`, `--yes`, and a firmware choice. Shell-only setup still
needs no Node and can use `--skip-node`.

Verify radio with `connect --channels radio` and `/ping`. Script ZIP staging and
output retrieval currently use RPC's radio-only mission-package path; see
`RPC_README.md` for its separate requirements. The original sensor recipe is
also included as `BEAM_PROVISIONING.md`.

## Replace an existing remote shell service

If a user systemd service already owns the remote webhook port, explicitly name
it during setup:

```sh
grid-shell-wizard setup --role remote --backup --skip-node \
  --replace-beam-service somewear-beam.service \
  --replace-rpc-service grid-rpc.service
```

Use the actual service names on your host. The wizard checks ownership, backs up
both unit files and executables, stops the previous RPC service before replacing
Beam, and starts `grid-shell-rpc.service` after Beam is ready. Previous installation
files remain available for rollback. Without an explicit RPC service flag,
guided mode asks before replacing the identified owner; non-interactive mode
requires the flag.

## Recovery and backups

Create a backup without starting setup:

```sh
grid-shell-wizard backup
```

Private archives live under `~/.local/share/somewear/grid-shell-backups`. They
include source-path/checksum metadata and `RESTORE.txt`; they are not live Beam
database snapshots and do not undo backend or Node changes. Stop corresponding
services before restoring files.

Rerun setup after resolving a failure. Existing identities are retained and
pending browser approvals resumed. `--backup` requests a snapshot; `--skip-backup`
declines the offer. `--dry-run` checks artifacts without installing packages,
creating backups, enrolling identities, or changing devices/services.

For an existing compatible Beam/RPC pair:

```sh
grid-shell-wizard setup --role operator \
  --beam /absolute/path/to/beam --rpc /absolute/path/to/rpc \
  --workspace WORKSPACE_ID --skip-node --backup
```

For scripts, add `--non-interactive --yes`. New identities can still require
browser approval. An existing different webhook is preserved unless you approve
its replacement or supply `--replace-webhook`.

To stop accepting remote commands:

```sh
systemctl --user disable --now grid-shell-rpc.service
```

Stopping RPC does not unregister a Node, revoke its Integration key, or restore
Beam's previous webhook. Those are separate Beam/identity operations.

## Upgrade software after setup

```sh
grid-shell-wizard upgrade --check
grid-shell-wizard upgrade
```

`update` is an alias. Upgrade uses the file server configured beside the
installed wizard; `--file-server URL` overrides it. For an offline release,
use `upgrade --bundle /path/to/extracted/bundle`. Only completed native bundle
setups can upgrade. The wizard checks the saved identity, workspace and
webhook before making changes, preserves all optional Node settings, and asks
no enrollment or provisioning questions. Unchanged packages make no changes;
RPC-only changes leave Beam running.

To download the latest wizard before upgrading the matching packages:

```sh
curl -fsSL "$FILE_SERVER/install.sh" | sh -s -- upgrade \
  --file-server "$FILE_SERVER" --role operator
```

Use `--role remote` on the remote computer. Guided upgrades offer a backup;
`upgrade --yes` applies changes with a backup by default. `--skip-backup`
declines it. Pass bootstrap wizard flags after `--`, for example `-- --yes`.
For scripts use `upgrade --non-interactive --yes`; `--state` and
`--wait-timeout` retain their setup meanings.

Old software and `setup-before-upgrade.json` remain available. The main
receipt changes only after account/workspace/webhook verification succeeds.
If an upgrade fails after starting services, inspect their state and the
retained files before manual recovery. There is no automatic rollback.
