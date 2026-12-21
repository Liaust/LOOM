"""Launch-scoped metadata adapter for Hermes's native sidecar publisher.

The primary transport is untouched. Only the optional sidecar receives bounded,
content-free status snapshots. Reuse the native socket publisher, replacing a
dead instance and replaying the latest snapshot without blocking the agent.
"""
import json
import threading
import time

from herdr_status import REQUEST_KINDS, Status

MAX_BYTES = 256 << 10
METHOD = "herdr.status.snapshot"
EVENTS = {"message.start", "message.complete", "message.delta", "message.interim",
          "reasoning.delta", "reasoning.available", "error", "request.cancel",
          "tool.start", "tool.complete", "tool.generating", "thinking.delta", "session.info",
          "subagent.spawn_requested", "subagent.start", "subagent.progress", "subagent.thinking",
          "subagent.tool", "subagent.text", "subagent.complete"}


def identifier(value):
    return value if isinstance(value, str) and 0 < len(value) <= 256 and value.isprintable() else None


def project(frame):
    """Whitelist before any JSON serialization; never copy messages or text."""
    if not isinstance(frame, dict):
        return None
    result = frame.get("result")
    if isinstance(result, dict) and identifier(result.get("session_id")) and isinstance(result.get("messages"), list):
        if not (identifier(result.get("stored_session_id")) or
                (identifier(result.get("resumed")) and identifier(result.get("session_key")))):
            return None
        if not isinstance(result.get("info"), dict):
            return None
        # Both envelopes identify a new UI session. Status only needs the
        # presence marker, never the stored session ID or resume key.
        out = {"session_id": result["session_id"], "stored_session_id": True,
               "info": {}, "messages": []}
        if isinstance(result.get("running"), bool):
            out["running"] = result["running"]
        if isinstance(result["info"].get("running"), bool):
            out["info"]["running"] = result["info"]["running"]
        return {"result": out}
    params, method = frame.get("params"), frame.get("method")
    if not isinstance(method, str) or not isinstance(params, dict) or not identifier(params.get("session_id")):
        return None
    if method in REQUEST_KINDS and identifier(frame.get("id")):
        return {"id": frame["id"], "method": method, "params": {
            "session_id": params["session_id"], "tool_name": identifier(params.get("tool_name"))}}
    if method != "event" or not isinstance(params.get("type"), str) or params["type"] not in EVENTS:
        return None
    payload = params.get("payload")
    payload = payload if isinstance(payload, dict) else {}
    keys = ("subagent_id", "parent_id") if params["type"].startswith("subagent.") else {
        "request.cancel": ("id",), "tool.complete": ("name",), "message.complete": ("status",),
    }.get(params["type"], ())
    small = {key: payload[key] for key in keys
             if identifier(payload.get(key))}
    if params["type"] == "session.info" and isinstance(payload.get("running"), bool):
        small["running"] = payload["running"]
    return {"method": "event", "params": {"session_id": params["session_id"],
            "type": params["type"], "payload": small}}


def snapshot(status):
    state, kind, count = status.state or ("clear", None, 0)
    records = {child["path"]: {"state": "working" if child["active"] else "idle", "title": child["title"]}
               for child in status.children.values()}
    frame = {"method": METHOD, "params": {"version": 1,
             "state": state, "kind": kind, "children": count, "records": records}}
    if len(json.dumps(frame).encode()) > MAX_BYTES:
        frame["params"].update(state="error", kind=None, children=0, records={}, fault="metadata_limit")
    return frame


class MetadataPublisher:
    def __init__(self, url, *, native_factory, interval=0.1, heartbeat=1.0, **_kwargs):
        self._url, self._factory = url, native_factory
        self._interval, self._heartbeat = interval, heartbeat
        self._lock, self._stop = threading.Lock(), threading.Event()
        self._dirty = False
        self._status = Status(None, None, self._changed, self._changed)
        self._latest = None
        self._worker = threading.Thread(target=self._pump, name="herdr-status-metadata", daemon=True)
        self._worker.start()

    def _changed(self, *_):
        self._dirty = True

    def write(self, obj):
        if self._stop.is_set():
            return False
        frame = project(obj)
        if frame is not None:
            with self._lock:
                self._status.frame(frame)
        return True

    def _pump(self):
        publisher, sent, at = None, None, 0.0
        try:
            while not self._stop.wait(self._interval):
                with self._lock:
                    # Serialize once per display interval, not once per token.
                    if self._dirty:
                        self._latest = snapshot(self._status)
                        self._dirty = False
                    latest = self._latest
                if latest is None or (latest == sent and time.monotonic() - at < self._heartbeat):
                    continue
                try:
                    if publisher is None:
                        publisher = self._factory(self._url)
                    accepted = publisher.write(latest)
                except Exception:
                    accepted = False
                if accepted:
                    sent, at = latest, time.monotonic()
                else:
                    if publisher is not None:
                        try:
                            publisher.close()
                        except Exception:
                            pass
                    publisher, sent = None, None
                    self._stop.wait(self._heartbeat)
        finally:
            if publisher is not None:
                publisher.close()

    def close(self):
        self._stop.set()
        self._worker.join(timeout=3)


def install():
    from tui_gateway import event_publisher
    original = event_publisher.WsPublisherTransport
    if getattr(original, "_herdr_metadata", False):
        return

    class Publisher(MetadataPublisher):
        _herdr_metadata = True

        def __init__(self, url, **kwargs):
            super().__init__(url, native_factory=original, **kwargs)

    event_publisher.WsPublisherTransport = Publisher
