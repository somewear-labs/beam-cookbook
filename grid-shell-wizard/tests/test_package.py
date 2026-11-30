import argparse
import hashlib
import importlib.util
import io
from pathlib import Path
import tempfile
import unittest
import zipfile

spec = importlib.util.spec_from_file_location('shell_package', Path(__file__).parents[1] / 'package.py')
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)


class PackageTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name).resolve()
        self.bundle = self.root / 'sensor'
        self.bundle.mkdir()
        cookbook = io.BytesIO()
        with zipfile.ZipFile(cookbook, 'w') as archive:
            archive.writestr('beam-cookbook/rpc/bin/rpc_linux_arm64', b'old rpc')
            archive.writestr('beam-cookbook/sensors/README.md', b'sensor guide')
        files = {'beam': b'launcher', 'install.sh': b'installer',
                 'somewear-beam.jar': b'jar', 'GETTING_STARTED.md': b'original provisioning guide',
                 'beam-cookbook-sanitized.zip': cookbook.getvalue()}
        for name, data in files.items():
            (self.bundle / name).write_bytes(data)
        manifest = ''.join(f'{module.sha(data)}  {name}\n' for name, data in files.items()).encode()
        (self.bundle / 'SHA256SUMS').write_bytes(manifest)
        self.wizard = self.root / 'wizard'
        self.wizard.write_bytes(b'wizard binary')
        self.rpc = self.root / 'rpc'
        self.rpc.write_bytes(b'new rpc')
        self.args = argparse.Namespace(bundle=self.bundle, manifest_sha256=module.sha(manifest),
                                       wizard=self.wizard, rpc=self.rpc, os='linux', arch='arm64',
                                       output=self.root / 'release.zip')

    def test_preserves_provisioning_guide_and_pins_new_artifacts(self):
        module.package(self.args)
        with zipfile.ZipFile(self.args.output) as archive:
            self.assertEqual(archive.read('grid-shell/GETTING_STARTED.md'), b'original provisioning guide')
            self.assertIn(b'Grid remote shell', archive.read('grid-shell/REMOTE_SHELL.md'))
            self.assertEqual(archive.read('grid-shell/grid-shell-wizard'), b'wizard binary')
            manifest = archive.read('grid-shell/SHA256SUMS').decode()
            for line in manifest.splitlines():
                expected, name = line.split('  ', 1)
                self.assertEqual(expected, hashlib.sha256(archive.read('grid-shell/' + name)).hexdigest())
            with zipfile.ZipFile(io.BytesIO(archive.read('grid-shell/beam-cookbook-sanitized.zip'))) as cookbook:
                self.assertEqual(cookbook.read('beam-cookbook/rpc/bin/rpc_linux_arm64'), b'new rpc')
                self.assertEqual(cookbook.read('beam-cookbook/sensors/README.md'), b'sensor guide')
        with self.assertRaisesRegex(ValueError, 'already exists'):
            module.package(self.args)

    def test_tampered_source_produces_no_release(self):
        (self.bundle / 'install.sh').write_bytes(b'changed')
        with self.assertRaisesRegex(ValueError, 'checksum mismatch'):
            module.package(self.args)
        self.assertFalse(self.args.output.exists())

    def test_rejects_traversal_even_with_matching_manifest_hash(self):
        manifest = f'{module.sha(b"escape")}  ../escape\n'.encode()
        (self.bundle / 'SHA256SUMS').write_bytes(manifest)
        self.args.manifest_sha256 = module.sha(manifest)
        with self.assertRaisesRegex(ValueError, 'invalid or duplicate'):
            module.package(self.args)
        self.assertFalse(self.args.output.exists())


if __name__ == '__main__':
    unittest.main()
