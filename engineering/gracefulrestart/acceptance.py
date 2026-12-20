#!/usr/bin/env python3
"""Real-process Linux acceptance; only stdlib and no network dependency."""
import http.client
import json
import os
from pathlib import Path
import signal
import socket
import subprocess
import sys
import tempfile
import time


def eventually(fn, what, limit=4):
    deadline = time.monotonic() + limit
    while time.monotonic() < deadline:
        value = fn()
        if value:
            return value
        time.sleep(.015)
    raise AssertionError(what)


def request(port, path='GET /pid'):
    method, path = path.split(' ', 1)
    c = http.client.HTTPConnection('127.0.0.1', port, timeout=2)
    try:
        c.request(method, path)
        r = c.getresponse()
        body = json.loads(r.read())
        return r.status, body
    except (OSError, http.client.HTTPException):
        return None
    finally:
        c.close()


class Case:
    def __init__(self, root, exe, port=0, env=None, args=()):
        self.dir = Path(tempfile.mkdtemp(prefix='case-', dir=root))
        self.exe = exe
        self.status = self.dir
        self.error = (self.dir/'stderr.log').open('wb')
        # One process invokes the real service; this test does not import or
        # modify the service's internal state. Runtime traces go to stderr.
        self.chosen_port = int(os.environ.get('GRACEFUL_TEST_CHOSEN_PORT') or port or 28980)
        self.process = self.start(self.chosen_port, env, args)
        self.pid = self.process.pid
        self.child = None
        self.eventually = eventually
        if os.environ.get('GRACEFUL_TEST_TRACE'): print('test dir', self.dir, flush=True)

    def start(self, port=0, env=None, args=()):
        env2 = dict(os.environ)
        env2.update(GRACEFUL_TEST_STATUS=str(self.dir/'started'), GRACEFUL_TEST_LOG=str(self.dir/'log'), GRACEFUL_TEST_PORT=str(port), GRACEFUL_RECEIVED_HANDOFF_CONTROL_FD=os.environ.get('GRACEFUL_RECEIVED_HANDOFF_CONTROL_FD','3'))
        env2.update(env or {})
        return subprocess.Popen([str(self.exe), f'-port={port}'] + list(args), cwd=self.dir, env=env2, stdout=subprocess.DEVNULL, stderr=self.error)

    def rows(self):
        try:
            return [(int(pid), int(inherited == 'true')) for pid, inherited in (row.split() for row in (self.dir/'started').read_text().splitlines())]
        except FileNotFoundError:
            return []

    def await_n(self, count):
        return eventually(lambda: self.rows()[0] if len(self.rows())>=count else False, f'not started: {count} entries; {self.log()}')
    def await_inherited(self, count):
        # The first two identities can be simultaneous wait/wake events.
        # Subsequent inherited identities must have their own independent ACK.
        return eventually(lambda: (lambda rows: rows[count-1][0] if len(rows)>=count and rows[count-1][1] else 0)(self.rows()), f'no replacement {count}; {self.log()}')
    def log(self):
        self.error.flush()
        return (self.error_text() + '\n\n' + (self.dir/'log').read_text() if (self.dir/'log').exists() else self.error_text())
    def error_text(self):
        return (self.dir/'stderr.log').read_text()

    def pid_alive(self, pid):
        try:
            os.kill(pid,0)
            state = Path(f'/proc/{pid}/stat').read_text().split()[2]
            return state != 'Z'
        except (ProcessLookupError,FileNotFoundError):
            return False

    def cleanup(self, ports=()):
        for pid in [self.pid] + [p for p, yes in self.rows() if yes]:
            try: os.kill(pid, signal.SIGKILL)
            except ProcessLookupError: pass
        for p, _ in ports:
            if p:
                try: os.kill(p, signal.SIGKILL)
                except ProcessLookupError: pass
        try: self.process.wait(timeout=2)
        except Exception: pass
        self.error.close()


def do_restart(tmp, exe):
    s = Case(tmp,exe)
    try:
        old = s.pid
        row = s.await_n(1)
        assert tuple(row) == (old,0), s.log()
        port = s.chosen_port
        eventually(lambda: request(port)==(200,dict(pid=old,inherited=False)), 'root HTTP unhealthy: '+s.log())
        c = http.client.HTTPConnection('127.0.0.1',port,timeout=6)
        c.putrequest('POST','/upload'); c.putheader('Content-Length','4'); c.endheaders()
        c.send(b'{')
        # Hold the second byte until after handoff; response can be complete on
        # the wire while the handler itself remains active for connection lifetime.
        os.kill(old, signal.SIGHUP)
        new = s.await_inherited(2)
        assert new != old, s.log()
        assert request(port) == (200, dict(pid=new,inherited=True)), s.log()
        assert not s.pid_alive(old), 'old process died before completing its socket: '+s.log()
        c.send(b'  }')
        r = c.getresponse(); got=json.loads(r.read()); c.close()
        assert r.status==200 and got['pid']==old, (r.status,got,s.log())
        eventually(lambda: not s.pid_alive(old), 'old process did not retire: '+s.log())
        assert request(port)==(200,dict(pid=new,inherited=True)), s.log()
        print(f'PASS restart: {old} drained /upload, {new} handles same port')
        return s
    except Exception:
        s.cleanup(); raise


def do_rejected_start(tmp, exe, mode):
    s=Case(tmp,exe)
    try:
        old=s.await_n(1)[0]
        port=s.chosen_port
        env={'GRACEFUL_TEST_FAIL_START':'1'} if mode=='exit' else {'GRACEFUL_TEST_FAIL_READY':'1'}
        os.kill(old,signal.SIGHUP)
        assert s.await_inherited(1)==old
        if mode=='exit':
            eventually(lambda: list(s.dir.glob('gracefulrestart-*/ack')), 'no IPC for new launch')
        else:
            eventually(lambda: (s.dir/'prepared').exists(), 'no prepared barrier')
        eventually(lambda: request(port)==(200,dict(pid=old,inherited=False)), 'old stopped accepting')
        assert s.pid_alive(old)
    finally:
        s.cleanup()
    print('PASS rejected '+mode)


def do_signal_shutdown(tmp, exe, second):
    s=Case(tmp,exe)
    try:
        old=s.await_n(1)[0]
        port=s.chosen_port
        conn=http.client.HTTPConnection('127.0.0.1',port,timeout=2)
        conn.request('GET','/stall')
        eventually(lambda:(s.dir/'stalled').exists(),'stall request')
        os.kill(old,signal.SIGTERM)
        eventually(lambda: not request(port),'shutdown failed to close listener')
        if second: os.kill(old,signal.SIGTERM)
        eventually(lambda: not s.pid_alive(old),'process failed to exit; '+s.log())
        assert s.process.wait(timeout=2)==0, s.log()
        print('PASS ' + ('forced second signal' if second else 'drain'))
    finally: s.cleanup()


def main():
    root=Path(tempfile.mkdtemp(prefix='acceptance-',dir='/tmp'))
    try:
        exe=Path(os.environ.get('GRACEFUL_TEST_BINARY','')).resolve() if os.environ.get('GRACEFUL_TEST_BINARY') else root/'service'
        pkg=Path(__file__).resolve().parent
        if not os.environ.get('GRACEFUL_TEST_BINARY'):
            subprocess.run(['go','build','-o',str(exe),'.'],cwd=pkg/'testdata/fixture',check=True)
        do_restart(root,exe)
        for mode in ('exit','ready'): do_rejected_start(root,exe,mode)
        for second in (False,True): do_signal_shutdown(root,exe,second)
    finally:
        subprocess.run(['rm','-rf',str(root)],check=True)

if __name__=='__main__': main()
