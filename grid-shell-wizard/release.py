#!/usr/bin/env python3
"""Assemble the file-server release consumed by the shell wizard bootstrap."""
import argparse
import hashlib
import gzip
import io
import json
import re
from pathlib import Path, PurePosixPath
import tarfile
import tempfile
import zipfile


def digest(data):
    return hashlib.sha256(data).hexdigest()


def add(archive, name, data, mode=0o600):
    header = tarfile.TarInfo(name)
    header.size = len(data)
    header.mode = mode
    archive.addfile(header, io.BytesIO(data))



def firmware_files(manifest):
    if manifest.is_symlink():
        raise ValueError('firmware manifest must not be a symlink')
    root = manifest.parent.resolve()
    plan = json.loads((root / manifest.name).read_text())
    if plan.get('schemaVersion') != 1 or not plan.get('hardwareFlavor'):
        raise ValueError('firmware manifest requires schemaVersion 1 and hardwareFlavor')
    files = {}
    for component in ('application', 'network'):
        image = plan[component]
        path = PurePosixPath(image['file'])
        if path.is_absolute() or '..' in path.parts or '\\' in str(path) or not image.get('version'):
            raise ValueError('invalid firmware image path or version')
        source = root / path
        if any(p.is_symlink() for p in (source, *source.parents)):
            raise ValueError('firmware paths must not contain symlinks')
        if not source.is_file() or not 0 < source.stat().st_size <= 64 * 1024**2:
            raise ValueError('firmware image must be a regular file of at most 64 MiB')
        data = source.read_bytes()
        if digest(data) != image['sha256']:
            raise ValueError('firmware image checksum mismatch')
        if not source.name.endswith('.bin') or any(c not in 'abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-' for c in source.name):
            raise ValueError('firmware image filename must contain only letters, numbers, dots, underscores, or hyphens')
        image['file'] = f'{component}/{source.name}'
        files['bundle/firmware/' + image['file']] = data
    files['bundle/firmware/manifest.json'] = json.dumps(plan, indent=2).encode()
    return files


def firmware_catalog_files(root):
    root = root.resolve()
    defaults = root / 'defaults.json'
    if defaults.is_symlink() or not defaults.is_file():
        raise ValueError('firmware catalog defaults.json is missing or a symlink')
    catalog = json.loads(defaults.read_text())
    if catalog.get('schemaVersion') != 1 or not catalog.get('release') or set(catalog.get('manifests', {})) != {'pc01', 'pc02', 'pc04'}:
        raise ValueError('firmware catalog must name pc01, pc02, and pc04')
    files = {'bundle/firmware/defaults.json': defaults.read_bytes()}
    for flavor, name in catalog['manifests'].items():
        relative = PurePosixPath(name)
        if relative.is_absolute() or '..' in relative.parts or '\\' in name or not str(relative).startswith(catalog['release'] + '/' + flavor + '/'):
            raise ValueError('invalid firmware catalog manifest path')
        manifest = root / relative
        if not manifest.resolve().is_relative_to(root) or manifest.is_symlink() or not manifest.is_file() or manifest.stat().st_size > 65536:
            raise ValueError('invalid firmware catalog manifest')
        plan = json.loads(manifest.read_text())
        if plan.get('schemaVersion') != 1 or plan.get('hardwareFlavor') != 'HardwareFlavor' + flavor.upper():
            raise ValueError('firmware catalog hardware mismatch')
        files['bundle/firmware/' + name] = manifest.read_bytes()
        for component in ('application', 'network'):
            image = plan[component]
            image_name = PurePosixPath(image['file'])
            if image_name.is_absolute() or '..' in image_name.parts or '\\' in image['file'] or not image['version']:
                raise ValueError('invalid firmware catalog image path')
            source = manifest.parent / image_name
            if not source.resolve().is_relative_to(root) or source.is_symlink() or not source.is_file() or not 0 < source.stat().st_size <= 64 * 1024**2:
                raise ValueError('invalid firmware catalog image')
            data = source.read_bytes()
            if digest(data) != image['sha256']:
                raise ValueError('firmware catalog image checksum mismatch')
            files['bundle/firmware/' + str(relative.parent / image_name)] = data
    return files


def build(args):
    if not args.beam_command or not PurePosixPath(args.beam_command).is_relative_to('.') or '..' in PurePosixPath(args.beam_command).parts:
        raise ValueError('Beam command must be relative to its package root')
    beam = args.beam_package.read_bytes()
    beam_version = ''
    with tarfile.open(fileobj=io.BytesIO(beam), mode='r:gz') as archive:
        names = set()
        total = 0
        command = None
        for member in archive:
            name = member.name.removeprefix('./').rstrip('/')
            if name in ('', '.'):
                continue
            path = PurePosixPath(name)
            if path.is_absolute() or '..' in path.parts or '\\' in name or name in names or not (member.isfile() or member.isdir()):
                raise ValueError('Beam package contains links, duplicate entries, or unsafe paths')
            names.add(name)
            total += member.size
            if len(names) > 20000 or total > 2 * 1024**3:
                raise ValueError('Beam package exceeds extraction limits')
            if name == args.beam_command:
                command = member
            if name == 'lib/somewear-beam.jar' and member.isfile() and member.size <= 256 * 1024**2:
                try:
                    with zipfile.ZipFile(io.BytesIO(archive.extractfile(member).read())) as jar:
                        with jar.open('version.txt') as source:
                            version = source.read(129).decode('ascii').strip()
                        with jar.open('git-commit-hash.txt') as source:
                            commit = source.read(65).decode('ascii').strip()
                    if re.fullmatch(r'[0-9][0-9A-Za-z.+-]{0,127}', version) and re.fullmatch(r'[0-9a-fA-F]{7,64}', commit):
                        beam_version = f'{version} ({commit[:12]})'
                except (KeyError, ValueError, zipfile.BadZipFile):
                    pass
        if command is None or not command.isfile() or not command.mode & 0o111:
            raise ValueError('Beam package lacks its declared executable')
    rpc_binary = args.rpc.read_bytes()
    rpc_buffer = io.BytesIO()
    with gzip.GzipFile(fileobj=rpc_buffer, mode='wb', mtime=0) as compressed:
        with tarfile.open(fileobj=compressed, mode='w') as archive:
            add(archive, 'rpc', rpc_binary, 0o700)
            simulator = getattr(args, 'seismograph', None)
            if simulator is not None:
                add(archive, 'seismograph', simulator.read_bytes(), 0o700)
    rpc = rpc_buffer.getvalue()
    plan = {
        'schemaVersion': 1, 'os': args.os, 'arch': args.arch,
        'beam': {'source': 'beam.tar.gz', 'sha256': digest(beam), 'command': args.beam_command},
        'gridShell': {'source': 'rpc.tar.gz', 'sha256': digest(rpc), 'command': 'rpc'},
    }
    update_server = getattr(args, 'update_server', None) or args.file_server
    if any(c in url for url in (args.file_server, update_server) for c in "'\r\n"):
        raise ValueError('invalid file-server URL')
    root = Path(__file__).parent
    semantic_version = (root / 'cmd' / 'grid-shell-wizard' / 'VERSION').read_text().strip()
    if not re.fullmatch(r'(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-[0-9A-Za-z.-]+)?', semantic_version):
        raise ValueError('wizard VERSION must be a semantic version without build metadata')
    wizard_version = f'{semantic_version}+sha256.{digest(args.wizard.read_bytes())[:12]}'
    plan['wizardVersion'] = wizard_version
    bootstrap = (root / 'bootstrap' / 'install.sh').read_text()
    if args.file_server:
        bootstrap = bootstrap.replace("DEFAULT_FILE_SERVER=''", f"DEFAULT_FILE_SERVER='{args.file_server}'")
    destination = args.output_dir / 'install.sh'
    if destination.exists() and destination.read_text() != bootstrap:
        raise ValueError('output directory has a different bootstrap configuration')
    files = {
        'grid-shell-wizard': args.wizard.read_bytes(),
        'grid-shell-wizard.json': json.dumps({
            'schemaVersion': 1, 'fileServer': update_server, 'wizardVersion': wizard_version,
            'beamVersion': beam_version, 'rpcBuild': digest(rpc_binary)[:12],
        }).encode(),
        'bundle/install.json': json.dumps(plan, indent=2).encode(),
        'bundle/beam.tar.gz': beam, 'bundle/rpc.tar.gz': rpc,
        'REMOTE_SHELL.md': (root / 'GETTING_STARTED.md').read_bytes(),
        'BEAM_PROVISIONING.md': (root.parent / 'install-kit' / 'GETTING_STARTED.md').read_bytes(),
        'RPC_README.md': (root.parent / 'rpc' / 'README.md').read_bytes(),
    }
    firmware = getattr(args, 'firmware_manifest', None)
    catalog = getattr(args, 'firmware_catalog', None)
    if firmware is not None and catalog is not None:
        raise ValueError('choose one firmware manifest or catalog')
    if firmware is not None:
        files.update(firmware_files(firmware))
        plan['firmwareManifest'] = 'firmware/manifest.json'
        files['bundle/install.json'] = json.dumps(plan, indent=2).encode()
    if catalog is not None:
        files.update(firmware_catalog_files(catalog))
        plan['firmwareCatalog'] = 'firmware/defaults.json'
        files['bundle/install.json'] = json.dumps(plan, indent=2).encode()
    newtmgr = getattr(args, 'newtmgr', None)
    newtmgr_notices = getattr(args, 'newtmgr_notices', None)
    if newtmgr is not None:
        if newtmgr.is_symlink() or not newtmgr.is_file() or not newtmgr.stat().st_mode & 0o111:
            raise ValueError('newtmgr must be an executable regular file')
        files['bundle/dependencies/newtmgr-' + args.os + '-' + args.arch] = newtmgr.read_bytes()
    if newtmgr_notices is not None:
        if newtmgr is None or newtmgr_notices.is_symlink() or not newtmgr_notices.is_file() or newtmgr_notices.stat().st_size > 65536:
            raise ValueError('newtmgr notices require a bundled executable and a regular file of at most 64 KiB')
        files['THIRD_PARTY_NOTICES.txt'] = newtmgr_notices.read_bytes()
    args.output_dir.mkdir(parents=True, exist_ok=True)
    output = args.output_dir / f'{args.os}-{args.arch}.tar.gz'
    sidecar = Path(str(output) + '.sha256')
    if output.exists() or sidecar.exists():
        raise ValueError('release or checksum sidecar already exists')
    with tempfile.TemporaryDirectory(dir=args.output_dir) as tmp:
        stage = Path(tmp) / output.name
        with tarfile.open(stage, 'w:gz') as archive:
            for name, data in files.items():
                add(archive, name, data, 0o700 if name == 'grid-shell-wizard' or name.startswith('bundle/dependencies/newtmgr-') else 0o600)
        expected = digest(stage.read_bytes())
        stage.rename(output)
    sidecar.write_text(f'{expected}  {output.name}\n')
    destination.write_text(bootstrap)
    print(f'Release: {output}')
    print(f'SHA256: {expected}')
    print(f'Bootstrap: {destination}')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--beam-package', type=Path, required=True)
    parser.add_argument('--beam-command', default='bin/beam')
    parser.add_argument('--rpc', type=Path, required=True)
    parser.add_argument('--seismograph', type=Path, help='Optional simulator installed beside RPC for /seismograph')
    parser.add_argument('--wizard', type=Path, required=True)
    parser.add_argument('--os', choices=('linux', 'darwin'), required=True)
    parser.add_argument('--arch', choices=('arm64', 'amd64'), required=True)
    parser.add_argument('--file-server', default='')
    parser.add_argument('--update-server', help='File server used for future wizard updates, defaults to --file-server')
    parser.add_argument('--firmware-manifest', type=Path, help='Optional hardware-matched Node firmware manifest and images')
    parser.add_argument('--firmware-catalog', type=Path, help='Optional pc01/pc02/pc04 firmware catalog directory')
    parser.add_argument('--newtmgr', type=Path, help='Platform-matched newtmgr binary included for Node DFU')
    parser.add_argument('--newtmgr-notices', type=Path, help='License and notices for the bundled newtmgr executable')
    parser.add_argument('--output-dir', type=Path, required=True)
    try:
        build(parser.parse_args())
    except (OSError, ValueError, KeyError, TypeError, tarfile.TarError) as error:
        parser.error(str(error))


if __name__ == '__main__':
    main()
