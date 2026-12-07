"""Opt-in real TUN traffic in an unshared user/network namespace only."""
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest


class TunKernelTests(unittest.TestCase):
    def test_real_tun_rules_traffic_and_shutdown_restore_in_private_namespace(self):
        core=os.environ.get('DOMINO_TEST_CORE')
        if sys.platform!='linux' or not core or not Path(core).is_file():
            self.skipTest('requires Linux and explicit DOMINO_TEST_CORE')
        if not shutil.which('unshare') or not shutil.which('ip'):
            self.skipTest('unshare/ip unavailable')
        result=subprocess.run(['unshare','--user','--map-root-user','--net','true'],capture_output=True,timeout=5)
        if result.returncode:self.skipTest('unprivileged user/network namespaces unavailable')
        with tempfile.TemporaryDirectory(prefix='domino-tun-kernel-') as directory:
            script=Path(directory)/'check.py'
            script.write_text(r'''
import json,os,socket,socketserver,subprocess,sys,threading,time
from pathlib import Path
from types import SimpleNamespace
from urllib.request import Request,build_opener,ProxyHandler
sys.path.insert(0,sys.argv[2])
import domino_tun as tun
work=Path(sys.argv[3]);app=work/'runtime';data=app/'data';data.mkdir(parents=True)
helpers=work/'helpers';helpers.mkdir()
resolver=helpers/'resolvectl'
resolver.write_text('#!'+sys.executable+'\nfrom pathlib import Path\nPath('+repr(str(work/'dns-mutated'))+').touch()\nraise SystemExit(42)\n')
resolver.chmod(0o700)
os.environ['PATH']=str(helpers)+os.pathsep+os.environ['PATH']
def run(*args):return subprocess.run(args,capture_output=True,text=True,check=True,timeout=10).stdout
run('ip','link','set','lo','up')
run('ip','link','add','upstream0','type','dummy')
run('ip','address','add','192.0.2.2/24','dev','upstream0')
run('ip','link','set','upstream0','up')
run('ip','route','add','default','via','192.0.2.1','dev','upstream0')
ipv6=os.environ.get('DOMINO_TUN_TEST_IPV6')=='1'
if ipv6:
 run('ip','-6','address','add','2001:db8::2/64','dev','upstream0','nodad')
 run('ip','-6','route','add','default','via','2001:db8::1','dev','upstream0')
before_routes=json.loads(run('ip','-j','route','show','table','all'))
before_rules=json.loads(run('ip','-j','rule','show'))
before_routes6=json.loads(run('ip','-j','-6','route','show','table','all'))
before_rules6=json.loads(run('ip','-j','-6','rule','show'))
class Socks(socketserver.BaseRequestHandler):
 def read(self,n):
  value=b''
  while len(value)<n:
   chunk=self.request.recv(n-len(value))
   if not chunk:raise EOFError()
   value+=chunk
  return value
 def handle(self):
  self.request.settimeout(5)
  head=self.read(2);self.read(head[1]);self.request.sendall(b'\x05\x00')
  head=self.read(4)
  if head[3]==1:self.read(4)
  elif head[3]==3:self.read(self.read(1)[0])
  else:self.read(16)
  self.read(2)
  self.request.sendall(b'\x05\x00\x00\x01\x00\x00\x00\x00\x00\x00')
  request=b''
  while b'\r\n\r\n' not in request:request+=self.request.recv(4096)
  assert request.startswith(b'GET /tun-proof ')
  self.request.sendall(b'HTTP/1.1 200 OK\r\nContent-Length: 6\r\nConnection: close\r\n\r\ntun-ok')
server=socketserver.ThreadingTCPServer(('127.0.0.1',0),Socks);server.daemon_threads=True
threading.Thread(target=server.serve_forever,daemon=True).start()
profile={'mixed-port':17897,'external-controller':'127.0.0.1:19091','secret':'fixture-only',
 'mode':'rule','ipv6':ipv6,'log-level':'warning',
 'proxies':[{'name':'fixture','type':'socks5','server':'127.0.0.1','port':server.server_address[1]}],
 'rules':['IP-CIDR,203.0.113.10/32,fixture,no-resolve',
          'IP-CIDR6,2001:db8:1::10/128,fixture,no-resolve','MATCH,DIRECT']}
policy={'version':1,'enabled':True,'stack':'mixed','exclude':list(tun.PRIVATE)}
profile=tun.compose(profile,policy,nameservers=['1.1.1.1'])
(data/'config.json').write_text(json.dumps(profile))
opener=build_opener(ProxyHandler({}))
def controller(data,route,timeout=1):
 req=Request('http://127.0.0.1:19091'+route,headers={'Authorization':'Bearer fixture-only'})
 return opener.open(req,timeout=timeout).read()
ctx=SimpleNamespace(APP=app,controller=controller)
with (work/'core.log').open('w') as log:
 process=subprocess.Popen([sys.argv[1],'-d',str(data),'-f',str(data/'config.json')],stdout=log,stderr=log)
 try:
  tun.verify(ctx,True)
  print('INTERFACE_READY',flush=True)
  live=json.loads(controller(data,'/configs'))
  assert live['tun'].get('dns-mode')=='disabled',live['tun']
  assert tun.device() in tun.interfaces()
  reply=run('curl','--noproxy','*','--fail','--silent','--show-error','--connect-timeout','3','--max-time','5',
            'http://203.0.113.10/tun-proof')
  assert reply=='tun-ok',reply
  if ipv6:
   reply=run('curl','--noproxy','*','--fail','--silent','--show-error','--max-time','5',
             'http://[2001:db8:1::10]/tun-proof')
   assert reply=='tun-ok',reply
  print('TRAFFIC_OK',flush=True)
 finally:
  process.terminate()
  try:process.wait(timeout=15)
  except subprocess.TimeoutExpired:process.kill();process.wait();raise
tun.verify(ctx,False)
assert json.loads(run('ip','-j','rule','show'))==before_rules
assert json.loads(run('ip','-j','route','show','table','all'))==before_routes
assert json.loads(run('ip','-j','-6','rule','show'))==before_rules6
assert json.loads(run('ip','-j','-6','route','show','table','all'))==before_routes6
assert not (work/'dns-mutated').exists(),'core attempted to modify OS DNS'
server.shutdown();server.server_close()
print('TUN_TRAFFIC_AND_RULES_OK; INTERFACE_ROUTES_RULES_RESTORED')
''')
            environment={k:v for k,v in os.environ.items() if k.lower() not in ['http_proxy','https_proxy','all_proxy','no_proxy']}
            environment['HOME']=directory
            environment['DBUS_SYSTEM_BUS_ADDRESS']='unix:path='+directory+'/no-system-bus'
            environment['DBUS_SESSION_BUS_ADDRESS']='unix:path='+directory+'/no-session-bus'
            result=subprocess.run(['unshare','--user','--map-root-user','--net',sys.executable,str(script),
                str(Path(core).resolve()),str(Path(__file__).resolve().parents[1]/'src'),directory],
                env=environment,capture_output=True,text=True,timeout=50)
            log=Path(directory)/'core.log'
            self.assertEqual(result.returncode,0,result.stdout+'\n'+result.stderr+'\n'+(log.read_text()[-6500:] if log.exists() else ''))
            self.assertIn('TUN_TRAFFIC_AND_RULES_OK',result.stdout)
