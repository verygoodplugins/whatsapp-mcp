# WhatsApp MCP Server

[![CI](https://github.com/verygoodplugins/whatsapp-mcp/actions/workflows/ci.yml/badge.svg)](https://github.com/verygoodplugins/whatsapp-mcp/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](https://opensource.org/licenses/MIT)
[![Python 3.11+](https://img.shields.io/badge/python-3.11+-blue.svg)](https://www.python.org/downloads/)
[![Go 1.26+](https://img.shields.io/badge/go-1.26+-00ADD8.svg)](https://go.dev/)

A Model Context Protocol (MCP) server for WhatsApp, enabling Claude to read and send WhatsApp messages.

> Originally created by [Luke Harries](https://github.com/lharries/whatsapp-mcp). Maintained by [Very Good Plugins](https://verygoodplugins.com/?utm_source=github).

<p align="center">
  <a href="https://github.com/user-attachments/assets/9475af1d-2369-4315-9ccc-823dba2c5c32"><strong>Watch the WhatsApp MCP demo video</strong></a>
</p>

<p align="center">
  <sub>Product demo generated with Remotion using simulated data.</sub>
</p>

## Features

- **Message Management**: Search and read personal WhatsApp messages (text, images, videos, documents, audio)
- **Contact Search**: Search contacts by name or phone number with `sender_display` format ("Name (phone)")
- **Send Messages**: Send text messages to individuals or groups
- **Read Receipts**: Explicitly mark selected messages as read across linked devices
- **Media Support**: Send and download images, videos, documents, and voice messages
- **Call History**: Capture incoming voice/video calls into a local SQLite table (live, 1:1 and group)
- **Webhook Integration**: Forward incoming messages to external services
- **Local Storage**: All messages stored locally in SQLite - only sent to Claude when you allow it

## Installation

### Prerequisites

- Go 1.26+
- Python 3.11+
- [uv](https://docs.astral.sh/uv/) package manager
- Claude Desktop or Cursor
- FFmpeg (optional, for voice message conversion)

**Intel macOS:** patched `cryptography` releases no longer provide Intel Mac
wheels, so installation may compile this dependency from source. Install the
Xcode Command Line Tools (`xcode-select --install`) and, with Homebrew,
`brew install rust openssl@3 pkg-config`. Then install the Python dependencies:

```bash
cd whatsapp-mcp-server
OPENSSL_DIR="$(brew --prefix openssl@3)" uv sync
```

Use a Rust toolchain supported by the installed `cryptography` release; see its
[source-build instructions](https://cryptography.io/en/latest/installation/#building-cryptography-on-macos).
Keep the patched dependency rather than restoring the old vulnerable version pin.

### Quick Start

1. **Clone the repository**

   ```bash
   git clone https://github.com/verygoodplugins/whatsapp-mcp.git
   cd whatsapp-mcp
   ```

2. **Start the WhatsApp bridge**

   ```bash
   cd whatsapp-bridge
   go run .
   ```

   On first start, the bridge prints and stores a local REST API token at
   `whatsapp-bridge/store/.bridge-token`. Scan the QR code with WhatsApp on
   your phone to authenticate.

3. **Configure Claude Desktop**

   Add to `~/Library/Application Support/Claude/claude_desktop_config.json`:

   ```json
   {
     "mcpServers": {
       "whatsapp": {
         "command": "uv",
         "args": [
           "--directory",
           "/path/to/whatsapp-mcp/whatsapp-mcp-server",
           "run",
           "main.py"
         ]
       }
     }
   }
   ```

   Replace `/path/to/whatsapp-mcp` with your actual path.

4. **Restart Claude Desktop**

### Updating

Pull the latest changes, then refresh whichever components moved:

```bash
git pull
```

| You changed                                                              | What to do                                                                                                                                            |
| ------------------------------------------------------------------------ | ----------------------------------------------------------------------------------------------------------------------------------------------------- |
| **Bridge code** (`whatsapp-bridge/*.go`) and you run `go run .`          | Nothing — `go run` recompiles each launch. Just restart the bridge.                                                                                   |
| **Bridge code** and you run a built binary                               | `cd whatsapp-bridge && go build -o whatsapp-bridge && ./whatsapp-bridge`                                                                              |
| **MCP server** (`whatsapp-mcp-server/*.py`, `pyproject.toml`, `uv.lock`) | Restart Claude Desktop / Cursor — `uv` re-resolves from the lockfile on next launch. Force a sync with `cd whatsapp-mcp-server && uv sync` if needed. |

Updates do **not** require re-pairing or deleting `whatsapp.db` — your session and message history are preserved. Re-pairing is only needed when explicitly requesting full history (see [Requesting full history](#requesting-full-history)).

For `v0.2.1` and later, restart both the bridge and MCP server after updating
so the MCP server can read the bridge token. If the two components do not share
the same checkout, set the same `WHATSAPP_BRIDGE_TOKEN` value in both
environments.

### Cursor IDE Configuration

Add to your Cursor MCP settings (`~/.cursor/mcp.json`):

```json
{
  "mcp": {
    "servers": {
      "whatsapp": {
        "command": "uv",
        "args": [
          "--directory",
          "/path/to/whatsapp-mcp/whatsapp-mcp-server",
          "run",
          "main.py"
        ]
      }
    }
  }
}
```

## Tools

Messages include `sender_display` showing "Name (phone)" format for easy identification by agents.

### Contact Operations

#### `search_contacts`

Search contacts by name or phone number. Each person is returned once, even when WhatsApp stores them under both a phone number and a LID. People you have chatted with come first (whole-word name matches, then most recent chat); people you only share a group with come last.

**Parameters:**

- `query` (required): Name or phone number to search. Phone numbers match with or without `+`, spaces and punctuation.
- `limit` (optional): Maximum results, 1 to 50 (default 5)

**Returns** `name`, `phone_number`, `jid` and `last_active` for each person. `jid` is the one their chat is stored under, so it works in `get_chat` and `list_messages`. `last_active` is null when there is no chat with them, and `phone_number` is null when only their LID is known. If nothing matches, close spellings of saved or chatted contacts are returned with `approximate: true` ("Brian" finds "Bryan").

**Natural Language Examples:**

- "Find contacts named John"
- "Search for phone number 555-1234"
- "Who has the phone number starting with +1?"

#### `get_contact`

Resolve a WhatsApp contact name from a phone number, LID, or full JID.

**Parameters:**

- `identifier` (required): Phone number, LID, or full JID (aliases: `phone_number`, `phone`)
  - Examples: `12025551234`, `184125298348272`, `12025551234@s.whatsapp.net`, `184125298348272@lid`

**Natural Language Examples:**

- "What's the name for phone number 5551234567?"
- "Look up who owns this number"
- "Who is 184125298348272@lid?"

### Message Operations

#### `list_messages`

Get messages with filters, date ranges, and sorting.

`list_messages`, `get_message_context`, and `get_last_interaction` return the stored attachment
`filename` when available. For example, look for `invoice.pdf` in the results
before calling `download_media`. The bridge may generate a name if the sender
didn't supply one. Treat names as untrusted labels, never as local paths.
The `query` filter searches message content only. Messages without a filename
and reactions return `null` for `filename`. Reactions keep their target in
`reaction_to_message_id`.

**Parameters:**

- `chat_jid` (optional): Filter by specific chat JID
- `limit` (optional): Number of messages (default 50, max 500)
- `before` / `after` (optional): ISO-8601 date or datetime bounds. Comparisons use stored timestamps without normalizing offsets, so check boundary results if offsets differ.
- `query` / `sender_phone_number` (optional): Filter by message text or sender
- `include_context` (default `true`): Include nearby messages even if they fall outside the filters or exceed the match limit. Set to `false` for matches only.
- `context_before` / `context_after` (default 1 each): Number of nearby messages on either side of each match
- `page` (default 0): Page of matches to retrieve
- `sort_by` (optional): "newest" or "oldest" (default "newest")

**Natural Language Examples:**

- "Show me the last 100 messages from today"
- "Get messages from the family group chat"
- "Find messages from last week"

#### `send_message`

Send a text message to a contact or group, optionally as a quoted reply.

**Parameters:**

- `recipient` (required): Phone number or group JID
- `message` (required): Text content to send
- `quoted_message_id` (optional): ID of the message to reply to. When provided, the sent message appears as a quoted reply in WhatsApp.
- `quoted_sender_jid` (optional): Full JID of the author of the quoted message. Required for group replies so WhatsApp renders the correct attribution header.
- `quoted_content` (optional): Text content of the quoted message, used for the reply preview. Only plain text is supported.
- `mentions` (optional): List of users to @-mention, as phone numbers with country code (e.g. `["12025551234"]`) or JIDs. For each entry the message text must contain a matching `@<number>` token (e.g. `"thanks @12025551234!"`), which recipients' devices render as a highlighted, tappable mention that also notifies the user. If a JID cannot be parsed, the message is not sent and an error is returned. Only meaningful in group chats.

Inbound quoted replies are stored automatically. The `quoted_message_id` field in each message returned by `list_messages` indicates which message it is replying to (or `null` for non-replies).

**Natural Language Examples:**

- "Send 'Hello!' to +1234567890"
- "Message the team group saying 'Meeting at 3pm'"
- "Reply to that message saying 'Sounds good'"

#### `mark_messages_read`

Mark one or more messages from the same chat and sender as read. This explicitly
sends WhatsApp read receipts; reading or searching messages never does so
automatically.

**Parameters:**

- `message_ids` (required): IDs of messages from the same chat and sender
- `chat_jid` (required): JID of the chat containing the messages
- `sender_jid` (required for groups): Full JID or bare phone number of the original message sender
- `timestamp` (optional): RFC 3339 read timestamp; defaults to the current time

**Natural Language Examples:**

- "Mark those messages as read"
- "Mark the last three messages from Alice in the team group as read"

#### `send_reaction`

Send (or remove) an emoji reaction to a message.

**Parameters:**

- `recipient` (required): Chat JID the message belongs to (phone JID or group JID)
- `message_id` (required): ID of the message to react to
- `emoji` (required): Reaction emoji (e.g. `"👍"`). Pass an empty string `""` to remove an existing reaction.
- `from_me` (optional, default `false`): Whether the original message was sent by the current user
- `sender_jid` (optional): Full JID of the original message sender — required for group messages when `from_me` is `false` so the correct WhatsApp key is built

Inbound reactions received from others are stored automatically as messages with `media_type = "reaction"`. The `reaction_to_message_id` field in each reaction message indicates which message was reacted to.

When webhook forwarding is enabled, inbound reactions are also posted to `WEBHOOK_URL` as typed events. Reaction removals use an empty `content`/`reactionEmoji` and `reactionRemoved: true`.

```json
{
  "eventType": "reaction",
  "sender": "15551234567",
  "chatJID": "15551234567@s.whatsapp.net",
  "isFromMe": true,
  "content": "👍",
  "messageId": "reaction-stanza-id",
  "mediaType": "reaction",
  "reactionToMessageId": "target-message-id",
  "reactionEmoji": "👍",
  "reactionRemoved": false
}
```

**Natural Language Examples:**

- "React to that message with a thumbs up"
- "Remove my reaction from the last message in the group chat"

#### `send_file`

Send a media file (image, video, document).

Successfully sent attachments retain their download metadata in local history.
Use their message ID and chat JID with `download_media` to retrieve the uploaded
bytes again while WhatsApp still serves the attachment. This also applies to
voice messages sent with `send_audio_message`. It does not backfill metadata for
attachments sent by older bridge versions or prevent WhatsApp media expiry.

**Parameters:**

- `recipient` (required): Phone number or group JID
- `media_path` (required): Absolute path to the file
- `caption` (optional): Caption for the media

The bridge only reads files inside configured media roots. By default this is
`~/.local/share/whatsapp-mcp/outbox`; set `WHATSAPP_MEDIA_ROOTS` to allow
additional absolute directories.

For documents, recipients receive only the filename portion of `media_path`;
parent directories are not exposed.

#### `send_audio_message`

Send a voice message (automatically converts to Opus .ogg format).

**Parameters:**

- `recipient` (required): Phone number or group JID
- `media_path` (required): Absolute path to the audio file

The bridge checks the converted file against the same allowed media roots as
`send_file`. If the temporary directory is outside those roots, convert to
Opus `.ogg` in the outbox first.

#### `download_media`

Download media from a received message. Returns the **local file path**, which
is useful to clients with filesystem access. For image previews, use `view_media`.

When the server runs over `http`/`sse` and `WHATSAPP_MEDIA_BASE_URL` is set, the
result also has a `url`: a signed link to the same file, served by this server
at `/media/…`, so a client on another machine can fetch any media type (PDFs,
spreadsheets, archives) with plain HTTP. Each link names one file and expires
after an hour or when the server restarts.

Set the base to the external HTTPS URL of the MCP server, without the
`/mcp` or `/sse` endpoint. Forward `/media/` under that base to the same
server process, preserving the query string. The MCP server must see the
bridge download at the same path under the directory containing
`WHATSAPP_DB_PATH`. Keep links private. Anyone with a link and access to
the server can fetch the file. Avoid recording full URLs in access logs.

**Parameters:**

- `message_id` (required): ID of the message with media
- `chat_jid` (required): JID of the chat containing the message

#### `view_media`

View the media of a message as an image, for clients with no filesystem access
(Claude Desktop, a claude.ai chat). Images are returned as image content;
a video returns its first frame as a still. Both are downscaled first so one
photo cannot flood the context. Audio is rejected with a pointer to its
transcript.

Uses FFmpeg when available (already an optional dependency); without it, images
below 4 MB are returned unchanged and anything else reports what is missing.

**Parameters:**

- `message_id` (required): ID of the message with media
- `chat_jid` (required): JID of the chat containing the message
- `max_dimension` (optional): longest edge in pixels, default `1024`

`max_dimension` must be an integer from `1` to `2048`. Invalid values are
rejected before the server downloads or renders any media.

#### `transcribe_audio`

Transcribe a voice note with whisper.cpp (the default) or an OpenAI-compatible
endpoint and return its text. The transcript is also written into the message's
empty `content` field, so afterwards it is readable through `list_messages`
by any client — including one with no filesystem access — without transcribing
again. whisper.cpp runs entirely on this machine; the HTTP provider sends audio
to the endpoint you configure. Use a loopback URL to keep transcription local.

A stored transcript is returned immediately; a fresh one took about 2 s for a
30-second note with `large-v3-turbo` on an M-series Mac. Transcripts are
prefixed with `[transcript (whisper <model>)]` or
`[transcript (openai_compatible <model>)]` so they cannot be mistaken for
text a human typed, and a real message is never overwritten.

**Requirements:** [whisper.cpp](https://github.com/ggerganov/whisper.cpp)
(`whisper-cli` on `PATH`), FFmpeg, and `WHISPER_MODEL` pointing at a model
file. Optionally `WHISPER_LANGUAGE` (default `auto`).

To reuse an existing service, such as a local Parakeet server, configure:

```env
WHATSAPP_TRANSCRIPTION_PROVIDER=openai_compatible
WHATSAPP_TRANSCRIPTION_URL=http://127.0.0.1:8178/v1/audio/transcriptions
WHATSAPP_TRANSCRIPTION_MODEL=parakeet
```

`WHATSAPP_TRANSCRIPTION_PROVIDER` defaults to `whisper_cpp`. For
`openai_compatible`, URL and MODEL are required. URL is the **full endpoint**;
no path is appended. Optional `WHATSAPP_TRANSCRIPTION_API_KEY` supplies a bearer
token, and `WHATSAPP_TRANSCRIPTION_LANGUAGE` supplies a language code (`auto`
by default, omitted from the HTTP request). This provider uploads the original
audio using multipart `file`, `model`, and `response_format=json`; the server
must decode it (including WhatsApp Opus/OGG) and return `{"text": "..."}`.
It requires no local whisper.cpp, model file, or FFmpeg. Remote URLs send audio
off the machine; redirects, environment proxies, `.netrc` credentials, and
automatic provider fallbacks are disabled.
HTTP connections time out after 10 seconds, HTTP reads and Whisper inference
after 300 seconds, and local FFmpeg decoding after 60 seconds.

Stored transcripts are reused across provider changes unless `force=true`.
Cache reads and writes use both message ID and chat JID.

**Parameters:**

- `message_id` (required): ID of the message with the voice note
- `chat_jid` (required): JID of the chat containing the message
- `force` (optional): transcribe again even when a transcript is stored

### Chat Operations

All chat tools (`list_chats`, `get_chat`, `get_direct_chat_by_contact`,
`get_contact_chats`) return the same chat shape:

```jsonc
{
  "jid": "1234567890@s.whatsapp.net",
  "name": "Alice",
  "is_group": false,
  "last_message_time": "2024-01-15T10:30:00+00:00",
  "last_message": "hello world",       // null when include_last_message=false
  "last_sender": "1234567890",         // null when include_last_message=false
  "last_is_from_me": false,
  "last_read_time": "2024-01-15T09:00:00+00:00", // how far the chat is read
  "unread": true                       // last message is inbound and unread
}
```

#### Read state (`last_read_time` / `unread`)

`last_read_time` is the bridge's read marker for the chat, fed by read
receipts from your own devices and backfilled from history sync. `unread` is
derived from it: true when the chat's last message is inbound and newer than
the marker. This distinguishes a genuinely unread chat from one whose last
message merely happens to be inbound but was already read on the phone.

Caveats:

- **The marker only moves forward.** Marking an already-read chat as *unread*
  again on the phone is not reflected.
- **No marker means no read was ever reported** — for a chat with an inbound
  last message, `unread` then falls back to the old heuristic and reports
  true. Stores written by a bridge older than the `chats.last_read_time`
  column report `last_read_time: null` and behave the same way.
- **`unread` is a chat-level flag, not an unread count.** WhatsApp's unread
  counter is not persisted.

#### `list_chats`

List all chats with metadata.

**Parameters:**

- `limit` (optional): Number of chats (default 50, max 200)

#### `get_chat`

Get specific chat metadata by JID.

**Parameters:**

- `chat_jid` (required): Chat JID

#### `get_direct_chat_by_contact`

Find a direct message chat with a contact.

**Parameters:**

- `sender_phone_number` (required): Phone number of the contact

#### `get_contact_chats`

List all chats involving a specific contact.

**Parameters:**

- `jid` (required): Full contact JID

#### `get_last_interaction`

Get the latest message in the direct chat or sent by the contact in another chat.

**Parameters:**

- `jid` (required): Full contact JID

#### `get_message_context`

Get messages around a specific message for context.

**Parameters:**

- `message_id` (required): ID of the target message
- `before` (optional): Number of messages before (default 5)
- `after` (optional): Number of messages after (default 5)

## Configuration

Copy `.env.example` to `.env` and configure as needed:

| Variable               | Default                                  | Description                                  |
| ---------------------- | ---------------------------------------- | -------------------------------------------- |
| `WHATSAPP_BRIDGE_PORT` | `8080`                                   | Port for Go bridge REST API                  |
| `WEBHOOK_URL`          | `http://localhost:8769/whatsapp/webhook` | Webhook for incoming messages                |
| `WEBHOOK_ENABLED`      | `true`                                   | Set to `false` to disable outbound webhooks  |
| `WHATSAPP_AUTO_DOWNLOAD_MEDIA` | `true` | Automatically download incoming media, including webhook image bytes. `false` keeps webhook metadata/text without `mediaBase64` and leaves downloads to `/api/download` (`download_media`); delayed downloads may fail after media expires. Status messages are stored but never auto-downloaded or forwarded |
| `FORWARD_SELF`         | `true`                                   | Forward messages sent by self                |
| `WHATSAPP_DB_PATH`     | `../whatsapp-bridge/store/messages.db`   | Path to SQLite database                      |
| `WHATSMEOW_DB_PATH`    | `../whatsapp-bridge/store/whatsapp.db`   | whatsmeow DB used for LID ↔ phone resolution |
| `WHATSAPP_API_URL`     | `http://localhost:8080/api`              | Go bridge REST API URL                       |
| `WHATSAPP_BRIDGE_TOKEN` | generated next to `WHATSMEOW_DB_PATH` as `.bridge-token` | Bearer token for bridge REST calls; also signed onto outbound webhook POSTs |
| `WHATSAPP_HUB_URL` | `http://localhost:8767/ui/whatsapp` | AutoHub status/pairing page opened by macOS bridge notifications |
| `WHATSAPP_MEDIA_ROOTS` | `~/.local/share/whatsapp-mcp/outbox`     | Path-list of directories allowed for outbound media files |
| `WHATSAPP_DEVICE_NAME` | `whatsmeow` (whatsmeow default)          | Label shown for this connection under WhatsApp > Linked Devices. Set to a recognisable name. Applies at pair time only (re-pair to change) |
| `WHATSAPP_MCP_TRANSPORT` | `stdio`                                | MCP transport to serve clients: `stdio`, `http`, or `sse` |
| `WHATSAPP_MCP_HOST`    | `127.0.0.1`                              | Bind address for the `http`/`sse` transports |
| `WHATSAPP_MCP_PORT`    | `8000`                                   | Port for the `http`/`sse` transports |
| `WHATSAPP_MEDIA_BASE_URL` | unset | Public URL clients use to reach this server (e.g. `https://wa.example.com`, behind your proxy). When set, `download_media` also returns a signed, expiring `url` served at `<base>/media/…`. `http`/`sse` transports only |
| `WHATSAPP_PARENT_WATCHDOG_S` | `30`                              | Stdio parent-liveness poll interval (seconds); exits on parent reparent only |

### MCP transport (stdio vs http/sse)

By default the server speaks MCP over **stdio**, which is what local clients
like Claude Desktop and Cursor launch. To serve the server over the network
instead, set `WHATSAPP_MCP_TRANSPORT`:

```bash
# Streamable HTTP (current spec transport for remote MCP), endpoint at /mcp
WHATSAPP_MCP_TRANSPORT=http WHATSAPP_MCP_PORT=8000 uv run main.py

# Legacy Server-Sent Events transport (deprecated in the MCP spec), endpoint at /sse
WHATSAPP_MCP_TRANSPORT=sse uv run main.py
```

`http` is an alias for the spec's `streamable-http` transport and is the
recommended choice for remote connections; `sse` is kept for older clients.

> **Security:** `WHATSAPP_MCP_HOST` defaults to `127.0.0.1`, so the HTTP/SSE
> server is reachable only from the local machine. The server has no built-in
> authentication, and the underlying bridge can read and send WhatsApp messages
> on your account. Only bind to a non-loopback address (e.g. `0.0.0.0`) if you
> place an authenticating reverse proxy or tunnel in front of it.

### Bridge authentication and media paths

The bridge requires bearer-token authentication for every `/api/*` request and
accepts only exact loopback Host headers for its configured port. This protects
the local REST API from other local processes and browser DNS-rebinding attacks.

On first start, the bridge generates a 256-bit token, writes it to
`.bridge-token` in the active bridge store directory with owner-only
permissions, and prints a setup banner. The MCP server reads
`WHATSAPP_BRIDGE_TOKEN` first, then falls back to `.bridge-token` in the same
directory as `WHATSMEOW_DB_PATH`. For split deployments, containers, or process
managers that do not share the store directory, set the same
`WHATSAPP_BRIDGE_TOKEN` value for both the bridge and MCP server.

The bridge also signs its **outbound** webhook POSTs (to `WEBHOOK_URL`) with this
same token, sent as an `X-Bridge-Token: <token>` header — a dedicated header
rather than `Authorization`, so it never collides with a receiver's own
Authorization-based auth (e.g. HTTP Basic auth embedded in `WEBHOOK_URL` as
`http://user:pass@host/...`, which `net/http` applies automatically as long as
the bridge doesn't set its own `Authorization` header). The header is attached only when a token is configured **and** `WEBHOOK_URL` was
explicitly set — never to the built-in local default. The bridge token also
authorizes `/api/*` calls like sending messages, and nothing has vetted the
implicit default address, so it must never be handed to whatever process
happens to be listening there. Upgrades that predate the token rollout, or
that never set `WEBHOOK_URL`, keep working unchanged. The webhook client also
never follows redirects, so a misconfigured or malicious endpoint can't
redirect the bridge into leaking the token to a different host. If your
webhook receiver enforces the token, set its copy to this exact value: e.g.
the AutoHub hub's `WHATSAPP_BRIDGE_TOKEN` must equal this bridge's token (from
`.bridge-token` or its own env) — the hub accepts it via `X-Bridge-Token` or
`Authorization: Bearer`. The bridge always sends the token it has; the hub
rejects unauthenticated forwards only once its `WHATSAPP_BRIDGE_TOKEN` is set
to the matching value.

Outbound `media_path` values are confined to `WHATSAPP_MEDIA_ROOTS`. The default
outbox is `~/.local/share/whatsapp-mcp/outbox`, created on bridge startup. Move
files there before calling `send_file` or `send_audio_message`, or set
`WHATSAPP_MEDIA_ROOTS` to a colon-separated list of absolute directories.

### Connection status and phone linking

The authenticated bridge API remains available before linking:

- `GET /api/connection` returns `state`, `connected`, `paired`, `message`,
  `qrCode`, `qrExpiresAt`, `updatedAt`, and `lastError` (`code`/`message` or null).
  States are `connected`, `pairing`, `logged_out`, `disconnected`, `outdated`,
  `connecting`, and `error`. QR values expire and refresh automatically; responses
  use `Cache-Control: no-store`. Treat the QR as a short-lived pairing secret.
- `POST /api/connection/reconnect` retries the saved session or requests a new
  pairing QR if unpaired. Repeated requests share one connection attempt. It
  never deletes the databases or logs QR data when running in the background.
- `GET /api/health` keeps its 200/503 readiness behavior and includes the current
  `state`, `paired`, `message`, and `lastError`, without QR data.

AutoHub displays this status and QR at `/ui/whatsapp`. From your phone, use
WhatsApp **Linked Devices → Link a Device**. A healthy existing session reconnects
without scanning a new QR.

### Where runtime data is stored

The bridge keeps its runtime state in `store/`, resolved **relative to its
working directory**. `WHATSAPP_DB_PATH` and `WHATSMEOW_DB_PATH` configure the
MCP server's reads; they do not change the bridge's store location. That
store contains:

| Path | Contents |
| --- | --- |
| `whatsapp.db` | whatsmeow session state, including linked-device credentials |
| `messages.db` | locally synced chat and message history |
| `<chat_jid>/` | downloaded images, voice notes, documents, and other media |
| `.bridge-token` | the generated REST API bearer token, unless supplied through the environment |

The application does not encrypt these files at rest. Anyone who can read
`whatsapp.db` can obtain the linked-device credentials. Moving the store does
not automatically tighten permissions on existing files; check the destination's
access permissions as part of the move. An encrypted volume adds protection
when the machine or a backup is lost.

> **Cloud-synced folders:** a checkout inside Google Drive, Dropbox, iCloud
> Drive, or OneDrive puts the default store within that service's sync scope.
> Keep the checkout or its runtime store outside synced folders. Relocating
> prevents future sync of that store; it does not remove copies or version
> history already uploaded to a provider.

#### Relocate an existing installation

1. **Stop the bridge and every MCP server before copying or moving any files.**
   Quit clients that launch the stdio server (such as Claude Desktop or Cursor),
   stop any standalone HTTP/SSE MCP server, and disable automatic restarts while
   migrating. The macOS jobs only manage the bridge and its monitor, so stopping
   them does not stop MCP clients. If installed, unload both jobs:

   ```bash
   launchctl bootout "gui/$(id -u)/com.whatsapp-mcp.bridge-monitor"
   launchctl bootout "gui/$(id -u)/com.whatsapp-mcp.bridge"
   ```

   On Windows, run `scripts\uninstall-task-windows.ps1` if you installed the
   task; stopping the task also stops the bridge it runs.

   For a manually started bridge, stop it in its terminal. Confirm all bridge
   and MCP server processes have exited. Never copy live SQLite databases.

2. Build the binary and move the **entire existing store**, including hidden
   files and any SQLite `-wal`, `-shm`, or journal files, to an unsynced directory.
   Replace the checkout path below, and use the same terminal for later examples.
   If you already run the bridge from another working directory, use that
   directory's `store/` as the source instead.

   ```bash
   repo_dir="/absolute/path/to/whatsapp-mcp"
   runtime_dir="$HOME/.local/share/whatsapp-mcp/runtime"
   (
     set -eu
     cd "$repo_dir/whatsapp-bridge"
     go build -o whatsapp-bridge .
     mkdir -p "$runtime_dir"
     chmod 700 "$runtime_dir"
     if [ -e "$runtime_dir/store" ] || [ -L "$runtime_dir/store" ]; then
       echo "Destination store already exists; stop and inspect it before migrating." >&2
       exit 1
     fi
     mv "$repo_dir/whatsapp-bridge/store" "$runtime_dir/store"
   )
   ```

   Continue only if the move succeeds. Do not merge two stores or start with an
   empty store to relocate an existing session: that creates a new session and
   loses access to the existing local history.

3. In **every MCP client or server configuration**, set both database paths to
   the moved files, using absolute paths (JSON does not expand `$HOME` or `~`):

   ```json
   "env": {
     "WHATSAPP_DB_PATH": "/Users/you/.local/share/whatsapp-mcp/runtime/store/messages.db",
     "WHATSMEOW_DB_PATH": "/Users/you/.local/share/whatsapp-mcp/runtime/store/whatsapp.db"
   }
   ```

   The MCP server reads `.bridge-token` beside `WHATSMEOW_DB_PATH` when
   `WHATSAPP_BRIDGE_TOKEN` is unset. An explicit token takes precedence: preserve
   the same value in the bridge, MCP clients, and any authenticated webhook
   receiver. Keep token values private.

4. Choose how to restart the bridge, then restart the MCP servers and clients
   with their updated configuration:

   **Manual:** launch the built binary from the new runtime directory:

   ```bash
   cd "$runtime_dir"
   "$repo_dir/whatsapp-bridge/whatsapp-bridge"
   ```

   **macOS launchd:** before reloading either job, edit
   `~/Library/Application Support/whatsapp-mcp/launchd.env` to set
   `WHATSAPP_BRIDGE_DIR` to the absolute runtime directory. Keep
   `WHATSAPP_BRIDGE_BINARY` pointing to the built binary in the checkout.
   The runner explicitly executes `cd "$WHATSAPP_BRIDGE_DIR"`; changing only
   the plist's `WorkingDirectory` does not relocate the store. Update that
   plist value too so both directory settings agree:

   ```bash
   /usr/libexec/PlistBuddy -c "Set :WorkingDirectory $runtime_dir" \
     "$HOME/Library/LaunchAgents/com.whatsapp-mcp.bridge.plist"
   ```

   Recent installers also capture `WHATSAPP_BRIDGE_TOKEN` in `launchd.env`,
   which both the runner and monitor source. For a generated file token, ensure
   that cached value matches the moved `store/.bridge-token`; update a stale
   cached value privately before restarting. For an explicitly configured
   token, retain the same override in all consumers. Changing
   `WHATSAPP_BRIDGE_DIR` alone does not update the cached token. Keep
   `launchd.env` owner-readable/writable only (`chmod 600`).

   ```bash
   launchctl bootstrap "gui/$(id -u)" \
     "$HOME/Library/LaunchAgents/com.whatsapp-mcp.bridge.plist"
   launchctl bootstrap "gui/$(id -u)" \
     "$HOME/Library/LaunchAgents/com.whatsapp-mcp.bridge-monitor.plist"
   ```

   **Windows Task Scheduler:** the task always runs the bridge from the
   checkout's `whatsapp-bridge\` directory, so start a relocated bridge
   manually instead of reinstalling the task.

   Check that the bridge reconnects with the existing session and that the MCP
   client can read known history. An unexpected QR pairing prompt or empty
   history is a reason to stop and recheck paths before proceeding.

**Reinstalling:** the installer preserves existing runtime/store paths and saved
settings from `launchd.env`; explicitly exported values override saved settings.
It builds from the current checkout into the saved binary path. Existing session
and message databases are left in place.

**Fresh manual installation:** only when there is no session or history to
preserve, omit the `mv` step, create the runtime directory, and launch the built
binary there. Pair the new device, then point the MCP server at the new databases
and token as above. This is separate from migrating an existing installation.

### Run automatically on macOS

macOS users can install optional per-user `launchd` jobs that start the Go
bridge at login and monitor it every 60 seconds for API health, disconnects, and
QR relink signals. The installer does not require `sudo` and does not install or
start the MCP server.

```bash
scripts/install-launchd-macos.sh
```

The installer builds `whatsapp-bridge/whatsapp-bridge` with `go build` when Go is
available, writes generated support files to
`~/Library/Application Support/whatsapp-mcp/`, writes LaunchAgents to
`~/Library/LaunchAgents/`, and writes logs to `~/Library/Logs/whatsapp-mcp/`.
It safely reloads only these labels:

- `com.whatsapp-mcp.bridge`
- `com.whatsapp-mcp.bridge-monitor`

To customize the launchd environment, export values before running the installer.
Re-run the installer after changing them; saved values are otherwise preserved.

```bash
export WHATSAPP_BRIDGE_PORT=8080
export WEBHOOK_URL=http://localhost:8769/whatsapp/webhook
export FORWARD_SELF=false
export WHATSAPP_MEDIA_ROOTS="$HOME/.local/share/whatsapp-mcp/outbox"
scripts/install-launchd-macos.sh
```

Verify the jobs and inspect logs:

```bash
launchctl print gui/$(id -u)/com.whatsapp-mcp.bridge
launchctl print gui/$(id -u)/com.whatsapp-mcp.bridge-monitor
tail -n 100 ~/Library/Logs/whatsapp-mcp/bridge.err.log
tail -n 100 ~/Library/Logs/whatsapp-mcp/monitor.err.log
```

The monitor reports the actual connection cause: an outdated client needs a
bridge update; a logged-out or unpaired device needs phone linking; a temporary
disconnection is retried automatically. It deduplicates repeated alerts, reminds
you after six hours of persistent failure, and reports connection recovery.
Notifications open `WHATSAPP_HUB_URL` when `terminal-notifier` is installed;
the standard macOS fallback includes the same URL in its text.

If `store/.bridge-token` lives inside a macOS TCC-protected location (for example
`~/Documents` or `~/Desktop`), the sandboxed monitor can be denied read access to
it. The installer avoids this by copying the resolved token into the mode-`600`
`launchd.env` so the monitor reads it from the environment; if you ever see the
monitor exit without alerting, re-run the installer, or set `WHATSAPP_BRIDGE_TOKEN`
explicitly before running it.

Uninstall the generated LaunchAgents and support files with:

```bash
scripts/uninstall-launchd-macos.sh
```

Uninstall preserves `whatsapp-bridge/store/`, including WhatsApp session DBs,
message DBs, media, and `.bridge-token`. Logs are left in
`~/Library/Logs/whatsapp-mcp/` for manual cleanup.

### Run automatically on Windows

Windows users can install an optional per-user Task Scheduler task that starts
the Go bridge at login and starts it again whenever it exits, for example after
a crash. The installer does not need administrator rights, stores no password,
and does not install or start the MCP server.

Pair the bridge before installing: run it once in a terminal and scan the QR
code. The task runs the bridge without a terminal, so it never prints a QR
code. To link the phone again later, use the
[connection API](#connection-status-and-phone-linking), or stop the task and
run the bridge in a terminal. Stop any bridge you started by hand, then run
from the repository root:

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File scripts\install-task-windows.ps1
```

The installer builds `whatsapp-bridge\whatsapp-bridge.exe` with `go build` when
Go and a cgo C compiler are available (see [Windows](#windows)), and otherwise
uses the existing binary. It registers one task, `whatsapp-mcp-bridge`, writes
generated support files to `%LOCALAPPDATA%\whatsapp-mcp\`, and writes logs to
`%LOCALAPPDATA%\whatsapp-mcp\logs\`. The task runs a generated PowerShell
runner that starts the bridge in `whatsapp-bridge\` and starts it again 10
seconds after it exits. Reinstalling stops the task and the bridge it runs,
and the installer refuses to continue while the bridge port is still in use.

The task does not start `powershell.exe` directly, because Task Scheduler
would give it a console window, and Windows Terminal, the default terminal on
Windows 11, keeps that window minimized in the taskbar instead of hiding it.
Instead, the installer compiles a small launcher,
`%LOCALAPPDATA%\whatsapp-mcp\whatsapp-bridge-launcher.exe`, with the `csc.exe`
that ships with Windows. The launcher opens no window, and it ends the runner
and the bridge when the task stops. Its C# source is in
`scripts\install-task-windows.ps1`. The launcher is unsigned, so antivirus
software may flag it.

To customize the task environment, set variables before running the installer.
Re-run the installer after changing them; saved values are otherwise preserved.
To drop the saved values, uninstall and then install again. On Windows,
`WHATSAPP_MEDIA_ROOTS` separates directories with `;`.

```powershell
$env:WHATSAPP_BRIDGE_PORT = "8080"
$env:WEBHOOK_URL = "http://localhost:8769/whatsapp/webhook"
$env:FORWARD_SELF = "false"
$env:WHATSAPP_MEDIA_ROOTS = "$env:USERPROFILE\.local\share\whatsapp-mcp\outbox"
powershell -NoProfile -ExecutionPolicy Bypass -File scripts\install-task-windows.ps1
```

The installer also passes through `WEBHOOK_ENABLED`,
`WHATSAPP_AUTO_DOWNLOAD_MEDIA`, `WHATSAPP_DEVICE_NAME`, and
`WHATSAPP_BRIDGE_TOKEN`. It saves these
values in `%LOCALAPPDATA%\whatsapp-mcp\bridge-task.json`, which only your user
account can read. Without an explicit `WHATSAPP_BRIDGE_TOKEN`, the bridge keeps
using `whatsapp-bridge\store\.bridge-token`.

Verify the task and inspect logs:

```powershell
Get-ScheduledTask -TaskName whatsapp-mcp-bridge | Get-ScheduledTaskInfo
Get-Content "$env:LOCALAPPDATA\whatsapp-mcp\logs\runner.log" -Tail 20
Get-Content "$env:LOCALAPPDATA\whatsapp-mcp\logs\bridge.out.log" -Tail 100 -Encoding UTF8
```

Stop the bridge until the next login, or start it again:

```powershell
Stop-ScheduledTask -TaskName whatsapp-mcp-bridge
Start-ScheduledTask -TaskName whatsapp-mcp-bridge
```

Uninstall the task and the generated support files with:

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File scripts\uninstall-task-windows.ps1
```

Uninstall stops the task and the bridge it runs, and preserves
`whatsapp-bridge\store\`, including WhatsApp session DBs, message DBs, media,
and `.bridge-token`. Logs are left in `%LOCALAPPDATA%\whatsapp-mcp\logs\` for
manual cleanup.

### CLI flags (Go bridge)

| Flag                  | Default | Description                                                                                                                                                                                                                                                       |
| --------------------- | ------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `--full-history-pair` | `false` | Request full history at pair time. Only takes effect on a fresh pair (no existing `whatsapp.db`); no-op for already-paired sessions. The phone ultimately decides the actual history window sent — see [Requesting full history](#requesting-full-history) below. |

### Requesting full history

whatsmeow's default pairing asks for "recent sync" — roughly the last 3 months, with the exact window decided by the phone. If you want to pull more history at pair time:

```bash
# Stop the bridge
launchctl bootout gui/$UID/com.whatsapp-mcp.bridge    # or however you manage it

# Back up, then remove the auth session (keeps messages.db intact)
cp whatsapp-bridge/store/whatsapp.db{,.bak}
rm whatsapp-bridge/store/whatsapp.db

# Re-pair with the flag
cd whatsapp-bridge
./whatsapp-bridge --full-history-pair
# Scan the QR with WhatsApp → Settings → Linked Devices → Link a Device
# Wait for "History sync complete" in the logs (can take 10-30 minutes)
# Ctrl+C when sync has quiesced, then restart under your normal process manager
```

Caveats:

- **The phone decides the actual cap.** The flag requests up to 10 years / 100 GB, but WhatsApp's iOS primary device enforces its own retention policy. iPad companion is documented at ~1 year max; other linked devices appear to follow similar logic.
- **Only effective on a fresh pair.** With `whatsapp.db` already present, no new pair handshake fires and the flag is a no-op.
- **Messages the phone has deleted are not recoverable** — auto-expire, low-storage cleanup, and manual delete all leave no trace for the phone to share.

History sync preserves the same supported message text as live reception,
including WhatsApp Business templates, button messages, and image/video/document
captions. Shared contact cards are searchable text containing the display name
and phone numbers; they do not require a media download. Live contact cards
retain reply context and disappearing-message settings. Raw history envelopes
are unwrapped using the same parser as live events. This applies to both
active and archived chats. The fix does not
retroactively restore text skipped by an older bridge: the affected messages
must be delivered again through history sync, subject to the phone's limits.

Chat activity timestamps follow the newest history message stored as supported
text or media. Protocol-only entries do not advance chat activity. Their read
and disappearing-message settings are retained, while metadata-only rows are
excluded from chat listings until a message or reaction is stored.

### Requesting history for a single chat (on-demand)

`--full-history-pair` only applies to a fresh pair, so recovering a gap in one
chat otherwise means deleting `whatsapp.db` and re-syncing everything. To ask
the phone for older messages in a single chat *without* re-pairing:

```bash
curl -X POST http://127.0.0.1:8080/api/history \
  -H "Authorization: Bearer $(cat whatsapp-bridge/store/.bridge-token)" \
  -H "Content-Type: application/json" \
  -d '{"chat_jid": "1234567890@s.whatsapp.net", "count": 50}'
```

The request is anchored on the **oldest message already stored** for that chat,
so the phone returns messages from before it. Call it repeatedly to page
further back. Results arrive asynchronously through the normal history-sync
handler and land in `messages.db` — typically within a few seconds.

| Field | Required | Description |
| --------- | -------- | ------------------------------------------------------ |
| `chat_jid` | yes | Chat to backfill (`...@s.whatsapp.net` or `...@g.us`) |
| `count` | no | Messages to request; default `50`, capped at `500` |
| `from_newest` | no | Request messages immediately before the newest stored message to recover missing attachments. The anchor itself is excluded. |

To backfill an attachment on the newest message, wait until the chat has a
newer stored message. If the phone sends incomplete download details for an
attachment the bridge already knows how to fetch, the bridge keeps the existing
details. A complete replay can fill in or refresh them. This cannot recover
expired media or restore missing details the phone never returns.

Caveats:

- **The phone decides how much it returns**, exactly as with pair-time sync, so
  `count` is a request rather than a guarantee.
- **At least one message for the chat must already be stored**, since it is used
  as the anchor. Chats with no local messages return `404`; send or receive one
  message first.
- Messages the phone has deleted are not recoverable, as above.

## Call History

The bridge captures incoming WhatsApp voice and video calls live into a
dedicated `calls` table in `messages.db`. When a 1:1 call arrives
(`CallOffer`) or a group call is announced (`CallOfferNotice`), a row is
inserted with `result='in_progress'`. Subsequent `CallAccept` /
`CallReject` / `CallTerminate` events update the row — final result becomes
`answered`, `rejected`, `missed`, or `ended` depending on the event
sequence. See the state-machine comment above `StoreCallOffer` in `main.go`
for the exact transitions.

### Schema

```sql
CREATE TABLE calls (
    call_id TEXT,
    chat_jid TEXT,          -- group JID for group calls, call creator JID for 1:1
    from_jid TEXT,          -- JID of whoever started the call
    timestamp TIMESTAMP,    -- call start time
    is_from_me BOOLEAN,
    call_type TEXT,         -- 'voice' or 'video'
    is_group BOOLEAN,
    result TEXT,            -- 'in_progress' | 'answered' | 'ended' |
                            --   'missed' | 'rejected'
    duration_sec INTEGER,   -- computed when the call terminates
    ended_at TIMESTAMP,
    reason TEXT,            -- terminate reason string from whatsmeow
    PRIMARY KEY (call_id, chat_jid)
);
```

### Caveats

- **Outbound calls are not captured.** WhatsApp's primary device handles
  calls it initiates without notifying linked devices, so the bridge never
  sees an event for them.
- **Call results only reflect what the bridge saw.** If the bridge is
  offline when a call happens, the events are lost.
- **1:1 calls default to `call_type='voice'`.** `CallOffer` events don't
  expose media type directly (it's buried in the binary call data). Group
  calls via `CallOfferNotice` include a `Media` field and are recorded
  accurately as voice or video.

## Architecture

```mermaid
flowchart TB
    subgraph Clients["AI Clients"]
        CD[Claude Desktop]
        CU[Cursor IDE]
        CC[Claude Code]
    end

    subgraph MCP["MCP Layer"]
        PY[Python MCP Server<br/>FastMCP]
    end

    subgraph Bridge["WhatsApp Bridge"]
        GO[Go Bridge<br/>whatsmeow]
        DB[(SQLite<br/>messages.db)]
        WH[Webhook Handler]
    end

    subgraph External["External Services"]
        WA[WhatsApp Web API]
        EXT[External Webhook<br/>Receiver]
    end

    CD & CU & CC -->|MCP Protocol| PY
    PY -->|REST API| GO
    PY -->|Read| DB
    GO -->|Store| DB
    GO <-->|WebSocket| WA
    GO -->|Forward Messages| WH
    WH -->|POST| EXT
```

### Component Details

```mermaid
flowchart LR
    subgraph GoAPI["Go Bridge REST API"]
        direction TB
        SEND["/api/send"]
        READ["/api/mark-read"]
        DOWN["/api/download"]
        REACT["/api/react"]
        TYPE["/api/typing"]
        HIST["/api/history"]
        HEALTH["/api/health"]
    end

    subgraph MCPTools["MCP Tools"]
        direction TB
        CONT["Contact Tools<br/>search_contacts, get_contact"]
        MSG["Message Tools<br/>list_messages, send_message, etc."]
        CHAT["Chat Tools<br/>list_chats, get_chat, etc."]
        MEDIA["Media Tools<br/>send_file, download_media, etc."]
    end

    MCPTools -->|HTTP Requests| GoAPI
```

### Data Flow

```mermaid
sequenceDiagram
    participant User as User
    participant Claude as Claude Desktop
    participant MCP as Python MCP Server
    participant Bridge as Go Bridge
    participant WA as WhatsApp

    User->>Claude: "Send 'Hello' to Mom"
    Claude->>MCP: send_message(recipient, message)
    MCP->>Bridge: POST /api/send
    Bridge->>WA: Send via WebSocket
    WA-->>Bridge: Delivery confirmation
    Bridge-->>MCP: Success response
    MCP-->>Claude: Message sent
    Claude-->>User: "Message sent to Mom"
```

### Incoming Message Flow

```mermaid
sequenceDiagram
    participant WA as WhatsApp
    participant Bridge as Go Bridge
    participant DB as SQLite
    participant WH as Webhook
    participant EXT as External Service

    WA->>Bridge: New message
    Bridge->>DB: Store message
    Bridge->>Bridge: Auto-download media
    Bridge->>WH: Forward to webhook
    WH->>EXT: POST with message data
    Note over EXT: Process incoming message
```

## Development

### Running Tests

```bash
cd whatsapp-mcp-server
uv pip install -e ".[dev]"
uv run pytest -v
```

### Linting

```bash
# Python
cd whatsapp-mcp-server
uv run ruff check .
uv run ruff format .

# Go
cd whatsapp-bridge
golangci-lint run
```

### Building

```bash
# Go bridge
cd whatsapp-bridge
go build -o whatsapp-bridge

# Run the binary
./whatsapp-bridge

# During development (avoids stale binaries)
go run .
```

### Releasing (Maintainers)

Releases use Release Please automation; maintainer steps and fallback procedures
are documented in [docs/RELEASING.md](docs/RELEASING.md).

## Troubleshooting

### Chat names show phone numbers

The bridge retries name resolution when a stored chat name is a numeric
placeholder. It also repairs DMs previously named after your own account number
when another message or history-sync event reaches that chat. Real stored names
are preserved.

### Authentication Issues

- **Pairing fails with `Client outdated` or HTTP 405**: Update to the latest
  release and rebuild the bridge. WhatsApp periodically raises the minimum
  supported linked-device client version, which can make older whatsmeow builds
  fail before pairing completes.
- **QR Code Not Displaying**: Restart the bridge. Check terminal QR code support.
- **Phone says "check your connection" after scanning**: WhatsApp answers a scan
  with a `companion_reg_refresh` notification, whatsmeow rotates the pairing
  secret, and the bridge prints a **new** QR code marked `QR code refreshed`.
  Scan that one — the earlier code is dead at that point. Needs a whatsmeow
  build from 2026-09-15 or later; older ones never emit the rotated code.
- **Device Limit Reached**: Remove a linked device from WhatsApp Settings > Linked Devices.
- **No Messages Loading**: Initial sync can take several minutes for large chat histories.
- **MCP tools fail with `WhatsApp messages database not found`**: The MCP
  server opens `messages.db` read-only and refuses to create it. Start the
  bridge once so it creates `whatsapp-bridge/store/messages.db`, or set
  `WHATSAPP_DB_PATH` to wherever it lives.
- **Out of Sync**: Back up `whatsapp-bridge/store`, then move
  `whatsapp-bridge/store/whatsapp.db` aside and re-authenticate. Keep
  `messages.db` unless you intentionally want to discard local message history.
- **Bridge returns 401 Unauthorized**: Restart the bridge so it creates
  `.bridge-token` next to `WHATSMEOW_DB_PATH`, then restart the MCP server. If
  the MCP server cannot read that file, set `WHATSAPP_BRIDGE_TOKEN` to the same
  value in both environments.
- **Bridge returns 403 Forbidden for Host**: Use `WHATSAPP_API_URL` with
  `http://127.0.0.1:<port>/api`, `http://localhost:<port>/api`, or
  `http://[::1]:<port>/api`; custom hostnames and missing ports are rejected.
- **Bridge returns 403 Forbidden for media_path**: Move the file into
  `~/.local/share/whatsapp-mcp/outbox` or add its absolute parent directory to
  `WHATSAPP_MEDIA_ROOTS`.

### App State / LTHash Conflicts

Some WhatsApp account state is managed by whatsmeow in
`whatsapp-bridge/store/whatsapp.db`. If the bridge reports errors like:

```text
SendAppState failed: server returned error updating app state (regular_low):
<error code="409" text="conflict"/>
failed to verify patch v12345: mismatching LTHash
```

then WhatsApp's app-state patch chain for the linked device is out of sync.
This usually affects operations that write chat settings such as archive,
mute, or pin state. Incoming and outgoing messages may still work because
message storage lives separately in `messages.db`.

Known manual resync attempts such as `FetchAppState(..., fullSync=true)` may
still fail on this upstream app-state error class. The practical recovery path
is to reset the whatsmeow session and re-pair:

```bash
# Stop the bridge first.
launchctl bootout gui/$UID/com.whatsapp-mcp.bridge    # or however you manage it

# Back up the whole runtime store.
cp -a whatsapp-bridge/store whatsapp-bridge/store.bak.$(date +%Y%m%d%H%M%S)

# Reset only the whatsmeow session/app-state DB.
mv whatsapp-bridge/store/whatsapp.db whatsapp-bridge/store/whatsapp.db.lthash.bak

# Restart the bridge and scan the new QR code.
cd whatsapp-bridge
./whatsapp-bridge    # or `go run .` during development
```

Do not remove `whatsapp-bridge/store/messages.db` for this recovery unless you
also want to delete the local message archive.

### Windows

Windows requires CGO for go-sqlite3. Install [MSYS2](https://www.msys2.org/) and enable CGO:

```bash
go env -w CGO_ENABLED=1
go run .
```

To start the bridge at login and keep it running, see
[Run automatically on Windows](#run-automatically-on-windows).

## Security Notice

> **Caution**: As with many MCP servers, this is subject to [the lethal trifecta](https://simonwillison.net/2025/Jun/16/the-lethal-trifecta/). Prompt injection could lead to private data exfiltration. Use with awareness.

On Unix-like systems, newly created bridge `store/` and per-chat media
directories request owner-only permissions (`0700`), and newly created databases
and newly downloaded media files request `0600`. This is local filesystem defense-in-depth; it does not
encrypt data or protect it from privileged users, backups, or sync services.
Existing directories and files retain their permissions: the bridge does not
recursively change an existing store tree.

## License

MIT License - see [LICENSE](LICENSE) for details.

## Credits & History

This project is a maintained fork of [lharries/whatsapp-mcp](https://github.com/lharries/whatsapp-mcp), originally created by [Luke Harries](https://github.com/lharries).

**Why we forked:** The original repository hasn't been updated since April 2025. We needed continued maintenance, bug fixes, and new features for production use.

**Highlights since the fork:**

- `/api/typing`, `/api/health`, and webhook forwarding (with reply context + image media)
- Auto-download of incoming media with collision-safe filenames
- `get_contact` tool, `sender_display` field, and LID ↔ phone resolution via the whatsmeow store
- Live capture of incoming voice/video calls into a `calls` table
- `--full-history-pair` flag to request extended history at pair time
- Resilience: recovers from `StreamReplaced` session conflicts; pinned `anyio` to dodge a cancel-scope regression
- CI/CD with GitHub Actions, Release Please for automated versioning, and Dependabot

The full release-by-release list lives in [CHANGELOG.md](CHANGELOG.md).

**Recent contributors** (huge thanks):

- [@edmenendez](https://github.com/edmenendez) — call capture (#39), full-history flag (#37), caption surfacing (#42), media filename collisions (#40), download race fix (#41), LID matching (#43), contact resolution via whatsmeow store (#30)
- [@davidsimoes](https://github.com/davidsimoes) — `StreamReplaced` recovery (#27)
- [@davidggphy](https://github.com/davidggphy) — LID → phone JID consistency (#12)
- [@maikol-solis](https://github.com/maikol-solis) — bridge run command fix (#23)
- [@DeetBot](https://github.com/DeetBot) — `anyio` cancel-scope pin (#44)

And to Luke for creating the original project. See [CONTRIBUTING.md](CONTRIBUTING.md) if you'd like to join in.

## Links

- [Very Good Plugins](https://verygoodplugins.com/?utm_source=github)
- [MCP Specification](https://modelcontextprotocol.io/)
- [whatsmeow](https://github.com/tulir/whatsmeow) - WhatsApp Web API library for Go
- [FastMCP](https://github.com/jlowin/fastmcp) - Fast Model Context Protocol implementation
