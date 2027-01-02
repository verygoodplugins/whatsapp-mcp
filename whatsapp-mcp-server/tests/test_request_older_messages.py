from types import SimpleNamespace

import pytest
import requests

import main
import whatsapp

CHAT_JID = "12025551234@s.whatsapp.net"


class BridgeResponse:
    def __init__(self, status_code, success, message):
        self.status_code = status_code
        self._payload = {"success": success, "message": message}
        self.text = message

    def json(self):
        return self._payload


@pytest.fixture
def bridge(monkeypatch):
    """Capture bridge POSTs; tests override `response` to change the reply."""

    state = SimpleNamespace(
        calls=[],
        response=BridgeResponse(200, True, "Requested up to 50 messages"),
    )

    def fake_post(url, json, headers=None):
        state.calls.append({"url": url, "json": json, "headers": headers})
        if isinstance(state.response, Exception):
            raise state.response
        return state.response

    monkeypatch.setenv("WHATSAPP_BRIDGE_TOKEN", "test-token")
    monkeypatch.setattr(whatsapp.requests, "post", fake_post)
    return state


def test_tool_posts_history_request_to_bridge(bridge):
    result = main.request_older_messages(f" {CHAT_JID} ", count=200)

    assert result == {"success": True, "message": "Requested up to 50 messages"}
    assert bridge.calls == [
        {
            "url": f"{whatsapp.WHATSAPP_API_BASE_URL}/history",
            "json": {"chat_jid": CHAT_JID, "count": 200},
            "headers": {"Authorization": "Bearer test-token"},
        }
    ]


def test_tool_requests_fifty_messages_by_default(bridge):
    main.request_older_messages(CHAT_JID)

    assert bridge.calls[0]["json"]["count"] == 50


@pytest.mark.parametrize(
    ("chat_jid", "count", "expected_message"),
    [
        ("", 50, "Chat JID"),
        ("   ", 50, "Chat JID"),
        (CHAT_JID, 0, "between 1 and 500"),
        (CHAT_JID, 501, "between 1 and 500"),
    ],
)
def test_invalid_input_is_rejected_without_calling_bridge(bridge, chat_jid, count, expected_message):
    result = main.request_older_messages(chat_jid, count)

    assert result["success"] is False
    assert expected_message in result["message"]
    assert bridge.calls == []


@pytest.mark.parametrize(
    ("status_code", "bridge_message"),
    [
        (404, "No stored message for this chat to anchor the request"),
        (503, "Not connected to WhatsApp"),
    ],
)
def test_bridge_errors_are_surfaced(bridge, status_code, bridge_message):
    bridge.response = BridgeResponse(status_code, False, bridge_message)

    result = main.request_older_messages(CHAT_JID)

    assert result["success"] is False
    assert f"HTTP {status_code}" in result["message"]
    assert bridge_message in result["message"]


def test_unreachable_bridge_returns_failure(bridge):
    bridge.response = requests.ConnectionError("connection refused")

    result = main.request_older_messages(CHAT_JID)

    assert result["success"] is False
    assert "connection refused" in result["message"]
