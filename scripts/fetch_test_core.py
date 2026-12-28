#!/usr/bin/env python3
"""Download a digest-verified disposable Mihomo binary for CI only."""
import argparse
import gzip
import hashlib
import json
from pathlib import Path
import platform
import re
import tempfile
from urllib.request import Request, urlopen

REPO = 'MetaCubeX/mihomo'


def download(url):
    with urlopen(Request(url, headers={'User-Agent': 'Domino-CI'}), timeout=90) as response:
        if not response.url.startswith('https://'):
            raise ValueError('Invalid download redirect')
        return response.read()


def core(metadata, requested, system, machine):
    tag = metadata['tag_name']
    if not re.fullmatch(r'v\d+\.\d+\.\d+', tag) or requested not in ('latest', tag):
        raise ValueError('Core release version mismatch')
    arch = {'arm64': 'arm64', 'aarch64': 'arm64', 'x86_64': 'amd64-v1', 'amd64': 'amd64-v1'}[machine.lower()]
    if system not in ('darwin', 'linux'):
        raise ValueError('Unsupported test platform')
    name = f'mihomo-{system}-{arch}-{tag}.gz'
    asset, = [a for a in metadata['assets'] if a['name'] == name]
    url = f'https://github.com/{REPO}/releases/download/{tag}/{name}'
    if asset['browser_download_url'] != url:
        raise ValueError('Unexpected test core URL')
    data = download(url)
    if asset.get('digest') != 'sha256:' + hashlib.sha256(data).hexdigest():
        raise ValueError('Core digest mismatch')
    return gzip.decompress(data)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--version', default='v1.19.33')
    parser.add_argument('--output', type=Path, required=True)
    parser.add_argument('--release-json', type=Path)
    args = parser.parse_args()
    if not re.fullmatch(r'latest|v\d+\.\d+\.\d+', args.version):
        parser.error('Expected latest or a vX.Y.Z release')
    ref = 'latest' if args.version == 'latest' else 'tags/' + args.version
    metadata = json.loads(args.release_json.read_bytes() if args.release_json else
                          download(f'https://api.github.com/repos/{REPO}/releases/{ref}'))
    binary = core(metadata, args.version, platform.system().lower(), platform.machine())
    args.output.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=args.output.parent) as directory:
        staged = Path(directory) / 'mihomo'
        staged.write_bytes(binary)
        staged.chmod(0o755)
        staged.replace(args.output)
    print(json.dumps({'version': metadata['tag_name'], 'platform': platform.system(),
                      'arch': platform.machine(), 'installed_service': False}))


if __name__ == '__main__':
    main()
