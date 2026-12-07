"""Upgrade checks use public metadata; installers are simulated, never executed."""
from contextlib import redirect_stderr, redirect_stdout
import fcntl
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import Mock, patch

import domino_cli as cli
import domino_completion as completion
import domino_upgrade as upgrade


def process(stdout='', code=0):
    return subprocess.CompletedProcess([], code, stdout, 'PRIVATE-ERROR')


class UpgradeTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory(prefix='domino-upgrade-')
        self.addCleanup(temp.cleanup)
        self.home = Path(temp.name)
        home = patch.object(Path, 'home', return_value=self.home)
        home.start()
        self.addCleanup(home.stop)
        environment = patch.dict(os.environ, DOMINO_LANG='en', DOMINO_NO_UPDATE_CHECK='0')
        environment.start()
        self.addCleanup(environment.stop)
        self.launcher = self.home / 'domino'
        self.launcher.touch()
        argv = patch.object(sys, 'argv', [str(self.launcher)])
        argv.start()
        self.addCleanup(argv.stop)
        self.release = {'current': '1.3.2', 'latest': '1.4.0', 'update_available': True,
                        'download_url': upgrade.RELEASES + '/tag/v1.4.0'}

    def check(self, value):
        with patch.object(upgrade.subprocess, 'run', return_value=process(json.dumps(value))):
            return upgrade.check_latest('1.3.2')

    def test_checks_stable_software_version_numerically_without_downgrading(self):
        for version, expected in [('1.3.1', False), ('1.3.2', False), ('1.3.10', True), ('2.0.0', True)]:
            with self.subTest(version=version):
                result = self.check({'tag_name': 'v' + version, 'draft': False, 'prerelease': False})
                self.assertEqual(result['update_available'], expected)
                self.assertEqual(result['download_url'], upgrade.RELEASES + '/tag/v' + version)

    def test_rejects_drafts_prereleases_and_untrusted_version_strings(self):
        for value in [[], {}, {'tag_name': 'v1.4.0', 'draft': True, 'prerelease': False},
                      {'tag_name': 'v1.4.0', 'draft': False, 'prerelease': True},
                      {'tag_name': 'v1.4.0;echo PRIVATE', 'draft': False, 'prerelease': False},
                      {'tag_name': 'v1.4.0-rc1', 'draft': False, 'prerelease': False}]:
            with self.subTest(value=value), self.assertRaises(upgrade.UpgradeError):
                self.check(value)

    def test_check_uses_bounded_https_without_authentication_or_raw_errors(self):
        with patch.object(upgrade.subprocess, 'run', return_value=process('PRIVATE', code=60)) as run:
            with self.assertRaises(upgrade.UpgradeError) as error:
                upgrade.check_latest('1.3.2')
        self.assertNotIn('PRIVATE', str(error.exception))
        arguments = run.call_args.args[0]
        self.assertEqual(arguments[-1], upgrade.RELEASE_API)
        self.assertNotIn('--insecure', arguments)
        self.assertNotIn('Authorization', str(arguments))
        self.assertLessEqual(run.call_args.kwargs['timeout'], 3)

    def test_startup_only_notifies_by_default_and_does_not_write_policy(self):
        with patch.object(upgrade, 'check_latest', return_value=self.release), \
                patch.object(upgrade, 'upgrade') as install, redirect_stdout(io.StringIO()) as output:
            upgrade.startup('1.3.2')
        self.assertIn('domino upgrade', output.getvalue())
        self.assertIn(self.release['download_url'], output.getvalue())
        install.assert_not_called()
        self.assertFalse(upgrade.policy_path().exists())

    def test_startup_offline_or_current_is_nonfatal_and_quiet_when_current(self):
        for result in [dict(self.release, update_available=False), upgrade.UpgradeError('Unavailable')]:
            with self.subTest(result=result), patch.object(upgrade, 'check_latest') as check, \
                    patch.object(upgrade, 'upgrade') as install, redirect_stdout(io.StringIO()) as output:
                if isinstance(result, Exception):check.side_effect=result
                else:check.return_value=result
                upgrade.startup('1.3.2')
                install.assert_not_called()
                if isinstance(result, Exception):self.assertIn('Unavailable', output.getvalue())
                else:self.assertEqual(output.getvalue(), '')

    def test_startup_network_opt_out_does_not_disable_explicit_check(self):
        with patch.dict(os.environ, DOMINO_NO_UPDATE_CHECK='1'), \
                patch.object(upgrade, 'check_latest', return_value=self.release) as check, \
                redirect_stdout(io.StringIO()):
            upgrade.startup('1.3.2')
            check.assert_not_called()
            self.assertEqual(cli.main(['upgrade', 'check']), 0)
            check.assert_called_once()

    def test_auto_policy_is_explicit_private_and_does_not_install_while_toggling(self):
        with patch.object(upgrade, 'check_latest') as check, patch.object(upgrade, 'upgrade') as install, \
                redirect_stdout(io.StringIO()):
            self.assertEqual(cli.main(['upgrade', 'auto', 'status']), 0)
            self.assertFalse(upgrade.policy_path().exists())
            self.assertEqual(cli.main(['upgrade', 'auto', 'on']), 0)
            self.assertTrue(upgrade.read_policy()['auto'])
            self.assertEqual(upgrade.policy_path().stat().st_mode & 0o777, 0o600)
            self.assertEqual(cli.main(['upgrade', 'auto', 'off']), 0)
            self.assertFalse(upgrade.read_policy()['auto'])
        check.assert_not_called()
        install.assert_not_called()

    def test_auto_startup_installs_only_after_explicit_opt_in(self):
        path = upgrade.policy_path()
        path.parent.mkdir(parents=True)
        path.write_text('{"version":1,"auto":true}')
        with patch.object(upgrade, 'check_latest', return_value=self.release), \
                patch.object(upgrade, 'upgrade') as install, redirect_stdout(io.StringIO()):
            upgrade.startup('1.3.2')
        install.assert_called_once_with(self.release, automatic=True)
        for value in ['{', '{"version":true,"auto":true}', '{"version":1,"auto":"yes"}']:
            path.write_text(value)
            with self.assertRaises(upgrade.UpgradeError):upgrade.read_policy()

    def test_cli_bare_command_checks_and_other_commands_do_not(self):
        with patch.object(cli, 'command_overview_snapshot', return_value={'installed': False}), \
                patch.object(upgrade, 'startup') as startup, redirect_stdout(io.StringIO()):
            self.assertEqual(cli.main([]), 0)
            startup.assert_called_once_with(cli.VERSION)
            startup.reset_mock()
            for arguments in [['--version'], ['--help'], ['upgrade', '--help']]:
                with self.assertRaises(SystemExit):cli.main(arguments)
            with patch.object(cli, 'manage'):
                self.assertEqual(cli.main(['update', 'uxin']), 0)
            startup.assert_not_called()

    def test_upgrade_parser_and_completion_do_not_change_subscription_update(self):
        args = cli.normalize_command(cli.build_parser().parse_args(['update', 'uxin']))
        self.assertEqual(args.update, 'uxin')
        self.assertEqual(completion.candidates(['upgrade', ''])[1], ['auto', 'check'])
        self.assertEqual(completion.candidates(['upgrade', 'auto', ''])[1], ['off', 'on', 'status'])
        with redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
            self.assertNotEqual(cli.main(['upgrade', 'check', 'on']), 0)

    def simulate_upgrade(self, kind, *, automatic=False, after='1.4.0', install_code=0):
        responses = [process('1.3.2\n')]
        responses += [process(code=install_code)] * (2 if kind == 'apt' else 1)
        responses += [process(after + '\n')]
        with patch.object(upgrade, 'installation', return_value=kind), \
                patch.object(upgrade.os, 'geteuid', return_value=1000), \
                patch.object(upgrade.subprocess, 'run', side_effect=responses) as run, \
                redirect_stdout(io.StringIO()) as output:
            result = upgrade.upgrade(self.release, automatic=automatic)
        return result, run.call_args_list, output.getvalue()

    def test_pip_upgrade_is_pinned_and_verified_without_service_actions(self):
        result, calls, output = self.simulate_upgrade('pip')
        self.assertEqual(result['current'], '1.4.0')
        self.assertEqual(calls[1].args[0][-1], 'domino-proxy==1.4.0')
        self.assertEqual(calls[-1].args[0], [str(self.launcher), '--version'])
        self.assertNotIn('systemctl', str(calls))
        self.assertNotIn('PRIVATE', output)

    def test_apt_auto_upgrade_cannot_prompt_for_password_and_brew_keeps_tap(self):
        _, calls, _ = self.simulate_upgrade('apt', automatic=True)
        self.assertEqual(calls[1].args[0], ['sudo', '-n', 'apt-get', 'update'])
        self.assertIn('domino-proxy=1.4.0', calls[2].args[0])
        self.assertEqual(calls[2].kwargs['stdin'], subprocess.DEVNULL)
        _, calls, _ = self.simulate_upgrade('brew')
        self.assertEqual(calls[1].args[0], ['brew', 'upgrade', 'KJaebye/tap/domino'])

    def test_failed_or_unverified_upgrade_never_reports_success(self):
        for after, code in [('1.3.2', 0), ('1.4.0', 1)]:
            with self.subTest(after=after, code=code), self.assertRaises(upgrade.UpgradeError) as error:
                self.simulate_upgrade('pip', after=after, install_code=code)
            self.assertEqual(error.exception.effect, 'unknown')
            self.assertNotIn('PRIVATE', str(error.exception))

    def test_manual_apt_authentication_is_visible_before_captured_package_logs(self):
        responses = [process('1.3.2'), process(), process(), process(), process('1.4.0')]
        with patch.object(upgrade, 'installation', return_value='apt'), \
                patch.object(upgrade.os, 'geteuid', return_value=1000), \
                patch.object(upgrade.subprocess, 'run', side_effect=responses) as run, \
                redirect_stdout(io.StringIO()):
            upgrade.upgrade(self.release)
        authentication = run.call_args_list[1]
        self.assertEqual(authentication.args[0], ['sudo', '-v'])
        self.assertNotIn('capture_output', authentication.kwargs)
        self.assertEqual(run.call_args_list[2].args[0][:2], ['sudo', '-n'])

    def test_source_installs_are_not_replaced_and_newer_installs_not_downgraded(self):
        with patch.object(upgrade, 'installation', return_value=None), \
                patch.object(upgrade.subprocess, 'run') as run:
            with self.assertRaises(upgrade.UpgradeError):upgrade.upgrade(self.release)
            run.assert_not_called()
        with patch.object(upgrade, 'installation', return_value='pip'), \
                patch.object(upgrade.subprocess, 'run', return_value=process('1.5.0')) as run, \
                redirect_stdout(io.StringIO()):
            result = upgrade.upgrade(self.release)
        self.assertEqual(result['current'], '1.5.0')
        run.assert_called_once()

    def test_detects_only_known_package_ownership(self):
        with patch.object(cli, '__file__', '/usr/lib/domino/cli/domino_cli.py'), \
                patch.object(upgrade.shutil, 'which', return_value='/usr/bin/dpkg-query'), \
                patch.object(upgrade.subprocess, 'run', return_value=process('domino-proxy: /usr/lib/domino/cli/domino_cli.py')):
            self.assertEqual(upgrade.installation(), 'apt')
        with patch.object(cli, '__file__', '/opt/homebrew/Cellar/domino/1.3.2/libexec/cli/domino_cli.py'), \
                patch.object(upgrade.shutil, 'which', return_value='/opt/homebrew/bin/brew'):
            self.assertEqual(upgrade.installation(), 'brew')
        root = self.home / 'venv'
        root.mkdir()
        (root / 'pyvenv.cfg').touch()
        with patch.object(cli, '__file__', str(root / 'lib/domino_cli.py')), \
                patch.object(sys, 'prefix', str(root)), \
                patch.object(upgrade.importlib.metadata, 'distribution') as distribution:
            distribution.return_value.read_text.return_value = None
            self.assertEqual(upgrade.installation(), 'pip')
            distribution.return_value.read_text.return_value = '{"dir_info":{"editable":true}}'
            self.assertIsNone(upgrade.installation())

    def test_parallel_upgrade_is_rejected_before_running_a_package_manager(self):
        lock = self.home / '.local/state/domino/upgrade.lock'
        lock.parent.mkdir(parents=True)
        with lock.open('w') as handle:
            fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
            with patch.object(upgrade.subprocess, 'run') as run:
                with self.assertRaises(upgrade.UpgradeError) as error:
                    upgrade.upgrade(self.release)
                self.assertEqual(error.exception.code, 'UPGRADE_BUSY')
                run.assert_not_called()

    def test_real_bare_cli_checks_each_invocation_with_a_synthetic_network_response(self):
        binary = self.home / 'bin'
        binary.mkdir()
        calls = self.home / 'checks'
        fake_curl = binary / 'curl'
        body = json.dumps({'tag_name': 'v99.0.0', 'draft': False, 'prerelease': False})
        fake_curl.write_text('#!' + sys.executable + '\nfrom pathlib import Path\n'
                             + f'with Path({str(calls)!r}).open("a") as log: log.write("check\\n")\n'
                             + 'print(' + repr(body) + ')\n')
        fake_curl.chmod(0o700)
        environment = dict(os.environ, HOME=str(self.home), DOMINO_LANG='en',
                           DOMINO_NO_UPDATE_CHECK='0', PATH=str(binary) + os.pathsep + os.environ['PATH'])
        for _ in range(2):
            result = subprocess.run([sys.executable, cli.__file__], env=environment,
                                    capture_output=True, text=True, timeout=10)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn('Version 99.0.0 available', result.stdout)
            self.assertIn('domino upgrade', result.stdout)
            self.assertIn(upgrade.RELEASES + '/tag/v99.0.0', result.stdout)
        self.assertEqual(calls.read_text(), 'check\ncheck\n')
        self.assertFalse(upgrade.policy_path().exists())
