# Install the wizard from a file server

This follows the UXS wizard bootstrap: download a platform release, verify its
SHA-256, install the wizard on the user's PATH, and pass the interactive terminal
to Go setup. Go then installs Beam and the Grid shell utility from the bundled
native packages. There is no TVPN package.

```sh
FILE_SERVER=https://YOUR_FILE_SERVER/grid-shell
curl -fsSL "$FILE_SERVER/install.sh" | sh -s -- setup \
  --file-server "$FILE_SERVER"
```

The wizard asks whether this is an operator or remote computer. Pass `--role operator` or `--role remote` to skip that choice. The downloader accepts HTTPS
or development HTTP on a private/loopback IPv4 address. Checksums come from the
same trusted file server; they detect corruption, not compromise of that server.

Use `--install-only` to install the wizard without starting Beam, enrolling an
identity, or provisioning a Node. After installation:

```sh
export PATH="$HOME/.local/bin:$PATH"
grid-shell-wizard setup --role operator
```

The wizard finds `bundle/install.json` beside its real executable, including
when invoked through its PATH symlink. No bundle directory or checksum prompt
is required. The bootstrap retains old version directories, preserves unmanaged
commands, resumes partial downloads, and adds PATH configuration for Bash/Zsh.

To request a backup explicitly when handing off:

```sh
curl -fsSL "$FILE_SERVER/install.sh" | sh -s -- setup \
  --file-server "$FILE_SERVER" --role operator -- --backup
```

The backup choice is also offered during interactive setup. It is handled by
the installed Go wizard, not by the downloader.

## Prepare files for the server

Build platform-matched wizard and RPC binaries. Obtain a native Beam package
with confirmed Grid provisioning, then run from the wizard directory:

```sh
python3 release.py \
  --wizard bin/grid-shell-wizard-darwin-arm64 \
  --beam-package /path/to/beam-darwin-arm64.tar.gz \
  --rpc /path/to/rpc-darwin-arm64 \
  --os darwin --arch arm64 \
  --file-server https://YOUR_FILE_SERVER/grid-shell \
  --output-dir /path/to/grid-shell-release
```

Repeat for each supported platform. Operator and remote setups on the same platform use the same archive. Default Beam command is `bin/beam`;
set `--beam-command` when the native archive has a different layout. The helper
validates archive paths and declared executable, but does not build or execute
supplied binaries to prove their architecture.

Serve the output directory containing `install.sh`, platform `.tar.gz`
releases, and `.sha256` sidecars. For a local-only test:

```sh
python3 -m http.server 8768 --bind 127.0.0.1 --directory /path/to/grid-shell-release
```

Use `http://127.0.0.1:8768` as the file-server URL on that computer. Publishing to
an existing shared server remains a separate release action.

## Upgrade an existing shell installation

```sh
curl -fsSL "$FILE_SERVER/install.sh" | sh -s -- upgrade \
  --file-server "$FILE_SERVER" --role operator
```

`update` aliases `upgrade`; the saved setup identifies the host's role.
This downloads and verifies the latest matching archive, installs its wizard
on PATH, and executes `upgrade --bundle RELEASE/bundle`. Flags after `--` go
to the wizard, for example `-- --check`, `-- --yes`, or
`-- --state /path/to/completed/state --non-interactive --yes`.
`--install-only` refreshes the wizard without upgrading Beam or RPC.

The wizard requires completed native bundle setup and preserves the saved
identity, workspace, role, webhook and Node settings. It verifies that live
Beam matches those settings before backup or service changes. Unchanged
packages are a no-op. The direct `grid-shell-wizard upgrade` command downloads
the same platform archive and `.sha256` from the installed configuration's
`fileServer`; the publisher needs no extra update manifest. Direct upgrades
use the current wizard. Bootstrap upgrades refresh the wizard first, so
`--check` through bootstrap can update the wizard while leaving Beam/RPC alone.

Upgrade offers a backup by default; `--yes` accepts it and `--skip-backup`
declines. A failed postcheck preserves the previous receipt and old software
for inspection; service changes are not automatically rolled back.
