from contextlib import redirect_stdout
import io
import json
from pathlib import Path
import tempfile
import gzip
import hashlib
import unittest
from unittest.mock import patch

from scripts import fetch_test_core as fetch


class CoreFixtureTests(unittest.TestCase):
    def test_platform_and_integrity(self):
        tag = 'v1.19.34'
        data = gzip.compress(b'isolated core')
        for system in ('darwin', 'linux'):
            for machine, arch in [('arm64', 'arm64'), ('aarch64', 'arm64'), ('x86_64', 'amd64-v1')]:
                name = f'mihomo-{system}-{arch}-{tag}.gz'
                url = f'https://github.com/MetaCubeX/mihomo/releases/download/{tag}/{name}'
                asset = {'name': name, 'browser_download_url': url,
                         'digest': 'sha256:' + hashlib.sha256(data).hexdigest()}
                metadata = {'tag_name': tag, 'assets': [asset]}
                with patch.object(fetch, 'download', return_value=data) as download:
                    self.assertEqual(fetch.core(metadata, tag, system, machine), b'isolated core')
                    download.assert_called_once_with(url)
                    asset['digest'] = 'sha256:' + '0' * 64
                    with self.assertRaisesRegex(ValueError, 'digest'):
                        fetch.core(metadata, tag, system, machine)
                    asset['browser_download_url'] = 'https://example.invalid/core.gz'
                    with self.assertRaisesRegex(ValueError, 'URL'):
                        fetch.core(metadata, tag, system, machine)
                    with self.assertRaisesRegex(ValueError, 'version'):
                        fetch.core(metadata, 'v1.19.33', system, machine)

    def test_resource_mirror_stages_the_explicit_macos_intel_baseline(self):
        from scripts import build_resources
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            name = 'mihomo-darwin-amd64-v1-v1.19.33.gz'
            archive = root / name
            archive.write_bytes(b'public fixture archive')
            metadata = root / 'release.json'
            metadata.write_text(json.dumps({'tag_name': 'v1.19.33', 'assets': [{'name': name,
                'digest': 'sha256:' + hashlib.sha256(archive.read_bytes()).hexdigest()}]}))
            output = root / 'resources'
            arguments = ['build_resources.py', '--base-url', 'https://cdn.example.test/domino/',
                '--release-json', str(metadata), '--archive', str(archive), '--output', str(output)]
            with patch('sys.argv', arguments), redirect_stdout(io.StringIO()):
                build_resources.main()
            self.assertEqual((output / 'mihomo/v1.19.33' / name).read_bytes(), archive.read_bytes())
            self.assertEqual(json.loads((output / 'mihomo/latest.json').read_text())['assets'][0]['name'], name)
