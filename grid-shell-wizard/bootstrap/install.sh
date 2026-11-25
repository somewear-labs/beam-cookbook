#!/bin/sh
set -eu
umask 077

DEFAULT_FILE_SERVER=''
file_server=${GRID_SHELL_FILE_SERVER:-$DEFAULT_FILE_SERVER}
role=
install_only=no
action=setup

fail() { printf '\nInstallation stopped\n%s\n\n' "$*" >&2; exit 1; }
usage() {
    cat <<'EOF'
Download the latest Grid Remote Shell wizard and start setup or upgrade.

  install.sh setup [--role operator|remote] [--file-server URL] [--install-only]
                   [-- WIZARD_FLAGS...]
  install.sh upgrade [--role operator|remote] [--file-server URL]
                     [-- --check|--yes WIZARD_FLAGS...]
  install.sh update  (alias for upgrade)

Run as your normal user. Setup installs Beam and RPC for the normal user.
--install-only installs the wizard without changing Beam or RPC services.
EOF
}
case "${1-}" in setup) shift ;; upgrade|update) action=upgrade; shift ;; esac
while [ "$#" -gt 0 ]; do
    case "$1" in
        --role) [ "$#" -ge 2 ] || fail 'Provide --role operator or remote'; role=$2; shift 2 ;;
        --file-server) [ "$#" -ge 2 ] || fail 'Provide --file-server URL'; file_server=$2; shift 2 ;;
        --install-only) install_only=yes; shift ;;
        --help|-h) usage; exit 0 ;;
        --) shift; break ;;
        *) fail "Unknown bootstrap option: $1" ;;
    esac
done
[ "$(id -u)" != 0 ] || fail 'Run the downloader as your normal user, without sudo'
[ -n "${HOME-}" ] && [ -d "$HOME" ] || fail 'A user home directory is required'
case "$file_server" in ''|*'@'*|*'?'*|*'#'*|*[[:space:]]*) fail 'Provide a file-server base URL with --file-server' ;; esac
file_server=${file_server%/}
case "$file_server" in
    https://?*) ;;
    http://*)
        host=${file_server#http://}; host=${host%%/*}; host=${host%%:*}
        printf '%s\n' "$host" | awk -F. '
            NF != 4 { exit 1 }
            { for (i=1;i<=4;i++) if ($i !~ /^[0-9]+$/ || $i>255) exit 1 }
            !($1==127 || $1==10 || ($1==192 && $2==168) || ($1==172 && $2>=16 && $2<=31)) { exit 1 }
        ' || fail 'HTTP downloads require a private or loopback IPv4 address'
        ;;
    *) fail 'Downloads require HTTPS, or HTTP on a local IP address' ;;
esac
for tool in curl tar awk mktemp uname; do command -v "$tool" >/dev/null 2>&1 || fail "Install $tool before continuing"; done
if command -v sha256sum >/dev/null 2>&1; then
    digest() { sha256sum "$1" | awk '{print $1}'; }
elif command -v shasum >/dev/null 2>&1; then
    digest() { shasum -a 256 "$1" | awk '{print $1}'; }
else
    fail 'Install sha256sum or shasum before continuing'
fi
case "$(uname -s)" in Darwin) platform=darwin ;; Linux) platform=linux ;; *) fail 'This bootstrap supports macOS and Linux' ;; esac
case "$(uname -m)" in arm64|aarch64) arch=arm64 ;; x86_64|amd64) arch=amd64 ;; *) fail 'Unsupported processor architecture' ;; esac
case "$role" in '') ;; operator) ;; remote) [ "$platform" = linux ] || fail 'The remote computer must run Linux' ;; *) fail 'Choose role operator or remote' ;; esac
wizard_name=grid-shell-wizard
archive_name=$platform-$arch.tar.gz
cache=${XDG_CACHE_HOME:-$HOME/.cache}/grid-shell-wizard
releases=${XDG_DATA_HOME:-$HOME/.local/share}/grid-shell-wizard/releases
bin_dir=$HOME/.local/bin
mkdir -p "$cache" "$releases" "$bin_dir"
lock=$cache/bootstrap.lock
mkdir "$lock" 2>/dev/null || fail "Another download is active; if interrupted, remove $lock and retry"
stage=
checksum_file=
cleanup() {
    [ -z "$stage" ] || rm -rf "$stage"
    [ -z "$checksum_file" ] || rm -f "$checksum_file"
    rmdir "$lock" 2>/dev/null || :
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM HUP
checksum_file=$(mktemp "$cache/checksum.XXXXXX")
curl -fsSL --noproxy '*' --proto '=https,http' --proto-redir '=https' --connect-timeout 10 \
    "$file_server/$archive_name.sha256" -o "$checksum_file"
expected=$(awk 'NR==1 {print $1}' "$checksum_file")
case "$expected" in ''|*[!0-9a-f]*) fail 'Invalid release checksum' ;; esac
[ "${#expected}" = 64 ] || fail 'Invalid release checksum'
archive=$cache/$platform-$arch-$expected.tar.gz
if [ ! -f "$archive" ] || [ "$(digest "$archive")" != "$expected" ]; then
    printf '\nDownloading Grid Remote Shell (%s-%s)...\n' "$platform" "$arch" >&2
    if curl -fL --noproxy '*' --proto '=https,http' --proto-redir '=https' --connect-timeout 10 \
        --retry 3 --retry-delay 1 --continue-at - --progress-bar "$file_server/$archive_name" -o "$archive"; then :
    else fail 'Download interrupted; run the same command to resume'; fi
fi
if [ "$(digest "$archive")" != "$expected" ]; then
    mv "$archive" "$archive.rejected-$(date +%s)"
    fail 'Release checksum mismatch; retry to download a fresh copy'
fi
version=$releases/$platform-$arch-$expected
if [ ! -f "$version/.grid-shell-wizard-install" ]; then
    tar -tzf "$archive" | awk -v wizard="$wizard_name" '
        { if (seen[$0]++) exit 1 }
        $0 ~ /^bundle\/firmware\/(manifest.json|(application|network)\/[-A-Za-z0-9_.]+\.bin)$/ { next }
        $0 ~ /^bundle\/firmware\/(defaults.json|[-A-Za-z0-9_.]+\/(pc01|pc02|pc04)\/(wizard-firmware.json|app_update.bin|net_core_app_update.bin))$/ { next }
        $0 ~ /^bundle\/dependencies\/newtmgr-(darwin|linux)-(arm64|amd64)$/ { next }
        $0 != wizard && $0 !~ /^(grid-shell-wizard.json|THIRD_PARTY_NOTICES.txt|REMOTE_SHELL.md|BEAM_PROVISIONING.md|RPC_README.md|bundle\/?|bundle\/(beam.tar.gz|rpc.tar.gz|install.json))$/ { exit 1 }
    ' || fail 'Unexpected paths in the installation download'
    tar -tvzf "$archive" | awk 'substr($0,1,1) !~ /[-d]/ {exit 1}' || fail 'Links are not allowed in the installation download'
    stage=$(mktemp -d "$releases/.download.XXXXXX")
    tar -xzf "$archive" -C "$stage" --no-same-owner
    for file in "$wizard_name" grid-shell-wizard.json bundle/install.json bundle/beam.tar.gz bundle/rpc.tar.gz; do
        [ -f "$stage/$file" ] && [ ! -L "$stage/$file" ] || fail "Installation file missing: $file"
    done
    chmod 755 "$stage/$wizard_name"
    printf '%s\n' "$expected" > "$stage/.grid-shell-wizard-install"
    [ ! -e "$version" ] || fail "Incomplete installation at $version; remove it and retry"
    mv "$stage" "$version"; stage=
fi
launcher=$bin_dir/$wizard_name
for command_name in "$wizard_name" grid-shell grid-rpc; do
    command_path=$bin_dir/$command_name
    if [ -e "$command_path" ] || [ -L "$command_path" ]; then
        [ -L "$command_path" ] || fail "Existing command at $command_path was preserved; move it before retrying"
        target=$(readlink "$command_path")
        case "$target" in "$releases/"*/"$wizard_name") ;; *) fail "Unmanaged command at $command_path was preserved" ;; esac
    fi
done
for command_name in "$wizard_name" grid-shell grid-rpc; do
    ln -s "$version/$wizard_name" "$lock/$command_name"
    mv -f "$lock/$command_name" "$bin_dir/$command_name"
done
path_line='export PATH="$HOME/.local/bin:$PATH"'
case "${SHELL-}" in
    */zsh) profiles="$HOME/.zprofile
$HOME/.zshrc" ;;
    */bash) profiles="$HOME/.profile
$HOME/.bashrc"; [ ! -f "$HOME/.bash_profile" ] || profiles="$profiles
$HOME/.bash_profile" ;;
    */sh|'') profiles="$HOME/.profile" ;;
    *) profiles= ;;
esac
old_ifs=$IFS
IFS='
'
for profile in $profiles; do
    if [ ! -f "$profile" ] || ! grep -Fqx "$path_line" "$profile"; then
        printf '\n%s\n' "$path_line" >> "$profile"
    fi
done
IFS=$old_ifs
printf '\nWizard installed\n%s\n' "$launcher" >&2
printf '\nCommands installed\ngrid-shell\ngrid-rpc\n' >&2
case ":${PATH-}:" in *":$bin_dir:"*) ;; *) printf 'For this terminal, run:\n\n%s\n\n' "$path_line" >&2 ;; esac
if [ "$install_only" = yes ]; then
    if [ "$action" = setup ]; then
        if [ -n "$role" ]; then
            printf 'Start setup in a new terminal:\n\ngrid-shell-wizard setup --role %s\n\n' "$role" >&2
        else
            printf 'Start setup in a new terminal:\n\ngrid-shell-wizard setup\n\n' >&2
        fi
    else
        printf 'Start upgrade in a new terminal:\n\ngrid-shell-wizard upgrade --bundle %s/bundle\n\n' "$version" >&2
    fi
    exit 0
fi

if [ "$action" = upgrade ]; then
    cleanup
    trap - EXIT INT TERM HUP
    if ( : </dev/tty ) 2>/dev/null; then
        exec "$launcher" upgrade --bundle "$version/bundle" "$@" </dev/tty
    fi
    exec "$launcher" upgrade --bundle "$version/bundle" "$@"
fi
( : </dev/tty ) 2>/dev/null || fail 'Wizard installed; start setup from an interactive terminal'
cleanup
trap - EXIT INT TERM HUP
if [ -n "$role" ]; then
    exec "$launcher" setup --role "$role" "$@" </dev/tty
fi
exec "$launcher" setup "$@" </dev/tty
