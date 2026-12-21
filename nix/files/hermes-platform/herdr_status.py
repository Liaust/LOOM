"""Report one native Hermes TUI's lifecycle through Herdr's OSC7501 protocol."""

import argparse
import asyncio
import base64
import contextlib
from collections import deque
import hashlib
import hmac
import json
import os
from pathlib import Path
import re
import secrets
import signal
import sys
import time


NATIVE_WRAPPER = Path("/etc/profiles/per-user/agents/bin/hermes")
REQUEST_KINDS = {"clarify": "question", "approval": "permission", "sudo": "permission",
                 "secret": "auth", "vault.unlock_prompt": "auth", "vault.save_login": "auth",
                 "vault.code": "auth", "setup_beat": "question", "theme.pick": "question"}


class Status:
    def __init__(self, app, title, emit, emit_record=None):
        self.app, self.title, self.emit = app, title, emit
        self.emit_record = emit_record or (lambda record_id, state, title: None)
        self.session = None
        self.state = None
        self.parent_state = None
        self.requests = {}
        self.active = False
        self.pending_outcome = None
        self.children = {}
        self.finished_children = deque(maxlen=1024)
        self.child_number = 0

    @property
    def child_count(self):
        return sum(child["active"] for child in self.children.values())

    def set(self, state, kind=None):
        self.parent_state = (state, kind)
        self.refresh()

    def refresh(self):
        state, kind = self.parent_state or ("clear", None)
        count = self.child_count
        if count and state not in {"blocked", "error"}:
            state, kind = "working", None
        value = (state, kind, count)
        if self.state == value:
            return
        self.state = value
        self.emit(state, kind)

    def clear(self):
        self.session = None
        self.requests.clear()
        self.active = False
        self.pending_outcome = None
        self.children.clear()
        self.finished_children.clear()
        self.child_number = 0
        self.set("clear")

    def subagent(self, event, payload):
        """Only called for events on the exact owned parent session.

        Emit standard per-terminal records, never helper terminals or private
        goal/text/tool payloads. Keep ended ancestors while descendants run:
        clearing an OSC7501 path would otherwise clear its children as well.
        """
        sid = payload.get("subagent_id")
        if not isinstance(sid, str) or not sid or len(sid) > 256:
            return
        if event == "subagent.complete":
            child = self.children.get(sid)
            if sid not in self.finished_children:
                self.finished_children.append(sid)
            if child is None:
                return
            child["active"] = False
            for key, item in sorted(list(self.children.items()),
                                    key=lambda pair: len(pair[1]["path"]), reverse=True):
                if item["active"]:
                    continue
                descendants = any(c["active"] and c["path"].startswith(item["path"] + "/")
                                  for c in self.children.values())
                if descendants:
                    self.emit_record(item["path"], "idle", item["title"])
                else:
                    self.emit_record(item["path"], "clear", "")
                    del self.children[key]
            if not self.child_count and not self.active and self.parent_state in {
                    ("idle", None), ("done", None)}:
                self.parent_state = ("done", None)
            self.refresh()
            return
        if event not in {"subagent.spawn_requested", "subagent.start", "subagent.progress",
                         "subagent.thinking", "subagent.tool", "subagent.text"}:
            return
        if sid in self.finished_children:
            return  # late progress must not resurrect an ended child
        if sid not in self.children:
            parent_id = payload.get("parent_id")
            parent = self.children.get(parent_id) if isinstance(parent_id, str) else None
            segment = "hermes-" + hashlib.sha256(sid.encode()).hexdigest()[:16]
            path = parent["path"] + "/" + segment if parent else segment
            self.child_number += 1
            self.children[sid] = {"active": True, "path": path,
                                  "title": f"Subagent {self.child_number}"}
            self.emit_record(path, "working", self.children[sid]["title"])
        self.refresh()

    def frame(self, frame):
        if not isinstance(frame, dict):
            return
        result = frame.get("result")
        # Native create and resume have different envelopes. Resume has
        # resumed/session_key (stored_session_id lives inside info), so requiring
        # create's top-level stored_session_id stranded us on the old UI sid.
        # A plain session-info/list response is not a conversation switch.
        if (isinstance(result, dict) and isinstance(result.get("session_id"), str)
                and ("stored_session_id" in result
                     or (isinstance(result.get("resumed"), str)
                         and isinstance(result.get("session_key"), str)))
                and isinstance(result.get("info"), dict)
                and isinstance(result.get("messages"), list)):
            if self.session and self.session != result["session_id"]:
                self.clear()
            self.session = result["session_id"]
            self.requests.clear()
            self.pending_outcome = None
            running = result["info"].get("running", result.get("running"))
            self.active = running is True
            self.set("working" if self.active else "idle" if running is False else "clear")
            return
        params = frame.get("params")
        if not isinstance(params, dict) or not self.session or params.get("session_id") != self.session:
            return
        method = frame.get("method")
        if method in REQUEST_KINDS and isinstance(frame.get("id"), str):
            self.requests[frame["id"]] = (method, params.get("tool_name"))
            self.set("blocked", REQUEST_KINDS[method])
            return
        if method != "event":
            return
        event = params.get("type")
        payload = params.get("payload")
        payload = payload if isinstance(payload, dict) else {}
        if isinstance(event, str) and event.startswith("subagent."):
            self.subagent(event, payload)
        elif event == "message.complete":
            self.requests.clear()
            outcome = payload.get("status")
            self.pending_outcome = {"error": "error", "interrupted": "idle", "complete": "done"}.get(outcome, "clear")
            if outcome != "complete":
                self.active = False
            # Native prompt_turn emits this BEFORE goal/loop hooks and releases
            # running only in its finally block. Reply text is not proof that
            # the session is idle; the settled session.info is that bookend.
            self.set("working" if self.active and outcome == "complete" else self.pending_outcome)
        elif event == "error":
            self.requests.clear()
            self.active = False
            self.pending_outcome = None
            self.set("error")
        elif event == "request.cancel":
            pending = self.requests.pop(payload.get("id"), None)
            if pending and not self.requests:
                self.set("working" if self.active else "idle")
        elif event == "tool.complete":
            name = payload.get("name")
            if not isinstance(name, str):
                return
            self.requests = {key: value for key, value in self.requests.items()
                             if value[0] != name and value[1] != name}
            if self.active and not self.requests:
                self.set("working")
        elif event == "message.start":
            self.active = True
            self.pending_outcome = None
            self.requests.clear()
            self.set("working")
        elif event in {"message.delta", "message.interim", "reasoning.delta", "reasoning.available"}:
            if self.active:
                # A new model iteration after a human request proves it resumed.
                self.requests.clear()
                self.set("working")
        elif event in {"tool.start", "tool.generating", "thinking.delta"}:
            if self.active and not self.requests:
                self.set("working")
        elif event == "session.info":
            if payload.get("running") is True:
                self.active = True
                if not self.requests:
                    self.set("working")
            elif payload.get("running") is False:
                was_active = self.active
                self.active = False
                if self.pending_outcome is not None:
                    outcome, self.pending_outcome = self.pending_outcome, None
                    self.requests.clear()
                    self.set(outcome)
                elif was_active:
                    # Manual compression has running edges without a message
                    # completion. Settle it too, without fabricating a reply.
                    self.requests.clear()
                    if self.parent_state != ("error", None):
                        self.set("idle")
                elif self.state is None or self.state[0] == "clear":
                    self.set("idle")


def osc(app, title, state, kind=None, *, record_id=None, msg=None):
    if state == "clear":
        suffix = f":id={record_id}" if record_id else ""
        return f"\x1b]7501;state=clear{suffix}\x1b\\".encode()
    fields = [f"state={state}", f"app={app}",
              "title=" + base64.b64encode(title.encode()).decode()]
    if kind:
        fields.append(f"kind={kind}")
    if record_id:
        fields.append(f"id={record_id}")
    if msg:
        fields.append("msg=" + base64.b64encode(msg.encode()).decode())
    return ("\x1b]7501;" + ":".join(fields) + "\x1b\\").encode()


def native_python(wrapper=NATIVE_WRAPPER):
    matches = re.findall(r"^export HERMES_PYTHON='(/nix/store/[^'\n]+/bin/python3)'$",
                         wrapper.read_text(), re.M)
    if len(matches) != 1 or not os.access(matches[0], os.X_OK):
        raise ValueError("native Hermes interpreter declaration changed")
    return matches[0]


def authorized(path, token, connected):
    return not connected and isinstance(path, str) and hmac.compare_digest(path.encode(), token.encode())


class Reports:
    """Apply authoritative small snapshots; retain identity when the feed fails."""
    def __init__(self, write):
        self.write = write
        self.records = {}
        self.state = None
        self.child_count = 0

    def apply(self, frame):
        if not isinstance(frame, dict) or frame.get("method") != "herdr.status.snapshot":
            raise ValueError("unsupported status feed")
        data = frame.get("params")
        if not isinstance(data, dict) or data.get("version") != 1:
            raise ValueError("unsupported status snapshot")
        state, kind = data.get("state"), data.get("kind")
        count, records = data.get("children"), data.get("records")
        if (state not in {"clear", "idle", "working", "done", "blocked", "error"}
                or kind not in {None, "question", "permission", "auth"}
                or type(count) is not int or not 0 <= count <= 2048
                or not isinstance(records, dict) or len(records) > 2048):
            raise ValueError("invalid status snapshot")
        for path, record in records.items():
            if (not isinstance(path, str) or len(path) > 8192
                    or not re.fullmatch(r"hermes-[a-f0-9]{16}(?:/hermes-[a-f0-9]{16})*", path)
                    or not isinstance(record, dict) or record.get("state") not in {"idle", "working"}
                    or not isinstance(record.get("title"), str)
                    or not re.fullmatch(r"Subagent [0-9]{1,9}", record["title"])):
                raise ValueError("invalid child snapshot")
        removed = set(self.records) - set(records)
        for path in sorted(removed, key=len, reverse=True):
            self.write("clear", None, "", record_id=path)
        for path, record in sorted(records.items(), key=lambda pair: len(pair[0])):
            if self.records.get(path) != record or any(path.startswith(old + "/") for old in removed):
                self.write(record["state"], None, record["title"], record_id=path)
        self.records = records
        self.child_count = count
        fault = data.get("fault") == "metadata_limit"
        value = (state, kind, count, fault)
        if value != self.state:
            self.state = value
            msg = ("Status metadata limit exceeded" if fault else
                   f"{count} subagent{'s' if count != 1 else ''} running" if count else None)
            self.write(state, kind, None, msg=msg)

    def unavailable(self):
        # Feed loss proves neither Idle nor exit. Keep the known agent icon and
        # expose a recoverable error instead of falling back to Python.
        for path in sorted(self.records, key=len, reverse=True):
            self.write("clear", None, "", record_id=path)
        self.records = {}
        self.child_count = 0
        if self.state != ("disconnected",):
            self.write("error", None, None, msg="Status connection lost; reconnecting")
            self.state = ("disconnected",)

    def clear(self):
        self.records = {}
        self.child_count = 0
        self.state = None
        self.write("clear", None, None)


async def run(command, app, title, trace=None):
    try:
        from websockets.asyncio.server import serve
        from websockets.exceptions import ConnectionClosed
    except ImportError:
        print("Herdr status unavailable: native WebSocket dependency changed; starting Hermes normally.", file=sys.stderr)
        os.execv(command[0], command)

    token = "/status?token=" + secrets.token_urlsafe(32)
    connected = False
    trace_left = 128

    def write_report(state, kind, report_title, record_id=None, msg=None):
        nonlocal trace_left
        with contextlib.suppress(OSError):
            os.write(sys.stdout.fileno(), osc(app, title if report_title is None else report_title, state, kind,
                                             record_id=record_id, msg=msg))
        if trace is not None and trace_left:
            trace_left -= 1
            with contextlib.suppress(OSError):
                trace.write(json.dumps(dict(at=time.time(), app=app, state=state, kind=kind,
                                            record_id=record_id, children=reports.child_count)) + "\n")
                trace.flush()

    reports = Reports(write_report)
    stopping = False
    last_seen = time.monotonic()

    async def receive(connection):
        nonlocal connected, last_seen
        if not authorized(connection.request.path, token, connected):
            await connection.close(code=1008)
            return
        connected = True
        try:
            with contextlib.suppress(ConnectionClosed):
                async for raw in connection:
                    try:
                        reports.apply(json.loads(raw))
                        last_seen = time.monotonic()
                    except (ValueError, TypeError):
                        reports.unavailable()
        finally:
            connected = False
            if not stopping:
                reports.unavailable()

    async def watch():
        while True:
            await asyncio.sleep(2)
            if time.monotonic() - last_seen > 6:
                reports.unavailable()

    try:
        server = await serve(receive, "127.0.0.1", 0, ping_interval=None, max_size=256 << 10,
                             max_queue=16, compression=None)
    except OSError:
        print("Herdr status unavailable: local event listener could not start; starting Hermes normally.", file=sys.stderr)
        os.execv(command[0], command)
    async with server:
        env = dict(os.environ)
        env.pop("LOOM_HERDR_STATUS_TRACE", None)
        bootstrap = Path(__file__).resolve().parent / "herdr_gateway_bootstrap"
        if not (bootstrap / "sitecustomize.py").is_file() or not (bootstrap.parent / "herdr_publisher.py").is_file():
            print("Herdr compact status unavailable: launch adapter missing; starting Hermes normally.", file=sys.stderr)
            os.execv(command[0], command)
        env["PYTHONPATH"] = str(bootstrap) + (os.pathsep + env["PYTHONPATH"] if env.get("PYTHONPATH") else "")
        env["LOOM_HERDR_STATUS_METADATA"] = "1"
        # Native Nix exports HERMES_TUI_DIR after this wrapper. The private
        # Python bootstrap selects this optional overlay after those defaults.
        env.pop("LOOM_HERDR_TUI_DIR", None)
        frontend = bootstrap.parent / "tui"
        if (frontend / "dist/entry.js").is_file():
            env["LOOM_HERDR_TUI_DIR"] = str(frontend)
        port = server.sockets[0].getsockname()[1]
        env["HERMES_TUI_SIDECAR_URL"] = f"ws://127.0.0.1:{port}{token}"
        child = await asyncio.create_subprocess_exec(*command, env=env)
        watchdog = asyncio.create_task(watch())
        loop = asyncio.get_running_loop()
        for signum in (signal.SIGTERM, signal.SIGHUP):
            loop.add_signal_handler(signum, lambda sig=signum: child.send_signal(sig) if child.returncode is None else None)
        # The TUI owns raw keyboard input; an external Ctrl+C reaches its process too.
        loop.add_signal_handler(signal.SIGINT, lambda: None)
        try:
            return await child.wait()
        finally:
            stopping = True
            watchdog.cancel()
            with contextlib.suppress(asyncio.CancelledError):
                await watchdog
            reports.clear()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app", choices=("loom-mina", "loom-tyler"), required=True)
    parser.add_argument("command", nargs=argparse.REMAINDER)
    args = parser.parse_args()
    command = args.command[1:] if args.command[:1] == ["--"] else args.command
    if not command or not Path(command[0]).is_absolute():
        parser.error("an absolute native launcher is required")
    if not os.environ.get("HC_TERMINAL_ID") or not sys.stdout.isatty() or os.environ.get("HERMES_TUI_SIDECAR_URL"):
        os.execv(command[0], command)
    try:
        python = native_python()
    except (OSError, ValueError):
        print("Herdr status unavailable: native interpreter selection changed; starting Hermes normally.", file=sys.stderr)
        os.execv(command[0], command)
    if os.path.realpath(sys.executable) != os.path.realpath(python):
        os.execv(python, [python, str(Path(__file__).resolve()), *sys.argv[1:]])
    title = "MINA" if args.app == "loom-mina" else "Tyler"
    trace_path = os.environ.get("LOOM_HERDR_STATUS_TRACE")
    with contextlib.ExitStack() as stack:
        trace = None
        if trace_path:
            fd = os.open(trace_path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
            trace = stack.enter_context(os.fdopen(fd, "w"))
        return asyncio.run(run(command, args.app, title, trace))


if __name__ == "__main__":
    sys.exit(main())
