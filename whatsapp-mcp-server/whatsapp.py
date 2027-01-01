import difflib
import json
import os
import os.path
import re
import sqlite3
import sys
from dataclasses import dataclass, field
from datetime import UTC, datetime
from pathlib import Path
from typing import Any

import requests

import audio

# Configuration via environment variables with sensible defaults
_DEFAULT_BRIDGE_STORE_DIR = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "whatsapp-bridge", "store")
MESSAGES_DB_PATH = os.getenv(
    "WHATSAPP_DB_PATH",
    os.path.join(_DEFAULT_BRIDGE_STORE_DIR, "messages.db"),
)
WHATSMEOW_DB_PATH = os.getenv(
    "WHATSMEOW_DB_PATH",
    os.path.join(_DEFAULT_BRIDGE_STORE_DIR, "whatsapp.db"),
)
WHATSAPP_API_BASE_URL = os.getenv("WHATSAPP_API_URL", "http://localhost:8080/api")

_BRIDGE_TOKEN_PATH = os.path.join(os.path.dirname(WHATSMEOW_DB_PATH), ".bridge-token")


def _connect_messages_db() -> sqlite3.Connection:
    """Open messages.db read-only, refusing to invent it.

    sqlite3.connect() silently creates an empty database when the path is
    wrong, and every read path here maps sqlite3.Error to an empty result, so
    a misconfigured WHATSAPP_DB_PATH (or a bridge that never ran) used to read
    as "you have no messages" rather than a setup problem. FileNotFoundError is
    not a sqlite3.Error, so it surfaces to the MCP client as a tool error with
    an actionable message. SQLite's mode=ro prevents both database creation
    and writes, even if the path disappears before the connection opens.
    """
    path = Path(MESSAGES_DB_PATH).resolve()
    try:
        return sqlite3.connect(path.as_uri() + "?mode=ro", uri=True)
    except sqlite3.OperationalError as exc:
        if not path.is_file():
            raise FileNotFoundError(
                f"WhatsApp messages database not found at {MESSAGES_DB_PATH}. "
                "Start the bridge once so it creates the store, or point WHATSAPP_DB_PATH at it."
            ) from exc
        raise


def _read_bridge_token() -> str | None:
    env = os.getenv("WHATSAPP_BRIDGE_TOKEN", "").strip()
    if env:
        return env
    try:
        with open(_BRIDGE_TOKEN_PATH, encoding="utf-8") as fh:
            value = fh.read().strip()
            return value or None
    except FileNotFoundError:
        return None
    except OSError:
        return None


def _bridge_headers() -> dict[str, str]:
    token = _read_bridge_token()
    if not token:
        return {}
    return {"Authorization": f"Bearer {token}"}


@dataclass
class Message:
    timestamp: datetime
    sender: str
    content: str
    is_from_me: bool
    chat_jid: str
    id: str
    chat_name: str | None = None
    media_type: str | None = None
    # For media_type == "reaction", the bridge stores the reacted-to message ID
    # in the `filename` column. Exposed to callers as `reaction_to_message_id`.
    filename: str | None = None
    # ID of the message this one is replying to (NULL for non-replies).
    quoted_message_id: str | None = None


@dataclass
class Chat:
    jid: str
    name: str | None
    last_message_time: datetime | None
    last_message: str | None = None
    last_sender: str | None = None
    last_is_from_me: bool | None = None
    # Bridge read marker (chats.last_read_time): how far we have read this
    # chat, from read receipts and history-sync backfill. NULL when the
    # bridge has never seen a read for the chat, or predates the column.
    last_read_time: datetime | None = None

    @property
    def is_group(self) -> bool:
        """Determine if chat is a group based on JID pattern."""
        return self.jid.endswith("@g.us")

    @property
    def unread(self) -> bool:
        """Whether the chat's last message is inbound and unread by us.

        With a read marker this is genuine unread — a chat read on the phone
        or another linked device is not reported. Without one (older bridge,
        or a chat WhatsApp never reported a read for) it degrades to the old
        heuristic: unread if the last message is inbound.

        A missing last-message row (`last_is_from_me is None`) cannot establish
        direction — protocol/unsupported events can advance last_message_time
        without storing a message — so those chats are not reported as unread.
        """
        if self.last_message_time is None or self.last_is_from_me is None:
            return False
        if self.last_is_from_me:
            return False
        if self.last_read_time is None:
            return True
        return self.last_message_time > self.last_read_time


@dataclass
class Contact:
    phone_number: str | None
    name: str | None
    jid: str


@dataclass
class MessageContext:
    message: Message
    before: list[Message]
    after: list[Message]


def msg_to_dict(message: Message, include_sender_name: bool = True) -> dict[str, Any]:
    """Convert a Message dataclass to a dictionary for JSON serialization."""
    # Extract phone number from JID (e.g., "1234567890@s.whatsapp.net" -> "1234567890")
    sender_phone = message.sender.split("@")[0] if "@" in message.sender else message.sender

    sender_name = None
    sender_display = None
    if include_sender_name:
        if message.is_from_me:
            sender_name = "Me"
            sender_display = "Me"
        else:
            resolved_name = get_sender_name(message.sender)
            # Check if we got an actual name (not just the JID back)
            if resolved_name and resolved_name != message.sender and resolved_name != sender_phone:
                sender_name = resolved_name
                sender_display = f"{resolved_name} ({sender_phone})"
            else:
                sender_name = sender_phone
                sender_display = sender_phone

    return {
        "id": message.id,
        "timestamp": message.timestamp.isoformat(),
        "sender_jid": message.sender,
        "sender_phone": sender_phone,
        "sender_name": sender_name,
        "sender_display": sender_display,  # "Name (phone)" or just phone if no name
        "content": message.content,
        "is_from_me": message.is_from_me,
        "chat_jid": message.chat_jid,
        "chat_name": message.chat_name,
        "media_type": message.media_type,
        "filename": (message.filename or None) if message.media_type and message.media_type != "reaction" else None,
        "reaction_to_message_id": (message.filename if message.media_type == "reaction" else None),
        "quoted_message_id": message.quoted_message_id,
    }


def chat_to_dict(chat: "Chat") -> dict[str, Any]:
    """Convert a Chat dataclass to a dictionary for JSON serialization."""
    return {
        "jid": chat.jid,
        "name": chat.name,
        "is_group": chat.is_group,
        "last_message_time": chat.last_message_time.isoformat() if chat.last_message_time else None,
        "last_message": chat.last_message,
        "last_sender": chat.last_sender,
        "last_is_from_me": chat.last_is_from_me,
        "last_read_time": chat.last_read_time.isoformat() if chat.last_read_time else None,
        "unread": chat.unread,
    }


def contact_to_dict(contact: "Contact") -> dict[str, Any]:
    """Convert a Contact dataclass to a dictionary for JSON serialization."""
    return {"phone_number": contact.phone_number, "name": contact.name, "jid": contact.jid}


def _last_read_time_select(cursor: sqlite3.Cursor, table_alias: str) -> str:
    """SELECT expression for chats.last_read_time, or a NULL literal.

    The bridge adds the column through its own migration, so a messages.db
    written by an older bridge doesn't have it yet. Reads must keep working
    against such a store — those chats simply report last_read_time = None.
    """
    columns = {row[1] for row in cursor.execute("PRAGMA table_info(chats)").fetchall()}
    return f"{table_alias}.last_read_time" if "last_read_time" in columns else "NULL"


def _last_message_join(chat_alias: str, msg_alias: str) -> str:
    """Deterministic single-row join to the chat's latest message.

    Multiple messages can share last_message_time (history sync is second-
    resolution). Joining solely on timestamp would duplicate chat rows and
    make last_is_from_me / unread non-deterministic; pick one id as tie-break.
    """
    return f"""
            LEFT JOIN messages {msg_alias} ON {chat_alias}.jid = {msg_alias}.chat_jid
                AND {msg_alias}.id = (
                    SELECT m.id FROM messages m
                    WHERE m.chat_jid = {chat_alias}.jid
                      AND m.timestamp = {chat_alias}.last_message_time
                    ORDER BY m.id DESC
                    LIMIT 1
                )
    """


def _sender_aliases(value: str) -> list[str]:
    # messages.sender is written inconsistently: the same contact may appear as
    # bare phone ("13232432100"), full phone JID ("13232432100@s.whatsapp.net"),
    # bare LID ("231241139937355"), or full LID JID ("231241139937355@lid").
    # whatsmeow_lid_map (whatsapp.db) maps pn<->lid; we emit all four forms so
    # an IN-based filter catches every row regardless of which form was stored.
    bare = value.split("@", 1)[0]
    pn: str | None = None
    lid: str | None = None
    if os.path.isfile(WHATSMEOW_DB_PATH):
        try:
            conn = sqlite3.connect(WHATSMEOW_DB_PATH)
            try:
                row = conn.execute("SELECT lid FROM whatsmeow_lid_map WHERE pn = ?", (bare,)).fetchone()
                if row:
                    pn, lid = bare, row[0]
                else:
                    row = conn.execute("SELECT pn FROM whatsmeow_lid_map WHERE lid = ?", (bare,)).fetchone()
                    if row:
                        lid, pn = bare, row[0]
            finally:
                conn.close()
        except sqlite3.Error:
            pass

    aliases: list[str] = []
    if pn:
        aliases += [pn, f"{pn}@s.whatsapp.net"]
    if lid:
        aliases += [lid, f"{lid}@lid"]
    if not aliases:
        # No mapping found; emit the bare form plus both possible suffixes so
        # we still match whichever form the bridge happened to store.
        aliases = [bare, f"{bare}@s.whatsapp.net", f"{bare}@lid"]
    return aliases


def _resolve_lid_to_phone(lid_or_jid: str) -> str | None:
    """Resolve a WhatsApp LID (linked device identifier) to a phone number.

    WhatsApp's newer protocol uses opaque LIDs (e.g. '35047067385985') as sender
    identifiers instead of phone numbers. The whatsmeow_lid_map table maps these
    back to real phone numbers.

    Returns the phone number if found, None otherwise.
    """
    if not os.path.exists(WHATSMEOW_DB_PATH):
        return None
    # Extract the numeric part from JID-style strings (e.g. '35047067385985@lid')
    lid = lid_or_jid.split("@")[0] if "@" in lid_or_jid else lid_or_jid
    try:
        conn = sqlite3.connect(WHATSMEOW_DB_PATH)
        cursor = conn.cursor()
        cursor.execute("SELECT pn FROM whatsmeow_lid_map WHERE lid = ? LIMIT 1", (lid,))
        row = cursor.fetchone()
        return row[0] if row else None
    except sqlite3.Error:
        return None
    finally:
        if "conn" in locals():
            conn.close()


def _resolve_name_from_whatsmeow(jid: str) -> str | None:
    """Look up a contact name from whatsmeow's contact store (whatsapp.db).

    Handles both standard JIDs (12345@s.whatsapp.net) and LIDs (opaque numeric
    identifiers used by WhatsApp's linked device protocol). LIDs are first
    resolved to phone numbers via whatsmeow_lid_map, then looked up in contacts.

    Falls back gracefully if the DB or table doesn't exist.
    """
    if not os.path.exists(WHATSMEOW_DB_PATH):
        return None

    lookup_jid = jid
    jid_prefix = jid.split("@")[0] if "@" in jid else jid
    jid_suffix = jid.split("@")[1] if "@" in jid else ""

    # If this is a LID (@lid suffix) or a raw number, try LID map first.
    # LIDs overlap in length with phone numbers (12-15 digits) so we always
    # attempt LID resolution and fall through to direct contact lookup if not found.
    if jid_suffix in ("lid", ""):
        phone = _resolve_lid_to_phone(jid_prefix)
        if phone:
            lookup_jid = phone + "@s.whatsapp.net"
        elif jid_suffix == "lid":
            # Definitely a LID but not in the map — can't resolve
            return None

    try:
        conn = sqlite3.connect(WHATSMEOW_DB_PATH)
        cursor = conn.cursor()
        # whatsmeow_contacts columns: our_jid, their_jid, first_name, full_name, push_name, business_name
        cursor.execute(
            "SELECT full_name, push_name, first_name, business_name FROM whatsmeow_contacts WHERE their_jid = ? LIMIT 1",
            (lookup_jid,),
        )
        row = cursor.fetchone()
        if row:
            # Prefer full_name, then push_name, then first_name, then business_name
            return row[0] or row[1] or row[2] or row[3] or None
        return None
    except sqlite3.Error:
        return None
    finally:
        if "conn" in locals():
            conn.close()


def _is_placeholder_chat_name(jid: str, name: str | None) -> bool:
    """Report whether a stored chat name is one of the bridge's own fallbacks.

    When the bridge cannot resolve a display name it writes the bare numeric
    user-part of the JID (or "Group <id>") into chats.name. Those are stand-ins,
    not names anyone chose, so they may be replaced by anything better we find.
    """
    if not name:
        return True
    bare = jid.split("@")[0]
    return name == bare or name == f"Group {bare}"


def _display_chat_name(jid: str, stored_name: str | None) -> str | None:
    """Return the best display name for a chat.

    messages.db is the source of truth and is used as-is whenever it holds a
    real name. Only when it holds a placeholder do we consult whatsmeow's
    contact store, which is where names live after a contact sync — the same
    lookup get_sender_name already does for message senders. The placeholder is
    kept when nothing better exists.

    The lookup opens its own short-lived connection, so it is deliberately
    gated on the placeholder check rather than run for every row.
    """
    placeholder = _is_placeholder_chat_name(jid, stored_name)
    wrong_self_name = not placeholder and _is_stored_self_name(jid, stored_name)
    if not placeholder and not wrong_self_name:
        return stored_name
    fallback = jid.split("@")[0] if wrong_self_name else stored_name
    return _resolve_name_from_whatsmeow(jid) or fallback


def _is_stored_self_name(jid: str, name: str | None) -> bool:
    """Recognize outgoing-first DM names cached as our own account number."""
    user, _, server = jid.partition("@")
    if server not in ("s.whatsapp.net", "lid") or not name or not name.isdecimal() or user == name:
        return False
    conn = None
    try:
        conn = sqlite3.connect(Path(WHATSMEOW_DB_PATH).resolve().as_uri() + "?mode=ro", uri=True)
        columns = {row[1] for row in conn.execute("PRAGMA table_info(whatsmeow_device)")}
        fields = [field for field in ("jid", "lid") if field in columns]
        own_jids = []
        if fields:
            own_jids = [
                jid
                for row in conn.execute("SELECT " + ", ".join(fields) + " FROM whatsmeow_device")
                for jid in row
                if jid
            ]
        if not own_jids:
            # Compatibility with stores that predate the device identity table.
            own_jids = [row[0] for row in conn.execute("SELECT DISTINCT our_jid FROM whatsmeow_contacts") if row[0]]
        own_users = {jid.split("@")[0].split(":")[0].split(".")[0] for jid in own_jids}
        peer = (_resolve_lid_to_phone(user) or user) if server == "lid" else user
        named_user = _resolve_lid_to_phone(name) or name
        return named_user in own_users and peer not in own_users
    except sqlite3.Error:
        return False
    finally:
        if conn is not None:
            conn.close()


def _like_escape(value: str) -> str:
    """Escape SQL LIKE wildcards so user input is matched literally (pair with ESCAPE '\\\\')."""
    return value.replace("\\", "\\\\").replace("%", "\\%").replace("_", "\\_")


def get_sender_name(sender_jid: str) -> str:
    try:
        conn = _connect_messages_db()
        cursor = conn.cursor()

        # First try matching by exact JID
        cursor.execute(
            """
            SELECT name
            FROM chats
            WHERE jid = ?
            LIMIT 1
        """,
            (sender_jid,),
        )

        result = cursor.fetchone()

        # If no result, try looking for the number within JIDs
        if not result:
            # Extract the phone number part if it's a JID
            if "@" in sender_jid:
                phone_part = sender_jid.split("@")[0]
            else:
                phone_part = sender_jid

            # Anchor on the user part so a short number cannot match a longer
            # unrelated JID by substring (e.g. 5551234 inside 15551234567@...).
            cursor.execute(
                """
                SELECT name
                FROM chats
                WHERE jid LIKE ? ESCAPE '\\'
                LIMIT 1
            """,
                (f"{_like_escape(phone_part)}@%",),
            )

            result = cursor.fetchone()

        if result and result[0] and not result[0].replace("+", "").isdigit():
            return result[0]

        # Fall back to whatsmeow contact store
        whatsmeow_name = _resolve_name_from_whatsmeow(sender_jid)
        if whatsmeow_name:
            return whatsmeow_name

        # Try with @s.whatsapp.net suffix if bare number
        if "@" not in sender_jid:
            whatsmeow_name = _resolve_name_from_whatsmeow(sender_jid + "@s.whatsapp.net")
            if whatsmeow_name:
                return whatsmeow_name

        return sender_jid

    except (sqlite3.Error, FileNotFoundError) as e:
        # Name enrichment must never break a result that was already read;
        # the primary read tools surface a missing store loudly on their own.
        print(f"Database error while getting sender name: {e}")
        return sender_jid
    finally:
        if "conn" in locals():
            conn.close()


def format_message(message: Message, show_chat_info: bool = True) -> None:
    """Print a single message with consistent formatting."""
    output = ""

    if show_chat_info and message.chat_name:
        output += f"[{message.timestamp:%Y-%m-%d %H:%M:%S}] Chat: {message.chat_name} "
    else:
        output += f"[{message.timestamp:%Y-%m-%d %H:%M:%S}] "

    content_prefix = ""
    if hasattr(message, "media_type") and message.media_type:
        content_prefix = f"[{message.media_type} - Message ID: {message.id} - Chat JID: {message.chat_jid}] "

    try:
        sender_name = get_sender_name(message.sender) if not message.is_from_me else "Me"
        output += f"From: {sender_name}: {content_prefix}{message.content}\n"
    except Exception as e:
        print(f"Error formatting message: {e}")
    return output


def format_messages_list(messages: list[Message], show_chat_info: bool = True) -> None:
    output = ""
    if not messages:
        output += "No messages to display."
        return output

    for message in messages:
        output += format_message(message, show_chat_info)
    return output


def list_messages(
    after: str | None = None,
    before: str | None = None,
    sender_phone_number: str | None = None,
    chat_jid: str | None = None,
    query: str | None = None,
    limit: int = 20,
    page: int = 0,
    include_context: bool = True,
    context_before: int = 1,
    context_after: int = 1,
    sort_by: str = "newest",
) -> list[dict[str, Any]]:
    """Get messages matching the specified criteria with optional context.

    Args:
        after: Optional ISO-8601 formatted string to only return messages after this date
        before: Optional ISO-8601 formatted string to only return messages before this date
        sender_phone_number: Optional phone number to filter messages by sender
        chat_jid: Optional chat JID to filter messages by chat
        query: Optional search term to filter messages by content
        limit: Maximum number of messages to return (default 20)
        page: Page number for pagination (default 0)
        include_context: Whether to include messages before and after matches (default True)
        context_before: Number of messages to include before each match (default 1)
        context_after: Number of messages to include after each match (default 1)
        sort_by: Sort order - "newest" (default) or "oldest" for chronological ordering

    Returns:
        List of message dictionaries with id, timestamp, sender, content, etc.
    """
    try:
        conn = _connect_messages_db()
        cursor = conn.cursor()

        # Build base query
        query_parts = [
            "SELECT messages.timestamp, messages.sender, chats.name, messages.content, messages.is_from_me, chats.jid, messages.id, messages.media_type, messages.quoted_message_id, messages.filename FROM messages"
        ]
        query_parts.append("JOIN chats ON messages.chat_jid = chats.jid")
        where_clauses = []
        params = []

        # Add filters
        if after:
            try:
                after = datetime.fromisoformat(after)
            except ValueError:
                raise ValueError(f"Invalid date format for 'after': {after}. Please use ISO-8601 format.")

            where_clauses.append("messages.timestamp > ?")
            params.append(after)

        if before:
            try:
                before = datetime.fromisoformat(before)
            except ValueError:
                raise ValueError(f"Invalid date format for 'before': {before}. Please use ISO-8601 format.")

            where_clauses.append("messages.timestamp < ?")
            params.append(before)

        if sender_phone_number:
            aliases = _sender_aliases(sender_phone_number)
            placeholders = ",".join("?" * len(aliases))
            where_clauses.append(f"messages.sender IN ({placeholders})")
            params.extend(aliases)

        if chat_jid:
            where_clauses.append("messages.chat_jid = ?")
            params.append(chat_jid)

        if query:
            # SQLite's LOWER() only handles ASCII, so LIKE LOWER(...) silently
            # excludes Unicode matches. instr() on the raw column preserves them.
            where_clauses.append("(instr(LOWER(messages.content), LOWER(?)) > 0 OR instr(messages.content, ?) > 0)")
            params.extend([query, query])

        if where_clauses:
            query_parts.append("WHERE " + " AND ".join(where_clauses))

        # Add sorting and pagination
        offset = page * limit
        order = "DESC" if sort_by == "newest" else "ASC"
        query_parts.append(f"ORDER BY messages.timestamp {order}")
        query_parts.append("LIMIT ? OFFSET ?")
        params.extend([limit, offset])

        cursor.execute(" ".join(query_parts), tuple(params))
        messages = cursor.fetchall()

        result = []
        for msg in messages:
            message = Message(
                timestamp=datetime.fromisoformat(msg[0]),
                sender=msg[1],
                chat_name=msg[2],
                content=msg[3],
                is_from_me=msg[4],
                chat_jid=msg[5],
                id=msg[6],
                media_type=msg[7],
                quoted_message_id=msg[8] if len(msg) > 8 else None,
                filename=msg[9] if len(msg) > 9 else None,
            )
            result.append(message)

        if include_context and result:
            # Add context for each message, deduplicated by message ID
            seen_ids = set()
            messages_with_context = []
            for msg in result:
                context = get_message_context(msg.id, context_before, context_after)
                for ctx_msg in context.before:
                    if ctx_msg.id not in seen_ids:
                        seen_ids.add(ctx_msg.id)
                        messages_with_context.append(ctx_msg)
                if context.message.id not in seen_ids:
                    seen_ids.add(context.message.id)
                    messages_with_context.append(context.message)
                for ctx_msg in context.after:
                    if ctx_msg.id not in seen_ids:
                        seen_ids.add(ctx_msg.id)
                        messages_with_context.append(ctx_msg)

            return [msg_to_dict(msg) for msg in messages_with_context]

        # Return messages without context
        return [msg_to_dict(msg) for msg in result]

    except sqlite3.Error as e:
        print(f"Database error: {e}")
        return []
    finally:
        if "conn" in locals():
            conn.close()


def get_message_context(message_id: str, before: int = 5, after: int = 5) -> MessageContext:
    """Get context around a specific message."""
    try:
        conn = _connect_messages_db()
        cursor = conn.cursor()

        # Get the target message first
        cursor.execute(
            """
            SELECT messages.timestamp, messages.sender, chats.name, messages.content, messages.is_from_me, chats.jid, messages.id, messages.chat_jid, messages.media_type, messages.quoted_message_id, messages.filename
            FROM messages
            JOIN chats ON messages.chat_jid = chats.jid
            WHERE messages.id = ?
        """,
            (message_id,),
        )
        msg_data = cursor.fetchone()

        if not msg_data:
            raise ValueError(f"Message with ID {message_id} not found")

        target_message = Message(
            timestamp=datetime.fromisoformat(msg_data[0]),
            sender=msg_data[1],
            chat_name=msg_data[2],
            content=msg_data[3],
            is_from_me=msg_data[4],
            chat_jid=msg_data[5],
            id=msg_data[6],
            media_type=msg_data[8],
            quoted_message_id=msg_data[9] if len(msg_data) > 9 else None,
            filename=msg_data[10] if len(msg_data) > 10 else None,
        )

        # Get messages before
        cursor.execute(
            """
            SELECT messages.timestamp, messages.sender, chats.name, messages.content, messages.is_from_me, chats.jid, messages.id, messages.media_type, messages.quoted_message_id, messages.filename
            FROM messages
            JOIN chats ON messages.chat_jid = chats.jid
            WHERE messages.chat_jid = ? AND messages.timestamp < ?
            ORDER BY messages.timestamp DESC
            LIMIT ?
        """,
            (msg_data[7], msg_data[0], before),
        )

        before_messages = []
        for msg in cursor.fetchall():
            before_messages.append(
                Message(
                    timestamp=datetime.fromisoformat(msg[0]),
                    sender=msg[1],
                    chat_name=msg[2],
                    content=msg[3],
                    is_from_me=msg[4],
                    chat_jid=msg[5],
                    id=msg[6],
                    media_type=msg[7],
                    quoted_message_id=msg[8] if len(msg) > 8 else None,
                    filename=msg[9] if len(msg) > 9 else None,
                )
            )

        # Get messages after
        cursor.execute(
            """
            SELECT messages.timestamp, messages.sender, chats.name, messages.content, messages.is_from_me, chats.jid, messages.id, messages.media_type, messages.quoted_message_id, messages.filename
            FROM messages
            JOIN chats ON messages.chat_jid = chats.jid
            WHERE messages.chat_jid = ? AND messages.timestamp > ?
            ORDER BY messages.timestamp ASC
            LIMIT ?
        """,
            (msg_data[7], msg_data[0], after),
        )

        after_messages = []
        for msg in cursor.fetchall():
            after_messages.append(
                Message(
                    timestamp=datetime.fromisoformat(msg[0]),
                    sender=msg[1],
                    chat_name=msg[2],
                    content=msg[3],
                    is_from_me=msg[4],
                    chat_jid=msg[5],
                    id=msg[6],
                    media_type=msg[7],
                    quoted_message_id=msg[8] if len(msg) > 8 else None,
                    filename=msg[9] if len(msg) > 9 else None,
                )
            )

        return MessageContext(message=target_message, before=before_messages, after=after_messages)

    except sqlite3.Error as e:
        print(f"Database error: {e}")
        raise
    finally:
        if "conn" in locals():
            conn.close()


def list_chats(
    query: str | None = None,
    limit: int = 20,
    page: int = 0,
    include_last_message: bool = True,
    sort_by: str = "last_active",
) -> list[dict[str, Any]]:
    """Get chats matching the specified criteria.

    Returns:
        List of chat dictionaries with jid, name, is_group, last_message, etc.
    """
    try:
        conn = _connect_messages_db()
        cursor = conn.cursor()

        names: dict[tuple[str, str | None], str | None] = {}

        def name_for_chat(jid, stored_name):
            key = (jid, stored_name)
            if key not in names:
                names[key] = _display_chat_name(jid, stored_name)
            return names[key]

        # Resolve before filtering/sorting/pagination, using the same cached
        # value for the returned row. The default activity path stays bounded
        # to the selected page when no name search is requested.
        conn.create_function("resolved_chat_name", 2, name_for_chat)

        # The last message is always joined — is_from_me feeds the unread
        # flag — but its content is only selected when asked for. The columns
        # are referenced by tuple index downstream, so the result shape stays
        # constant across the branch.
        if include_last_message:
            last_message_select = "messages.content as last_message, messages.sender as last_sender"
        else:
            last_message_select = "NULL as last_message, NULL as last_sender"

        query_parts = [
            f"""
            SELECT
                chats.jid,
                chats.name,
                chats.last_message_time,
                {last_message_select},
                messages.is_from_me as last_is_from_me,
                {_last_read_time_select(cursor, "chats")}
            FROM chats
            {_last_message_join("chats", "messages")}
        """
        ]

        # Keep read/ephemeral state for unknown conversations, but do not list
        # metadata-only rows as chats until content or a reaction is stored.
        where_clauses = [
            "(chats.last_message_time IS NOT NULL OR EXISTS "
            "(SELECT 1 FROM messages activity WHERE activity.chat_jid = chats.jid))"
        ]
        params = []

        if query:
            # instr() on the raw column matches Unicode; LOWER()+LIKE only covers ASCII.
            where_clauses.append(
                "(instr(LOWER(resolved_chat_name(chats.jid, chats.name)), LOWER(?)) > 0 "
                "OR instr(resolved_chat_name(chats.jid, chats.name), ?) > 0 OR chats.jid LIKE ?)"
            )
            params.extend([query, query, f"%{query}%"])

        if where_clauses:
            query_parts.append("WHERE " + " AND ".join(where_clauses))

        # Add sorting
        order_by = (
            "chats.last_message_time DESC" if sort_by == "last_active" else "resolved_chat_name(chats.jid, chats.name)"
        )
        query_parts.append(f"ORDER BY {order_by}")

        # Add pagination
        offset = (page) * limit
        query_parts.append("LIMIT ? OFFSET ?")
        params.extend([limit, offset])

        cursor.execute(" ".join(query_parts), tuple(params))
        chats = cursor.fetchall()

        result = []
        for chat_data in chats:
            chat = Chat(
                jid=chat_data[0],
                name=name_for_chat(chat_data[0], chat_data[1]),
                last_message_time=datetime.fromisoformat(chat_data[2]) if chat_data[2] else None,
                last_message=chat_data[3],
                last_sender=chat_data[4],
                last_is_from_me=chat_data[5],
                last_read_time=datetime.fromisoformat(chat_data[6]) if chat_data[6] else None,
            )
            result.append(chat_to_dict(chat))

        return result

    except sqlite3.Error as e:
        print(f"Database error: {e}")
        return []
    finally:
        if "conn" in locals():
            conn.close()


def _connect_whatsmeow_db() -> sqlite3.Connection | None:
    """Open whatsmeow's store read-only, or return None when there isn't one."""
    path = Path(WHATSMEOW_DB_PATH).resolve()
    if not path.is_file():
        return None
    return sqlite3.connect(path.as_uri() + "?mode=ro", uri=True)


def _parse_activity(value: str | None) -> datetime | None:
    """Parse chats.last_message_time so values with different offsets compare."""
    if not value:
        return None
    try:
        parsed = datetime.fromisoformat(value)
    except ValueError:
        return None
    return parsed if parsed.tzinfo else parsed.replace(tzinfo=UTC)


@dataclass
class _Person:
    """Everything both stores know about one person, merged across phone and LID."""

    # The JID their latest chat is stored under, which chat lookups need;
    # without a chat, the phone JID when it is known.
    jid: str
    phone: str | None = None
    jids: set[str] = field(default_factory=set)
    saved_name: str | None = None
    names: list[str] = field(default_factory=list)
    last_active: datetime | None = None

    @property
    def name(self) -> str:
        return self.saved_name or next(iter(self.names), "")

    def add_name(self, name: str | None) -> None:
        # The bridge stores a bare number when it knows no name (or our own
        # number for chats we started), so an all-digit value is not a name.
        if name and not name.lstrip("+").isdigit() and name not in self.names:
            self.names.append(name)


def _load_people() -> list[_Person]:
    """Merge chats and whatsmeow contacts into one entry per person."""
    conn = _connect_messages_db()
    try:
        chats = conn.execute("SELECT jid, name, last_message_time FROM chats").fetchall()
    finally:
        conn.close()

    contacts: list[tuple] = []
    phone_by_lid: dict[str, str] = {}
    try:
        store = _connect_whatsmeow_db()
        if store:
            try:
                contacts = store.execute(
                    "SELECT their_jid, full_name, push_name, first_name, business_name FROM whatsmeow_contacts"
                ).fetchall()
                phone_by_lid = dict(store.execute("SELECT lid, pn FROM whatsmeow_lid_map"))
            finally:
                store.close()
    except sqlite3.Error as e:
        print(f"Database error (whatsapp.db): {e}", file=sys.stderr)

    people: dict[str, _Person] = {}
    chat_jids = {jid for jid, _, _ in chats}

    def person_for(jid: str) -> _Person | None:
        user, _, server = jid.partition("@")
        if server not in ("s.whatsapp.net", "lid"):
            return None  # groups, broadcast lists, channels
        phone = phone_by_lid.get(user) if server == "lid" else user
        key = f"{phone}@s.whatsapp.net" if phone else jid
        person = people.setdefault(key, _Person(jid=key, phone=phone))
        person.jids.update((key, jid))
        return person

    for jid, name, last_message_time in chats:
        if person := person_for(jid):
            person.add_name(name)
            active = _parse_activity(last_message_time)
            if active and (person.last_active is None or active > person.last_active):
                person.last_active = active
                person.jid = jid
            elif person.jid not in chat_jids:
                person.jid = jid
    for jid, full_name, *other_names in contacts:
        if person := person_for(jid):
            person.saved_name = person.saved_name or full_name or None
            for name in (full_name, *other_names):
                person.add_name(name)
    return list(people.values())


def _name_match(person: _Person, query: str) -> int:
    """3 = the query is a whole word of a name, 2 = starts one, 1 = is inside one, 0 = no match."""
    best = 0
    for name in person.names:
        folded = name.casefold()
        if query not in folded:
            continue
        pattern = re.escape(query)
        if re.search(rf"(?<!\w){pattern}(?!\w)", folded):
            return 3
        best = max(best, 2 if re.search(rf"(?<!\w){pattern}", folded) else 1)
    return best


def _number_match(person: _Person, query: str) -> int:
    """4 = a full JID or complete number, 3 = part of their phone number, 0 = no match."""
    if "@" in query:
        return 4 if query in person.jids else 0
    if not re.fullmatch(r"[\d\s()+./-]+", query):
        return 0
    digits = re.sub(r"\D", "", query)
    if not digits:
        return 0
    # A trunk or international prefix, which JIDs never have. In a short
    # fragment the zeros may be part of the number, so they stay.
    unprefixed = digits.lstrip("0")
    if any(unprefixed == jid.partition("@")[0] for jid in person.jids):
        return 4
    phone = person.phone or ""
    return 3 if digits in phone or (len(unprefixed) >= 6 and unprefixed in phone) else 0


def _sounds_like(person: _Person, words: list[str]) -> bool:
    """Whether one of the person's names has a near-spelling of every query word. Numbers must be exact."""

    def near(word: str, name_words: list[str]) -> bool:
        cutoff = 1.0 if any(c.isdigit() for c in word) else 0.76
        return bool(difflib.get_close_matches(word, name_words, 1, cutoff))

    return any(all(near(word, re.findall(r"\w+", name.casefold())) for word in words) for name in person.names)


def search_contacts(query: str, limit: int = 5) -> list[dict[str, Any]]:
    """Find people by name or phone number, most recently active chat first.

    One person can be stored under a phone JID and a LID; they are returned once.
    whatsmeow also stores every member of every shared group, so people we have a
    chat with rank above those we don't. When nothing matches, close spellings of
    known people are returned instead, marked approximate.
    """
    query = query.strip().casefold()
    if not query:
        return []

    try:
        people = _load_people()
    except sqlite3.Error as e:
        print(f"Database error (messages.db): {e}", file=sys.stderr)
        return []

    matches: list[tuple[int, _Person]] = []
    for person in people:
        strength = _number_match(person, query) or _name_match(person, query)
        if strength:
            matches.append((strength, person))

    approximate = False
    if not matches and "@" not in query and any(c.isalpha() for c in query):
        approximate = True
        words = re.findall(r"\w+", query)
        matches = [(0, p) for p in people if (p.last_active or p.saved_name) and _sounds_like(p, words)]

    never = datetime.min.replace(tzinfo=UTC)
    matches.sort(key=lambda m: m[1].name.casefold())
    matches.sort(key=lambda m: (m[0] == 4, m[1].last_active is not None, m[0], m[1].last_active or never), reverse=True)

    result = []
    for _, person in matches[: max(limit, 0)]:
        contact = contact_to_dict(Contact(phone_number=person.phone, name=person.name, jid=person.jid))
        contact["last_active"] = person.last_active.isoformat() if person.last_active else None
        if approximate:
            contact["approximate"] = True
        result.append(contact)
    return result


def get_contact_chats(jid: str, limit: int = 20, page: int = 0) -> list[dict[str, Any]]:
    """Get all chats involving the contact.

    Args:
        jid: The contact's JID to search for
        limit: Maximum number of chats to return (default 20)
        page: Page number for pagination (default 0)
    """
    try:
        conn = _connect_messages_db()
        cursor = conn.cursor()

        aliases = _sender_aliases(jid)
        placeholders = ",".join("?" * len(aliases))
        cursor.execute(
            f"""
            SELECT DISTINCT
                c.jid,
                c.name,
                c.last_message_time,
                last_msg.content as last_message,
                last_msg.sender as last_sender,
                last_msg.is_from_me as last_is_from_me,
                {_last_read_time_select(cursor, "c")}
            FROM chats c
            {_last_message_join("c", "last_msg")}
            WHERE EXISTS (
                SELECT 1
                FROM messages contact_msg
                WHERE contact_msg.chat_jid = c.jid
                    AND contact_msg.sender IN ({placeholders})
            ) OR c.jid = ?
            ORDER BY c.last_message_time DESC
            LIMIT ? OFFSET ?
        """,
            (*aliases, jid, limit, page * limit),
        )

        chats = cursor.fetchall()

        result = []
        for chat_data in chats:
            chat = Chat(
                jid=chat_data[0],
                name=_display_chat_name(chat_data[0], chat_data[1]),
                last_message_time=datetime.fromisoformat(chat_data[2]) if chat_data[2] else None,
                last_message=chat_data[3],
                last_sender=chat_data[4],
                last_is_from_me=chat_data[5],
                last_read_time=datetime.fromisoformat(chat_data[6]) if chat_data[6] else None,
            )
            result.append(chat_to_dict(chat))

        return result

    except sqlite3.Error as e:
        print(f"Database error: {e}")
        return []
    finally:
        if "conn" in locals():
            conn.close()


def get_last_interaction(jid: str) -> dict[str, Any] | None:
    """Get most recent message involving the contact.

    Args:
        jid: The JID of the contact to search for

    Returns:
        Message dictionary or None if no messages found
    """
    try:
        conn = _connect_messages_db()
        cursor = conn.cursor()

        aliases = _sender_aliases(jid)
        placeholders = ",".join("?" * len(aliases))
        cursor.execute(
            f"""
            SELECT
                m.timestamp,
                m.sender,
                c.name,
                m.content,
                m.is_from_me,
                c.jid,
                m.id,
                m.media_type,
                m.filename
            FROM messages m
            JOIN chats c ON m.chat_jid = c.jid
            WHERE m.sender IN ({placeholders}) OR c.jid = ?
            ORDER BY m.timestamp DESC
            LIMIT 1
        """,
            (*aliases, jid),
        )

        msg_data = cursor.fetchone()

        if not msg_data:
            return None

        message = Message(
            timestamp=datetime.fromisoformat(msg_data[0]),
            sender=msg_data[1],
            chat_name=msg_data[2],
            content=msg_data[3],
            is_from_me=msg_data[4],
            chat_jid=msg_data[5],
            id=msg_data[6],
            media_type=msg_data[7],
            filename=msg_data[8],
        )

        return msg_to_dict(message)

    except sqlite3.Error as e:
        print(f"Database error: {e}")
        return None
    finally:
        if "conn" in locals():
            conn.close()


def get_chat(chat_jid: str, include_last_message: bool = True) -> dict[str, Any] | None:
    """Get chat metadata by JID.

    Returns:
        Chat dictionary or None if not found
    """
    try:
        conn = _connect_messages_db()
        cursor = conn.cursor()

        # See list_chats: the last message is always joined for is_from_me,
        # and the result tuple shape stays stable across the branch.
        if include_last_message:
            last_message_select = "m.content as last_message, m.sender as last_sender"
        else:
            last_message_select = "NULL as last_message, NULL as last_sender"

        query = f"""
            SELECT
                c.jid,
                c.name,
                c.last_message_time,
                {last_message_select},
                m.is_from_me as last_is_from_me,
                {_last_read_time_select(cursor, "c")}
            FROM chats c
            {_last_message_join("c", "m")}
            WHERE c.jid = ?
        """

        cursor.execute(query, (chat_jid,))
        chat_data = cursor.fetchone()

        if not chat_data:
            return None

        chat = Chat(
            jid=chat_data[0],
            name=_display_chat_name(chat_data[0], chat_data[1]),
            last_message_time=datetime.fromisoformat(chat_data[2]) if chat_data[2] else None,
            last_message=chat_data[3],
            last_sender=chat_data[4],
            last_is_from_me=chat_data[5],
            last_read_time=datetime.fromisoformat(chat_data[6]) if chat_data[6] else None,
        )
        return chat_to_dict(chat)

    except sqlite3.Error as e:
        print(f"Database error: {e}")
        return None
    finally:
        if "conn" in locals():
            conn.close()


def get_direct_chat_by_contact(sender_phone_number: str) -> dict[str, Any] | None:
    """Get chat metadata by sender phone number."""
    try:
        conn = _connect_messages_db()
        cursor = conn.cursor()

        cursor.execute(
            f"""
            SELECT
                c.jid,
                c.name,
                c.last_message_time,
                m.content as last_message,
                m.sender as last_sender,
                m.is_from_me as last_is_from_me,
                {_last_read_time_select(cursor, "c")}
            FROM chats c
            {_last_message_join("c", "m")}
            WHERE c.jid LIKE ? ESCAPE '\\' AND c.jid NOT LIKE '%@g.us'
            LIMIT 1
        """,
            (f"{_like_escape(sender_phone_number.split('@')[0])}@%",),
        )

        chat_data = cursor.fetchone()

        if not chat_data:
            return None

        chat = Chat(
            jid=chat_data[0],
            name=_display_chat_name(chat_data[0], chat_data[1]),
            last_message_time=datetime.fromisoformat(chat_data[2]) if chat_data[2] else None,
            last_message=chat_data[3],
            last_sender=chat_data[4],
            last_is_from_me=chat_data[5],
            last_read_time=datetime.fromisoformat(chat_data[6]) if chat_data[6] else None,
        )
        return chat_to_dict(chat)

    except sqlite3.Error as e:
        print(f"Database error: {e}")
        return None
    finally:
        if "conn" in locals():
            conn.close()


def send_message(
    recipient: str,
    message: str,
    quoted_message_id: str = "",
    quoted_sender_jid: str = "",
    quoted_content: str = "",
    mentions: list[str] | None = None,
) -> tuple[bool, str]:
    try:
        # Validate input
        if not recipient:
            return False, "Recipient must be provided"

        url = f"{WHATSAPP_API_BASE_URL}/send"
        payload: dict[str, Any] = {
            "recipient": recipient,
            "message": message,
        }
        if quoted_message_id:
            payload["quoted_message_id"] = quoted_message_id
            payload["quoted_sender_jid"] = quoted_sender_jid
            payload["quoted_content"] = quoted_content
        if mentions:
            payload["mentions"] = mentions

        response = requests.post(url, json=payload, headers=_bridge_headers())

        # Check if the request was successful
        if response.status_code == 200:
            result = response.json()
            return result.get("success", False), result.get("message", "Unknown response")
        else:
            return False, f"Error: HTTP {response.status_code} - {response.text}"

    except requests.RequestException as e:
        return False, f"Request error: {str(e)}"
    except json.JSONDecodeError:
        return False, f"Error parsing response: {response.text}"
    except Exception as e:
        return False, f"Unexpected error: {str(e)}"


def send_file(recipient: str, media_path: str, caption: str = "") -> tuple[bool, str]:
    """Send a media file (image, video, document) with an optional caption.

    The bridge populates the WA media-message Caption field from `message`, so
    passing both in one /api/send call produces a single attachment-with-caption
    message instead of two separate messages.
    """
    try:
        # Validate input
        if not recipient:
            return False, "Recipient must be provided"

        if not media_path:
            return False, "Media path must be provided"

        if not os.path.isfile(media_path):
            return False, f"Media file not found: {media_path}"

        url = f"{WHATSAPP_API_BASE_URL}/send"
        payload = {"recipient": recipient, "media_path": media_path}
        if caption:
            payload["message"] = caption

        response = requests.post(url, json=payload, headers=_bridge_headers())

        # Check if the request was successful
        if response.status_code == 200:
            result = response.json()
            return result.get("success", False), result.get("message", "Unknown response")
        else:
            return False, f"Error: HTTP {response.status_code} - {response.text}"

    except requests.RequestException as e:
        return False, f"Request error: {str(e)}"
    except json.JSONDecodeError:
        return False, f"Error parsing response: {response.text}"
    except Exception as e:
        return False, f"Unexpected error: {str(e)}"


def send_audio_message(recipient: str, media_path: str) -> tuple[bool, str]:
    try:
        # Validate input
        if not recipient:
            return False, "Recipient must be provided"

        if not media_path:
            return False, "Media path must be provided"

        if not os.path.isfile(media_path):
            return False, f"Media file not found: {media_path}"

        converted_path: str | None = None
        if not media_path.endswith(".ogg"):
            try:
                media_path = audio.convert_to_opus_ogg_temp(media_path)
                converted_path = media_path
            except Exception as e:
                return False, f"Error converting file to opus ogg. You likely need to install ffmpeg: {str(e)}"

        try:
            url = f"{WHATSAPP_API_BASE_URL}/send"
            payload = {"recipient": recipient, "media_path": media_path}

            response = requests.post(url, json=payload, headers=_bridge_headers())

            # Check if the request was successful
            if response.status_code == 200:
                result = response.json()
                return result.get("success", False), result.get("message", "Unknown response")
            else:
                return False, f"Error: HTTP {response.status_code} - {response.text}"
        finally:
            # The converted file is a NamedTemporaryFile(delete=False); remove it
            # once the bridge has read it so every audio send doesn't leak an .ogg.
            if converted_path:
                try:
                    os.unlink(converted_path)
                except OSError:
                    pass

    except requests.RequestException as e:
        return False, f"Request error: {str(e)}"
    except json.JSONDecodeError:
        return False, f"Error parsing response: {response.text}"
    except Exception as e:
        return False, f"Unexpected error: {str(e)}"


def send_reaction(
    recipient: str,
    message_id: str,
    emoji: str,
    from_me: bool = False,
    sender_jid: str = "",
) -> tuple[bool, str]:
    """Send (or remove) a reaction to a WhatsApp message.

    Args:
        recipient: The chat JID the message belongs to (phone JID or group JID).
        message_id: The ID of the message to react to.
        emoji: The reaction emoji. Pass an empty string to remove an existing reaction.
        from_me: Whether the original message was sent by the current user.
        sender_jid: JID of the original message sender (required for group messages
                    when from_me is False so the bridge can build the correct key).

    Returns:
        Tuple of (success, status_message).
    """
    try:
        if not recipient:
            return False, "Recipient must be provided"
        if not message_id:
            return False, "Message ID must be provided"

        url = f"{WHATSAPP_API_BASE_URL}/react"
        payload: dict[str, Any] = {
            "recipient": recipient,
            "message_id": message_id,
            "emoji": emoji,
            "from_me": from_me,
            "sender_jid": sender_jid,
        }

        response = requests.post(url, json=payload, headers=_bridge_headers())

        if response.status_code == 200:
            result = response.json()
            if result.get("ok"):
                return True, "Reaction sent"
            return False, result.get("error", "Unknown error")
        else:
            return False, f"Error: HTTP {response.status_code} - {response.text}"

    except requests.RequestException as e:
        return False, f"Request error: {str(e)}"
    except json.JSONDecodeError:
        return False, f"Error parsing response: {response.text}"
    except Exception as e:
        return False, f"Unexpected error: {str(e)}"


def mark_messages_read(
    message_ids: list[str],
    chat_jid: str,
    sender_jid: str = "",
    timestamp: str | None = None,
) -> tuple[bool, str]:
    """Mark selected messages as read through the WhatsApp bridge."""
    try:
        normalized_ids = [message_id.strip() for message_id in message_ids]
        if not normalized_ids or any(not message_id for message_id in normalized_ids):
            return False, "At least one non-empty message ID must be provided"
        if not chat_jid:
            return False, "Chat JID must be provided"
        if chat_jid.endswith("@g.us") and not sender_jid:
            return False, "Sender JID must be provided for group read receipts"

        payload: dict[str, Any] = {
            "message_ids": normalized_ids,
            "chat_jid": chat_jid,
        }
        if sender_jid:
            payload["sender_jid"] = sender_jid
        if timestamp:
            payload["timestamp"] = timestamp

        response = requests.post(
            f"{WHATSAPP_API_BASE_URL}/mark-read",
            json=payload,
            headers=_bridge_headers(),
        )

        if response.status_code == 200:
            result = response.json()
            return result.get("success", False), result.get("message", "Unknown response")
        return False, f"Error: HTTP {response.status_code} - {response.text}"

    except requests.RequestException as e:
        return False, f"Request error: {str(e)}"
    except json.JSONDecodeError:
        return False, f"Error parsing response: {response.text}"
    except Exception as e:
        return False, f"Unexpected error: {str(e)}"


# Messages per bridge request. Keep in sync with maxDeleteForMeBatch in
# whatsapp-bridge/delete_for_me.go.
MAX_DELETE_BATCH = 200
# Messages one tool call may delete; a larger selection is sent as several bridge batches.
MAX_DELETE_PER_CALL = 1000
# SQLite builds before 3.32 allow only 999 bound variables per statement.
_SQL_IN_CHUNK = 500


def select_messages_for_deletion(
    chat_jid: str,
    after: str | None = None,
    before: str | None = None,
    message_ids: list[str] | None = None,
    limit: int = MAX_DELETE_PER_CALL + 1,
) -> list[dict[str, Any]]:
    """List the stored messages a delete-for-me call would remove, oldest first.

    Select either by message_ids or by a half-open [after, before) ISO-8601
    range. A range needs both bounds so a forgotten one can never widen the
    selection to the whole chat. Reaction rows are skipped: they are not
    messages the user sees in the chat.
    """
    if not chat_jid:
        raise ValueError("chat_jid must be provided")
    if message_ids:
        if after or before:
            raise ValueError("Use either message_ids or after/before, not both")
        if len(message_ids) > MAX_DELETE_PER_CALL:
            raise ValueError(f"At most {MAX_DELETE_PER_CALL} message_ids can be given per call")
    elif not (after and before):
        raise ValueError("Provide message_ids, or both after and before")

    clauses = ["chat_jid = ?", "COALESCE(media_type, '') != 'reaction'"]
    params: list[Any] = [chat_jid]
    if not message_ids:
        for name, value, op in (("after", after, ">="), ("before", before, "<")):
            try:
                bound = datetime.fromisoformat(value)
            except ValueError:
                raise ValueError(f"Invalid date format for '{name}': {value}. Please use ISO-8601 format.")
            # The bridge stores "YYYY-MM-DD HH:MM:SS+HH:MM", so compare in that form.
            clauses.append(f"timestamp {op} ?")
            params.append(bound.isoformat(sep=" "))

    select = "SELECT id, timestamp, sender, is_from_me, media_type FROM messages WHERE "
    conn = _connect_messages_db()
    try:
        if message_ids:
            rows = []
            for start in range(0, len(message_ids), _SQL_IN_CHUNK):
                chunk = message_ids[start : start + _SQL_IN_CHUNK]
                in_clause = f"id IN ({','.join('?' * len(chunk))})"
                rows.extend(conn.execute(select + " AND ".join([*clauses, in_clause]), (*params, *chunk)).fetchall())
            rows = sorted(rows, key=lambda row: row[1])[:limit]
        else:
            rows = conn.execute(
                select + " AND ".join(clauses) + " ORDER BY timestamp ASC LIMIT ?",
                (*params, limit),
            ).fetchall()
    finally:
        conn.close()

    return [
        {
            "id": row[0],
            "timestamp": row[1],
            "sender": row[2],
            "is_from_me": bool(row[3]),
            "media_type": row[4],
        }
        for row in rows
    ]


def delete_messages_for_me(chat_jid: str, message_ids: list[str]) -> tuple[bool, str]:
    """Delete messages from this WhatsApp account only ("Delete for me").

    The messages disappear from the phone and every linked device and are
    removed from the local store. The other participants keep their copies.
    """
    try:
        normalized_ids = [message_id.strip() for message_id in message_ids]
        if not chat_jid:
            return False, "Chat JID must be provided"
        if not normalized_ids or any(not message_id for message_id in normalized_ids):
            return False, "At least one non-empty message ID must be provided"
        if len(normalized_ids) > MAX_DELETE_BATCH:
            return False, f"At most {MAX_DELETE_BATCH} messages can be deleted per call"

        response = requests.post(
            f"{WHATSAPP_API_BASE_URL}/delete-for-me",
            json={"chat_jid": chat_jid, "message_ids": normalized_ids},
            headers=_bridge_headers(),
        )

        if response.status_code == 200:
            result = response.json()
            return result.get("success", False), result.get("message", "Unknown response")
        return False, f"Error: HTTP {response.status_code} - {response.text}"

    except requests.RequestException as e:
        return False, f"Request error: {str(e)}"
    except json.JSONDecodeError:
        return False, f"Error parsing response: {response.text}"
    except Exception as e:
        return False, f"Unexpected error: {str(e)}"


def delete_messages_for_me_batched(
    chat_jid: str,
    message_ids: list[str],
    batch_size: int = MAX_DELETE_BATCH,
) -> dict[str, Any]:
    """Delete messages for this account in bridge-sized batches.

    Stops at the first failing batch. Batches already sent stay deleted (the
    bridge also drops their local rows), so `deleted` is always exact and a
    retry with the same selection only covers what is left.

    Returns:
        {"success", "deleted", "batches", "message"}; on failure "failed_batch"
        (1-based) tells which batch did not go through.
    """
    deleted = 0
    batches = 0
    for start in range(0, len(message_ids), batch_size):
        batch = message_ids[start : start + batch_size]
        success, message = delete_messages_for_me(chat_jid, batch)
        if not success:
            return {
                "success": False,
                "deleted": deleted,
                "batches": batches,
                "failed_batch": batches + 1,
                "message": message,
            }
        deleted += len(batch)
        batches += 1
    return {"success": True, "deleted": deleted, "batches": batches, "message": f"{deleted} message(s) deleted for me"}


def download_media(message_id: str, chat_jid: str) -> str | None:
    """Download media from a message and return the local file path.

    Args:
        message_id: The ID of the message containing the media
        chat_jid: The JID of the chat containing the message

    Returns:
        The local file path if download was successful, None otherwise
    """
    try:
        url = f"{WHATSAPP_API_BASE_URL}/download"
        payload = {"message_id": message_id, "chat_jid": chat_jid}

        response = requests.post(url, json=payload, headers=_bridge_headers())

        if response.status_code == 200:
            result = response.json()
            if result.get("success", False):
                path = result.get("path")
                print(f"Media downloaded successfully: {path}")
                return path
            else:
                print(f"Download failed: {result.get('message', 'Unknown error')}")
                return None
        else:
            print(f"Error: HTTP {response.status_code} - {response.text}")
            return None

    except requests.RequestException as e:
        print(f"Request error: {str(e)}")
        return None
    except json.JSONDecodeError:
        print(f"Error parsing response: {response.text}")
        return None
    except Exception as e:
        print(f"Unexpected error: {str(e)}")
        return None
