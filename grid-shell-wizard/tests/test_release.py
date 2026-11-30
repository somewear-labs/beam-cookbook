import argparse
import importlib.util
import io
import json
from pathlib import Path
import tarfile
import tempfile
import unittest
import zipfile
from unittest import mock

spec = importlib.util.spec_from_file_location('shell_release', Path(__file__).parents[1] / 'release.py')
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)


class ReleaseTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.beam = self.root / 'beam.tar.gz'
        with tarfile.open(self.beam, 'w:gz') as archive:
            module.add(archive, 'bin/beam', b'native Beam', 0o700)
            module.add(archive, 'package.json', b'original metadata')
        self.rpc = self.root / 'rpc'
        self.rpc.write_bytes(b'RPC binary')
        self.wizard = self.root / 'wizard'
        self.wizard.write_bytes(b'wizard binary')
        self.args = argparse.Namespace(beam_package=self.beam, beam_command='bin/beam', rpc=self.rpc,
                                       wizard=self.wizard, os='darwin', arch='arm64',
                                       file_server='https://example.com/shell', output_dir=self.root / 'release')

    def test_release_drives_bootstrap_and_native_package_installer(self):
        jar_bytes = io.BytesIO()
        with zipfile.ZipFile(jar_bytes, 'w') as jar:
            jar.writestr('version.txt', '1.16.0')
            jar.writestr('git-commit-hash.txt', 'c42a4945')
        with tarfile.open(self.beam, 'w:gz') as beam:
            module.add(beam, 'bin/beam', b'native Beam', 0o700)
            module.add(beam, 'lib/somewear-beam.jar', jar_bytes.getvalue())
        self.args.update_server = 'https://example.com/latest'
        module.build(self.args)
        archive = self.args.output_dir / 'darwin-arm64.tar.gz'
        sidecar = Path(str(archive) + '.sha256').read_text()
        self.assertEqual(sidecar.split()[0], module.digest(archive.read_bytes()))
        with tarfile.open(archive) as release:
            self.assertEqual(release.extractfile('grid-shell-wizard').read(), b'wizard binary')
            self.assertIn('BEAM_PROVISIONING.md', release.getnames())
            self.assertIn('REMOTE_SHELL.md', release.getnames())
            self.assertIn('RPC_README.md', release.getnames())
            plan = json.load(release.extractfile('bundle/install.json'))
            semantic_version = (Path(__file__).parents[1] / 'cmd/grid-shell-wizard/VERSION').read_text().strip()
            expected_version = semantic_version + '+sha256.' + module.digest(b'wizard binary')[:12]
            self.assertEqual(plan['wizardVersion'], expected_version)
            config = json.load(release.extractfile('grid-shell-wizard.json'))
            self.assertEqual(config['fileServer'], self.args.update_server)
            self.assertEqual(config['wizardVersion'], expected_version)
            self.assertEqual(config['beamVersion'], '1.16.0 (c42a4945)')
            self.assertEqual(config['rpcBuild'], module.digest(b'RPC binary')[:12])
            self.assertNotIn('tvpn', plan)
            for name in ['beam', 'gridShell']:
                entry = plan[name]
                self.assertEqual(entry['sha256'], module.digest(release.extractfile('bundle/' + entry['source']).read()))
        bootstrap = (self.args.output_dir / 'install.sh').read_text()
        self.assertIn("DEFAULT_FILE_SERVER='https://example.com/shell'", bootstrap)
        with self.assertRaisesRegex(ValueError, 'already exists'):
            module.build(self.args)

    def test_release_includes_verified_firmware(self):
        firmware = self.root / 'firmware'
        firmware.mkdir()
        plan = {'schemaVersion': 1, 'hardwareFlavor': 'HardwareFlavorPC02'}
        for component in ('application', 'network'):
            name = component + '.bin'
            data = component.encode()
            (firmware / name).write_bytes(data)
            plan[component] = {'file': name, 'sha256': module.digest(data), 'version': '3.30.0'}
        manifest = firmware / 'manifest.json'
        manifest.write_text(json.dumps(plan))
        self.args.firmware_manifest = manifest
        module.build(self.args)
        archive = self.args.output_dir / 'darwin-arm64.tar.gz'
        with tarfile.open(archive) as release:
            install = json.load(release.extractfile('bundle/install.json'))
            self.assertEqual(install['firmwareManifest'], 'firmware/manifest.json')
            bundled = json.load(release.extractfile('bundle/firmware/manifest.json'))
            for component in ('application', 'network'):
                entry = bundled[component]
                data = release.extractfile('bundle/firmware/' + entry['file']).read()
                self.assertEqual(module.digest(data), entry['sha256'])
        (firmware / 'application.bin').write_bytes(b'changed')
        with self.assertRaisesRegex(ValueError, 'checksum'):
            module.firmware_files(manifest)

    def test_release_includes_all_firmware_flavors_and_newtmgr(self):
        firmware = self.root / 'catalog'
        release = '3.30.0-rc'
        catalog = {'schemaVersion': 1, 'release': release, 'manifests': {}}
        for flavor in ('pc01', 'pc02', 'pc04'):
            directory = firmware / release / flavor
            directory.mkdir(parents=True)
            plan = {'schemaVersion': 1, 'hardwareFlavor': 'HardwareFlavor' + flavor.upper()}
            for component in ('application', 'network'):
                data = (flavor + component).encode()
                filename = component + '.bin'
                (directory / filename).write_bytes(data)
                plan[component] = {'file': filename, 'sha256': module.digest(data), 'version': '3.30.0'}
            (directory / 'wizard-firmware.json').write_text(json.dumps(plan))
            catalog['manifests'][flavor] = f'{release}/{flavor}/wizard-firmware.json'
        (firmware / 'defaults.json').write_text(json.dumps(catalog))
        newtmgr = self.root / 'newtmgr'
        newtmgr.write_bytes(b'newtmgr binary')
        newtmgr.chmod(0o700)
        self.args.firmware_catalog = firmware
        self.args.newtmgr = newtmgr
        module.build(self.args)
        with tarfile.open(self.args.output_dir / 'darwin-arm64.tar.gz') as archive:
            self.assertEqual(json.load(archive.extractfile('bundle/install.json'))['firmwareCatalog'], 'firmware/defaults.json')
            self.assertEqual(archive.extractfile('bundle/firmware/defaults.json').read(), (firmware / 'defaults.json').read_bytes())
            self.assertEqual(archive.extractfile('bundle/dependencies/newtmgr-darwin-arm64').read(), b'newtmgr binary')
            self.assertTrue(archive.getmember('bundle/dependencies/newtmgr-darwin-arm64').mode & 0o111)
            self.assertIn('bundle/firmware/3.30.0-rc/pc04/network.bin', archive.getnames())

    def test_catalog_rejects_intermediate_symlink(self):
        catalog = self.root / 'catalog'
        catalog.mkdir()
        outside = self.root / 'outside'
        outside.mkdir()
        (catalog / '3.30.0-rc').symlink_to(outside, target_is_directory=True)
        (catalog / 'defaults.json').write_text(json.dumps({
            'schemaVersion': 1, 'release': '3.30.0-rc',
            'manifests': {flavor: f'3.30.0-rc/{flavor}/wizard-firmware.json'
                          for flavor in ('pc01', 'pc02', 'pc04')},
        }))
        (outside / 'pc01').mkdir()
        (outside / 'pc01' / 'wizard-firmware.json').write_text('{}')
        with self.assertRaisesRegex(ValueError, 'invalid firmware catalog manifest'):
            module.firmware_catalog_files(catalog)

    def test_release_includes_simulator_in_verified_rpc_package(self):
        self.args.seismograph = self.root / 'seismograph'
        self.args.seismograph.write_bytes(b'simulator binary')
        module.build(self.args)
        with tarfile.open(self.args.output_dir / 'darwin-arm64.tar.gz') as release:
            plan = json.load(release.extractfile('bundle/install.json'))
            package = release.extractfile('bundle/rpc.tar.gz').read()
            self.assertEqual(module.digest(package), plan['gridShell']['sha256'])
        with tarfile.open(fileobj=io.BytesIO(package), mode='r:gz') as archive:
            self.assertEqual(archive.extractfile('rpc').read(), b'RPC binary')
            self.assertEqual(archive.extractfile('seismograph').read(), b'simulator binary')
            self.assertTrue(archive.getmember('seismograph').mode & 0o111)

    def test_rpc_package_is_stable_across_release_times(self):
        packages = []
        for index, clock in enumerate((100000, 200000)):
            self.args.output_dir = self.root / f'release-{index}'
            with mock.patch('gzip.time.time', return_value=clock):
                module.build(self.args)
            with tarfile.open(self.args.output_dir / 'darwin-arm64.tar.gz') as release:
                plan = json.load(release.extractfile('bundle/install.json'))
                packages.append((plan['gridShell']['sha256'], release.extractfile('bundle/rpc.tar.gz').read()))
        self.assertEqual(packages[0], packages[1])

    def test_rejects_unsafe_native_beam_package(self):
        with tarfile.open(self.beam, 'w:gz') as archive:
            module.add(archive, 'bin/beam', b'Beam', 0o700)
            link = tarfile.TarInfo('link')
            link.type = tarfile.SYMTYPE
            link.linkname = '/tmp/outside'
            archive.addfile(link)
        with self.assertRaisesRegex(ValueError, 'links'):
            module.build(self.args)
        self.assertFalse(self.args.output_dir.exists())

if __name__ == '__main__':
    unittest.main()
