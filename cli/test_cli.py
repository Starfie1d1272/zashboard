"""Black-box CLI contracts with isolated synthetic Controllers."""
from contextlib import contextmanager
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from tempfile import TemporaryDirectory
from threading import Thread
import json
import os
import subprocess
import sys
import shutil
from uuid import uuid4

BINARY = str(Path(sys.argv[1]).resolve())
TOKEN = "synthetic-value-not-for-output"


@contextmanager
def controller(version, *, secret=None, redirect=None):
    methods = []

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def do_GET(self):
            methods.append((self.path, self.headers.get('Authorization')))
            if redirect:
                self.send_response(302)
                self.send_header('Location', redirect)
                self.end_headers()
                return
            if secret and self.headers.get('Authorization') != f'Bearer {secret}':
                self.send_response(401)
                self.end_headers()
                self.wfile.write(TOKEN.encode())
                return
            self.send_response(200)
            self.send_header('Content-Type', 'application/json')
            self.end_headers()
            body = {'version': version, 'meta': True} if self.path.endswith('/version') else {'hello': 'mihomo'}
            self.wfile.write(json.dumps(body).encode())

    with ThreadingHTTPServer(('127.0.0.1', 0), Handler) as srv:
        thread = Thread(target=srv.serve_forever, daemon=True)
        thread.start()
        try:
            yield f'http://127.0.0.1:{srv.server_port}', methods
        finally:
            srv.shutdown()
            thread.join()


@contextmanager
def fixture_state():
    if os.name == 'nt':
        # Let the CLI create the private ACL atomically. Python's staging
        # directory inherits the hosted runner's unrelated owner and ACL.
        path = Path(os.environ['LOCALAPPDATA']) / f'zashboard-cli-fixture-{uuid4().hex}'
        try:
            yield path
        finally:
            if path.is_dir():
                shutil.rmtree(path)
    else:
        with TemporaryDirectory() as tmp:
            yield Path(tmp).resolve() / 'state'


with fixture_state() as state_dir, controller('vA', secret=TOKEN) as (a, first), controller('alpha-smart-abcdef0') as (b, second), controller('unused', redirect=f'{b}/version') as (r, redirected):
    env = {**os.environ, 'ZASHBOARD_CONFIG_DIR': str(state_dir), 'ZS_TEST_TOKEN': TOKEN, 'ZASHBOARD_FEEDBACK_HINT': '0'}

    def invoke(*args, expect=0, override=None, structured=True, stdin=None):
        p = subprocess.run([BINARY, *(['--json'] if structured else []), *args],
                           env={**env, **(override or {})}, input=stdin, capture_output=True,
                           text=True, encoding='utf-8', timeout=10)
        assert p.returncode == expect, (args, p.returncode, p.stdout, p.stderr)
        assert TOKEN not in p.stdout + p.stderr, (args, "credential leaked")
        if structured:
            assert p.stderr == '', p.stderr
            envelope = json.loads(p.stdout)
            assert envelope['schemaVersion'] == 1 and envelope['observedAt'], envelope
            return envelope
        return p.stdout, p.stderr

    assert invoke('version')['data']['commit'] not in ('', 'unknown')
    assert 'ZASHBOARD_CONFIG_DIR' in invoke('--help')['data']['help']
    assert 'ZASHBOARD_FEEDBACK_HINT=0' in invoke('--help')['data']['help']
    assert 'other.' in invoke('feedback', 'add', '--help')['data']['help']
    assert 'accepted, partial.' in invoke('feedback', 'add', '--help')['data']['help']
    assert invoke('status', '--timeout', 'bad', expect=2)['error']['code'] == 'usage'
    proc = subprocess.run([BINARY, 'status', '--timeout', 'bad', '--json'], env=env,
                          capture_output=True, text=True, encoding='utf-8', timeout=10)
    assert proc.returncode == 2 and not proc.stderr and json.loads(proc.stdout)['error']['code'] == 'usage'
    invoke('profile', 'add', 'a', '--url', f'{a}/controller', '--token-env', 'ZS_TEST_TOKEN')
    invoke('profile', 'add', 'b', '--url', b)
    assert invoke('status', expect=1)['error']['code'] == 'profile_required'
    assert first == second == []
    assert invoke('status', '--profile', 'a', override={'ZS_TEST_TOKEN': ''}, expect=1)['error']['code'] == 'credential_missing'
    assert first == []
    assert invoke('status', '--profile', 'a', override={'ZS_TEST_TOKEN': 'different'}, expect=1)['error']['code'] == 'unauthorized'
    assert invoke('status', '--profile', 'a')['data'] == {'family': 'mihomo', 'reachable': True, 'version': 'vA'}
    assert invoke('status', '--profile', 'b')['data'] == {
        'family': 'mihomo-smart', 'reachable': True, 'version': 'alpha-smart-abcdef0'}
    assert first[-1] == ('/controller/version', f'Bearer {TOKEN}')
    assert second == [('/version', None)]
    if os.name != 'nt':
        state = Path(env['ZASHBOARD_CONFIG_DIR'])
        state.chmod(0o777)
        assert invoke('status', '--profile', 'a', expect=1)['error']['code'] == 'invalid_local_state'
        state.chmod(0o700)
        assert len(first) == 2
    invoke('profile', 'edit', 'a', '--url', b, expect=2)
    assert invoke('profile', 'show', 'a')['data']['endpoint'] == f'{a}/controller'
    invoke('profile', 'use', 'a')
    assert invoke('status')['profile'] == 'a'
    caps = invoke('capabilities')
    assert caps['data']['writes'] == 'unknown'
    assert caps['evidence'] == [{'method': 'GET', 'route': '/version', 'state': 'verified'},
                                {'method': 'GET', 'route': '/', 'state': 'verified'}]
    assert {path for path, _ in first} == {'/controller/version', '/controller'}
    invoke('profile', 'add', 'redirect', '--url', r, '--token-env', 'ZS_TEST_TOKEN')
    assert invoke('status', '--profile', 'redirect', expect=1)['error']['code'] == 'redirect'
    assert len(redirected) == 1 and len(second) == 1
    invoke('profile', 'remove', 'a')
    assert invoke('status', expect=1)['error']['code'] == 'profile_required'
    assert invoke('status', '--profile', 'missing', expect=1)['error']['code'] == 'profile_not_found'

    invoke('feedback', 'add', '--stdin', stdin=json.dumps(
        {'expected': 'verifiable result', 'observed': f'Use Bearer {TOKEN}, http://private.example/p, user@example.com or 127.0.0.7',
         'domain': 'status', 'state': 'unknown'}))
    assert len(invoke('feedback', 'list')['data']) == 1
    out, _ = invoke('feedback', 'export', structured=False)
    assert '[redacted]' in out and 'private.example' not in out and 'user@example.com' not in out and '127.0.0.7' not in out
    assert json.loads(out)['at'].endswith('T00:00:00Z')
    invoke('feedback', 'clear', '--yes')
    assert invoke('feedback', 'list')['data'] == []
    assert TOKEN not in (state_dir / 'profiles.json').read_text()

print('CLI end-to-end contracts passed')
