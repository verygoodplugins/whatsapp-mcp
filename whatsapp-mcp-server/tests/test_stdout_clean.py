"""stdout carries JSON-RPC on the stdio transport, so nothing else may write to it."""

import ast
import json
import os
import subprocess
import sys
from pathlib import Path

import pytest
import requests

import whatsapp

SERVER_DIR = Path(__file__).resolve().parent.parent


def _stdout_prints(tree: ast.Module) -> list[int]:
    """Line numbers of print() calls without file=sys.stderr, ignoring `if __name__ == "__main__"` CLIs."""
    lines = []
    for statement in tree.body:
        # main.py's __main__ block *is* the server; audio.py's is a standalone CLI.
        for node in ast.walk(statement):
            if isinstance(node, ast.Call) and isinstance(node.func, ast.Name) and node.func.id == "print":
                if not any(k.arg == "file" and ast.unparse(k.value) == "sys.stderr" for k in node.keywords):
                    lines.append(node.lineno)
    return lines


@pytest.mark.parametrize("path", sorted(SERVER_DIR.glob("*.py")), ids=lambda p: p.name)
def test_server_modules_never_print_to_stdout(path):
    tree = ast.parse(path.read_text(encoding="utf-8"))
    if path.name == "audio.py":
        tree.body = [s for s in tree.body if not (isinstance(s, ast.If) and "__name__" in ast.unparse(s.test))]
    assert _stdout_prints(tree) == []


def test_download_failure_is_logged_to_stderr(monkeypatch, capsys):
    def refuse(*args, **kwargs):
        raise requests.ConnectionError("bridge is down")

    monkeypatch.setattr(whatsapp.requests, "post", refuse)

    assert whatsapp.download_media("msg1", "12025550100@s.whatsapp.net") is None

    captured = capsys.readouterr()
    assert captured.out == ""
    assert "bridge is down" in captured.err


def test_stdio_server_writes_only_json_rpc_to_stdout(tmp_path):
    env = {
        **os.environ,
        "PYTHONUNBUFFERED": "1",  # otherwise a stray print can sit in the buffer and hide the bug
        "WHATSAPP_MCP_TRANSPORT": "stdio",
        "WHATSAPP_API_URL": "http://127.0.0.1:1/api",  # nothing listens here
        "WHATSAPP_DB_PATH": str(tmp_path / "messages.db"),
        "WHATSMEOW_DB_PATH": str(tmp_path / "whatsapp.db"),
    }
    requests_ = [
        {
            "jsonrpc": "2.0",
            "id": 1,
            "method": "initialize",
            "params": {
                "protocolVersion": "2025-06-18",
                "capabilities": {},
                "clientInfo": {"name": "test", "version": "0"},
            },
        },
        {"jsonrpc": "2.0", "method": "notifications/initialized"},
        {
            "jsonrpc": "2.0",
            "id": 2,
            "method": "tools/call",
            "params": {
                "name": "download_media",
                "arguments": {"message_id": "msg1", "chat_jid": "12025550100@s.whatsapp.net"},
            },
        },
    ]
    server = subprocess.Popen(
        [sys.executable, str(SERVER_DIR / "main.py")],
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        env=env,
    )
    try:
        server.stdin.write("".join(json.dumps(r) + "\n" for r in requests_))
        server.stdin.flush()
        lines = []
        # Keep stdin open until the tool call is answered, or the server may drop it.
        while line := server.stdout.readline():
            lines.append(line)
            if '"id":2' in line:
                break
        rest, errors = server.communicate(timeout=30)
    finally:
        server.kill()

    for line in lines + rest.splitlines():
        assert json.loads(line)["jsonrpc"] == "2.0"
    assert "Request error" in errors
