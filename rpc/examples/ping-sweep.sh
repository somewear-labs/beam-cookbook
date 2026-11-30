#!/usr/bin/env bash
set -euo pipefail
umask 077

if [[ ${1:-} == --help || $# -gt 1 ]]; then
    printf 'Usage: ping-sweep.sh [interface]\nWrites results into SCRIPT_OUTPUT_DIR. Requires Linux ip, ping, and Python 3.\n'
    exit 0
fi
for tool in ip ping python3; do
    command -v "$tool" >/dev/null || { printf 'Missing command: %s\n' "$tool" >&2; exit 1; }
done
: "${SCRIPT_OUTPUT_DIR:?Run through /script execute or set SCRIPT_OUTPUT_DIR}"
mkdir -p "$SCRIPT_OUTPUT_DIR"
output=$(cd -- "$SCRIPT_OUTPUT_DIR" && pwd)
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
interface=${1:-}

python3 - "$interface" "$output" > "$scratch/hosts" <<'PY'
import ipaddress
import json
from pathlib import Path
import subprocess
import sys
from datetime import datetime, timezone

interface, output = sys.argv[1:]
if not interface:
    routes = json.loads(subprocess.check_output(['ip', '-j', '-4', 'route', 'show', 'default']))
    interface = next((route['dev'] for route in routes if 'dev' in route), '')
if not interface:
    sys.exit('No default interface; supply an interface name')
addresses = json.loads(subprocess.check_output(['ip', '-j', '-4', 'addr', 'show', 'dev', interface]))
private = [ipaddress.ip_network(value) for value in ('10.0.0.0/8', '172.16.0.0/12', '192.168.0.0/16')]
networks = [ipaddress.ip_interface(f"{a['local']}/{a['prefixlen']}")
            for device in addresses for a in device.get('addr_info', []) if a.get('family') == 'inet']
selected = next((address for address in networks if any(address.network.subnet_of(block) for block in private)), None)
if selected is None:
    sys.exit('Interface has no directly connected private IPv4 subnet')
if selected.network.num_addresses > 256:
    sys.exit(f'Refusing {selected.network}: sweep is limited to a /24 or smaller subnet')
metadata = {'interface': interface, 'localAddress': str(selected.ip), 'subnet': str(selected.network),
            'startedAt': datetime.now(timezone.utc).isoformat(), 'workers': 8}
Path(output, 'sweep.json').write_text(json.dumps(metadata, indent=2) + '\n')
for host in selected.network.hosts():
    if host != selected.ip:
        print(host)
PY

probe() {
    local address=$1
    if ping -n -c 1 -W 1 -w 2 "$address" >/dev/null 2>&1; then
        printf '%s\n' "$address" > "$scratch/$address.up"
    fi
}
count=0
active=0
while IFS= read -r address; do
    probe "$address" &
    count=$((count + 1))
    active=$((active + 1))
    if (( active == 8 )); then
        wait
        active=0
    fi
done < "$scratch/hosts"
wait

python3 - "$scratch" "$output" "$count" <<'PY'
from datetime import datetime, timezone
import ipaddress
import json
from pathlib import Path
import sys

scratch, output = map(Path, sys.argv[1:3])
metadata = json.loads((output / 'sweep.json').read_text())
alive = sorted((file.read_text().strip() for file in scratch.glob('*.up')), key=ipaddress.ip_address)
metadata.update(finishedAt=datetime.now(timezone.utc).isoformat(), probed=int(sys.argv[3]), responding=alive)
(output / 'sweep.json').write_text(json.dumps(metadata, indent=2) + '\n')
(output / 'responding-hosts.txt').write_text(''.join(address + '\n' for address in alive))
summary = f"Ping sweep: {metadata['subnet']} on {metadata['interface']}\n{len(alive)} responded / {metadata['probed']} probed\n"
(output / 'summary.txt').write_text(summary)
print(summary, end='')
PY
