"""Build the native runtime and the same four Go binaries as a PEP 517 wheel."""
import base64
import csv
import hashlib
import io
import json
import os
from pathlib import Path
import re
import subprocess
import tarfile
import tempfile
import zipfile

ROOT = Path(__file__).resolve().parents[1]
TARGETS = ('darwin-amd64', 'darwin-arm64', 'linux-amd64', 'linux-arm64')
PLATFORMS = ('macosx_11_0_arm64', 'macosx_11_0_x86_64', 'manylinux_2_17_aarch64', 'manylinux_2_17_x86_64')
REPO = 'https://github.com/KJaebye/domino'


def wheel_name(version):
    tag = '.'.join(PLATFORMS) if int(version.split('.')[0]) >= 2 else 'any'
    return f'domino_proxy-{version}-py3-none-{tag}.whl'


def version_at(root):
    text = (root / 'cmd/domino/main.go').read_text()
    version, = re.findall(r'^const version = "(\d+\.\d+\.\d+)"$', text, re.M)
    if f'version = "{version}"' not in (root / 'pyproject.toml').read_text().splitlines():
        raise ValueError('Go and package versions differ')
    return version


def sources(root):
    paths = ['Makefile', 'go.mod', 'go.sum', 'NOTICE', 'LICENSE', 'README.md', 'README.pypi.md',
             'CHANGELOG.md', 'pyproject.toml', 'scripts/build-launchers.sh', 'scripts/native_release.py',
             'src/domino_assets/icon.go', 'src/domino_assets/Domino.icns', 'install.sh', 'domino']
    for pattern in ('cmd/*/*.go', 'cmd/domino/assets/*', 'cmd/domino/testdata/**/*', 'licenses/*.txt', 'docs/*.md'):
        paths.extend(p.relative_to(root).as_posix() for p in root.glob(pattern) if p.is_file() and not p.name.startswith('.'))
    for name in paths:
        if (root / name).is_symlink():
            raise ValueError('Unexpected source symlink: ' + name)
    return {name: (root / name).read_bytes() for name in sorted(set(paths))}


def sha(data):
    return hashlib.sha256(data).hexdigest()


def metadata(root, version):
    return (f'Metadata-Version: 2.2\nName: domino-proxy\nVersion: {version}\n'
            'Summary: Native Domino proxy management and independent SSH deployment\n'
            'License: GPL-3.0-only\nRequires-Python: >=3.9\n'
            f'Project-URL: Repository, {REPO}\nDescription-Content-Type: text/markdown\n\n'
            + (root / 'README.pypi.md').read_text()).encode()


def launcher(entry, location):
    # Resolve pipx and Homebrew symlinks without requiring GNU readlink on macOS.
    action = ' init' if entry == 'domino-install' else ''
    return ('''#!/bin/sh
set -eu
file=$0
while [ -L "$file" ]; do
    link=$(readlink "$file")
    case "$link" in /*) file=$link ;; *) file=$(dirname "$file")/$link ;; esac
done
bin=$(CDPATH= cd -P "$(dirname "$file")" && pwd)
case "$(uname -s)-$(uname -m)" in
    Darwin-arm64) target=darwin-arm64 ;;
    Darwin-x86_64) target=darwin-amd64 ;;
    Linux-aarch64|Linux-arm64) target=linux-arm64 ;;
    Linux-x86_64) target=linux-amd64 ;;
    *) echo "Unsupported Domino platform" >&2; exit 1 ;;
esac
''' + f'exec "{location}/domino-targets/domino-$target"{action} "$@"\n').encode()


def runtime(root):
    subprocess.run(['make', 'cross'], cwd=root, check=True,
                   env=dict(os.environ, GOFLAGS='-buildvcs=false -mod=readonly', GOWORK='off'))
    files = {}
    sums = []
    for target in TARGETS:
        name = 'domino-' + target
        body = (root / 'build' / name).read_bytes()
        files['cli/domino-targets/' + name] = body
        sums.append(f'{sha(body)}  {name}\n')
    files['cli/domino-targets/SHA256SUMS'] = ''.join(sums).encode()
    for name in ('domino', 'domino-install'):
        files['bin/' + name] = launcher(name, '$bin/../cli')
    for suffix in ('bash', 'zsh'):
        name = 'completion.' + suffix
        files['cli/' + name] = (root / 'cmd/domino/assets' / name).read_bytes()
    for name in ('LICENSE', 'NOTICE', 'README.md', 'CHANGELOG.md'):
        files[name] = (root / name).read_bytes()
    for path in (root / 'licenses').glob('*.txt'):
        files['licenses/' + path.name] = path.read_bytes()
    return files


def executable(name):
    return name.startswith(('bin/', 'cli/domino-targets/domino-')) or name in ('domino', 'install.sh')


def archive(path, prefix, files):
    with tarfile.open(path, 'x:gz', compresslevel=5) as tar:
        for name, body in sorted(files.items()):
            item = tarfile.TarInfo(prefix + '/' + name)
            item.mode = 0o755 if executable(name) else 0o644
            item.size = len(body)
            tar.addfile(item, io.BytesIO(body))


def make_wheel(root, output, version, files):
    name = 'domino_proxy-' + version
    path = output / wheel_name(version)
    info = name + '.dist-info/'
    record = io.StringIO()
    rows = csv.writer(record, lineterminator='\n')
    with zipfile.ZipFile(path, 'x', compression=zipfile.ZIP_DEFLATED, compresslevel=5) as z:
        def add(key, data, mode=0o644):
            item = zipfile.ZipInfo(key)
            item.external_attr = (0o100000 | mode) << 16
            z.writestr(item, data, zipfile.ZIP_DEFLATED, 5)
            digest = base64.urlsafe_b64encode(hashlib.sha256(data).digest()).rstrip(b'=').decode()
            rows.writerow([key, 'sha256=' + digest, len(data)])
        add(info + 'METADATA', metadata(root, version))
        tags = ''.join('Tag: py3-none-' + platform + '\n' for platform in PLATFORMS)
        add(info + 'WHEEL', ('Wheel-Version: 1.0\nGenerator: domino\nRoot-Is-Purelib: false\n' + tags).encode())
        for key, body in sorted(files.items()):
            if key.startswith('bin/'):
                entry = key[4:]
                add(name + '.data/scripts/' + entry, launcher(entry, '$bin/../share/domino-proxy/cli'), 0o755)
            else:
                add(name + '.data/data/share/domino-proxy/' + key, body, 0o755 if executable(key) else 0o644)
        rows.writerow([info + 'RECORD', '', ''])
        z.writestr(info + 'RECORD', record.getvalue())
    return path


def build_wheel(wheel_directory, config_settings=None, metadata_directory=None):
    return make_wheel(ROOT, Path(wheel_directory), version_at(ROOT), runtime(ROOT)).name


def build_sdist(sdist_directory, config_settings=None):
    version = version_at(ROOT)
    base = 'domino_proxy-' + version
    path = Path(sdist_directory) / (base + '.tar.gz')
    archive(path, base, dict(sources(ROOT), **{'PKG-INFO': metadata(ROOT, version)}))
    return path.name


def formula(archive_name, version, checksum, base):
    return f'''class Domino < Formula
  desc "Command-line proxy management and independent deployment"
  homepage "{REPO}"
  license "GPL-3.0-only"
  url "{base or 'https://example.invalid'}/{archive_name}"
  version "{version}"
  sha256 "{checksum}"

  def install
    libexec.install "cli", "bin"
    bin.install_symlink libexec/"bin/domino", libexec/"bin/domino-install"
    zsh_completion.install libexec/"cli/completion.zsh" => "_domino"
    bash_completion.install libexec/"cli/completion.bash" => "domino"
  end

  test do
    assert_equal version.to_s, shell_output("#{{bin}}/domino --version").strip
  end
end
'''


def build(source, output, inputs, version, base):
    for name, data in inputs.items():
        path = source / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(data)
    files = runtime(source)
    wheel = make_wheel(source, output, version, files)
    bundle = output / f'domino-runtime-{version}.tar.gz'
    archive(bundle, 'domino-' + version, files)
    ruby = output / ('domino.rb' if base else 'domino.rb.in')
    ruby.write_text(formula(bundle.name, version, sha(bundle.read_bytes()), base))
    return [wheel, bundle, ruby]


def validate_payload(files):
    targets = 'cli/domino-targets/'
    expected = ''.join(f'{sha(files[targets+"domino-"+target])}  domino-{target}\n'
                       for target in TARGETS)
    if files.get(targets + 'SHA256SUMS') != expected.encode():
        raise ValueError('Invalid native executable checksums')
    for entry in ('domino', 'domino-install'):
        if files.get('bin/'+entry) != launcher(entry, '$bin/../cli'):
            raise ValueError('Unexpected native launcher')


def verify(root, release, manifest, files):
    version = version_at(root)
    if manifest['version'] != version or manifest['source_files'] != {
            k: sha(v) for k, v in sources(root).items()}:
        raise ValueError('Native build differs from source')
    validate_payload(files)
    with tempfile.TemporaryDirectory() as temp:
        folder = Path(temp)
        home = folder / 'home'
        home.mkdir()
        env = dict(os.environ, HOME=str(home), DOMINO_NO_UPDATE_CHECK='1')
        for key, data in files.items():
            path = folder / key
            path.parent.mkdir(exist_ok=True, parents=True)
            path.write_bytes(data)
            if executable(key):
                path.chmod(0o755)
        reference = make_wheel(root, folder, version, files)
        with zipfile.ZipFile(reference) as expected, zipfile.ZipFile(release / reference.name) as actual:
            if actual.namelist() != expected.namelist() or any(
                    expected.read(k) != actual.read(k)
                    or expected.getinfo(k).external_attr != actual.getinfo(k).external_attr
                    for k in expected.namelist()):
                raise ValueError('Wheel and native runtime differ')
        subprocess.run([os.sys.executable, '-m', 'venv', str(folder/'venv')], check=True)
        subprocess.run([str(folder/'venv/bin/python'), '-m', 'pip', '--isolated', 'install',
                        '--no-index', '--no-deps', str((release/reference.name).resolve())],
                       check=True, cwd=temp, env=env)
        for bin_dir in (folder/'bin', folder/'venv/bin'):
            if subprocess.check_output([str(bin_dir/'domino'), '--version'], cwd=temp, env=env,
                                       text=True).strip() != version:
                raise ValueError('Native version mismatch')
            subprocess.run([str(bin_dir/'domino-install'), '--help'], check=True, cwd=temp,
                           env=env, stdout=subprocess.DEVNULL)
        return dict(version=version, ok=True, checksums_match=True, source_artifact_match=True,
                    wheel_runtime_smoke=True, native=True)
