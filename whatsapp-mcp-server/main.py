import os
import signal
import sys
import tempfile
from pathlib import Path
from typing import Annotated, Any

from mcp.server.fastmcp import FastMCP, Image
from mcp.types import ToolAnnotations
from pydantic import Field
from starlette.requests import Request
from starlette.responses import FileResponse, PlainTextResponse, Response

import media_links
import media_preview
import transcription
from mcp_config import resolve_host, resolve_port, resolve_transport
from parent_watchdog import install_stdio_parent_watchdog
from whatsapp import (
    MAX_DELETE_PER_CALL,
    MESSAGES_DB_PATH,
    msg_to_dict,
)
from whatsapp import (
    delete_messages_for_me_batched as whatsapp_delete_messages_for_me_batched,
)
from whatsapp import (
    download_media as whatsapp_download_media,
)
from whatsapp import (
    get_chat as whatsapp_get_chat,
)
from whatsapp import (
    get_contact_chats as whatsapp_get_contact_chats,
)
from whatsapp import (
    get_direct_chat_by_contact as whatsapp_get_direct_chat_by_contact,
)
from whatsapp import (
    get_last_interaction as whatsapp_get_last_interaction,
)
from whatsapp import (
    get_message_context as whatsapp_get_message_context,
)
from whatsapp import (
    get_sender_name as whatsapp_get_sender_name,
)
from whatsapp import (
    list_chats as whatsapp_list_chats,
)
from whatsapp import (
    list_messages as whatsapp_list_messages,
)
from whatsapp import (
    mark_messages_read as whatsapp_mark_messages_read,
)
from whatsapp import (
    search_contacts as whatsapp_search_contacts,
)
from whatsapp import (
    select_messages_for_deletion as whatsapp_select_messages_for_deletion,
)
from whatsapp import (
    send_audio_message as whatsapp_audio_voice_message,
)
from whatsapp import (
    send_file as whatsapp_send_file,
)
from whatsapp import (
    send_message as whatsapp_send_message,
)
from whatsapp import (
    send_reaction as whatsapp_send_reaction,
)

# Initialize FastMCP server. Env-var handling is deferred to the __main__ block
# so importing this module never parses env vars or exits the process.
mcp = FastMCP("whatsapp")
# Imported ASGI apps can serve HTTP without setting the CLI transport variable.
transport: str | None = None

PreviewDimension = Annotated[
    int,
    Field(
        strict=True,
        ge=media_preview.MIN_MAX_DIMENSION,
        le=media_preview.MAX_MAX_DIMENSION,
        description="Longest preview edge in pixels; must be an integer from 1 to 2048.",
    ),
]


@mcp.tool()
def search_contacts(query: str, limit: int = 5) -> list[dict[str, Any]]:
    """Find WhatsApp contacts by partial name or phone number and return their JIDs, one entry per
    person. The most recent chat comes first and is usually who is meant; last_active is null for
    people never messaged. approximate marks a close spelling: confirm it before sending."""
    # Cap limit at 50 to keep broad queries out of the caller's context
    return whatsapp_search_contacts(query, max(1, min(limit, 50)))


@mcp.tool()
def get_contact(
    identifier: str | None = None,
    phone_number: str | None = None,
    phone: str | None = None,
) -> dict[str, Any]:
    """Resolve one WhatsApp contact by phone number, LID or full JID. Supply identifier
    (aliases phone_number and phone). Bare digits try phone first. Check resolved before trusting the name."""
    if identifier is None:
        identifier = phone_number
    if identifier is None:
        identifier = phone
    if identifier is None:
        raise ValueError("Missing required argument: identifier (or phone_number / phone)")

    identifier = identifier.strip()
    if not identifier:
        raise ValueError("identifier must be non-empty")

    # Detect identifier type and normalize to JID.
    bare_numeric_digits: str | None = None
    if "@" in identifier:
        # Already a JID - use as-is
        jid = identifier
        is_lid = jid.endswith("@lid") or jid.split("@", 1)[-1] == "lid"
    else:
        digits = "".join(c for c in identifier if c.isdigit())
        if digits:
            # LIDs can overlap phone-number lengths, so bare numeric inputs try phone first.
            jid = f"{digits}@s.whatsapp.net"
            is_lid = False
            if identifier.isdigit():
                bare_numeric_digits = digits
        else:
            # Non-numeric and not a JID; try as-is.
            jid = identifier
            is_lid = False

    jid_user = jid.split("@", 1)[0]

    display_name: str | None = None
    resolved = False

    # Prefer chats table lookup via get_chat (works for both phone and LID contacts).
    candidates: list[tuple[str, bool]] = [(jid, is_lid)]
    if bare_numeric_digits:
        candidates.append((f"{bare_numeric_digits}@lid", True))

    chat = None
    for candidate_jid, candidate_is_lid in candidates:
        chat = whatsapp_get_chat(candidate_jid, include_last_message=False)
        if chat:
            jid = candidate_jid
            is_lid = candidate_is_lid
            jid_user = jid.split("@", 1)[0]
            break

    if chat and chat.get("name"):
        display_name = chat["name"]
        resolved = display_name not in (jid, jid_user)
    else:
        # Fallback: best-effort sender-name resolution (may use fuzzy LIKE lookup).
        display_name = whatsapp_get_sender_name(jid)
        resolved = display_name not in (jid, jid_user, identifier)

    return {
        "identifier": identifier,
        "jid": jid,
        "phone_number": jid_user if not is_lid else None,
        "lid": jid_user if is_lid else None,
        "name": display_name if resolved else jid_user,
        "display_name": display_name,
        "is_lid": is_lid,
        "resolved": resolved,
    }


@mcp.tool()
def list_messages(
    after: str | None = None,
    before: str | None = None,
    sender_phone_number: str | None = None,
    chat_jid: str | None = None,
    query: str | None = None,
    limit: int = 50,
    page: int = 0,
    include_context: bool = True,
    context_before: int = 1,
    context_after: int = 1,
    sort_by: str = "newest",
) -> list[dict[str, Any]]:
    """Search stored WhatsApp messages by text, sender, chat or ISO-8601 dates.
    Use the stored timestamp offset. Offsets aren't normalized. Sort by "newest" or "oldest".
    The limit caps matches at 500. Context can exceed it and fall outside filters. Set include_context=false
    for matches only. Check filename for attachments. The query searches message text only."""
    # Cap limit at 500 to prevent excessive queries
    limit = max(1, min(limit, 500))
    page = max(0, page)
    messages = whatsapp_list_messages(
        after=after,
        before=before,
        sender_phone_number=sender_phone_number,
        chat_jid=chat_jid,
        query=query,
        limit=limit,
        page=page,
        include_context=include_context,
        context_before=context_before,
        context_after=context_after,
        sort_by=sort_by,
    )
    return messages


@mcp.tool()
def list_chats(
    query: str | None = None,
    limit: int = 50,
    page: int = 0,
    include_last_message: bool = True,
    sort_by: str = "last_active",
) -> list[dict[str, Any]]:
    """Find WhatsApp chats by name or JID. Sort by "last_active" or "name" (max 200 per page).
    Returns JIDs and unread status. Without a synced read marker, an inbound last message counts as unread."""
    # Cap limit at 200 to prevent excessive queries
    limit = max(1, min(limit, 200))
    page = max(0, page)
    chats = whatsapp_list_chats(
        query=query, limit=limit, page=page, include_last_message=include_last_message, sort_by=sort_by
    )
    return chats


@mcp.tool()
def get_chat(chat_jid: str, include_last_message: bool = True) -> dict[str, Any]:
    """Get one WhatsApp chat by exact JID, including unread status and optionally its latest message."""
    chat = whatsapp_get_chat(chat_jid, include_last_message)
    return chat


@mcp.tool()
def get_direct_chat_by_contact(sender_phone_number: str) -> dict[str, Any]:
    """Find a one-to-one WhatsApp chat by phone number. Use get_chat if you have the chat JID."""
    chat = whatsapp_get_direct_chat_by_contact(sender_phone_number)
    return chat


@mcp.tool()
def get_contact_chats(jid: str, limit: int = 20, page: int = 0) -> list[dict[str, Any]]:
    """Use a contact's full JID to list their direct chat and chats where they sent messages.
    Most recent first, up to 200 per page."""
    limit = max(1, min(limit, 200))
    page = max(0, page)
    chats = whatsapp_get_contact_chats(jid, limit, page)
    return chats


@mcp.tool()
def get_last_interaction(jid: str) -> dict[str, Any]:
    """Use a contact's full JID to find the latest message in their direct chat or sent by them
    in another chat. Returns an empty object if none was found."""
    message = whatsapp_get_last_interaction(jid)
    return message if message else {}


@mcp.tool()
def get_message_context(message_id: str, before: int = 5, after: int = 5) -> dict[str, Any]:
    """Read a stored WhatsApp message by ID with nearby messages in its chat.
    Each includes the attachment filename when available."""
    context = whatsapp_get_message_context(message_id, before, after)
    return {
        "message": msg_to_dict(context.message),
        "before": [msg_to_dict(message) for message in context.before],
        "after": [msg_to_dict(message) for message in context.after],
    }


@mcp.tool()
def send_message(
    recipient: str,
    message: str,
    quoted_message_id: str = "",
    quoted_sender_jid: str = "",
    quoted_content: str = "",
    mentions: list[str] | None = None,
) -> dict[str, Any]:
    """Send WhatsApp text to a JID or phone number with country code (digits only). Groups require a JID.
    Reply with quoted_message_id and optionally plain text in quoted_content. Group replies require
    the author's full quoted_sender_jid. For group mentions, include each phone number or JID in
    mentions and the matching @<number> in the text. An unparseable mention JID cancels the send."""
    # Validate input
    if not recipient:
        return {"success": False, "message": "Recipient must be provided"}

    # Call the whatsapp_send_message function with the unified recipient parameter
    success, status_message = whatsapp_send_message(
        recipient, message, quoted_message_id, quoted_sender_jid, quoted_content, mentions
    )
    return {"success": success, "message": status_message}


@mcp.tool()
def send_reaction(
    recipient: str,
    message_id: str,
    emoji: str,
    from_me: bool = False,
    sender_jid: str = "",
) -> dict[str, Any]:
    """React to a WhatsApp message. Set recipient to the chat JID. Pass emoji="" to remove the reaction.
    Set from_me=true for your own messages. For others' group messages, supply the author's sender_jid."""
    success, status_message = whatsapp_send_reaction(recipient, message_id, emoji, from_me, sender_jid)
    return {"success": success, "message": status_message}


@mcp.tool()
def mark_messages_read(
    message_ids: list[str],
    chat_jid: str,
    sender_jid: str = "",
    timestamp: str | None = None,
) -> dict[str, Any]:
    """Send WhatsApp read receipts for messages from one sender in one chat.
    Groups require sender_jid (JID or bare phone number). Omit timestamp for the current time or use RFC 3339."""
    success, status_message = whatsapp_mark_messages_read(message_ids, chat_jid, sender_jid, timestamp)
    return {"success": success, "message": status_message}


def _delete_error(error_code: str, message: str, **extra: Any) -> dict[str, Any]:
    """A failed delete result an agent can branch on: a stable error_code plus the human message."""
    return {"success": False, "error_code": error_code, "message": message, **extra}


@mcp.tool(
    annotations=ToolAnnotations(
        title="Delete WhatsApp messages for me",
        readOnlyHint=False,
        destructiveHint=True,
        idempotentHint=True,
        openWorldHint=True,
    )
)
def delete_messages_for_me(
    chat_jid: str,
    after: str | None = None,
    before: str | None = None,
    message_ids: list[str] | None = None,
    confirm: bool = False,
) -> dict[str, Any]:
    """Delete WhatsApp messages from this account only ("Delete for me"). IRREVERSIBLE.

    The messages disappear from the phone and all linked devices and are removed
    from messages.db (media files already downloaded to disk stay). Other
    participants keep their copies. Works for messages of any sender and any
    age, unlike deleting for everyone.

    Workflow: call without confirm for a dry run and show the list to the user;
    call again with the same selection and confirm=true only after they agree.
    Never set confirm=true on the first call.

    Select with message_ids, or with BOTH after and before (ISO-8601, half-open
    range [after, before); for one day use the user's UTC offset, e.g.
    after="2026-10-13T00:00:00-03:00" and before="2026-10-14T00:00:00-03:00").
    Up to 1000 messages per call, sent to the bridge in batches of 200. Group
    messages from other participants are not supported yet.

    Only messages stored in messages.db can be selected, and the bridge keeps
    just a sample of the history: a message the phone still shows may be
    missing here (use list_messages to check).

    Args:
        chat_jid: JID of the chat containing the messages
        after: Start of the range, inclusive (needs before)
        before: End of the range, exclusive (needs after)
        message_ids: Specific message IDs to delete (instead of a range)
        confirm: Must be true to actually delete; default false is a dry run

    Returns:
        success and a message. A dry run adds dry_run, count and messages (id,
        timestamp, sender, is_from_me, media_type; no text). A failure adds
        error_code: invalid_selector, unknown_ids (with missing_ids), no_match,
        too_many (with max) or bridge_error (with deleted, the number already
        deleted, and failed_batch). Nothing is deleted unless success is true,
        except after bridge_error, where earlier batches stay deleted.
    """
    try:
        selected = whatsapp_select_messages_for_deletion(chat_jid, after, before, message_ids)
    except ValueError as e:
        return _delete_error("invalid_selector", str(e))

    if message_ids:
        found = {m["id"] for m in selected}
        missing = [message_id for message_id in message_ids if message_id not in found]
        if missing:
            return _delete_error(
                "unknown_ids",
                "Some message_ids are not stored for this chat; nothing was deleted",
                missing_ids=missing,
            )
    if not selected:
        return _delete_error(
            "no_match",
            "No stored messages match; nothing was deleted. The bridge keeps a sample of the history, "
            "so messages the phone still shows can be missing here.",
        )
    if len(selected) > MAX_DELETE_PER_CALL:
        return _delete_error(
            "too_many",
            f"More than {MAX_DELETE_PER_CALL} messages match; narrow the range. Nothing was deleted.",
            max=MAX_DELETE_PER_CALL,
        )

    if not confirm:
        return {
            "success": True,
            "dry_run": True,
            "count": len(selected),
            "messages": selected,
            "message": (
                f"Dry run: {len(selected)} message(s) would be deleted for this account only. "
                "Show this to the user, then call again with confirm=true to delete them."
            ),
        }

    result = whatsapp_delete_messages_for_me_batched(chat_jid, [m["id"] for m in selected])
    if not result["success"]:
        return _delete_error(
            "bridge_error",
            result["message"],
            deleted=result["deleted"],
            failed_batch=result["failed_batch"],
        )
    return {"success": True, "deleted": result["deleted"], "message": result["message"]}


@mcp.tool()
def send_file(recipient: str, media_path: str, caption: str = "") -> dict[str, Any]:
    """Send an image, video or document with an optional caption in one WhatsApp message.
    Use an absolute path under an allowed media root. Send to a JID or phone number with
    country code (digits only). Groups require a JID."""

    # Call the whatsapp_send_file function
    success, status_message = whatsapp_send_file(recipient, media_path, caption)
    return {"success": success, "message": status_message}


@mcp.tool()
def send_audio_message(recipient: str, media_path: str) -> dict[str, Any]:
    """Send a WhatsApp voice note to a JID or phone number with country code (digits only).
    Groups require a JID. Use an absolute path to an Opus .ogg file in an allowed media root.
    Other extensions require FFmpeg and its temporary output must also be in an allowed root."""
    success, status_message = whatsapp_audio_voice_message(recipient, media_path)
    return {"success": success, "message": status_message}


@mcp.tool()
def download_media(message_id: str, chat_jid: str) -> dict[str, Any]:
    """Download a WhatsApp attachment to the server and return its local path. For an inline preview, use view_media.
    On HTTP or SSE, a configured server also returns a link that expires within an hour or on restart.
    Keep it private. Anyone with the link and access to the server can download the attachment."""
    file_path = whatsapp_download_media(message_id, chat_jid)

    if not file_path:
        return {"success": False, "message": "Failed to download media"}
    result = {"success": True, "message": "Media downloaded successfully", "file_path": file_path}
    if transport == "stdio":
        return result
    url = media_links.signed_url(file_path, Path(MESSAGES_DB_PATH).parent)
    if url:
        result["url"] = url
    return result


@mcp.custom_route(media_links.ROUTE_PREFIX + "{path:path}", methods=["GET"])
async def media_file(request: Request) -> Response:
    """Serve a file named by a signed URL from download_media (http/sse transports only)."""
    target = media_links.resolve(
        request.path_params["path"],
        request.query_params.get("expires", ""),
        request.query_params.get("sig", ""),
        Path(MESSAGES_DB_PATH).parent,
    )
    if target is None:
        return PlainTextResponse("Not found", status_code=404)
    return FileResponse(target, filename=target.name, headers={"Cache-Control": "private, no-store"})


@mcp.tool()
def view_media(
    message_id: str,
    chat_jid: str,
    max_dimension: PreviewDimension = media_preview.DEFAULT_MAX_DIMENSION,
) -> Any:
    """Show a scaled WhatsApp image or the first frame of a video inline. Use download_media for
    the file path or transcribe_audio for voice notes."""
    try:
        media_preview.validate_max_dimension(max_dimension)
    except media_preview.PreviewError as exc:
        return {"success": False, "message": str(exc)}

    file_path = whatsapp_download_media(message_id, chat_jid)
    if not file_path:
        return {"success": False, "message": "Failed to download media"}

    with tempfile.TemporaryDirectory() as work_dir:
        try:
            data, image_format = media_preview.render_preview(file_path, max_dimension=max_dimension, work_dir=work_dir)
        except media_preview.PreviewError as exc:
            return {"success": False, "message": str(exc), "file_path": file_path}

    return Image(data=data, format=image_format)


@mcp.tool()
def transcribe_audio(message_id: str, chat_jid: str, force: bool = False) -> dict[str, Any]:
    """Transcribe a WhatsApp voice note locally with whisper.cpp or upload audio to the configured
    transcription endpoint. Saves text in empty message content for list_messages. Reuses stored
    transcripts unless force=true."""
    if not force:
        existing = transcription.stored_transcript(MESSAGES_DB_PATH, message_id, chat_jid)
        if existing:
            return {"success": True, "message": "Transcript already stored", "transcript": existing}

    # WhatsApp expires media server-side after a few weeks, so the file has to
    # be on disk. This is a no-op when the bridge already downloaded it.
    file_path = whatsapp_download_media(message_id, chat_jid)
    if not file_path:
        return {
            "success": False,
            "message": (
                "Could not obtain the audio file. WhatsApp expires media after a while, "
                "so an old voice note may no longer be downloadable."
            ),
        }
    if not transcription.is_audio(file_path):
        return {
            "success": False,
            "message": "This message is not audio. Use download_media instead.",
            "file_path": file_path,
        }

    try:
        provider = transcription.provider_name()
        model = transcription.configured_model(provider)
        with tempfile.TemporaryDirectory() as work_dir:
            text = transcription.transcribe_file(file_path, work_dir, model=model, provider=provider)
    except transcription.TranscriptionError as exc:
        return {"success": False, "message": str(exc)}

    if not transcription.store_transcript(MESSAGES_DB_PATH, message_id, chat_jid, text, model, provider=provider):
        # The words are worth returning even when the row could not be updated,
        # but say so: without the row, list_messages will not show them.
        return {
            "success": True,
            "message": "Transcribed, but the transcript could not be stored on the message row",
            "transcript": text,
        }

    return {
        "success": True,
        "message": "Transcribed",
        "transcript": f"{transcription.label(model, provider)}{text}",
    }


def shutdown_handler(signum, frame):
    """Handle shutdown signals gracefully to prevent zombie processes."""
    sys.exit(0)


if __name__ == "__main__":
    # Capture before any await — os.getppid() is dynamic.
    parent_pid = os.getppid()
    # Register signal handlers for clean shutdown
    signal.signal(signal.SIGINT, shutdown_handler)
    signal.signal(signal.SIGTERM, shutdown_handler)

    # Resolve the transport first: host/port are only used (and validated) for the
    # network transports, so a bad WHATSAPP_MCP_PORT can't break a stdio launch.
    # The localhost default keeps a remote server unreachable until explicitly opened up.
    try:
        transport = resolve_transport(os.getenv("WHATSAPP_MCP_TRANSPORT"))
        if transport != "stdio":
            mcp.settings.host = resolve_host(os.getenv("WHATSAPP_MCP_HOST"))
            mcp.settings.port = resolve_port(os.getenv("WHATSAPP_MCP_PORT"))
            # stdout is reserved for the protocol on stdio; log startup to stderr.
            print(
                f"WhatsApp MCP server listening on {mcp.settings.host}:{mcp.settings.port} via {transport}",
                file=sys.stderr,
            )
    except ValueError as exc:
        raise SystemExit(str(exc)) from None

    if transport == "stdio":
        install_stdio_parent_watchdog("WHATSAPP_PARENT_WATCHDOG_S", parent_pid=parent_pid)
    mcp.run(transport=transport)
