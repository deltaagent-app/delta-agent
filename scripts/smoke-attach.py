"""Exercise the release binary's direct host and attach without a real agent."""

import fcntl
import json
import os
from pathlib import Path
import pty
import select
import socket
import struct
import subprocess
import tempfile
import termios
import time

ROOT = Path(__file__).resolve().parents[1]
BINARY = ROOT / "bin/delta-agent"
SERVER = ROOT / "scripts/server.sh"


def wait_for(fd, marker):
    output = bytearray()
    deadline = time.monotonic() + 10
    while marker not in output:
        if not select.select([fd], [], [], max(0, deadline - time.monotonic()))[0]:
            raise TimeoutError(f"missing {marker!r} in {output[-512:]!r}")
        output.extend(os.read(fd, 4096))


def check_attach(env, host):
    with socket.socket(socket.AF_UNIX) as conn:
        conn.settimeout(5)
        conn.connect(str(host))
        request = {"id": "1", "method": "workspace.create",
                   "params": {"cwd": env["HOME"], "label": "attach-test"}}
        conn.sendall(json.dumps(request).encode() + b"\n")
        reply = json.loads(conn.makefile("rb").readline())
        assert "result" in reply, reply

    master, slave = pty.openpty()
    try:
        fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", 31, 92, 0, 0))
        original = termios.tcgetattr(slave)
        with subprocess.Popen([BINARY, "attach", "--resize", "attach-test"],
                              env=env, stdin=slave, stdout=slave, stderr=slave) as proc:
            try:
                wait_for(master, b"Ctrl-] detaches")
                os.write(master, b"echo size-$(stty size)\r")
                wait_for(master, b"size-30 92")
                os.write(master, b"\x1d")
                assert proc.wait(timeout=5) == 0
                assert termios.tcgetattr(slave) == original, "terminal left in raw mode"
            finally:
                if proc.poll() is None:
                    proc.kill()
    finally:
        os.close(master)
        os.close(slave)


def smoke(home):
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        port = listener.getsockname()[1]
    env = {"HOME": str(home), "PATH": os.environ["PATH"], "SHELL": "/bin/sh",
           "DELTA_AGENT_ADDR": f"127.0.0.1:{port}", "TERM": "xterm-256color"}
    # Generate a fresh config with the binary's own backend selection.
    subprocess.run([BINARY, "config", "set", "pricing.refresh=false"], env=env, check=True)
    host = home / ".local/share/delta-agent/host.sock"
    try:
        # A first start prints an operator sign-in link. Keep it out of CI logs.
        subprocess.run(["/bin/bash", SERVER, "start"], env=env, check=True,
                       stdout=subprocess.DEVNULL)
        try:
            subprocess.run(["/bin/bash", SERVER, "status"], env=env, check=True)
            subprocess.run([BINARY, "host", "status"], env=env, check=True)
            check_attach(env, host)
        finally:
            subprocess.run(["/bin/bash", SERVER, "stop", "--timeout", "10"], env=env, check=True)
    finally:
        if host.exists():
            subprocess.run([BINARY, "host", "stop", "--socket", host], env=env, check=True)


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(dir="/tmp") as tmp:
        smoke(Path(tmp).resolve())
