# SPDX-License-Identifier: GPL-3.0-only
# Copyright (C) 2026 KJaebye
"""Owned TUN preferences and transactional service transitions; rules stay independent."""
from domino_i18n import tr as _t
import copy
import errno
import ipaddress
import json
import os
from pathlib import Path
import shutil
import socket
import stat
import subprocess
import sys
import tempfile
import time
import uuid
from domino_model import DomainError

MARKER = '# Managed by Domino TUN v1'
DROPIN = '50-domino-tun.conf'
PRIVATE = ['10.0.0.0/8', '172.16.0.0/12', '192.168.0.0/16', 'fc00::/7']
LOCAL = ['127.0.0.0/8', '169.254.0.0/16', '::1/128', 'fe80::/10']
TUN_DEVICE = Path('/dev/net/tun')


def policy_path(app):
    return Path(app) / 'tun-policy.json'


def exclusions(values):
    if not isinstance(values, list) or len(values) > 128:
        raise DomainError(_t('TUN 排除地址必须是有效的 IP 网段。'), code='INVALID_TUN_POLICY', exit_code=2)
    result = []
    try:
        for value in values:
            if not isinstance(value, str): raise ValueError()
            network = ipaddress.ip_network(value, strict=False)
            if network.prefixlen == 0: raise ValueError()
            result.append(str(network))
    except ValueError:
        raise DomainError(_t('TUN 排除地址必须是有效的 IP 网段。'), code='INVALID_TUN_POLICY', exit_code=2) from None
    return list(dict.fromkeys(result))


def read_policy(app):
    path = policy_path(app)
    if path.is_symlink():
        raise DomainError(_t('TUN 设置路径不安全。'), code='INVALID_TUN_POLICY', exit_code=3)
    try: value = json.loads(path.read_text())
    except FileNotFoundError:
        return {'version': 1, 'enabled': False, 'stack': 'mixed', 'exclude': list(PRIVATE)}
    except (OSError, ValueError):
        raise DomainError(_t('TUN 设置无效。'), code='INVALID_TUN_POLICY', exit_code=3) from None
    if (not isinstance(value, dict) or set(value) != {'version', 'enabled', 'stack', 'exclude'}
            or type(value['version']) is not int or value['version'] != 1
            or type(value['enabled']) is not bool or value['stack'] not in ['system', 'gvisor', 'mixed']):
        raise DomainError(_t('TUN 设置无效。'), code='INVALID_TUN_POLICY', exit_code=3)
    return dict(value, exclude=exclusions(value['exclude']))


def device(system=None):
    return 'utun' + str(100 + os.getuid()) if (system or sys.platform) == 'darwin' else 'domino-tun'


def dns_servers(system=None):
    """Use real upstream IPs, not a loopback stub that would recurse through TUN."""
    candidates = []
    if (system or sys.platform) == 'darwin':
        result = subprocess.run(['scutil', '--dns'], capture_output=True, text=True, timeout=5)
        for line in result.stdout.splitlines():
            if 'nameserver[' in line and ':' in line:
                candidates.append(line.split(':', 1)[1].strip())
    else:
        for path in [Path('/run/systemd/resolve/resolv.conf'), Path('/etc/resolv.conf')]:
            if path.is_file():
                for line in path.read_text().splitlines():
                    parts = line.split()
                    if len(parts) >= 2 and parts[0] == 'nameserver': candidates.append(parts[1])
    result = []
    for value in candidates:
        try:
            address = ipaddress.ip_address(value)
            if address.is_loopback or address.is_unspecified or address.is_multicast: continue
            result.append('[' + str(address) + ']' if address.version == 6 else str(address))
        except ValueError: pass
    if not result:
        raise DomainError(_t('未找到可用于 TUN 的非回环 DNS 上游；请先检查系统 DNS。'), code='TUN_DNS_UNAVAILABLE', exit_code=3)
    return list(dict.fromkeys(result))


def compose(profile, policy, *, system=None, nameservers=None):
    from domino_sources import independent_dns
    value = copy.deepcopy(profile)
    value['dns'] = independent_dns(value)
    value['tun'] = {'enable': False}
    if not policy['enabled']:
        return value
    system = system or sys.platform
    value['tun'] = {'enable': True, 'device': device(system), 'stack': policy['stack'],
                    'auto-route': True, 'auto-detect-interface': True,
                    'strict-route': False, 'dns-mode': 'disabled', 'dns-hijack': ['any:53', 'tcp://any:53'],
                    'route-exclude-address': list(dict.fromkeys(LOCAL + policy['exclude']))}
    if system == 'linux':
        value['tun'].update({'auto-redirect': False,
                             'iproute2-table-index': 20000 + os.getuid() % 10000,
                             'iproute2-rule-index': 10000 + os.getuid() % 10000})
    if value.get('ipv6') is True:
        value['tun']['inet6-address'] = ['fdfe:dcba:9876::1/126']
    value['dns']['nameserver'] = list(nameservers or dns_servers(system))
    # SNI/HTTP inspection supplements domain matching when OS-local DNS bypasses
    # the virtual interface (notably macOS LAN resolvers).
    value['sniffer'] = {'enable': True, 'sniff': {'HTTP': {'ports': [80, 8080]},
                                               'TLS': {'ports': [443, 8443]},
                                               'QUIC': {'ports': [443, 8443]}}}
    return value


def apply_preferences(app, profile, *, current=None):
    policy = read_policy(app)
    if not policy['enabled']: return profile
    dns = (current or {}).get('dns', {}).get('nameserver')
    if not dns or dns == ['system']: dns = None
    return compose(profile, policy, nameservers=dns)


def runtime_paths(app, profile, system=None):
    """The macOS root daemon keeps its writable cache outside user data."""
    if (system or sys.platform) != 'darwin': return profile
    from domino_sources import _walk_certs
    value=copy.deepcopy(profile)
    base=Path(app)/'data'
    for kind in ['proxy-providers','rule-providers']:
        for provider in value.get(kind,{}).values():
            if provider.get('path') and not Path(provider['path']).is_absolute():
                provider['path']=str(base/provider['path'])
    for node,key,path in _walk_certs(value):
        if not Path(path).is_absolute(): node[key]=str(base/path)
    return value


def interfaces():
    return {name for _, name in socket.if_nameindex()}


def routes(name):
    if sys.platform == 'linux':
        found=[]
        for family in ['-4', '-6']:
            result = subprocess.run(['ip', '-j', family, 'route', 'show', 'table', 'all', 'dev', name],
                                    capture_output=True, text=True, timeout=5)
            if result.returncode == 0: found.extend(json.loads(result.stdout))
        return found
    result = subprocess.run(['netstat', '-rn'], capture_output=True, text=True, timeout=5)
    if result.returncode:
        raise DomainError(_t('无法读回 TUN 路由状态。'), code='TUN_READBACK_FAILED', exit_code=5)
    return [line.split() for line in result.stdout.splitlines() if name in line.split()]


def linux_rules():
    found=[]
    for family in ['-4', '-6']:
        result = subprocess.run(['ip', '-j', family, 'rule', 'show'], capture_output=True, text=True, timeout=5)
        if result.returncode:
            raise DomainError(_t('无法读回 TUN 路由状态。'), code='TUN_READBACK_FAILED', exit_code=5)
        start=10000 + os.getuid() % 10000
        found.extend(item for item in json.loads(result.stdout)
                     if str(item.get('table')) == str(20000 + os.getuid() % 10000)
                     or start <= item.get('priority',-1) <= start+20)
    return found


def linux_table_used():
    for family in ['-4','-6']:
        result=subprocess.run(['ip','-j','-N',family,'route','show','table','all'],capture_output=True,text=True,timeout=5)
        if result.returncode:
            raise DomainError(_t('无法读回 TUN 路由状态。'),code='TUN_READBACK_FAILED',exit_code=5)
        if any(str(route.get('table'))==str(20000+os.getuid()%10000) for route in json.loads(result.stdout)):
            return True
    return False


def verify(ctx, enabled):
    name = device()
    for attempt in range(30):
        present = name in interfaces()
        observed = routes(name) if present or not enabled else []
        if enabled:
            try:
                live = json.loads(ctx.controller(ctx.APP / 'data', '/configs', timeout=1))
                if live.get('tun', {}).get('enable') is True and live['tun'].get('dns-mode') != 'disabled':
                    raise DomainError(_t('当前内核不支持确认 TUN 的 dns-mode=disabled，请先更新 Mihomo。'),
                                      code='TUN_CORE_UNSUPPORTED', exit_code=3, effect='unknown')
                confirmed = live.get('tun', {}).get('enable') is True and live['tun'].get('dns-mode') == 'disabled'
            except DomainError as error:
                if error.code == 'TUN_CORE_UNSUPPORTED': raise
                confirmed = False
            except (OSError, ValueError): confirmed = False
            if present and observed and confirmed: return
        elif not present and not observed and (sys.platform != 'linux' or not linux_rules()):
            return
        if attempt < 29: time.sleep(.1)
    raise DomainError(_t('TUN 网卡或路由读回不一致，请检查服务日志。'),
                      code='TUN_READBACK_FAILED', exit_code=5, effect='unknown')


def dropin(ctx):
    _, service = ctx.current_installation()
    return service.parent / (service.name + '.d') / DROPIN


def linux_privileges(ctx, enabled):
    path = dropin(ctx)
    if path.is_symlink() or path.parent.is_symlink() or (path.exists() and not path.read_text().startswith(MARKER + '\n')):
        raise DomainError(_t('同名 TUN 服务设置不属于 Domino，未覆盖。'), code='TUN_SERVICE_CONFLICT', exit_code=3)
    if enabled:
        with tempfile.TemporaryDirectory(prefix='domino-tun-unit-') as directory:
            source = Path(directory) / DROPIN
            source.write_text(MARKER + '\n[Service]\nAmbientCapabilities=CAP_NET_ADMIN CAP_NET_RAW\n'
                              'Environment=DBUS_SYSTEM_BUS_ADDRESS=unix:path=/nonexistent-domino-tun-bus\n'
                              'CapabilityBoundingSet=CAP_NET_ADMIN CAP_NET_RAW\n')
            ctx.sudo('install', '-d', '-m', '755', str(path.parent))
            ctx.sudo('install', '-m', '644', str(source), str(path))
    elif path.exists():
        ctx.sudo('rm', '-f', str(path))
    ctx.sudo('systemctl', 'daemon-reload')


def require_supported(ctx):
    app, service = ctx.current_installation()
    if app != ctx.APP or sys.platform not in ['linux', 'darwin']:
        raise DomainError(_t('TUN 仅支持当前 Domino 的 macOS/Linux 安装。'), code='TUN_UNSUPPORTED', exit_code=3)
    if not (app / 'data/config.json').is_file() or not (app / 'mihomo').is_file():
        raise DomainError(_t('请先安装 Domino 运行环境，再设置 TUN。'), code='NOT_INSTALLED', exit_code=3)
    if sys.platform == 'linux':
        ctx.owned_service()
        if not service.is_file() or not TUN_DEVICE.exists() or not stat.S_ISCHR(TUN_DEVICE.stat().st_mode) or not shutil.which('ip'):
            raise DomainError(_t('TUN 需要受管理的 systemd 服务和 /dev/net/tun。'), code='TUN_UNSUPPORTED', exit_code=3)
    else:
        import domino_macos
        domino_macos.owned(ctx)
        import domino_tun_macos
        domino_tun_macos.owned(ctx.HOME)
        domino_tun_macos.check_source(ctx)


def authorize(ctx, batch):
    ctx.run(['sudo', *(['-n'] if batch else []), '-v'])


def stop_engine(ctx, policy):
    if sys.platform == 'darwin':
        if policy['enabled']:
            from domino_tun_macos import stop
            stop(ctx)
        else:
            import domino_macos
            domino_macos.stop(ctx.HOME)
    else:
        _, service = ctx.current_installation()
        ctx.sudo('systemctl', 'stop', service.name)
    if policy['enabled']: verify(ctx, False)


def prepare_engine(ctx, policy):
    if sys.platform == 'darwin':
        import domino_tun_macos
        if policy['enabled']: domino_tun_macos.install(ctx)
        else: domino_tun_macos.remove(ctx)
    else:
        linux_privileges(ctx, policy['enabled'])


def wait_user_ports(ctx, timeout=90):
    """Darwin can retain root-owned TCP endpoints after the root core exits.

    An unprivileged bind, unlike a connect/listener check, also detects the
    cross-UID TIME_WAIT/FIN_WAIT restriction. Do not change ports or sysctls.
    """
    profile = json.loads((ctx.APP / 'data/config.json').read_text())
    ports = [profile['mixed-port'], int(profile['external-controller'].rsplit(':', 1)[1])]
    deadline = time.monotonic() + timeout
    while True:
        probes = []
        try:
            for port in ports:
                probe = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
                probes.append(probe)
                probe.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
                probe.bind(('127.0.0.1', port))
            return
        except OSError as error:
            if error.errno != errno.EADDRINUSE:
                raise
            if time.monotonic() >= deadline:
                raise DomainError(_t('macOS 尚未释放原代理端口，无法恢复普通用户服务。'),
                                  code='TUN_PORT_HANDOFF_TIMEOUT', exit_code=7) from None
        finally:
            for probe in probes:
                probe.close()
        time.sleep(.2)


def start_engine(ctx, policy):
    if sys.platform == 'darwin':
        if policy['enabled']:
            from domino_tun_macos import start
            start(ctx)
        else:
            import domino_macos
            wait_user_ports(ctx)
            domino_macos.launch('enable', domino_macos.domain() + '/' + domino_macos.LABEL)
            domino_macos.start(ctx.HOME)
    else:
        _, service = ctx.current_installation()
        ctx.sudo('systemctl', 'start', service.name)
    if policy['enabled']: verify(ctx, True)
    else:
        for attempt in range(30):
            try:
                ctx.controller(ctx.APP / 'data', '/version', timeout=1)
                return
            except (OSError, DomainError):
                if attempt == 29: raise
                time.sleep(.1)


def set_enabled(ctx, enabled, *, stack=None, exclude=None, batch=False, render=True):
    require_supported(ctx)
    old = read_policy(ctx.APP)
    new = dict(old, enabled=enabled)
    if stack is not None: new['stack'] = stack
    if exclude is not None: new['exclude'] = exclusions(exclude)
    if new['stack'] not in ['system', 'gvisor', 'mixed']:
        raise DomainError(_t('TUN 协议栈无效。'), code='INVALID_ARGUMENT', exit_code=2)
    if new == old:
        return status(ctx, render=render)
    if enabled and device() in interfaces() and not old['enabled']:
        raise DomainError(_t('TUN 网卡名称已被其他服务使用，未修改。'), code='TUN_DEVICE_CONFLICT', exit_code=6)
    if enabled and not old['enabled'] and sys.platform == 'linux' and (linux_rules() or linux_table_used()):
        raise DomainError(_t('TUN 路由表编号已被其他服务使用，未修改。'), code='TUN_DEVICE_CONFLICT', exit_code=6)
    path = ctx.APP / 'data/config.json'
    mode = stat.S_IMODE(path.stat().st_mode)
    before, before_policy = path.read_bytes(), policy_path(ctx.APP).read_bytes() if policy_path(ctx.APP).exists() else None
    profile = json.loads(before)
    candidate = runtime_paths(ctx.APP, compose(profile, new))
    if old['enabled'] and not enabled: candidate.pop('sniffer', None)
    # Validate before changing either service or privileges.
    with tempfile.TemporaryDirectory(prefix='.tun-check-', dir=path.parent) as directory:
        check = Path(directory) / 'config.json'
        ctx.write_private(check, json.dumps(candidate, ensure_ascii=False))
        ctx.run([str(ctx.APP / 'mihomo'), '-t', '-d', str(path.parent), '-f', str(check)],
                capture_output=True, text=True, timeout=60)
    authorize(ctx, batch)
    active = ctx.systemctl('is-active')
    backup = ctx.BACKUPS / ('tun-' + uuid.uuid4().hex)
    ctx.write_private(backup / 'config.json', before)
    if before_policy is not None: ctx.write_private(backup / 'tun-policy.json', before_policy)
    selections = {}
    if active:
        live = json.loads(ctx.controller(path.parent, '/proxies'))['proxies']
        selections = {name: item['now'] for name, item in live.items()
                      if str(item.get('type', '')).lower() in ['selector', 'select'] and item.get('now')}
    changed = False
    try:
        changed = True
        if active: stop_engine(ctx, old)
        prepare_engine(ctx, new)
        ctx.write_private(path, json.dumps(candidate, ensure_ascii=False))
        path.chmod(mode)
        ctx.write_private(policy_path(ctx.APP), json.dumps(new))
        if active:
            start_engine(ctx, new)
            restore_selections(ctx, selections)
    except BaseException as failure:
        if not changed:
            raise
        try:
            stop_engine(ctx, new)
            ctx.write_private(path, before)
            path.chmod(mode)
            if before_policy is None: policy_path(ctx.APP).unlink(missing_ok=True)
            else: ctx.write_private(policy_path(ctx.APP), before_policy)
            prepare_engine(ctx, old)
            if active:
                start_engine(ctx, old)
                restore_selections(ctx, selections)
        except BaseException:
            try: ctx.system_proxy('off', non_interactive=True, render=False)
            except BaseException: pass
            raise DomainError(_t('TUN 恢复未完成；备份：{0}', str(backup)), code='RECOVERY_INCOMPLETE',
                              exit_code=9, effect='unknown') from None
        if isinstance(failure, KeyboardInterrupt):
            failure.domino_effect = 'rolled_back'
            raise
        raise DomainError(_t('TUN 未应用，已恢复原状态；备份：{0}', str(backup)), code='APPLY_ROLLED_BACK',
                          exit_code=8, effect='rolled_back') from None
    return status(ctx, render=render)


def restore_selections(ctx, selections):
    from urllib.parse import quote
    for name, selected in selections.items():
        value = json.loads(ctx.controller(ctx.APP / 'data', '/proxies/' + quote(name, safe='')))
        if selected in value.get('all', []):
            ctx.controller(ctx.APP / 'data', '/proxies/' + quote(name, safe=''), {'name': selected})
            if json.loads(ctx.controller(ctx.APP / 'data', '/proxies/' + quote(name, safe=''))).get('now') != selected:
                raise DomainError(_t('TUN 切换后节点选择读回不一致。'), code='TUN_READBACK_FAILED', effect='unknown')


def status(ctx, *, render=True):
    policy = read_policy(ctx.APP)
    present = device() in interfaces()
    value = dict(policy, supported=sys.platform in ['linux', 'darwin'], device=device(),
                 interface_present=present, route_count=len(routes(device())) if present else 0)
    value['ready'] = policy['enabled'] and present and value['route_count'] > 0
    if render:
        ctx.human_header('TUN', _t('已开启') if policy['enabled'] else _t('已关闭'), '32' if policy['enabled'] else '31')
        ctx.human_row(_t('实际接入'), _t('网卡和路由已就绪') if value['ready'] else _t('未就绪或服务已停止'))
        if getattr(ctx, 'OUTPUT_VERBOSE', False):
            ctx.human_row(_t('网卡'), value['device'])
            ctx.human_row(_t('协议栈'), policy['stack'])
            ctx.human_row(_t('排除地址'), ', '.join(LOCAL + policy['exclude']), wrap=True)
    return value


def service_action(ctx, action, *, batch=False, lines=100, follow=False):
    policy = read_policy(ctx.APP)
    if not policy['enabled']: return False
    if action == 'logs' and not 1 <= lines <= 10000:
        raise DomainError(_t('日志行数必须在 1–10000 之间。'), code='INVALID_ARGUMENT', exit_code=2)
    if action in ['start', 'restart']: require_supported(ctx)
    authorize(ctx, batch)
    if action == 'logs':
        if sys.platform == 'darwin':
            from domino_tun_macos import paths
            command = ['tail', '-n', str(lines), *(['-f'] if follow else []), str(paths(ctx.HOME)[1] / 'data/tun.log')]
        else:
            command = ['journalctl', '-u', ctx.current_installation()[1].name, '-n', str(lines), '--no-pager', *(['-f'] if follow else [])]
        ctx.run(['sudo', '-n', *command])
        return True
    if action == 'stop':
        ctx.system_proxy('off', non_interactive=batch, render=False)
        stop_engine(ctx, policy)
    else:
        if action == 'restart' or ctx.systemctl('is-active'): stop_engine(ctx, policy)
        candidate = runtime_paths(ctx.APP, compose(json.loads((ctx.APP / 'data/config.json').read_text()), policy))
        ctx.write_private(ctx.APP / 'data/config.json', json.dumps(candidate, ensure_ascii=False))
        prepare_engine(ctx, policy)
        start_engine(ctx, policy)
        try: ctx.system_proxy('on', non_interactive=batch, render=False)
        except DomainError as error:
            raise DomainError(_t('TUN 已启动，但系统代理接通失败：{0}', str(error)),
                              code=error.code, exit_code=error.exit_code, effect='unknown') from None
    ctx.human_header(_t('运行状态'), _t('● 已关闭') if action == 'stop' else _t('● 已开启'))
    ctx.human_row('TUN', _t('网卡和路由已撤销') if action == 'stop' else _t('网卡和路由已就绪'))
    return True


def require_off(ctx):
    if read_policy(ctx.APP)['enabled']:
        raise DomainError(_t('请先运行 domino tun off，再重新安装或回滚运行环境。'), code='TUN_ACTIVE', exit_code=3)


def cleanup(ctx):
    """Uninstall only the known per-user privileged resources."""
    policy = read_policy(ctx.APP)
    if sys.platform == 'darwin':
        import domino_tun_macos
        plist, runtime = domino_tun_macos.paths(ctx.HOME)
        if not policy['enabled'] and not plist.exists() and not runtime.exists(): return
    elif not policy['enabled'] and not dropin(ctx).exists(): return
    stop_engine(ctx, dict(policy, enabled=True))
    prepare_engine(ctx, dict(policy, enabled=False))


def has_privileges(ctx):
    if sys.platform == 'darwin':
        from domino_tun_macos import paths
        plist, runtime = paths(ctx.HOME)
        return plist.exists() or runtime.exists()
    return dropin(ctx).exists()
