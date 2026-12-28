from contextlib import redirect_stdout
import hashlib
import io
import json
from pathlib import Path
import tarfile
import tempfile
import unittest
from unittest.mock import patch

from scripts import build_release


class ReleaseTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name) / 'repo'
        self.root.mkdir()
        self.version = '2.0.0'
        for name in build_release.native_release.sources(build_release.ROOT):
            path = self.root / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text('fixture ' + name)
        (self.root / 'cmd/domino/main.go').write_text('const version = "2.0.0"\n')
        (self.root / 'pyproject.toml').write_text('[project]\nversion = "2.0.0"\n')
        self.output = Path(self.temp.name) / 'release'
        self.root_patch = patch.object(build_release, 'ROOT', self.root)
        self.root_patch.start()
        self.addCleanup(self.root_patch.stop)
        compiler = patch.object(build_release.native_release.subprocess, 'run', side_effect=self.compile)
        self.compiler = compiler.start()
        self.addCleanup(compiler.stop)

    def compile(self, command, *, cwd, **options):
        self.assertEqual(command, ['make', 'cross'])
        self.assertNotEqual(cwd, self.root)
        self.assertFalse(list((cwd / 'src').rglob('*.py')))
        (cwd / 'build').mkdir()
        for target in build_release.native_release.TARGETS:
            (cwd / 'build' / ('domino-' + target)).write_bytes(target.encode())

    def run_build(self, *args):
        with patch.object(build_release.sys, 'argv', ['build_release.py', *args]), redirect_stdout(io.StringIO()):
            build_release.main()

    def assert_no_temporary_outputs(self):
        self.assertEqual(list(self.output.parent.glob('.domino-build-*')), [])
        self.assertFalse(self.output.exists())

    def test_native_artifacts_exclude_old_python_runtime(self):
        self.run_build('--output', str(self.output))
        with tarfile.open(self.output / 'domino-runtime-2.0.0.tar.gz') as archive:
            names = archive.getnames()
            self.assertFalse(any(n.endswith('.py') or '_vendor/' in n for n in names))
            for target in build_release.native_release.TARGETS:
                self.assertIn('domino-2.0.0/cli/domino-targets/domino-' + target, names)
        manifest = json.loads((self.output / 'release.json').read_text())
        self.assertEqual(manifest['implementation'], 'go')
        self.assertIn('cmd/domino/main.go', manifest['source_files'])

    def test_default_output_keeps_flat_release_and_root_wheel(self):
        self.run_build()
        output = self.root / 'dist/release'
        self.assertTrue((output / 'release.json').is_file())
        wheel = build_release.wheel_name(self.version)
        self.assertEqual((self.root / 'dist' / wheel).read_bytes(), (output / wheel).read_bytes())
        self.assertFalse((output / self.version).exists())
        self.assertFalse((self.root / 'dist/.domino-release.lock').exists())
        before = {path.name: path.read_bytes() for path in output.iterdir()}
        with self.assertRaises(FileExistsError):
            self.run_build()
        self.assertEqual(before, {path.name: path.read_bytes() for path in output.iterdir()})
        self.assertEqual(self.compiler.call_count, 1)

    def previous_flat_release(self):
        output = self.root / 'dist/release'
        output.mkdir(parents=True)
        contents = {'domino-0.12.0-py3-none-any.whl': b'previous wheel',
                    'domino-runtime-0.12.0.tar.gz': b'previous runtime',
                    'domino.rb.in': b'previous formula'}
        entries = [{'name': name, 'bytes': len(content), 'sha256': hashlib.sha256(content).hexdigest()}
                   for name, content in contents.items()]
        # Match the historical schema: only artifacts in the checksum file, no source hashes.
        contents['release.json'] = json.dumps({'schema_version': 1, 'version': '0.12.0',
                                             'published': False, 'files': entries}).encode()
        contents['SHA256SUMS'] = ''.join(item['sha256'] + '  ' + item['name'] + '\n'
                                        for item in entries).encode()
        for name, content in contents.items():
            (output / name).write_bytes(content)
        (output.parent / 'domino-0.11.1-py3-none-any.whl').write_bytes(b'older root wheel')
        (output.parent / 'installed-verification.json').write_bytes(b'old installed verification')
        return output, contents

    def test_flat_release_archives_previous_metadata_without_moving_old_packages(self):
        output, previous = self.previous_flat_release()
        self.run_build()
        for name, content in previous.items():
            self.assertEqual((output / 'history/0.12.0' / name).read_bytes(), content)
            if name.endswith(('.whl', '.tar.gz')):
                self.assertEqual((output / name).read_bytes(), content)
        manifest = json.loads((output / 'release.json').read_text())
        self.assertEqual(manifest['version'], self.version)
        self.assertEqual({item['name'] for item in manifest['files']},
                         {build_release.wheel_name(self.version),
                          f'domino-runtime-{self.version}.tar.gz', 'domino.rb.in'})
        self.assertEqual((output.parent / 'domino-0.11.1-py3-none-any.whl').read_bytes(), b'older root wheel')
        self.assertEqual((output.parent / 'installed-verification.json').read_bytes(), b'old installed verification')

    def test_next_patch_release_accepts_new_manifest_and_archives_public_formula(self):
        self.run_build('--base-url', 'https://example.test/releases')
        output = self.root / 'dist/release'
        old = {path.name: path.read_bytes() for path in output.iterdir()}
        major, minor, patch_version = self.version.split('.')
        version = f'{major}.{minor}.{int(patch_version) + 1}'
        (self.root / 'cmd/domino/main.go').write_text(f'const version = "{version}"\n')
        (self.root / 'pyproject.toml').write_text(f'[project]\nversion = "{version}"\n')
        self.run_build()
        self.assertFalse((output / 'domino.rb').exists())
        self.assertTrue((output / 'domino.rb.in').is_file())
        self.assertEqual(json.loads((output / 'release.json').read_text())['version'], version)
        for name, content in old.items():
            self.assertEqual((output / 'history' / self.version / name).read_bytes(), content)

    def test_existing_root_wheel_blocks_default_build_without_changing_release(self):
        output, previous = self.previous_flat_release()
        wheel = output.parent / build_release.wheel_name(self.version)
        wheel.write_bytes(b'existing version')
        with self.assertRaises(FileExistsError):
            self.run_build()
        self.compiler.assert_not_called()
        self.assertEqual(wheel.read_bytes(), b'existing version')
        self.assertEqual((output / 'release.json').read_bytes(), previous['release.json'])

    def test_corrupt_previous_flat_release_fails_before_build(self):
        output, previous = self.previous_flat_release()
        (output / 'domino.rb.in').write_bytes(b'corrupted formula')
        with self.assertRaisesRegex(ValueError, 'checksum mismatch'):
            self.run_build()
        self.compiler.assert_not_called()
        self.assertEqual((output / 'release.json').read_bytes(), previous['release.json'])
        self.assertFalse((output.parent / '.domino-release.lock').exists())

    def test_flat_publish_failure_restores_old_metadata_and_removes_new_packages(self):
        output, previous = self.previous_flat_release()
        real_replace = Path.replace
        def fail_once(path, target):
            if path.parent.name == 'artifacts' and path.name == 'release.json':
                raise OSError('manifest commit failed')
            return real_replace(path, target)
        with patch.object(Path, 'replace', fail_once), self.assertRaisesRegex(OSError, 'manifest commit failed'):
            self.run_build()
        for name, content in previous.items():
            self.assertEqual((output / name).read_bytes(), content)
        self.assertFalse((output / 'history/0.12.0').exists())
        self.assertFalse((output / f'domino-runtime-{self.version}.tar.gz').exists())
        self.assertFalse((output / build_release.wheel_name(self.version)).exists())
        self.assertFalse((output.parent / build_release.wheel_name(self.version)).exists())
        self.assertFalse((output.parent / '.domino-release.lock').exists())

    def test_changed_previous_release_during_build_is_not_overwritten(self):
        output, previous = self.previous_flat_release()
        def mutate(*args, **kwargs):
            self.compile(*args, **kwargs)
            (output / 'domino.rb.in').write_bytes(b'concurrent owner')
        with patch.object(self.compiler, 'side_effect', mutate), self.assertRaises(ValueError):
            self.run_build()
        self.assertEqual((output / 'domino.rb.in').read_bytes(), b'concurrent owner')
        self.assertEqual((output / 'release.json').read_bytes(), previous['release.json'])
        self.assertFalse((output / 'history').exists())

    def test_flat_build_lock_is_not_removed_when_owned_by_another_build(self):
        lock = self.root / 'dist/.domino-release.lock'
        lock.mkdir(parents=True)
        with self.assertRaises(FileExistsError):
            self.run_build()
        self.compiler.assert_not_called()
        self.assertTrue(lock.is_dir())

    def test_version_preflight(self):
        for v in ('1.3.5', '2.0', '02.0.0', '2.0.0-dev'):
            (self.root / 'pyproject.toml').write_text(f'[project]\nversion = "{v}"\n')
            with patch('sys.stderr', io.StringIO()), self.assertRaises(SystemExit):
                self.run_build()
        self.compiler.assert_not_called()

    def test_checked_in_versions_match(self):
        root = Path(build_release.__file__).resolve().parents[1]
        version = build_release.native_release.version_at(root)
        self.assertIn(f'const version = "{version}"', (root / 'cmd/domino/main.go').read_text())
        self.assertIn(f'version = "{version}"', (root / 'pyproject.toml').read_text())
        self.assertIn('manylinux', build_release.wheel_name(version))
        self.assertTrue(build_release.wheel_name('1.3.5').endswith('-any.whl'))

    def test_existing_outputs_including_dangling_links_are_never_overwritten(self):
        for kind in ['empty', 'nonempty', 'file', 'symlink']:
            with self.subTest(kind=kind):
                if kind in ('empty', 'nonempty'):
                    self.output.mkdir()
                    if kind == 'nonempty':
                        (self.output / 'keep').write_bytes(b'previous build')
                elif kind == 'file':
                    self.output.write_bytes(b'previous build')
                else:
                    self.output.symlink_to(self.output.parent / 'missing')
                with patch('sys.stderr', io.StringIO()), self.assertRaises(SystemExit):
                    self.run_build('--output', str(self.output))
                if self.output.is_symlink():
                    self.assertTrue(self.output.is_symlink())
                    self.output.unlink()
                elif self.output.is_file():
                    self.assertEqual(self.output.read_bytes(), b'previous build')
                    self.output.unlink()
                else:
                    if kind == 'nonempty':
                        self.assertEqual((self.output / 'keep').read_bytes(), b'previous build')
                        (self.output / 'keep').unlink()
                    self.output.rmdir()
        self.compiler.assert_not_called()

    def test_build_failures_clean_temporary_and_final_outputs(self):
        for step in ['runtime', 'make_wheel', 'archive']:
            with self.subTest(step=step), patch.object(build_release.native_release, step, side_effect=OSError(step)):
                with self.assertRaises(OSError):
                    self.run_build('--output', str(self.output))
                self.assert_no_temporary_outputs()

    def test_sources_changed_during_build_fail_without_delivering(self):
        def mutate(*args, **kwargs):
            self.compile(*args, **kwargs)
            (self.root / 'README.md').write_text('changed while building')
        with patch.object(self.compiler, 'side_effect', mutate), self.assertRaisesRegex(RuntimeError, 'Sources changed'):
            self.run_build('--output', str(self.output))
        self.assert_no_temporary_outputs()

    def test_output_created_concurrently_is_not_overwritten(self):
        def create_output(*args, **kwargs):
            self.compile(*args, **kwargs)
            self.output.mkdir()
            (self.output / 'keep').write_bytes(b'concurrent owner')
        with patch.object(self.compiler, 'side_effect', create_output), self.assertRaises(FileExistsError):
            self.run_build('--output', str(self.output))
        self.assertEqual((self.output / 'keep').read_bytes(), b'concurrent owner')
        self.assertEqual(list(self.output.parent.glob('.domino-build-*')), [])

    def test_failed_publication_cleans_reserved_output(self):
        real_rename = Path.rename
        def fail(path, destination):
            if Path(destination).parent == self.output:
                raise OSError('publication failed')
            return real_rename(path, destination)
        with patch.object(Path, 'rename', fail), self.assertRaises(OSError):
            self.run_build('--output', str(self.output))
        self.assert_no_temporary_outputs()

    def test_public_formula_is_opt_in_and_old_output_is_untouched(self):
        self.output.mkdir()
        (self.output / 'old.whl').write_bytes(b'old')
        new_output = self.output.parent / 'new-release'
        self.run_build('--output', str(new_output), '--base-url', 'https://example.test/releases')
        formula = (new_output / 'domino.rb').read_text()
        self.assertIn('https://example.test/releases/domino-runtime-' + self.version, formula)
        self.assertNotIn('old.whl', (new_output / 'release.json').read_text())
        self.assertEqual((self.output / 'old.whl').read_bytes(), b'old')
