# SPDX-License-Identifier: GPL-3.0-only
# Copyright (C) 2026 KJaebye
"""Public stable-release checks and upgrades through the original package manager."""
from domino_i18n import tr as _t
import fcntl
import importlib.metadata
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys

from domino_model import DomainError

RELEASE_API = 'https://api.github.com/repos/KJaebye/domino/releases/latest'
RELEASES = 'https://github.com/KJaebye/domino/releases'


class UpgradeError(DomainError):
    pass


def version_key(value):
    if not isinstance(value, str) or not re.fullmatch(r'(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)', value):
        raise UpgradeError(_t('正式版本信息无效。'), code='INVALID_RELEASE', exit_code=3)
    return tuple(map(int, value.split('.')))


def check_latest(current):
    # No GitHub credentials, subscription data, user config, or service probes.
    command = ['curl', '--disable', '--fail', '--silent', '--show-error',
               '--proto', '=https', '--connect-timeout', '1', '--max-time', '2',
               '--max-filesize', '1048576', '--user-agent', 'Domino/' + current,
               '--header', 'Accept: application/vnd.github+json', RELEASE_API]
    try:
        result = subprocess.run(command, capture_output=True, text=True, timeout=3)
        if result.returncode or len(result.stdout) > 1048576:
            raise ValueError()
        release = json.loads(result.stdout)
        tag = release['tag_name']
        if release.get('draft') is not False or release.get('prerelease') is not False:
            raise ValueError()
        latest = tag[1:] if isinstance(tag, str) and tag.startswith('v') else tag
        newer = version_key(latest) > version_key(current)
    except (OSError, ValueError, KeyError, TypeError, AttributeError, subprocess.TimeoutExpired):
        raise UpgradeError(_t('暂时无法检查新版本，请稍后运行 domino upgrade check。'),
                           code='UPDATE_CHECK_UNAVAILABLE', exit_code=5, retryable=True) from None
    return {'current': current, 'latest': latest, 'update_available': newer,
            'download_url': RELEASES + '/tag/v' + latest}


def policy_path():
    return Path.home() / '.config/domino/upgrade.json'


def read_policy():
    path = policy_path()
    if any(parent.is_symlink() for parent in [path, path.parent, path.parent.parent]):
        raise UpgradeError(_t('软件升级设置无效。'), code='INVALID_UPGRADE_POLICY', exit_code=3)
    try:
        value = json.loads(path.read_text())
    except FileNotFoundError:
        return {'version': 1, 'auto': False}
    except (OSError, ValueError):
        raise UpgradeError(_t('软件升级设置无效。'), code='INVALID_UPGRADE_POLICY', exit_code=3) from None
    if (not isinstance(value, dict) or set(value) != {'version', 'auto'}
            or type(value['version']) is not int or value['version'] != 1
            or type(value['auto']) is not bool):
        raise UpgradeError(_t('软件升级设置无效。'), code='INVALID_UPGRADE_POLICY', exit_code=3)
    return value


def installation():
    """Only known package ownership can authorize choosing an installer."""
    import domino_cli
    module = Path(domino_cli.__file__).resolve()
    if module.is_relative_to(Path('/usr/lib/domino/cli')) and shutil.which('dpkg-query'):
        try:
            result = subprocess.run(['dpkg-query', '-S', str(module)], capture_output=True, text=True, timeout=3)
        except (OSError, subprocess.TimeoutExpired):
            return None
        if result.returncode == 0 and any(line.startswith('domino-proxy: ') for line in result.stdout.splitlines()):
            return 'apt'
    if any(module.is_relative_to(Path(root)) for root in ['/opt/homebrew/Cellar/domino', '/usr/local/Cellar/domino']):
        if shutil.which('brew'):
            return 'brew'
    root = Path(sys.prefix).resolve()
    if (root / 'pyvenv.cfg').is_file() and module.is_relative_to(root):
        try:
            distribution = importlib.metadata.distribution('domino-proxy')
            direct = json.loads(distribution.read_text('direct_url.json') or '{}')
            if not direct.get('dir_info', {}).get('editable'):
                return 'pip'
        except (importlib.metadata.PackageNotFoundError, ValueError, AttributeError):
            pass
    return None


def upgrade(release, *, automatic=False):
    if not release['update_available']:
        return release
    # Serialize repeated startup checks in different terminals.
    lock = Path.home() / '.local/state/domino/upgrade.lock'
    if any(path.is_symlink() for path in [lock, *list(lock.parents)[:4]]):
        raise UpgradeError(_t('软件升级锁路径无效。'), code='UPGRADE_UNSUPPORTED', exit_code=3)
    lock.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    with os.fdopen(os.open(lock, os.O_CREAT | os.O_RDWR | getattr(os, 'O_NOFOLLOW', 0), 0o600), 'a') as handle:
        try:
            fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise UpgradeError(_t('已有软件升级正在进行，请稍后重试。'), code='UPGRADE_BUSY', exit_code=6) from None
        return _upgrade(release, automatic=automatic)


def _upgrade(release, *, automatic=False):
    latest = release['latest']
    version_key(latest)
    kind = installation()
    if kind is None:
        raise UpgradeError(_t('当前为源码或未知安装方式，请使用原安装方式升级；下载：{0}', release['download_url']),
                           code='UPGRADE_UNSUPPORTED', exit_code=3)
    launcher = Path(sys.argv[0]).absolute() if '/' in sys.argv[0] else Path(shutil.which(sys.argv[0]) or '')
    if not launcher.is_file():
        raise UpgradeError(_t('无法确认当前 Domino 命令入口，未升级。'), code='UPGRADE_UNSUPPORTED', exit_code=3)
    try:
        before = subprocess.run([str(launcher), '--version'], capture_output=True, text=True, timeout=10)
        if before.returncode:
            raise ValueError()
        if version_key(before.stdout.strip()) >= version_key(latest):
            result = dict(release, current=before.stdout.strip(), update_available=False)
            describe(result)
            return result
    except (OSError, ValueError, UpgradeError, subprocess.TimeoutExpired):
        raise UpgradeError(_t('无法确认当前 Domino 命令入口，未升级。'), code='UPGRADE_UNSUPPORTED', exit_code=3) from None
    if kind == 'pip':
        commands = [[sys.executable, '-m', 'pip', 'install', '--disable-pip-version-check',
                     *(['--no-input'] if automatic else []), '--upgrade', 'domino-proxy==' + latest]]
    elif kind == 'brew':
        commands = [['brew', 'upgrade', 'KJaebye/tap/domino']]
    else:
        if os.geteuid() != 0 and not automatic:
            # Let sudo show its own TTY prompt; package-manager logs below are
            # captured because private repository credentials can appear there.
            try:
                authenticated = subprocess.run(['sudo', '-v'], timeout=60)
                if authenticated.returncode:
                    raise OSError()
            except (OSError, subprocess.TimeoutExpired):
                raise UpgradeError(_t('未取得软件升级所需的管理员权限。'), code='UPGRADE_AUTH_REQUIRED', exit_code=4) from None
        prefix = [] if os.geteuid() == 0 else ['sudo', '-n']
        commands = [[*prefix, 'apt-get', 'update'],
                    [*prefix, 'apt-get', 'install', '--yes', '--only-upgrade', 'domino-proxy=' + latest]]
    from install_domino import human_header
    human_header(_t('软件升级'), _t('正在升级：{0} → {1}', release['current'], latest))
    for command in commands:
        try:
            result = subprocess.run(command, stdin=subprocess.DEVNULL if automatic else None,
                                    capture_output=True, text=True, timeout=600)
        except (OSError, subprocess.TimeoutExpired):
            raise UpgradeError(_t('软件升级未完成，请通过原包管理器检查安装状态。'), code='UPGRADE_FAILED', exit_code=5, effect='unknown') from None
        if result.returncode:
            # Package-manager output can contain private index credentials.
            raise UpgradeError(_t('软件升级失败，请通过原包管理器检查；退出码 {0}。', result.returncode),
                               code='UPGRADE_FAILED', exit_code=5, effect='unknown')
    try:
        actual = subprocess.run([str(launcher), '--version'], capture_output=True, text=True, timeout=10)
    except (OSError, subprocess.TimeoutExpired):
        actual = None
    try:
        verified = actual is not None and actual.returncode == 0 and version_key(actual.stdout.strip()) >= version_key(latest)
    except UpgradeError:
        verified = False
    if not verified:
        raise UpgradeError(_t('升级命令已执行，但尚未核验到目标版本 {0}。', latest), code='UPGRADE_READBACK_FAILED', exit_code=5, effect='unknown')
    human_header(_t('软件升级'), _t('已升级至 {0}；下次运行生效。', actual.stdout.strip()))
    return dict(release, current=actual.stdout.strip(), update_available=False)


def describe(release):
    from install_domino import human_row
    if release['update_available']:
        human_row(_t('软件更新'), _t('发现新版本 {0}（当前 {1}）；运行 domino upgrade 下载升级。',
                                   release['latest'], release['current']), wrap=True)
        human_row(_t('下载'), release['download_url'], wrap=True)
    else:
        human_row(_t('软件更新'), _t('当前 {0}；最新正式版 {1}，无需升级。', release['current'], release['latest']), wrap=True)


def startup(current):
    if os.environ.get('DOMINO_NO_UPDATE_CHECK') == '1':
        return
    from install_domino import human_row
    try:
        release = check_latest(current)
        if release['update_available']:
            print()
            describe(release)
            if read_policy()['auto']:
                upgrade(release, automatic=True)
    except (UpgradeError, OSError, subprocess.TimeoutExpired) as error:
        print()
        human_row(_t('软件更新'), str(error) if isinstance(error, UpgradeError) else
                  _t('暂时无法检查新版本，请稍后运行 domino upgrade check。'), wrap=True)


def run(args, current):
    from install_domino import human_header, write_private
    action = args.action or 'install'
    if args.auto_action is not None and action != 'auto':
        raise UpgradeError(_t('on/off/status 需用于 domino upgrade auto。'), code='INVALID_ARGUMENT', exit_code=2)
    if action == 'auto':
        policy = read_policy()
        if args.auto_action in ('on', 'off'):
            policy['auto'] = args.auto_action == 'on'
            write_private(policy_path(), json.dumps(policy))
        human_header(_t('自动升级'), _t('已开启：运行 domino 时检查并自动升级。') if policy['auto'] else
                     _t('已关闭：运行 domino 时仅检查并提示。'))
        return
    release = check_latest(current)
    if action == 'check' or not release['update_available']:
        human_header(_t('软件版本'))
        describe(release)
    else:
        upgrade(release)
