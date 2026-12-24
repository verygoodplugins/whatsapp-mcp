"""Delivery/read status of our own messages, read from the bridge's receipt tables."""

import sqlite3

import pytest

import main
import whatsapp

DM = "15550000001@s.whatsapp.net"
GROUP = "120000000001@g.us"
T1 = "2024-01-15 10:30:05+00:00"
T2 = "2024-01-15 10:31:00+00:00"
T3 = "2024-01-15 10:32:00+00:00"

SCHEMA = """
    CREATE TABLE chats (jid TEXT PRIMARY KEY, name TEXT, last_message_time TIMESTAMP);
    CREATE TABLE messages (
        id TEXT, chat_jid TEXT, sender TEXT, content TEXT, timestamp TIMESTAMP,
        is_from_me BOOLEAN, media_type TEXT, filename TEXT, quoted_message_id TEXT,
        PRIMARY KEY (id, chat_jid)
    );
"""
RECEIPT_SCHEMA = """
    CREATE TABLE message_receipts (
        message_id TEXT NOT NULL, chat_jid TEXT NOT NULL, recipient_jid TEXT NOT NULL,
        delivered_at TIMESTAMP, read_at TIMESTAMP, played_at TIMESTAMP,
        PRIMARY KEY (message_id, recipient_jid)
    );
    CREATE TABLE message_recipient_snapshots (
        message_id TEXT PRIMARY KEY, chat_jid TEXT NOT NULL,
        recorded_at TIMESTAMP NOT NULL, member_count INTEGER NOT NULL
    );
"""


def _member(n):
    return f"1555000010{n}@s.whatsapp.net"


@pytest.fixture
def db(tmp_path, monkeypatch):
    path = tmp_path / "messages.db"
    conn = sqlite3.connect(path)
    conn.executescript(SCHEMA + RECEIPT_SCHEMA)
    conn.execute("INSERT INTO chats VALUES (?, 'Alice', '2024-01-15 10:30:00+00:00')", (DM,))
    conn.execute("INSERT INTO chats VALUES (?, 'Team', '2024-01-15 10:30:00+00:00')", (GROUP,))
    for mid, chat, mine in [
        ("dm-out", DM, 1),
        ("dm-in", DM, 0),
        ("grp-out", GROUP, 1),
    ]:
        conn.execute(
            "INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me) VALUES (?, ?, ?, 'hi', ?, ?)",
            (mid, chat, "me" if mine else DM, "2024-01-15 10:30:00+00:00", mine),
        )
    conn.commit()
    conn.close()
    monkeypatch.setattr(whatsapp, "MESSAGES_DB_PATH", str(path))
    monkeypatch.setattr(whatsapp, "WHATSMEOW_DB_PATH", str(tmp_path / "absent.db"))
    return path


def _receipt(db, mid, jid, d=None, r=None, p=None, chat=DM):
    conn = sqlite3.connect(db)
    conn.execute("INSERT INTO message_receipts VALUES (?, ?, ?, ?, ?, ?)", (mid, chat, jid, d, r, p))
    conn.commit()
    conn.close()


def _snapshot(db, mid, chat=GROUP):
    conn = sqlite3.connect(db)
    conn.execute("INSERT INTO message_recipient_snapshots VALUES (?, ?, ?, 5)", (mid, chat, T1))
    conn.commit()
    conn.close()


@pytest.mark.parametrize(
    ("times", "status"),
    [
        ((None, None, None), "sent"),
        ((T1, None, None), "delivered"),
        ((T1, T2, None), "read"),
        ((T1, T2, T3), "played"),
        ((None, T2, None), "read"),  # read arrived without a delivery receipt
    ],
)
def test_dm_status_is_highest_stage_reached(db, times, status):
    _receipt(db, "dm-out", DM, *times)

    result = whatsapp.get_message_status("dm-out", DM)

    assert result["status"] == status
    assert result["is_group"] is False
    assert result["delivered_at"] == (times[0] and "2024-01-15T10:30:05+00:00")


def test_dm_without_receipts_is_sent(db):
    result = whatsapp.get_message_status("dm-out", DM)

    assert result["status"] == "sent"
    assert result["delivered_at"] is None and result["read_at"] is None


def test_message_not_ours_has_no_status(db):
    result = whatsapp.get_message_status("dm-in", DM)

    assert result["from_me"] is False
    assert result["status"] is None


def test_unknown_message_is_an_error(db):
    assert "not found" in whatsapp.get_message_status("nope", DM)["error"]


def test_group_with_everyone_delivered_and_two_read_is_delivered(db):
    _snapshot(db, "grp-out")
    for n in range(5):
        _receipt(db, "grp-out", _member(n), T1, T2 if n < 2 else None, chat=GROUP)

    result = whatsapp.get_message_status("grp-out", GROUP)

    assert result["status"] == "delivered"
    assert (result["recipients"], result["delivered"], result["read"], result["played"]) == (5, 5, 2, 0)
    assert result["recipients_complete"] is True
    assert [r["status"] for r in result["per_recipient"]] == ["delivered"] * 3 + ["read"] * 2


def test_group_with_one_recipient_not_yet_delivered_is_sent(db):
    _snapshot(db, "grp-out")
    _receipt(db, "grp-out", _member(0), T1, chat=GROUP)
    _receipt(db, "grp-out", _member(1), chat=GROUP)

    result = whatsapp.get_message_status("grp-out", GROUP)

    assert result["status"] == "sent"
    assert result["delivered"] == 1


def test_group_without_snapshot_is_flagged_incomplete(db):
    _receipt(db, "grp-out", _member(0), T1, chat=GROUP)

    assert whatsapp.get_message_status("grp-out", GROUP)["recipients_complete"] is False


def test_group_per_recipient_list_is_capped(db):
    for n in range(105):
        _receipt(db, "grp-out", f"1555001{n:04d}@s.whatsapp.net", T1, chat=GROUP)

    result = whatsapp.get_message_status("grp-out", GROUP)

    assert result["recipients"] == 105
    assert len(result["per_recipient"]) == 100
    assert result["per_recipient_truncated"] is True


def test_lid_and_phone_rows_for_one_person_count_once(db, tmp_path, monkeypatch):
    whatsmeow = tmp_path / "whatsapp.db"
    conn = sqlite3.connect(whatsmeow)
    conn.execute("CREATE TABLE whatsmeow_lid_map (lid TEXT PRIMARY KEY, pn TEXT)")
    conn.execute("INSERT INTO whatsmeow_lid_map VALUES ('99900011122', '15550000101')")
    conn.commit()
    conn.close()
    monkeypatch.setattr(whatsapp, "WHATSMEOW_DB_PATH", str(whatsmeow))
    _receipt(db, "grp-out", _member(1), T2, None, chat=GROUP)
    _receipt(db, "grp-out", "99900011122@lid", T1, T3, chat=GROUP)

    result = whatsapp.get_message_status("grp-out", GROUP)

    assert result["recipients"] == 1
    assert result["per_recipient"][0]["jid"] == _member(1)
    assert result["per_recipient"][0]["status"] == "read"


def test_missing_receipt_tables_read_as_sent(db):
    conn = sqlite3.connect(db)
    conn.executescript("DROP TABLE message_receipts; DROP TABLE message_recipient_snapshots;")
    conn.close()

    assert whatsapp.get_message_status("dm-out", DM)["status"] == "sent"
    assert whatsapp.get_message_status("grp-out", GROUP)["recipients_complete"] is False


def test_listing_shows_status_on_own_messages_only(db):
    _receipt(db, "dm-out", DM, T1, T2)

    messages = {m["id"]: m for m in whatsapp.list_messages(chat_jid=DM, include_context=False)}

    assert messages["dm-out"]["status"] == "read"
    assert "status" not in messages["dm-in"]
    assert "status_incomplete" not in messages["dm-in"]


def test_listing_marks_group_message_without_snapshot_incomplete(db):
    messages = whatsapp.list_messages(chat_jid=GROUP, include_context=False)

    assert messages[0]["status"] == "sent"
    assert messages[0]["status_incomplete"] is True


def test_listing_survives_a_broken_receipts_table(db):
    conn = sqlite3.connect(db)
    conn.execute("DROP TABLE message_receipts")
    conn.execute("CREATE TABLE message_receipts (message_id TEXT)")  # wrong shape
    conn.close()

    messages = whatsapp.list_messages(chat_jid=DM, include_context=False)

    assert {m["id"] for m in messages} == {"dm-out", "dm-in"}
    assert all("status" not in m for m in messages)


def test_context_tool_shows_status_on_own_messages(db):
    _receipt(db, "dm-out", DM, T1)

    result = main.get_message_context("dm-out", before=1, after=1)

    assert result["message"]["status"] == "delivered"


@pytest.mark.parametrize("bridge_payload", [{"success": True, "message": "ok", "message_id": "3EB0ABC"}])
def test_send_tools_return_message_id(monkeypatch, tmp_path, bridge_payload):
    media = tmp_path / "a.ogg"
    media.write_bytes(b"x")

    class Resp:
        status_code = 200
        text = ""

        def json(self):
            return bridge_payload

    monkeypatch.setattr(whatsapp.requests, "post", lambda *a, **k: Resp())

    assert main.send_message(DM, "hi")["message_id"] == "3EB0ABC"
    assert main.send_file(DM, str(media))["message_id"] == "3EB0ABC"
    assert main.send_audio_message(DM, str(media))["message_id"] == "3EB0ABC"


def test_send_from_an_older_bridge_returns_null_message_id(monkeypatch):
    class Resp:
        status_code = 200
        text = ""

        def json(self):
            return {"success": True, "message": "ok"}

    monkeypatch.setattr(whatsapp.requests, "post", lambda *a, **k: Resp())

    assert main.send_message(DM, "hi") == {"success": True, "message": "ok", "message_id": None}


@pytest.fixture
def whatsmeow_connects(tmp_path, monkeypatch):
    """A lid map with 20 people; returns the list of connections opened to it."""
    path = tmp_path / "whatsapp.db"
    conn = sqlite3.connect(path)
    conn.execute("CREATE TABLE whatsmeow_lid_map (lid TEXT PRIMARY KEY, pn TEXT)")
    conn.executemany(
        "INSERT INTO whatsmeow_lid_map VALUES (?, ?)",
        [(f"9990001{n:04d}", f"1555002{n:04d}") for n in range(20)],
    )
    conn.commit()
    conn.close()
    monkeypatch.setattr(whatsapp, "WHATSMEOW_DB_PATH", str(path))
    opened = []
    real_connect = sqlite3.connect

    def counting_connect(target, *args, **kwargs):
        if str(target) == str(path):
            opened.append(target)
        return real_connect(target, *args, **kwargs)

    monkeypatch.setattr(whatsapp.sqlite3, "connect", counting_connect)
    return opened


def test_status_of_many_lid_recipients_opens_whatsapp_db_once(db, whatsmeow_connects, monkeypatch):
    monkeypatch.setattr(whatsapp, "get_sender_name", lambda jid: jid)
    for n in range(20):
        _receipt(db, "grp-out", f"9990001{n:04d}@lid", T1, chat=GROUP)

    result = whatsapp.get_message_status("grp-out", GROUP)

    assert result["recipients"] == 20
    assert len(whatsmeow_connects) == 1


def test_listing_many_lid_recipients_opens_whatsapp_db_once(db, whatsmeow_connects):
    conn = sqlite3.connect(db)
    for k in range(3):
        conn.execute(
            "INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me) "
            "VALUES (?, ?, 'me', 'hi', '2024-01-15 10:30:00+00:00', 1)",
            (f"grp-extra-{k}", GROUP),
        )
    conn.commit()
    conn.close()
    for mid in ("grp-out", "grp-extra-0", "grp-extra-1", "grp-extra-2"):
        _snapshot(db, mid)
        for n in range(20):
            _receipt(db, mid, f"9990001{n:04d}@lid", T1, chat=GROUP)
    items = [
        {"id": mid, "chat_jid": GROUP, "is_from_me": True}
        for mid in ("grp-out", "grp-extra-0", "grp-extra-1", "grp-extra-2")
    ]

    whatsapp.add_message_statuses(items)

    assert all(i["status"] == "delivered" for i in items)
    assert len(whatsmeow_connects) == 1


def test_big_group_resolves_at_most_100_names(db, monkeypatch):
    for n in range(105):
        _receipt(db, "grp-out", f"1555001{n:04d}@s.whatsapp.net", T1, chat=GROUP)
    lookups = []
    monkeypatch.setattr(whatsapp, "get_sender_name", lambda jid: lookups.append(jid) or jid)

    result = whatsapp.get_message_status("grp-out", GROUP)

    assert len(lookups) <= 100
    assert result["per_recipient_truncated"] is True


def test_small_group_is_not_truncated(db):
    for n in range(3):
        _receipt(db, "grp-out", _member(n), T1, chat=GROUP)

    result = whatsapp.get_message_status("grp-out", GROUP)

    assert result["per_recipient_truncated"] is False


def test_group_without_snapshot_with_one_read_receipt_is_unknown(db):
    _receipt(db, "grp-out", _member(0), T1, T2, chat=GROUP)

    result = whatsapp.get_message_status("grp-out", GROUP)

    assert result["status"] == "unknown"
    assert (result["recipients"], result["read"], result["recipients_complete"]) == (1, 1, False)


def test_listing_group_without_snapshot_with_a_receipt_is_unknown(db):
    _receipt(db, "grp-out", _member(0), T1, T2, chat=GROUP)

    messages = whatsapp.list_messages(chat_jid=GROUP, include_context=False)

    assert messages[0]["status"] == "unknown"
    assert messages[0]["status_incomplete"] is True
