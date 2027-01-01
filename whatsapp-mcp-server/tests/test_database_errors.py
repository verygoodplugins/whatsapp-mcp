"""A database that cannot be read must be reported, not returned as "no data"."""

import sqlite3

import pytest
from mcp.server.fastmcp.exceptions import ToolError

import main
import whatsapp

JID = "12025550100@s.whatsapp.net"

READS = {
    "list_messages": lambda: whatsapp.list_messages(),
    "list_chats": lambda: whatsapp.list_chats(),
    "search_contacts": lambda: whatsapp.search_contacts("alex"),
    "get_contact_chats": lambda: whatsapp.get_contact_chats(JID),
    "get_last_interaction": lambda: whatsapp.get_last_interaction(JID),
    "get_chat": lambda: whatsapp.get_chat(JID),
    "get_direct_chat_by_contact": lambda: whatsapp.get_direct_chat_by_contact("12025550100"),
}


@pytest.fixture
def broken_messages_db(tmp_path, monkeypatch):
    path = tmp_path / "messages.db"
    path.write_bytes(b"this is not a SQLite database" * 100)
    monkeypatch.setattr(whatsapp, "MESSAGES_DB_PATH", str(path))
    monkeypatch.setattr(whatsapp, "WHATSMEOW_DB_PATH", str(tmp_path / "whatsapp.db"))
    return path


@pytest.mark.parametrize("read", READS.values(), ids=READS.keys())
def test_unreadable_messages_db_raises(broken_messages_db, read):
    with pytest.raises(sqlite3.DatabaseError):
        read()


def test_unreadable_contact_store_raises(tmp_path, monkeypatch):
    messages = tmp_path / "messages.db"
    conn = sqlite3.connect(messages)
    conn.execute("CREATE TABLE chats (jid TEXT PRIMARY KEY, name TEXT, last_message_time TIMESTAMP)")
    conn.close()
    contacts = tmp_path / "whatsapp.db"
    contacts.write_bytes(b"this is not a SQLite database" * 100)
    monkeypatch.setattr(whatsapp, "MESSAGES_DB_PATH", str(messages))
    monkeypatch.setattr(whatsapp, "WHATSMEOW_DB_PATH", str(contacts))

    with pytest.raises(sqlite3.DatabaseError):
        whatsapp.search_contacts("alex")


async def test_database_error_reaches_the_client_as_a_tool_error(broken_messages_db):
    with pytest.raises(ToolError, match="file is not a database"):
        await main.mcp.call_tool("list_chats", {})


def test_sender_name_lookup_stays_best_effort(broken_messages_db):
    # Name enrichment must not break a result that was already read.
    assert whatsapp.get_sender_name(JID) == JID
