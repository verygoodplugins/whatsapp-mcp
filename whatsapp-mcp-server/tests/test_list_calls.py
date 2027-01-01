"""list_calls: reads the bridge's calls table.

Live rows are keyed by whatever JID the call event carried (usually a LID),
so a phone-number filter must reach them through whatsmeow_lid_map. A live
row's duration is ring time on the linked device and is not reported; a
call_log row's is the phone's talk time. Stores from bridges without the
`source` column (or without a calls table) must still read.
"""

import sqlite3

import pytest

import whatsapp
from main import mcp

CHATS = "CREATE TABLE chats (jid TEXT PRIMARY KEY, name TEXT, last_message_time TIMESTAMP);"
CALLS = """
    CREATE TABLE calls (
        call_id TEXT, chat_jid TEXT, from_jid TEXT, timestamp TIMESTAMP, is_from_me BOOLEAN,
        call_type TEXT, is_group BOOLEAN, result TEXT, duration_sec INTEGER, ended_at TIMESTAMP,
        reason TEXT, {source}
        PRIMARY KEY (call_id, chat_jid)
    );
"""

ALICE_PN = "972500000001"
ALICE_LID = "86350596112"
BOB = "972500000002@s.whatsapp.net"


@pytest.fixture
def whatsmeow_db(tmp_path, monkeypatch):
    path = tmp_path / "whatsapp.db"
    conn = sqlite3.connect(path)
    conn.executescript(
        "CREATE TABLE whatsmeow_lid_map (lid TEXT PRIMARY KEY, pn TEXT);"
        "CREATE TABLE whatsmeow_contacts (our_jid TEXT, their_jid TEXT, first_name TEXT, full_name TEXT,"
        " push_name TEXT, business_name TEXT);"
    )
    conn.execute("INSERT INTO whatsmeow_lid_map VALUES (?, ?)", (ALICE_LID, ALICE_PN))
    conn.commit()
    conn.close()
    monkeypatch.setattr(whatsapp, "WHATSMEOW_DB_PATH", str(path))


def _messages_db(tmp_path, monkeypatch, *, with_source=True, with_calls=True):
    path = tmp_path / "messages.db"
    conn = sqlite3.connect(path)
    conn.executescript(CHATS)
    conn.execute("INSERT INTO chats VALUES (?, ?, NULL)", (f"{ALICE_PN}@s.whatsapp.net", "Alice"))
    conn.execute("INSERT INTO chats VALUES (?, ?, NULL)", (BOB, "Bob"))
    if with_calls:
        conn.executescript(CALLS.format(source="source TEXT NOT NULL DEFAULT 'live'," if with_source else ""))
        rows = [
            # Live incoming call answered on the phone: 5 s of ringing seen.
            (
                "C1",
                f"{ALICE_LID}@lid",
                f"{ALICE_LID}@lid",
                "2026-11-30 15:59:43+00:00",
                0,
                "voice",
                0,
                "ended",
                5,
                "2026-11-30 15:59:48+00:00",
                "accepted_elsewhere",
                "live",
            ),
            # Phone call log: outgoing call to Alice with real talk time.
            (
                "C2",
                f"{ALICE_PN}@s.whatsapp.net",
                "972599999999@s.whatsapp.net",
                "2026-11-20 08:00:00+00:00",
                1,
                "voice",
                0,
                "ended",
                754,
                "2026-11-20 08:12:34+00:00",
                None,
                "call_log",
            ),
            ("C3", BOB, BOB, "2026-11-25 10:00:00+00:00", 0, "video", 0, "missed", 30, None, "", "live"),
        ]
        cols = 12 if with_source else 11
        conn.executemany(f"INSERT INTO calls VALUES ({','.join('?' * cols)})", [r[:cols] for r in rows])
    conn.commit()
    conn.close()
    monkeypatch.setattr(whatsapp, "MESSAGES_DB_PATH", str(path))


def test_lists_newest_first_with_trusted_durations_only(tmp_path, monkeypatch, whatsmeow_db):
    _messages_db(tmp_path, monkeypatch)
    calls = whatsapp.list_calls()
    assert [c["call_id"] for c in calls] == ["C1", "C3", "C2"]
    by_id = {c["call_id"]: c for c in calls}
    assert by_id["C1"]["duration_sec"] is None  # ring time, not talk time
    assert by_id["C1"]["ended_at"] is None
    assert by_id["C2"]["ended_at"] == "2026-11-20 08:12:34+00:00"
    assert by_id["C2"]["duration_sec"] == 754
    assert by_id["C2"]["direction"] == "outgoing" and by_id["C2"]["caller"] is None
    assert by_id["C1"]["direction"] == "incoming"
    assert by_id["C3"]["call_type"] == "video" and by_id["C3"]["reason"] is None


def test_phone_filter_matches_lid_keyed_live_rows(tmp_path, monkeypatch, whatsmeow_db):
    _messages_db(tmp_path, monkeypatch)
    assert [c["call_id"] for c in whatsapp.list_calls(jid=ALICE_PN)] == ["C1", "C2"]
    assert [c["call_id"] for c in whatsapp.list_calls(jid=f"{ALICE_LID}@lid", limit=1)] == ["C1"]


def test_lid_row_resolves_contact_name(tmp_path, monkeypatch, whatsmeow_db):
    _messages_db(tmp_path, monkeypatch)
    (c1,) = whatsapp.list_calls(jid=ALICE_PN, limit=1)
    assert c1["chat_name"] == "Alice"


def test_date_and_result_filters(tmp_path, monkeypatch, whatsmeow_db):
    _messages_db(tmp_path, monkeypatch)
    assert [c["call_id"] for c in whatsapp.list_calls(after="2026-11-21", before="2026-11-30")] == ["C3"]
    # An offset bound is compared in UTC: 17:59 +02:00 is 15:59 UTC.
    assert [c["call_id"] for c in whatsapp.list_calls(after="2026-11-30T17:59:00+02:00")] == ["C1"]
    assert [c["call_id"] for c in whatsapp.list_calls(result="missed")] == ["C3"]
    with pytest.raises(ValueError):
        whatsapp.list_calls(result="nope")
    with pytest.raises(ValueError):
        whatsapp.list_calls(after="yesterday")


def test_store_without_source_column_reads_as_live(tmp_path, monkeypatch, whatsmeow_db):
    _messages_db(tmp_path, monkeypatch, with_source=False)
    calls = whatsapp.list_calls()
    assert {c["source"] for c in calls} == {"live"}
    assert all(c["duration_sec"] is None for c in calls)


def test_store_without_calls_table_returns_empty(tmp_path, monkeypatch, whatsmeow_db):
    _messages_db(tmp_path, monkeypatch, with_calls=False)
    assert whatsapp.list_calls() == []


def test_offset_timestamps_sort_and_filter_by_real_time(tmp_path, monkeypatch, whatsmeow_db):
    """Older bridges stored live calls in the host's zone (e.g. +02:00)."""
    _messages_db(tmp_path, monkeypatch)
    conn = sqlite3.connect(whatsapp.MESSAGES_DB_PATH)
    # 17:30 +02:00 is 15:30 UTC: before C1 (15:59 UTC), though its text sorts after.
    conn.execute(
        "INSERT INTO calls VALUES ('C4', ?, ?, '2026-11-30 17:30:00+02:00', 0, 'voice', 0,"
        " 'missed', 20, NULL, '', 'live')",
        (BOB, BOB),
    )
    conn.commit()
    conn.close()
    assert [c["call_id"] for c in whatsapp.list_calls(limit=2)] == ["C1", "C4"]
    assert [c["call_id"] for c in whatsapp.list_calls(after="2026-11-30 15:45")] == ["C1"]
    # Exclusive at the exact second, whatever the stored offset suffix.
    assert [c["call_id"] for c in whatsapp.list_calls(after="2026-11-30 15:59:43")] == []


async def test_result_values_are_in_the_published_schema():
    (tool,) = [t for t in await mcp.list_tools() if t.name == "list_calls"]
    options = tool.inputSchema["properties"]["result"]["anyOf"]
    assert {"type": "null"} in options
    assert [o["enum"] for o in options if "enum" in o] == [list(whatsapp.CALL_RESULTS)]
