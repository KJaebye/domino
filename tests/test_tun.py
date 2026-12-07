"""TUN transitions use private fixtures; no host service, routing or DNS changes."""
import copy
import errno
import json
import os
from pathlib import Path
import plistlib
import shutil
from types import SimpleNamespace
import tempfile
import unittest
from unittest.mock import Mock, patch

import domino_cli as cli
import domino_completion as completion
import domino_tun as tun
import domino_tun_macos as mac
import domino_macos as launch
import domino_macos_app as native
import install_domino as control
from domino_model import DomainError


class TunTests(unittest.TestCase):
    def setUp(self):
        temp=tempfile.TemporaryDirectory(prefix='domino-tun-')
        self.addCleanup(temp.cleanup)
        self.root=Path(temp.name)
        self.app=self.root/'home/.local/share/domino'
        (self.app/'data').mkdir(parents=True)
        (self.app/'mihomo').touch()
        self.service=self.root/'etc/systemd/system/domino.service'
        self.service.parent.mkdir(parents=True)
        self.service.write_text(control.MARKER+'\n[Service]\nUser=fixture\nNoNewPrivileges=true\n')
        self.profile={'mixed-port':17897,'external-controller':'127.0.0.1:19091','secret':'FIXTURE',
            'mode':'rule','rules':['DOMAIN-SUFFIX,corp.example,DIRECT','MATCH,Fixture'],
            'proxies':[{'name':'Fixture','type':'socks5','server':'192.0.2.1','port':1080}],
            'tun':{'enable':False},'dns':{'enable':True,'nameserver':['system']}}
        (self.app/'data/config.json').write_text(json.dumps(self.profile))
        self.ctx=SimpleNamespace(APP=self.app,HOME=self.root/'home',BACKUPS=self.root/'backups',
            current_installation=lambda:(self.app,self.service),write_private=control.write_private,
            run=Mock(),sudo=Mock(),owned_service=Mock(),systemctl=Mock(return_value=True),
            controller=Mock(return_value=b'{"proxies":{}}'),system_proxy=Mock(),
            human_header=Mock(),human_row=Mock())

    def policy(self, enabled):
        value=tun.read_policy(self.app)
        value['enabled']=enabled
        control.write_private(tun.policy_path(self.app),json.dumps(value))
        return value

    def test_tun_preserves_rules_providers_nodes_and_mode_on_both_platforms(self):
        before=copy.deepcopy(self.profile)
        for system in ['linux','darwin']:
            with self.subTest(system=system):
                result=tun.compose(before,self.policy(True),system=system,nameservers=['192.168.1.1'])
                for key in ['rules','mode','proxies','mixed-port','secret']:
                    self.assertEqual(result[key],before[key])
                self.assertTrue(result['tun']['enable'])
                self.assertTrue(result['tun']['auto-route'])
                self.assertIn('127.0.0.0/8',result['tun']['route-exclude-address'])
                self.assertIn('10.0.0.0/8',result['tun']['route-exclude-address'])
                self.assertEqual(result['dns']['nameserver'],['192.168.1.1'])
        self.assertEqual(before,self.profile)

    def test_subscription_candidate_gets_local_policy_without_changing_cache(self):
        self.policy(True)
        cache=copy.deepcopy(self.profile)
        current=dict(cache,dns={'nameserver':['192.168.1.1']})
        result=tun.apply_preferences(self.app,cache,current=current)
        self.assertTrue(result['tun']['enable'])
        self.assertFalse(cache['tun']['enable'])
        self.assertEqual(result['rules'],cache['rules'])
        self.assertEqual(result['dns']['nameserver'],['192.168.1.1'])

    def test_invalid_policies_and_exclusions_are_rejected(self):
        self.assertFalse(tun.read_policy(self.app)['enabled'])
        for value in ['{','[]','{"version":true,"enabled":true,"stack":"mixed","exclude":[]}',
                      '{"version":1,"enabled":"yes","stack":"mixed","exclude":[]}']:
            tun.policy_path(self.app).write_text(value)
            with self.assertRaises(DomainError):tun.read_policy(self.app)
        for addresses in [['bad'],['0.0.0.0/0'],['::/0'],[None]]:
            with self.assertRaises(DomainError):tun.exclusions(addresses)
        self.assertEqual(tun.exclusions(['192.168.1.2/24','192.168.1.0/24']),['192.168.1.0/24'])

    def test_mac_root_cache_uses_absolute_resources_from_private_user_data(self):
        profile=dict(self.profile,**{'proxy-providers':{'Fixture':{'path':'providers/nodes.yaml'}},
            'rule-providers':{'rules':{'path':'rules/list.yaml'}}})
        profile['proxies']=[dict(self.profile['proxies'][0],certificate='certs/server.pem')]
        result=tun.runtime_paths(self.app,profile,system='darwin')
        self.assertEqual(result['proxy-providers']['Fixture']['path'],str(self.app/'data/providers/nodes.yaml'))
        self.assertEqual(result['rule-providers']['rules']['path'],str(self.app/'data/rules/list.yaml'))
        self.assertEqual(result['proxies'][0]['certificate'],str(self.app/'data/certs/server.pem'))
        self.assertEqual(profile['proxies'][0]['certificate'],'certs/server.pem')

    def test_mac_dns_preserves_ipv6_interface_scope_and_ignores_loopback_stubs(self):
        response=SimpleNamespace(returncode=0,stdout='nameserver[0] : ::1\nnameserver[1] : fe80::1%en0\nnameserver[2] : 192.168.1.1\n')
        with patch.object(tun.subprocess,'run',return_value=response):
            self.assertEqual(tun.dns_servers('darwin'),['[fe80::1%en0]','192.168.1.1'])

    def transitions(self, *, start_error=None):
        patches=[patch.object(tun,'require_supported'),patch.object(tun,'interfaces',return_value=set()),
                 patch.object(tun,'linux_rules',return_value=[]),patch.object(tun,'linux_table_used',return_value=False),
                 patch.object(tun,'dns_servers',return_value=['192.168.1.1']),
                 patch.object(tun,'stop_engine'),patch.object(tun,'prepare_engine'),
                 patch.object(tun,'start_engine',side_effect=start_error)]
        values=[]
        for p in patches:
            values.append(p.start())
            self.addCleanup(p.stop)
        return values[-3:]

    def test_enable_disable_restores_proxy_mode_and_never_changes_desktop_or_shell_policy(self):
        stop,prepare,start=self.transitions()
        self.ctx.systemctl.return_value=True
        result=tun.set_enabled(self.ctx,True,render=False)
        self.assertTrue(result['enabled'])
        self.assertEqual(json.loads((self.app/'data/config.json').read_text())['rules'],self.profile['rules'])
        self.assertEqual(tun.policy_path(self.app).stat().st_mode & 0o777,0o600)
        self.assertFalse((self.app/'shell-policy.json').exists())
        self.ctx.system_proxy.assert_not_called()
        tun.set_enabled(self.ctx,False,render=False)
        actual=json.loads((self.app/'data/config.json').read_text())
        self.assertFalse(actual['tun']['enable'])
        self.assertEqual(actual['mode'],'rule')
        self.assertEqual(stop.call_count,2)
        self.assertEqual(start.call_count,2)

    def test_stopped_service_is_not_started_when_saving_tun_preference(self):
        stop,prepare,start=self.transitions()
        self.ctx.systemctl.return_value=False
        tun.set_enabled(self.ctx,True,render=False)
        stop.assert_not_called()
        start.assert_not_called()
        prepare.assert_called_once()

    def test_validation_fails_before_stopping_service_or_changing_files(self):
        stop,prepare,start=self.transitions()
        self.ctx.run.side_effect=DomainError('invalid fixture')
        before=(self.app/'data/config.json').read_bytes()
        with self.assertRaises(DomainError):tun.set_enabled(self.ctx,True,render=False)
        self.assertEqual((self.app/'data/config.json').read_bytes(),before)
        self.assertFalse(tun.policy_path(self.app).exists())
        stop.assert_not_called()
        prepare.assert_not_called()

    def test_failed_start_restores_original_config_policy_and_service(self):
        stop,prepare,start=self.transitions(start_error=[DomainError('startup failed'),None])
        before=(self.app/'data/config.json').read_bytes()
        with self.assertRaises(DomainError) as error:tun.set_enabled(self.ctx,True,render=False)
        self.assertEqual(error.exception.effect,'rolled_back')
        self.assertEqual((self.app/'data/config.json').read_bytes(),before)
        self.assertFalse(tun.policy_path(self.app).exists())
        self.assertFalse(start.call_args.args[1]['enabled'])

    def test_incomplete_recovery_does_not_report_success_and_releases_desktop_proxy(self):
        self.transitions(start_error=DomainError('failed'))
        with self.assertRaises(DomainError) as error:tun.set_enabled(self.ctx,True,render=False)
        self.assertEqual(error.exception.code,'RECOVERY_INCOMPLETE')
        self.assertEqual(error.exception.effect,'unknown')
        self.ctx.system_proxy.assert_called_once_with('off',non_interactive=True,render=False)

    def test_linux_capabilities_are_owned_dropin_and_removed_without_rewriting_service(self):
        def sudo(*args):
            if args[0]=='install' and args[1]=='-d':Path(args[-1]).mkdir(parents=True,exist_ok=True)
            elif args[0]=='install':shutil.copyfile(args[-2],args[-1])
            elif args[0]=='rm':Path(args[-1]).unlink()
        self.ctx.sudo.side_effect=sudo
        before=self.service.read_bytes()
        tun.linux_privileges(self.ctx,True)
        text=tun.dropin(self.ctx).read_text()
        self.assertIn('AmbientCapabilities=CAP_NET_ADMIN CAP_NET_RAW',text)
        self.assertNotIn('User=root',text)
        self.assertEqual(self.service.read_bytes(),before)
        tun.linux_privileges(self.ctx,False)
        self.assertFalse(tun.dropin(self.ctx).exists())
        tun.dropin(self.ctx).write_text('# owned by someone else')
        with self.assertRaises(DomainError):tun.linux_privileges(self.ctx,True)
        self.assertEqual(tun.dropin(self.ctx).read_text(),'# owned by someone else')

    def test_stop_requires_interface_routes_and_policy_rules_to_be_removed(self):
        with patch.object(tun.sys,'platform','linux'),patch.object(tun,'interfaces',return_value=set()), \
                patch.object(tun,'routes',return_value=[]),patch.object(tun,'linux_rules',return_value=[{'table':21000}]), \
                patch.object(tun.time,'sleep'):
            with self.assertRaises(DomainError) as error:tun.verify(self.ctx,False)
        self.assertEqual(error.exception.effect,'unknown')
        self.ctx.sudo.assert_not_called()

    def test_node_selection_is_read_back_after_switching_service_identity(self):
        self.ctx.controller.side_effect=[b'{"all":["A","B"],"now":"A"}',b'{}',b'{"now":"B"}']
        tun.restore_selections(self.ctx,{'group name':'B'})
        self.assertIn('/proxies/group%20name',self.ctx.controller.call_args.args)
        self.ctx.controller.side_effect=[b'{"all":["A","B"]}',b'{}',b'{"now":"A"}']
        with self.assertRaises(DomainError):tun.restore_selections(self.ctx,{'group name':'B'})

    def test_agent_preview_contains_network_privileges_and_never_prompts_or_writes(self):
        from domino_service import Application
        with patch.object(tun,'require_supported'):
            plan=Application(self.ctx).plan('tun.on',{'stack':'gvisor','exclude':['10.1.0.0/16']})
        self.assertTrue(plan['requires_sudo'])
        self.assertTrue(plan['would_change'])
        self.assertFalse(tun.policy_path(self.app).exists())
        self.ctx.run.assert_not_called()
        self.ctx.sudo.assert_not_called()

    def test_ready_tun_does_not_request_desktop_or_shell_proxy_activation(self):
        state={'installed':True,'active':True,'healthy':True,'controller_reachable':True,'exit_checked':True,
               'tun':{'enabled':True,'ready':True,'interface_present':True,'route_count':1},
               'system_proxy':{'routing':'off'}}
        with patch.dict(os.environ,DOMINO_LANG='zh'):
            text=control.status_text(state,state['system_proxy'],color=False)
        self.assertNotIn('接通系统代理',text)
        self.assertNotIn('系统代理未接通',text)
        self.assertEqual(control.recommended_action(state),'domino status')

    def test_parser_completion_and_remote_target_keep_rule_mode_separate(self):
        for words,expected in [(['tun'],'status'),(['tun','on'],'on'),(['user@host','tun','off'],'off')]:
            args=cli.build_parser().parse_args(words)
            self.assertEqual(args.tun_action,expected)
            options,privileged=cli.management_options(args)
            self.assertEqual(privileged,expected!='status')
        args=cli.build_parser().parse_args(['user@host','tun','on','--stack','gvisor','--exclude','10.1.0.0/16','--batch'])
        self.assertEqual(args.target,'user@host')
        self.assertIn('--non-interactive',cli.management_options(args)[0])
        self.assertEqual(completion.candidates(['tun',''])[1],['off','on','status'])


class MacTunTests(unittest.TestCase):
    setUp=TunTests.setUp

    def test_user_handoff_waits_for_both_ports_even_without_a_listener(self):
        first, busy, proxy, controller = [Mock() for _ in range(4)]
        busy.bind.side_effect = OSError(errno.EADDRINUSE, 'root-owned TCP endpoint')
        with patch.object(tun.socket, 'socket', side_effect=[first, busy, proxy, controller]), \
                patch.object(tun.time, 'sleep') as sleep:
            tun.wait_user_ports(self.ctx)
        sleep.assert_called_once_with(.2)
        proxy.bind.assert_called_once_with(('127.0.0.1', 17897))
        controller.bind.assert_called_once_with(('127.0.0.1', 19091))
        for probe in [first, busy, proxy, controller]:
            probe.close.assert_called_once()
            probe.listen.assert_not_called()

    def test_user_handoff_has_a_deadline_and_keeps_original_ports(self):
        probe = Mock()
        probe.bind.side_effect = OSError(errno.EADDRINUSE, 'busy')
        with patch.object(tun.socket, 'socket', return_value=probe), \
                patch.object(tun.time, 'monotonic', side_effect=[0, 90]):
            with self.assertRaises(DomainError) as error:
                tun.wait_user_ports(self.ctx)
        self.assertEqual(error.exception.code, 'TUN_PORT_HANDOFF_TIMEOUT')
        probe.close.assert_called_once()
        self.assertEqual(json.loads((self.app/'data/config.json').read_text()), self.profile)

    def test_native_root_service_never_executes_python_or_user_writable_core(self):
        app=self.app/native.APP_NAME
        (app/native.EXECUTABLE).parent.mkdir(parents=True)
        (app/native.EXECUTABLE).write_text('NATIVE-FIXTURE')
        (app/'Contents/Info.plist').write_bytes(plistlib.dumps({'DominoManaged':1,'CFBundleIdentifier':native.BUNDLE_ID}))
        root=self.root/'privileged'
        daemons=self.root/'daemons'
        daemons.mkdir()
        def sudo(*args):
            if args[0]=='install' and args[1]=='-d':Path(args[-1]).mkdir(parents=True,exist_ok=True)
            elif args[0]=='install':shutil.copyfile(args[-2],args[-1])
            elif args[0]=='ditto':shutil.copytree(args[1],args[2])
            elif args[0]=='mv':shutil.move(args[1],args[2])
            elif args[0]=='rm':
                path=Path(args[-1]);self.assertTrue(path.is_relative_to(self.root))
                if path.is_dir():shutil.rmtree(path)
                elif path.exists():path.unlink()
        self.ctx.sudo.side_effect=sudo
        with patch.object(mac,'ROOT',root),patch.object(mac,'DAEMONS',daemons), \
                patch.object(mac,'protected'),patch.object(launch,'launch') as launchctl:
            mac.install(self.ctx)
            plist,runtime=mac.paths(self.ctx.HOME)
            job=plistlib.loads(plist.read_bytes())
            self.assertEqual(job['UserName'],'root')
            self.assertEqual(Path(job['ProgramArguments'][0]),runtime/native.APP_NAME/native.EXECUTABLE)
            self.assertEqual(Path(job['ProgramArguments'][1]),runtime/'mihomo')
            self.assertFalse(any(arg.endswith('.py') for arg in job['ProgramArguments']))
            self.assertEqual(job['ProgramArguments'][-1],str(self.app/'data/config.json'))
            self.assertEqual(job['EnvironmentVariables'],{'SAFE_PATHS':str(self.app/'data')})
            self.assertFalse((runtime/'data/config.json').exists())
            self.assertIn(('chown','-R','root:wheel'),[call.args[:3] for call in self.ctx.sudo.call_args_list])
            launchctl.assert_called_with('disable',launch.domain()+'/'+launch.LABEL)

    def test_foreign_or_writable_privileged_resources_are_rejected(self):
        path=self.root/'writable'
        path.write_text('fixture')
        path.chmod(0o666)
        with self.assertRaises(DomainError):mac.protected(path)
        with patch.object(mac,'ROOT',self.root/'root'),patch.object(mac,'DAEMONS',self.root/'daemons'), \
                patch.object(mac,'protected'):
            _,runtime=mac.paths(self.ctx.HOME)
            runtime.mkdir(parents=True)
            (runtime/'managed.json').write_text('{"uid":-1}')
            with self.assertRaises(DomainError):mac.owned(self.ctx.HOME)
