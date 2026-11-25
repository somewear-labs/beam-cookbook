#!/usr/bin/env python3
"""Package the Beam JAR with a platform Java runtime for Grid Shell releases."""

import argparse
import gzip
import io
from pathlib import Path
import tarfile


LAUNCHER = b'''#!/bin/sh
set -eu
root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd -P)
export BEAM_IS_JAR=true
exec "$root/runtime/bin/java" -XX:TieredStopAtLevel=1 -jar "$root/lib/somewear-beam.jar" --daemon-path "$root/bin/beam" "$@"
'''


def add_bytes(archive, name, data, mode):
    header = tarfile.TarInfo(name)
    header.size = len(data)
    header.mode = mode
    header.mtime = 0
    archive.addfile(header, io.BytesIO(data))


def build(jar, runtime, output):
    runtime = runtime.resolve()
    java = runtime / 'bin' / 'java'
    if not jar.is_file() or not java.is_file():
        raise ValueError('Beam JAR and Java runtime/bin/java are required')
    if output.exists():
        raise ValueError('Beam package already exists')
    output.parent.mkdir(parents=True, exist_ok=True)
    with output.open('xb') as destination:
        with gzip.GzipFile(fileobj=destination, mode='wb', mtime=0) as compressed:
            with tarfile.open(fileobj=compressed, mode='w') as archive:
                add_bytes(archive, 'bin/beam', LAUNCHER, 0o700)
                add_bytes(archive, 'lib/somewear-beam.jar', jar.read_bytes(), 0o600)
                for path in sorted(runtime.rglob('*')):
                    if path.is_dir():
                        continue
                    resolved = path.resolve()
                    if not resolved.is_relative_to(runtime) or not resolved.is_file():
                        raise ValueError(f'Java runtime contains an unsafe path: {path}')
                    relative = path.relative_to(runtime)
                    mode = 0o700 if path.stat().st_mode & 0o111 else 0o600
                    add_bytes(archive, 'runtime/' + relative.as_posix(), resolved.read_bytes(), mode)
    print(output)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--jar', type=Path, required=True)
    parser.add_argument('--runtime-dir', type=Path, required=True)
    parser.add_argument('--output', type=Path, required=True)
    args = parser.parse_args()
    try:
        build(args.jar, args.runtime_dir, args.output)
    except (OSError, ValueError) as error:
        parser.error(str(error))


if __name__ == '__main__':
    main()
