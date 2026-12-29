"""Real unified installer and Recorder, with an isolated fake Linux supervisor."""
import datetime
import http.server
import json
import os
from pathlib import Path
import socket
import subprocess
import sys
import tempfile
import threading
import time

binary = str(Path(sys.argv[1]).resolve())
if sys.platform != "linux":
    raise SystemExit("This synthetic systemd-user fixture runs only on Linux")
secret = "fixture-controller-secret"
at = datetime.datetime.now(datetime.timezone.utc).isoformat()
node = {"name": "node", "type": "ss", "history": [{"time": at, "delay": 20}]}
responses = {
    "/version": {"version": "fixture", "meta": True},
    "/proxies": {"proxies": {"node": node}},
    "/providers/proxies": {"providers": {}},
    "/connections": {"connections": []},
}

class Controller(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        if self.headers.get("Authorization") != f"Bearer {secret}" or self.path not in responses:
            self.send_error(401)
            return
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(json.dumps(responses[self.path]).encode())

    def log_message(self, *_):
        pass

with tempfile.TemporaryDirectory(prefix="zs-service-") as tmp, http.server.ThreadingHTTPServer(("127.0.0.1", 0), Controller) as server:
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    root = Path(tmp)
    home = root / "home"
    home.mkdir(mode=0o700)
    fake = root / "fake"
    fake.mkdir()
    manager = fake / "systemctl"
    manager.write_text("""#!/usr/bin/env python3
import os, signal, subprocess, sys, time
from pathlib import Path
home = Path(os.environ['HOME'])
root = home.parent
if not root.name.startswith('zs-service-'):
    raise SystemExit('refusing any non-fixture supervisor action')
if sys.argv[1] == '--system':
    assert sys.argv[2:]==['show','zashboard-recorder.service','-p','LoadState']
    print('LoadState=loaded' if (root/'external-registration').exists() else 'LoadState=not-found')
    raise SystemExit(0)
if sys.argv[1] != '--user':
    raise SystemExit('refusing any non-fixture supervisor action')
action = sys.argv[2]
with (root / "service-events").open("a") as log: log.write(action + "\\n")
unit = home / '.config/systemd/user/zashboard-recorder.service'
binary = home / '.local/bin/zashboard-recorder'
config = Path(os.environ['XDG_CONFIG_HOME']) / 'zashboard-recorder/config.json'
pidfile = root / 'collector.pid'
enabled = root / 'enabled'
def pid():
    if not pidfile.exists(): return None
    value = int(pidfile.read_text())
    try:
        command = Path(f'/proc/{value}/cmdline').read_bytes().split(b'\\0')
    except FileNotFoundError: return None
    if os.fsencode(binary) not in command or os.fsencode(config) not in command: return None
    return value
def stop():
    value = pid()
    if value is not None:
        os.kill(value, signal.SIGTERM)
        for _ in range(100):
            if pid() is None: break
            time.sleep(0.05)
        else: raise SystemExit('fixture collector did not stop')
    pidfile.unlink(missing_ok=True)
if action == 'show':
    if not unit.exists():
        print('LoadState=not-found')
        raise SystemExit(1)
    props = {'LoadState':'loaded','ActiveState':'active' if pid() else 'inactive',
             'UnitFileState':'enabled' if enabled.exists() else 'disabled','FragmentPath':str(unit),
             'ExecStart':f'{{ path={binary} ; argv[]={binary} serve --config {config} ; ignore_errors=no ; }}',
             'NeedDaemonReload':'no','User':'foreign-fixture' if (root / 'foreign-owner').exists() else ''}
    names = [sys.argv[i+1] for i, x in enumerate(sys.argv[:-1]) if x == '-p']
    for name in names:
        value=props.get(name,'')
        print(value if '--value' in sys.argv else f'{name}={value}')
elif action == 'is-active': raise SystemExit(0 if pid() else 1)
elif action == 'is-enabled': raise SystemExit(0 if enabled.exists() else 1)
elif action == 'start':
    if (root/'pause-start').exists():
        (root/'start-entered').touch()
        for _ in range(200):
            if not (root/'pause-start').exists(): break
            time.sleep(0.05)
        else: raise SystemExit('fixture pause timed out')
    if pid() is None:
        process = subprocess.Popen([str(binary),'serve','--config',str(config)], stdin=subprocess.DEVNULL,stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL,start_new_session=True)
        pidfile.write_text(str(process.pid))
        time.sleep(0.1)
elif action == 'stop': stop()
elif action == 'enable': enabled.touch()
elif action == 'disable': enabled.unlink(missing_ok=True)
elif action != 'daemon-reload': raise SystemExit('unexpected synthetic supervisor action')
""")
    manager.chmod(0o700)
    env = {**os.environ, "HOME":str(home), "XDG_CONFIG_HOME":str(home / ".config"), "PATH":str(fake)+os.pathsep+os.environ["PATH"], "FIXTURE_CONTROLLER_SECRET":secret, "ZASHBOARD_FEEDBACK_HINT":"0"}
    config = home / ".config/zashboard-recorder/config.json"
    unit = home / ".config/systemd/user/zashboard-recorder.service"
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        port = listener.getsockname()[1]
    def call(*args):
        p = subprocess.run([binary, "--json", "history", *args], capture_output=True, text=True, env=env, timeout=75)
        assert p.returncode == 0, (args, p.returncode, p.stdout, p.stderr)
        assert secret not in p.stdout + p.stderr
        return json.loads(p.stdout)
    try:
        call("init","--config",str(config),"--listen",f"127.0.0.1:{port}","--interval","1")
        profile = subprocess.run([binary, "--json", "profile", "add", "fixture", "--url",
                                  f"http://127.0.0.1:{server.server_port}", "--token-env",
                                  "FIXTURE_CONTROLLER_SECRET"],env=env,capture_output=True,text=True,check=True)
        assert secret not in profile.stdout + profile.stderr
        refused=subprocess.run([binary,"--json","history","service","install","--profile","fixture"],env=env,capture_output=True,text=True,timeout=10)
        assert refused.returncode==1 and json.loads(refused.stdout)["error"]["code"]=="service_adoption_required"
        assert not unit.exists()
        registered=root/"external-registration"
        registered.touch()
        external_owner=subprocess.run([binary,"--json","history","service","install","--profile","fixture","--adopt-existing"],env=env,capture_output=True,text=True,timeout=10)
        assert external_owner.returncode==1 and json.loads(external_owner.stdout)["error"]["code"]=="service_external_owner"
        registered.unlink()
        assert not unit.exists()
        old_config=config.read_bytes()
        with socket.socket() as external:
            external.bind(("127.0.0.1",port))
            external.listen()
            busy=subprocess.run([binary,"--json","history","service","install","--profile","fixture","--adopt-existing"],env=env,capture_output=True,text=True,timeout=10)
            assert busy.returncode==1 and json.loads(busy.stdout)["error"]["code"]=="service_endpoint_busy"
            assert not unit.exists() and config.read_bytes()==old_config
        call("service","install","--profile","fixture","--adopt-existing")
        assert call("service","status")["data"]["serviceState"] == "active"
        assert call("status","--config",str(config))["data"]["healthy"]
        original_config=config.read_bytes()
        original_unit=unit.read_bytes()
        # The actual installer wrapper must reject a foreign effective owner
        # before staging or restarting; the synthetic service remains active.
        foreign = root / "foreign-owner"
        foreign.touch()
        rejected = subprocess.run([binary,"--json","history","service","update"],env=env,capture_output=True,text=True,timeout=10)
        assert rejected.returncode == 1 and json.loads(rejected.stdout)["error"]["code"] == "service_ownership"
        foreign.unlink()
        assert config.read_bytes() == original_config and unit.read_bytes() == original_unit
        assert call("service","status")["data"]["serviceState"] == "active"
        assert call("service","stop")["data"]["serviceState"] == "inactive"
        check=call("verify","--config",str(config),"--id","fixture")["data"]
        assert check["state"] == "verified" and check["rows"] > 0
        assert call("service","start")["data"]["serviceState"] == "active"
        pause=root/"pause-start"
        pause.touch()
        update=subprocess.Popen([binary,"--json","history","service","update"],env=env,stdout=subprocess.PIPE,stderr=subprocess.PIPE,text=True)
        try:
            deadline=time.monotonic()+15
            while not (root/"start-entered").exists():
                assert update.poll() is None and time.monotonic()<deadline
                time.sleep(0.05)
            before=(root/"service-events").read_bytes()
            concurrent=subprocess.run([binary,"--json","history","service","stop"],env=env,capture_output=True,text=True,timeout=10)
            assert concurrent.returncode==1 and json.loads(concurrent.stdout)["error"]["code"]=="service_busy"
            assert (root/"service-events").read_bytes()==before
        finally:
            pause.unlink(missing_ok=True)
            out,err=update.communicate(timeout=75)
        assert update.returncode==0 and json.loads(out)["state"]=="verified", (out,err)
        assert config.read_bytes()==original_config and unit.read_bytes()==original_unit
        assert call("service","uninstall")["data"]["serviceState"] == "not-installed"
        assert not unit.exists() and config.is_file() and (home / ".local/bin/zashboard-recorder").is_file()
        after=call("verify","--config",str(config),"--id","fixture")["data"]
        assert after["state"]=="verified" and after["rows"]>=check["rows"]
        journal=config.parent/"history"
        retained={str(f.relative_to(journal)):f.read_bytes() for f in journal.rglob("*") if f.is_file() and not f.name.endswith(".lock")}
        registered.touch()
        denied=subprocess.run([binary,"--json","history","service","install","--adopt-existing"],env=env,capture_output=True,text=True,timeout=10)
        assert denied.returncode==1 and json.loads(denied.stdout)["error"]["code"]=="service_external_owner"
        registered.unlink()
        assert not unit.exists() and config.read_bytes()==original_config
        assert retained=={str(f.relative_to(journal)):f.read_bytes() for f in journal.rglob("*") if f.is_file() and not f.name.endswith(".lock")}
        # Re-register the deliberately retained configuration only by explicit
        # adoption; keep its original config and journal intact.
        call("service","install","--adopt-existing")
        assert config.read_bytes()==original_config
        call("service","uninstall")
        again=call("verify","--config",str(config),"--id","fixture")["data"]
        assert again["state"]=="verified" and again["rows"]>=after["rows"]
    finally:
        subprocess.run([str(manager),"--user","stop"],env=env,timeout=10)
        server.shutdown()
print("Actual unified installer/update/stop/start/uninstall passed with synthetic supervisor and retained journal")
