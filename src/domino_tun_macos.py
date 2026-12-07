# SPDX-License-Identifier: GPL-3.0-only
# Copyright (C) 2026 KJaebye
"""Root-owned native launcher/core for macOS TUN; never run writable Python as root."""
from domino_i18n import tr as _t
import hashlib
import json
import os
from pathlib import Path
import plistlib
import shutil
import subprocess
import tempfile
import time
import uuid
from domino_model import DomainError

ROOT = Path('/Library/PrivilegedHelperTools/io.github.kjaebye.domino.tun')
DAEMONS = Path('/Library/LaunchDaemons')


def label():
    return 'io.github.kjaebye.domino.tun.' + str(os.getuid())


def paths(home):
    return DAEMONS / (label() + '.plist'), ROOT / str(os.getuid())


def command(home):
    from domino_macos_app import command as native
    _, runtime = paths(home)
    args = native(runtime)
    args[-1] = str(Path(home) / '.local/share/domino/data/config.json')
    return args


def owner_document(home):
    return {'version': 1, 'uid': os.getuid(), 'home': str(Path(home).absolute())}


def protected(path):
    """A system job must never execute a user/group-writable persistent file."""
    if path.is_symlink():
        raise DomainError(_t('macOS TUN 特权路径不安全。'), code='TUN_SERVICE_CONFLICT', exit_code=3)
    if path.exists():
        info = path.stat()
        if info.st_uid != 0 or info.st_mode & 0o022:
            raise DomainError(_t('macOS TUN 特权文件必须由 root 所有且不可被其他用户写入。'),
                              code='TUN_SERVICE_CONFLICT', exit_code=3)


def owned(home):
    plist, runtime = paths(home)
    for path in [DAEMONS, ROOT.parent, ROOT, runtime, plist]: protected(path)
    if runtime.exists():
        marker = runtime / 'managed.json'
        protected(marker)
        try:
            if json.loads(marker.read_text()) != owner_document(home): raise ValueError()
        except (OSError, ValueError):
            raise DomainError(_t('同名 macOS TUN 服务不属于当前 Domino，未修改。'), code='TUN_SERVICE_CONFLICT', exit_code=3) from None
        for name in ['mihomo', 'Domino.app', 'Domino.app/Contents', 'Domino.app/Contents/MacOS',
                     'Domino.app/Contents/MacOS/Domino', 'Domino.app/Contents/Info.plist']:
            protected(runtime / name)
    if plist.exists():
        try:
            value = plistlib.loads(plist.read_bytes())
            if (value.get('DominoManaged') != 1 or value.get('Label') != label()
                    or value.get('ProgramArguments') != command(home) or value.get('UserName') != 'root'):
                raise ValueError()
        except (ValueError, plistlib.InvalidFileException):
            raise DomainError(_t('同名 macOS TUN 服务不属于当前 Domino，未修改。'), code='TUN_SERVICE_CONFLICT', exit_code=3) from None


def query(*arguments):
    return subprocess.run(['launchctl', *arguments], capture_output=True, text=True, timeout=5)


def state(home):
    plist, _ = paths(home)
    result = query('print', 'system/' + label())
    disabled = query('print-disabled', 'system')
    import re
    enabled = plist.is_file() and not re.search(r'"' + re.escape(label()) + r'"\s*=>\s*true', disabled.stdout)
    return result.returncode == 0 and 'state = running' in result.stdout, bool(enabled)


def check_source(ctx):
    import domino_macos_app as native
    owned(ctx.HOME)
    app = native.app_path(ctx.APP)
    try:
        info = plistlib.loads((app / 'Contents/Info.plist').read_bytes())
        if info.get('DominoManaged') != 1 or info.get('CFBundleIdentifier') != native.BUNDLE_ID: raise ValueError()
        for path in [ctx.APP / 'mihomo', app, *app.rglob('*')]:
            if path.is_symlink() or not (path.is_file() or path.is_dir()): raise ValueError()
    except (OSError, ValueError, plistlib.InvalidFileException):
        raise DomainError(_t('TUN 需要完整的 Domino 原生应用和内核，请先更新运行环境。'), code='TUN_NATIVE_APP_REQUIRED', exit_code=3) from None
    ctx.run(['/usr/bin/codesign', '--verify', '--strict', str(app)], capture_output=True, text=True, timeout=15)


def install(ctx):
    import domino_macos
    import domino_macos_app as native
    owned(ctx.HOME)
    check_source(ctx)
    app = native.app_path(ctx.APP)
    plist, runtime = paths(ctx.HOME)
    same = (runtime / 'mihomo').is_file() and hashlib.sha256((runtime / 'mihomo').read_bytes()).digest() == hashlib.sha256((ctx.APP / 'mihomo').read_bytes()).digest()
    if not same:
        with tempfile.TemporaryDirectory(prefix='domino-tun-native-') as directory:
            source = Path(directory) / 'runtime'
            source.mkdir()
            shutil.copy2(ctx.APP / 'mihomo', source / 'mihomo')
            shutil.copytree(app, source / native.APP_NAME)
            (source / 'managed.json').write_text(json.dumps(owner_document(ctx.HOME)))
            stage = ROOT / ('.' + str(os.getuid()) + '-' + uuid.uuid4().hex)
            ctx.sudo('install', '-d', '-m', '755', str(ROOT))
            try:
                ctx.sudo('ditto', str(source), str(stage))
                ctx.sudo('chown', '-R', 'root:wheel', str(stage))
                ctx.sudo('chmod', '-R', 'go-w', str(stage))
                if runtime.exists(): ctx.sudo('rm', '-rf', str(runtime))
                ctx.sudo('mv', str(stage), str(runtime))
            finally:
                ctx.sudo('rm', '-rf', str(stage))
    ctx.sudo('install', '-d', '-m', '700', str(runtime / 'data'))
    # Public Geo assets only; config/secrets remain in the user's private data.
    for name in ['Country.mmdb', 'geoip.metadb', 'geoip.dat', 'geosite.dat', 'ASN.mmdb']:
        path = ctx.APP / 'data' / name
        if path.is_file() and not path.is_symlink():
            ctx.sudo('install', '-m', '600', str(path), str(runtime / 'data' / name))
    value = {'Label': label(), 'DominoManaged': 1, 'UserName': 'root',
             'ProgramArguments': command(ctx.HOME), 'WorkingDirectory': str(runtime / 'data'),
             'RunAtLoad': True, 'KeepAlive': True, 'Umask': 0o077,
             'EnvironmentVariables': {'SAFE_PATHS': str(ctx.APP / 'data')},
             'AssociatedBundleIdentifiers': [native.BUNDLE_ID],
             'StandardOutPath': str(runtime / 'data/tun.log'), 'StandardErrorPath': str(runtime / 'data/tun.log')}
    with tempfile.TemporaryDirectory(prefix='domino-tun-plist-') as directory:
        source = Path(directory) / plist.name
        source.write_bytes(plistlib.dumps(value))
        ctx.sudo('install', '-m', '644', str(source), str(plist))
    owned(ctx.HOME)
    # Prevent the login agent competing for the same controller/proxy ports.
    domino_macos.launch('disable', domino_macos.domain() + '/' + domino_macos.LABEL)


def start(ctx):
    owned(ctx.HOME)
    plist, _ = paths(ctx.HOME)
    if not plist.is_file():
        raise DomainError(_t('macOS TUN 特权服务尚未安装。'), code='TUN_SERVICE_MISSING', exit_code=3)
    ctx.sudo('launchctl', 'enable', 'system/' + label())
    if query('print', 'system/' + label()).returncode:
        ctx.sudo('launchctl', 'bootstrap', 'system', str(plist))
    else:
        ctx.sudo('launchctl', 'kickstart', 'system/' + label())


def stop(ctx):
    owned(ctx.HOME)
    if query('print', 'system/' + label()).returncode: return
    try: ctx.sudo('launchctl', 'bootout', 'system/' + label())
    except DomainError:
        if query('print', 'system/' + label()).returncode == 0: raise
    for _ in range(300):
        if query('print', 'system/' + label()).returncode: return
        time.sleep(.1)
    raise DomainError(_t('macOS TUN 特权服务未能停止。'), code='TUN_STOP_FAILED', exit_code=5, effect='unknown')


def remove(ctx):
    import domino_macos
    owned(ctx.HOME)
    plist, runtime = paths(ctx.HOME)
    stop(ctx)
    if plist.exists(): ctx.sudo('rm', '-f', str(plist))
    if runtime.exists(): ctx.sudo('rm', '-rf', str(runtime))
    domino_macos.launch('enable', domino_macos.domain() + '/' + domino_macos.LABEL)
