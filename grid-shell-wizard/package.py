#!/usr/bin/env python3
"""Add remote-shell setup to a verified, extracted sensor bundle."""
import argparse
import hashlib
import io
import json
from pathlib import Path, PurePosixPath
import re
import tempfile
import zipfile


def sha(data):
    return hashlib.sha256(data).hexdigest()


def bundle_files(root, expected):
    manifest = root / 'SHA256SUMS'
    if manifest.is_symlink() or sha(manifest.read_bytes()) != expected:
        raise ValueError('sensor bundle manifest does not match the trusted SHA-256')
    files = {}
    for line in manifest.read_text().splitlines():
        match = re.fullmatch(r'([a-f0-9]{64})  (.+)', line)
        if not match:
            raise ValueError('invalid checksum manifest')
        digest, name = match.groups()
        path = PurePosixPath(name)
        if path.is_absolute() or '..' in path.parts or '\\' in name or str(path) != name or name in files or name == 'SHA256SUMS':
            raise ValueError('invalid or duplicate bundle path')
        source = root / name
        if any(p.is_symlink() for p in [source, *source.parents] if p != root.parent):
            raise ValueError('bundle contains a symlink')
        if not source.is_file() or source.stat().st_size > 1024**3:
            raise ValueError('invalid bundle file or file exceeds 1 GiB')
        data = source.read_bytes()
        if sha(data) != digest:
            raise ValueError(f'checksum mismatch: {name}')
        files[name] = data
    for name in ('beam', 'install.sh', 'somewear-beam.jar', 'GETTING_STARTED.md', 'beam-cookbook-sanitized.zip'):
        if name not in files:
            raise ValueError(f'missing {name}')
    return files


def package(args):
    root = args.bundle.resolve()
    files = bundle_files(root, args.manifest_sha256)
    binary_name = f'beam-cookbook/rpc/bin/rpc_{args.os}_{args.arch}'
    output = io.BytesIO()
    with zipfile.ZipFile(io.BytesIO(files['beam-cookbook-sanitized.zip'])) as old, zipfile.ZipFile(output, 'w', zipfile.ZIP_DEFLATED) as new:
        names = set()
        for item in old.infolist():
            if item.filename in names:
                raise ValueError('duplicate cookbook archive entry')
            names.add(item.filename)
            if item.filename != binary_name:
                new.writestr(item, old.read(item))
        new.writestr(binary_name, args.rpc.read_bytes())
    files['beam-cookbook-sanitized.zip'] = output.getvalue()
    files['grid-shell-wizard'] = args.wizard.read_bytes()
    files['REMOTE_SHELL.md'] = (Path(__file__).parent / 'GETTING_STARTED.md').read_bytes()
    files['RPC_README.md'] = (Path(__file__).parent.parent / 'rpc' / 'README.md').read_bytes()
    files['shell-release.json'] = json.dumps({'schemaVersion': 1, 'os': args.os, 'arch': args.arch}, indent=2).encode()
    manifest = ''.join(f'{sha(data)}  {name}\n' for name, data in sorted(files.items())).encode()
    files['SHA256SUMS'] = manifest
    args.output.parent.mkdir(parents=True, exist_ok=True)
    if args.output.exists():
        raise ValueError('output already exists')
    with tempfile.TemporaryDirectory(dir=args.output.parent) as tmp:
        staged = Path(tmp) / 'release.zip'
        with zipfile.ZipFile(staged, 'w', zipfile.ZIP_DEFLATED) as archive:
            for name, data in sorted(files.items()):
                info = zipfile.ZipInfo('grid-shell/' + name)
                info.compress_type = zipfile.ZIP_DEFLATED
                info.external_attr = (0o100755 if name == 'grid-shell-wizard' else 0o100644) << 16
                archive.writestr(info, data)
        staged.rename(args.output)
    print(f'ZIP SHA256: {sha(args.output.read_bytes())}')
    print(f'SHA256SUMS SHA256: {sha(manifest)}')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--bundle', type=Path, required=True)
    parser.add_argument('--manifest-sha256', required=True)
    parser.add_argument('--wizard', type=Path, required=True)
    parser.add_argument('--rpc', type=Path, required=True)
    parser.add_argument('--os', choices=('linux', 'darwin'), required=True)
    parser.add_argument('--arch', choices=('arm64', 'amd64'), required=True)
    parser.add_argument('--output', type=Path, required=True)
    try:
        package(parser.parse_args())
    except (ValueError, OSError, zipfile.BadZipFile) as error:
        parser.error(str(error))


if __name__ == '__main__':
    main()
