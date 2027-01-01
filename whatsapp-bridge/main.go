package main

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"math/rand"
	"mime"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/mdp/qrterminal"

	"bytes"

	"go.mau.fi/whatsmeow"
	waProto "go.mau.fi/whatsmeow/binary/proto"
	"go.mau.fi/whatsmeow/proto/waCompanionReg"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
)

// Whether to forward messages sent by self via webhook.
// Defaults to true. Override with env FORWARD_SELF=false.
var forwardSelfMessages = getEnvBool("FORWARD_SELF", true)

// autoDownloadMediaEnabled reports whether incoming media is downloaded
// automatically, including images for webhooks. A false value leaves media to
// on-demand /api/download calls. Read per call so tests can toggle it.
func autoDownloadMediaEnabled() bool {
	return getEnvBool("WHATSAPP_AUTO_DOWNLOAD_MEDIA", true)
}

// CLI flag: request a full history sync at pair time.
// Only meaningful on a fresh pair (whatsapp.db deleted). See the usage block
// near NewClient for the full rationale and caveats.
var fullHistoryPairFlag = flag.Bool("full-history-pair", false,
	"Request full history at pair time (only effective when re-pairing; no-op for existing sessions)")

const whatsmeowDBPath = "store/whatsapp.db"

// getEnvBool reads a boolean env var with a default.
// Accepts: 1/true/yes/on and 0/false/no/off (case-insensitive)
func getEnvBool(key string, def bool) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	if v == "" {
		return def
	}
	switch v {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return def
	}
}

// resolveDeviceName returns the operator-configured linked-device label from
// WHATSAPP_DEVICE_NAME, trimmed of surrounding whitespace. An empty or unset
// value returns "", which callers treat as "keep the whatsmeow default".
func resolveDeviceName() string {
	return strings.TrimSpace(os.Getenv("WHATSAPP_DEVICE_NAME"))
}

// Message represents a chat message for our client
type Message struct {
	Time      time.Time
	Sender    string
	Content   string
	IsFromMe  bool
	MediaType string
	Filename  string
}

// Database handler for storing message history
type MessageStore struct {
	db   *sql.DB
	waDB *sql.DB // whatsmeow's DB for contact name resolution fallback
}

type ChatEphemeralSettings struct {
	Expiration       uint32
	SettingTimestamp int64
}

func ensureOwnerOnlyDirectory(path string) error {
	return os.MkdirAll(path, 0o700)
}

func writeOwnerOnlyFile(path string, data []byte) error {
	return os.WriteFile(path, data, 0o600)
}

// createOwnerOnlyDatabase makes an empty 0600 file for SQLite to fill: SQLite
// takes an empty file as a new database and keeps its mode, and would create it
// 0644 itself. The -wal, -shm and -journal files copy the database's mode. An
// existing database keeps its permissions.
func createOwnerOnlyDatabase(path string) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return file.Close()
}

func validateStorePathComponent(name, value string) error {
	if value == "" || value == "." || value == ".." || filepath.IsAbs(value) ||
		filepath.Base(value) != value || strings.ContainsAny(value, `/\\`) {
		return fmt.Errorf("invalid %s for media store path", name)
	}
	return nil
}

func pathWithin(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func mediaDownloadStorePaths(chatJID, mediaType, messageID string, timestamp time.Time) (string, string, string, error) {
	chatComponent := strings.ReplaceAll(chatJID, ":", "_")
	if err := validateStorePathComponent("chat JID", chatComponent); err != nil {
		return "", "", "", err
	}
	if err := validateStorePathComponent("message ID", messageID); err != nil {
		return "", "", "", err
	}
	if err := validateStorePathComponent("media type", mediaType); err != nil {
		return "", "", "", err
	}
	// Recheck locality at the filesystem boundary. The checks above enforce the
	// stricter single-component contract, while IsLocal also rejects paths that
	// would escape a relative store path after cleaning.
	if !filepath.IsLocal(chatComponent) {
		return "", "", "", fmt.Errorf("invalid chat JID for media store path")
	}
	if !filepath.IsLocal(messageID) {
		return "", "", "", fmt.Errorf("invalid message ID for media store path")
	}
	if !filepath.IsLocal(mediaType) {
		return "", "", "", fmt.Errorf("invalid media type for media store path")
	}

	var ext string
	switch mediaType {
	case "image":
		ext = ".jpg"
	case "video":
		ext = ".mp4"
	case "audio":
		ext = ".ogg"
	case "sticker":
		ext = ".webp"
	}
	filename := fmt.Sprintf("%s_%s_%s%s", mediaType, timestamp.Format("20060102_150405"), messageID, ext)

	storeRoot, err := filepath.Abs("store")
	if err != nil {
		return "", "", "", fmt.Errorf("resolve media store path: %w", err)
	}
	chatDir := filepath.Join(storeRoot, chatComponent)
	localPath := filepath.Join(chatDir, filename)
	if !pathWithin(storeRoot, chatDir) || !pathWithin(storeRoot, localPath) {
		return "", "", "", errors.New("media store path escapes store directory")
	}

	return chatDir, localPath, filename, nil
}

// Initialize message store
func NewMessageStore() (*MessageStore, error) {
	// Create directory for database if it doesn't exist. Owner-only (0700):
	// this holds session keys and full message history, so it shouldn't be
	// group/other readable.
	if err := ensureOwnerOnlyDirectory("store"); err != nil {
		return nil, fmt.Errorf("failed to create store directory: %v", err)
	}

	if err := createOwnerOnlyDatabase("store/messages.db"); err != nil {
		return nil, fmt.Errorf("failed to create message database: %v", err)
	}

	// Open SQLite database for messages
	db, err := sql.Open("sqlite3", "file:store/messages.db?_foreign_keys=on")
	if err != nil {
		return nil, fmt.Errorf("failed to open message database: %v", err)
	}

	// Create tables if they don't exist
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS chats (
			jid TEXT PRIMARY KEY,
			name TEXT,
			last_message_time TIMESTAMP,
			ephemeral_expiration INTEGER NOT NULL DEFAULT 0,
			ephemeral_setting_timestamp INTEGER NOT NULL DEFAULT 0
		);
		
		CREATE TABLE IF NOT EXISTS messages (
			id TEXT,
			chat_jid TEXT,
			sender TEXT,
			content TEXT,
			timestamp TIMESTAMP,
			is_from_me BOOLEAN,
			media_type TEXT,
			filename TEXT,
			url TEXT,
			media_key BLOB,
			file_sha256 BLOB,
			file_enc_sha256 BLOB,
			file_length INTEGER,
			deleted_at TIMESTAMP,
			PRIMARY KEY (id, chat_jid),
			FOREIGN KEY (chat_jid) REFERENCES chats(jid)
		);

		CREATE TABLE IF NOT EXISTS calls (
			call_id TEXT,
			chat_jid TEXT,
			from_jid TEXT,
			timestamp TIMESTAMP,
			is_from_me BOOLEAN,
			call_type TEXT,
			is_group BOOLEAN,
			result TEXT,
			duration_sec INTEGER,
			ended_at TIMESTAMP,
			reason TEXT,
			PRIMARY KEY (call_id, chat_jid)
		);

		CREATE INDEX IF NOT EXISTS idx_calls_chat ON calls(chat_jid);
		CREATE INDEX IF NOT EXISTS idx_calls_timestamp ON calls(timestamp);
		CREATE INDEX IF NOT EXISTS idx_messages_chat_jid ON messages(chat_jid);
	`)
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("failed to create tables: %v", err)
	}

	// Open whatsmeow's database read-only for contact name resolution fallback.
	// Missing DBs are expected on first run and should not create a new file.
	waDB, err := openWhatsmeowContactsDB(whatsmeowDBPath)
	if err != nil {
		fmt.Printf("Warning: could not open whatsmeow database for contact resolution: %v\n", err)
	}

	if err := ensureMessageStoreSchema(db); err != nil {
		_ = db.Close()
		if waDB != nil {
			_ = waDB.Close()
		}
		return nil, err
	}

	return &MessageStore{db: db, waDB: waDB}, nil
}

func openWhatsmeowContactsDB(path string) (*sql.DB, error) {
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	db, err := sql.Open("sqlite3", fmt.Sprintf("file:%s?mode=ro", path))
	if err != nil {
		return nil, err
	}
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func ensureMessageStoreSchema(db *sql.DB) error {
	if err := ensureColumn(db, "chats", "ephemeral_expiration", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return fmt.Errorf("failed to ensure chats.ephemeral_expiration column: %w", err)
	}
	if err := ensureColumn(db, "chats", "ephemeral_setting_timestamp", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return fmt.Errorf("failed to ensure chats.ephemeral_setting_timestamp column: %w", err)
	}
	if err := ensureColumn(db, "chats", "last_read_time", "TIMESTAMP"); err != nil {
		return fmt.Errorf("failed to ensure chats.last_read_time column: %w", err)
	}
	if err := ensureColumn(db, "messages", "deleted_at", "TIMESTAMP"); err != nil {
		return fmt.Errorf("failed to ensure messages.deleted_at column: %w", err)
	}
	if err := ensureColumn(db, "messages", "quoted_message_id", "TEXT"); err != nil {
		return fmt.Errorf("failed to ensure messages.quoted_message_id column: %w", err)
	}
	if err := ensureColumn(db, "messages", "sticker_audio", "BLOB"); err != nil {
		return fmt.Errorf("failed to ensure messages.sticker_audio column: %w", err)
	}
	return nil
}

func ensureColumn(db *sql.DB, tableName, columnName, columnSpec string) error {
	rows, err := db.Query(fmt.Sprintf("PRAGMA table_info(%s)", tableName))
	if err != nil {
		return err
	}

	exists := false
	for rows.Next() {
		var cid int
		var name string
		var colType string
		var notNull int
		var dfltValue sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &pk); err != nil {
			_ = rows.Close()
			return err
		}
		if name == columnName {
			exists = true
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	// Close before ALTER: SQLite holds a read lock while rows are open,
	// which would make the schema change fail with "database is locked".
	if err := rows.Close(); err != nil {
		return err
	}
	if exists {
		return nil
	}

	_, err = db.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", tableName, columnName, columnSpec))
	return err
}

// MigrateLegacyLIDChatsToPhoneJIDs rewrites message/chat rows stored under
// legacy @lid chat JIDs into phone-based @s.whatsapp.net chat JIDs using the
// whatsmeow LID map in whatsapp.db.
func (store *MessageStore) MigrateLegacyLIDChatsToPhoneJIDs(whatsappDBPath string, logger waLog.Logger) error {
	if _, err := os.Stat(whatsappDBPath); err != nil {
		if os.IsNotExist(err) {
			logger.Infof("Skipping LID chat migration: %s not found", whatsappDBPath)
			return nil
		}
		return fmt.Errorf("failed to stat WhatsApp DB %s: %w", whatsappDBPath, err)
	}

	tx, err := store.db.Begin()
	if err != nil {
		return fmt.Errorf("failed to start LID chat migration transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	alias := fmt.Sprintf("wa_mig_%d", time.Now().UnixNano())
	escapedPath := strings.ReplaceAll(whatsappDBPath, "'", "''")
	if _, err := tx.Exec(fmt.Sprintf("ATTACH DATABASE '%s' AS %s;", escapedPath, alias)); err != nil {
		return fmt.Errorf("failed to attach WhatsApp DB for LID chat migration: %w", err)
	}

	var lidMapTableExists int
	if err := tx.QueryRow(fmt.Sprintf(
		"SELECT COUNT(1) FROM %s.sqlite_master WHERE type='table' AND name='whatsmeow_lid_map';",
		alias,
	)).Scan(&lidMapTableExists); err != nil {
		return fmt.Errorf("failed to inspect WhatsApp DB schema for LID migration: %w", err)
	}
	if lidMapTableExists == 0 {
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("failed to commit no-op LID chat migration: %w", err)
		}
		logger.Infof("Skipping LID chat migration: whatsmeow_lid_map table not found")
		return nil
	}

	if _, err := tx.Exec(fmt.Sprintf(`
		CREATE TEMP TABLE tmp_lid_to_phone AS
		SELECT DISTINCT
			lm.lid || '@lid' AS lid_jid,
			lm.pn || '@s.whatsapp.net' AS phone_jid
		FROM %s.whatsmeow_lid_map lm
		WHERE lm.lid != '' AND lm.pn != ''
		  AND (
		  	EXISTS (SELECT 1 FROM chats c WHERE c.jid = lm.lid || '@lid')
		  	OR EXISTS (SELECT 1 FROM messages m WHERE m.chat_jid = lm.lid || '@lid')
		  );
	`, alias)); err != nil {
		return fmt.Errorf("failed to build temporary LID mapping table: %w", err)
	}

	var mappedChats int
	if err := tx.QueryRow("SELECT COUNT(*) FROM tmp_lid_to_phone;").Scan(&mappedChats); err != nil {
		return fmt.Errorf("failed to count mapped LID chats: %w", err)
	}

	if mappedChats == 0 {
		if _, err := tx.Exec("DROP TABLE IF EXISTS tmp_lid_to_phone;"); err != nil {
			return fmt.Errorf("failed to clean temporary LID mapping table: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("failed to commit no-op LID chat migration: %w", err)
		}
		logger.Infof("LID chat migration: nothing to migrate")
		return nil
	}

	if _, err := tx.Exec(`
		CREATE TEMP TABLE tmp_lid_chat_candidates AS
		SELECT
			m.phone_jid AS phone_jid,
			m.lid_jid AS lid_jid,
			NULLIF(TRIM(c.name), '') AS source_name,
			COALESCE(
				c.last_message_time,
				(
					SELECT MAX(msg.timestamp)
					FROM messages msg
					WHERE msg.chat_jid = m.lid_jid
				)
			) AS source_last_message_time,
			c.last_read_time AS source_last_read_time
		FROM tmp_lid_to_phone m
		LEFT JOIN chats c ON c.jid = m.lid_jid;
	`); err != nil {
		return fmt.Errorf("failed to build temporary chat candidate table: %w", err)
	}

	if _, err := tx.Exec(`
		CREATE TEMP TABLE tmp_lid_chat_meta AS
		SELECT
			c.phone_jid AS phone_jid,
			COALESCE(
				(
					SELECT c2.source_name
					FROM tmp_lid_chat_candidates c2
					WHERE c2.phone_jid = c.phone_jid
						AND c2.source_name IS NOT NULL
					ORDER BY
						CASE WHEN c2.source_last_message_time IS NULL THEN 1 ELSE 0 END,
						c2.source_last_message_time DESC,
						c2.lid_jid ASC
					LIMIT 1
				),
				substr(c.phone_jid, 1, instr(c.phone_jid, '@') - 1)
			) AS source_name,
			MAX(c.source_last_message_time) AS source_last_message_time,
			MAX(c.source_last_read_time) AS source_last_read_time
		FROM tmp_lid_chat_candidates c
		GROUP BY c.phone_jid;
	`); err != nil {
		return fmt.Errorf("failed to build temporary chat metadata table: %w", err)
	}

	if _, err := tx.Exec(`
		INSERT OR IGNORE INTO chats (jid, name, last_message_time, last_read_time)
		SELECT phone_jid, source_name, source_last_message_time, source_last_read_time
		FROM tmp_lid_chat_meta;
	`); err != nil {
		return fmt.Errorf("failed to upsert destination chat rows: %w", err)
	}

	if _, err := tx.Exec(`
		UPDATE chats
		SET
			name = CASE
				WHEN (name IS NULL OR TRIM(name) = '') THEN (
					SELECT m.source_name
					FROM tmp_lid_chat_meta m
					WHERE m.phone_jid = chats.jid
				)
				ELSE name
			END,
			last_message_time = CASE
				WHEN (
					SELECT m.source_last_message_time
					FROM tmp_lid_chat_meta m
					WHERE m.phone_jid = chats.jid
				) IS NULL THEN last_message_time
				WHEN last_message_time IS NULL THEN (
					SELECT m.source_last_message_time
					FROM tmp_lid_chat_meta m
					WHERE m.phone_jid = chats.jid
				)
				WHEN (
					SELECT m.source_last_message_time
					FROM tmp_lid_chat_meta m
					WHERE m.phone_jid = chats.jid
				) > last_message_time THEN (
					SELECT m.source_last_message_time
					FROM tmp_lid_chat_meta m
					WHERE m.phone_jid = chats.jid
				)
				ELSE last_message_time
			END,
			last_read_time = CASE
				WHEN (
					SELECT m.source_last_read_time
					FROM tmp_lid_chat_meta m
					WHERE m.phone_jid = chats.jid
				) IS NULL THEN last_read_time
				WHEN last_read_time IS NULL THEN (
					SELECT m.source_last_read_time
					FROM tmp_lid_chat_meta m
					WHERE m.phone_jid = chats.jid
				)
				WHEN (
					SELECT m.source_last_read_time
					FROM tmp_lid_chat_meta m
					WHERE m.phone_jid = chats.jid
				) > last_read_time THEN (
					SELECT m.source_last_read_time
					FROM tmp_lid_chat_meta m
					WHERE m.phone_jid = chats.jid
				)
				ELSE last_read_time
			END
		WHERE jid IN (SELECT phone_jid FROM tmp_lid_chat_meta);
	`); err != nil {
		return fmt.Errorf("failed to merge destination chat metadata: %w", err)
	}

	insertResult, err := tx.Exec(`
		INSERT OR IGNORE INTO messages (
			id, chat_jid, sender, content, timestamp, is_from_me,
			media_type, filename, url, media_key, file_sha256, file_enc_sha256, file_length
		)
		SELECT
			msg.id,
			m.phone_jid,
			msg.sender,
			msg.content,
			msg.timestamp,
			msg.is_from_me,
			msg.media_type,
			msg.filename,
			msg.url,
			msg.media_key,
			msg.file_sha256,
			msg.file_enc_sha256,
			msg.file_length
		FROM messages msg
		JOIN tmp_lid_to_phone m ON m.lid_jid = msg.chat_jid;
	`)
	if err != nil {
		return fmt.Errorf("failed to copy legacy LID messages into phone chats: %w", err)
	}

	insertedMessages, _ := insertResult.RowsAffected()

	deleteMessagesResult, err := tx.Exec(`
		DELETE FROM messages
		WHERE chat_jid IN (SELECT lid_jid FROM tmp_lid_to_phone);
	`)
	if err != nil {
		return fmt.Errorf("failed to delete migrated LID messages: %w", err)
	}
	deletedMessages, _ := deleteMessagesResult.RowsAffected()

	deleteChatsResult, err := tx.Exec(`
		DELETE FROM chats
		WHERE jid IN (SELECT lid_jid FROM tmp_lid_to_phone);
	`)
	if err != nil {
		return fmt.Errorf("failed to delete migrated LID chats: %w", err)
	}
	deletedChats, _ := deleteChatsResult.RowsAffected()

	if _, err := tx.Exec("DROP TABLE IF EXISTS tmp_lid_to_phone;"); err != nil {
		return fmt.Errorf("failed to clean temporary LID mapping table: %w", err)
	}
	if _, err := tx.Exec("DROP TABLE IF EXISTS tmp_lid_chat_meta;"); err != nil {
		return fmt.Errorf("failed to clean temporary chat metadata table: %w", err)
	}
	if _, err := tx.Exec("DROP TABLE IF EXISTS tmp_lid_chat_candidates;"); err != nil {
		return fmt.Errorf("failed to clean temporary chat candidate table: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit LID chat migration: %w", err)
	}

	logger.Infof(
		"LID chat migration complete: mapped_chats=%d inserted_messages=%d deleted_lid_messages=%d deleted_lid_chats=%d",
		mappedChats,
		insertedMessages,
		deletedMessages,
		deletedChats,
	)
	return nil
}

// MigrateLegacyLIDSendersToPhones rewrites the `sender` column for any
// message whose stored value is a LID user-part for which whatsmeow has a
// known phone-number mapping. This is the row-level analogue of the
// chat-JID migration above and is required because earlier builds resolved
// the chat JID but stored the raw LID user-part as the sender, leaving
// the database internally inconsistent (chat = phone, sender = LID).
//
// The migration is idempotent: a second run finds no remaining LID-shaped
// senders to rewrite. It is safe to run on every startup.
func (store *MessageStore) MigrateLegacyLIDSendersToPhones(whatsappDBPath string, logger waLog.Logger) error {
	if _, err := os.Stat(whatsappDBPath); err != nil {
		if os.IsNotExist(err) {
			logger.Infof("Skipping LID sender migration: %s not found", whatsappDBPath)
			return nil
		}
		return fmt.Errorf("failed to stat WhatsApp DB %s: %w", whatsappDBPath, err)
	}

	tx, err := store.db.Begin()
	if err != nil {
		return fmt.Errorf("failed to start LID sender migration transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	alias := fmt.Sprintf("wa_sender_mig_%d", time.Now().UnixNano())
	escapedPath := strings.ReplaceAll(whatsappDBPath, "'", "''")
	if _, err := tx.Exec(fmt.Sprintf("ATTACH DATABASE '%s' AS %s;", escapedPath, alias)); err != nil {
		return fmt.Errorf("failed to attach WhatsApp DB for LID sender migration: %w", err)
	}

	var lidMapTableExists int
	if err := tx.QueryRow(fmt.Sprintf(
		"SELECT COUNT(1) FROM %s.sqlite_master WHERE type='table' AND name='whatsmeow_lid_map';",
		alias,
	)).Scan(&lidMapTableExists); err != nil {
		return fmt.Errorf("failed to inspect WhatsApp DB schema for LID sender migration: %w", err)
	}
	if lidMapTableExists == 0 {
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("failed to commit no-op LID sender migration: %w", err)
		}
		logger.Infof("Skipping LID sender migration: whatsmeow_lid_map table not found")
		return nil
	}

	// The sender column stores just the user-part (no @server suffix), so we
	// match directly against whatsmeow_lid_map.lid. We pre-build a temp table
	// scoped to senders that actually appear in our messages, both to avoid
	// scanning the full LID map per row and to give us an accurate row count.
	if _, err := tx.Exec(fmt.Sprintf(`
		CREATE TEMP TABLE tmp_lid_sender_map AS
		SELECT DISTINCT lm.lid AS lid_user, lm.pn AS phone_user
		FROM %s.whatsmeow_lid_map lm
		WHERE lm.lid != '' AND lm.pn != ''
		  AND EXISTS (SELECT 1 FROM messages m WHERE m.sender = lm.lid);
	`, alias)); err != nil {
		return fmt.Errorf("failed to build temporary LID sender mapping table: %w", err)
	}

	var mappedSenders int
	if err := tx.QueryRow("SELECT COUNT(*) FROM tmp_lid_sender_map;").Scan(&mappedSenders); err != nil {
		return fmt.Errorf("failed to count mapped LID senders: %w", err)
	}

	if mappedSenders == 0 {
		if _, err := tx.Exec("DROP TABLE IF EXISTS tmp_lid_sender_map;"); err != nil {
			return fmt.Errorf("failed to clean temporary LID sender mapping table: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("failed to commit no-op LID sender migration: %w", err)
		}
		logger.Infof("LID sender migration: nothing to migrate")
		return nil
	}

	updateResult, err := tx.Exec(`
		UPDATE messages
		SET sender = (
			SELECT phone_user FROM tmp_lid_sender_map WHERE lid_user = messages.sender
		)
		WHERE sender IN (SELECT lid_user FROM tmp_lid_sender_map);
	`)
	if err != nil {
		return fmt.Errorf("failed to rewrite legacy LID senders: %w", err)
	}
	updatedRows, _ := updateResult.RowsAffected()

	if _, err := tx.Exec("DROP TABLE IF EXISTS tmp_lid_sender_map;"); err != nil {
		return fmt.Errorf("failed to clean temporary LID sender mapping table: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit LID sender migration: %w", err)
	}

	logger.Infof(
		"LID sender migration complete: mapped_senders=%d updated_messages=%d",
		mappedSenders,
		updatedRows,
	)
	return nil
}

// Close the database connections
func (store *MessageStore) Close() error {
	var waErr error
	if store.waDB != nil {
		waErr = store.waDB.Close()
	}
	if err := store.db.Close(); err != nil {
		return err
	}
	return waErr
}

// Store a chat in the database. An empty `name` preserves any existing
// resolved contact/group name on the row — outbound-message persistence
// doesn't have a friendly name available at send time and must not clobber
// names set by inbound handling or history sync. last_message_time is
// merged monotonically so out-of-order delivery (history sync, backfill)
// can't move it backwards.
func (store *MessageStore) StoreChat(jid, name string, lastMessageTime time.Time) error {
	_, err := store.db.Exec(
		`INSERT INTO chats (jid, name, last_message_time)
		VALUES (?, ?, ?)
		ON CONFLICT(jid) DO UPDATE SET
			name = CASE WHEN excluded.name = '' THEN chats.name ELSE excluded.name END,
			last_message_time = CASE
				WHEN chats.last_message_time IS NULL THEN excluded.last_message_time
				WHEN excluded.last_message_time IS NULL THEN chats.last_message_time
				WHEN excluded.last_message_time > chats.last_message_time THEN excluded.last_message_time
				ELSE chats.last_message_time
			END`,
		jid, name, lastMessageTime,
	)
	return err
}

// StoreChatName refreshes a chat's display name without touching
// last_message_time. Events that are not content messages (reactions,
// protocol messages, polls, contact cards) go through here: they may keep
// the name fresh and must guarantee the chats row exists for the messages
// foreign key, but they must not reorder the chat in list_chats or make it
// look unread — WhatsApp itself neither bumps nor badges a chat for them.
// A new row gets a NULL last_message_time, the same shape MarkChatRead and
// UpdateChatEphemeralSettings already produce.
func (store *MessageStore) StoreChatName(jid, name string) error {
	_, err := store.db.Exec(
		`INSERT INTO chats (jid, name)
		VALUES (?, ?)
		ON CONFLICT(jid) DO UPDATE SET
			name = CASE WHEN excluded.name = '' THEN chats.name ELSE excluded.name END`,
		jid, name,
	)
	return err
}

// UpdateChatEphemeralSettings records the chat's disappearing-message timer.
// Writes are gated on settingTimestamp so that low-information events don't
// clobber authoritative ones:
//
//   - settingTimestamp == 0: skip entirely. Sparse history-sync chunks and
//     plain (non-ephemeral) messages deliver records with no ephemeral fields,
//     and we must not interpret that absence as "the user turned it off".
//   - settingTimestamp older than the stored one: skip. Out-of-order delivery
//     (replays, late history-sync chunks, old messages flowing in) would
//     otherwise downgrade newer state to older state.
func (store *MessageStore) UpdateChatEphemeralSettings(jid string, expiration uint32, settingTimestamp int64) error {
	if settingTimestamp == 0 {
		return nil
	}
	// INSERT only the ephemeral columns; leave name/last_message_time NULL
	// so a `GroupInfo` event firing before any StoreChat call doesn't
	// fabricate placeholder metadata (raw JID as name, year-0001 timestamp)
	// that would leak into list_chats output.
	_, err := store.db.Exec(
		`INSERT INTO chats (jid, ephemeral_expiration, ephemeral_setting_timestamp)
		VALUES (?, ?, ?)
		ON CONFLICT(jid) DO UPDATE SET
			ephemeral_expiration = excluded.ephemeral_expiration,
			ephemeral_setting_timestamp = excluded.ephemeral_setting_timestamp
		WHERE excluded.ephemeral_setting_timestamp >= chats.ephemeral_setting_timestamp`,
		jid, expiration, settingTimestamp,
	)
	return err
}

// MarkChatRead records that we read the chat up to readAt. The marker merges
// monotonically — out-of-order receipts and history-sync backfill can never
// move it backwards and un-read a chat. Like UpdateChatEphemeralSettings it
// inserts only its own column, leaving name/last_message_time NULL so a receipt
// arriving before any StoreChat call doesn't fabricate placeholder metadata.
func (store *MessageStore) MarkChatRead(jid string, readAt time.Time) error {
	_, err := store.db.Exec(
		`INSERT INTO chats (jid, last_read_time)
		VALUES (?, ?)
		ON CONFLICT(jid) DO UPDATE SET
			last_read_time = CASE
				WHEN chats.last_read_time IS NULL THEN excluded.last_read_time
				WHEN excluded.last_read_time IS NULL THEN chats.last_read_time
				WHEN excluded.last_read_time > chats.last_read_time THEN excluded.last_read_time
				ELSE chats.last_read_time
			END`,
		jid, readAt,
	)
	return err
}

func (store *MessageStore) GetChatEphemeralSettings(jid string) (ChatEphemeralSettings, error) {
	var settings ChatEphemeralSettings
	err := store.db.QueryRow(
		"SELECT ephemeral_expiration, ephemeral_setting_timestamp FROM chats WHERE jid = ?",
		jid,
	).Scan(&settings.Expiration, &settings.SettingTimestamp)
	if err != nil {
		return ChatEphemeralSettings{}, err
	}
	return settings, nil
}

// GetMessageIsFromMe resolves the origin of a stored message for a quoted
// reply. The boolean pointer distinguishes a known false value from a quote
// that is absent from the local store.
func (store *MessageStore) GetMessageIsFromMe(id, chatJID string) (*bool, error) {
	var isFromMe bool
	err := store.db.QueryRow(
		"SELECT is_from_me FROM messages WHERE id = ? AND chat_jid = ?",
		id, chatJID,
	).Scan(&isFromMe)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &isFromMe, nil
}

// bareSenderUser normalizes a phone/LID or full JID to the bare user part
// stored in messages.sender.
func bareSenderUser(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '@'); i >= 0 {
		return s[:i]
	}
	return s
}

// ValidateInboundMarkRead checks that every message ID exists in chatJID, is
// inbound, and belongs to the expected sender before we send a read receipt.
// senderHint may be bare or a full JID; when empty (DM), the chat user is used.
func (store *MessageStore) ValidateInboundMarkRead(chatJID, senderHint string, ids []string) error {
	expected := bareSenderUser(senderHint)
	if expected == "" {
		if jid, err := types.ParseJID(chatJID); err == nil {
			expected = jid.User
		}
	}
	if expected == "" {
		return fmt.Errorf("could not determine expected sender for chat %q", chatJID)
	}

	for _, id := range ids {
		var sender string
		var isFromMe bool
		err := store.db.QueryRow(
			`SELECT sender, is_from_me FROM messages WHERE id = ? AND chat_jid = ?`,
			id, chatJID,
		).Scan(&sender, &isFromMe)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("message %q not found in chat %q", id, chatJID)
		}
		if err != nil {
			return err
		}
		if isFromMe {
			return fmt.Errorf("message %q is outbound; only inbound messages can be marked read", id)
		}
		if bareSenderUser(sender) != expected {
			return fmt.Errorf("message %q sender %q does not match %q", id, sender, expected)
		}
	}
	return nil
}

// MaxMessageTimestamp returns the latest stored timestamp among the given
// message IDs in chatJID. ok is false when none of the IDs are present.
func (store *MessageStore) MaxMessageTimestamp(chatJID string, ids []string) (time.Time, bool, error) {
	if len(ids) == 0 {
		return time.Time{}, false, nil
	}
	placeholders := make([]string, len(ids))
	args := make([]any, 0, 1+len(ids))
	args = append(args, chatJID)
	for i, id := range ids {
		placeholders[i] = "?"
		args = append(args, id)
	}
	var raw any
	err := store.db.QueryRow(
		`SELECT MAX(timestamp) FROM messages WHERE chat_jid = ? AND id IN (`+strings.Join(placeholders, ",")+`)`,
		args...,
	).Scan(&raw)
	if err != nil {
		return time.Time{}, false, err
	}
	if raw == nil {
		return time.Time{}, false, nil
	}
	ts := anchorTime(raw)
	if ts.IsZero() {
		return time.Time{}, false, fmt.Errorf("unparseable message timestamp %v", raw)
	}
	return ts, true, nil
}

// Store a message in the database
func (store *MessageStore) StoreMessage(id, chatJID, sender, content string, timestamp time.Time, isFromMe bool,
	mediaType, filename, url string, mediaKey, fileSHA256, fileEncSHA256 []byte, fileLength uint64,
	quotedMessageId string) error {
	// Only store if there's actual content or media
	if content == "" && mediaType == "" {
		return nil
	}

	// Store empty quoted_message_id as SQL NULL so the column is null for
	// plain messages (no ContextInfo). This makes the ON CONFLICT merge
	// straightforward: COALESCE prefers the new non-null value over a
	// kept null, and ignores an incoming null so it cannot clobber a
	// previously-stored ID.
	var qmid interface{}
	if quotedMessageId != "" {
		qmid = quotedMessageId
	}

	// Keep the URL, key, hashes and length together. Mixing fields from two
	// deliveries can make the file impossible to download. Pick the stored
	// set only when a replay is incomplete, atomically with the other updates.
	incomplete := !hasCompleteMediaInfo(url, mediaKey, fileSHA256, fileEncSHA256, fileLength)
	_, err := store.db.Exec(
		`INSERT INTO messages
		(id, chat_jid, sender, content, timestamp, is_from_me, media_type, filename, url, media_key, file_sha256, file_enc_sha256, file_length, quoted_message_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id, chat_jid) DO UPDATE SET
			sender = excluded.sender,
			content = CASE
				WHEN excluded.media_type = 'audio' AND excluded.content = ''
					AND messages.media_type = 'audio' AND messages.content LIKE '[transcript (%'
				THEN messages.content
				ELSE excluded.content
			END,
			timestamp = excluded.timestamp,
			is_from_me = excluded.is_from_me,
			(media_type, filename, url, media_key, file_sha256, file_enc_sha256, file_length) = (
				SELECT messages.media_type, messages.filename, messages.url, messages.media_key,
					messages.file_sha256, messages.file_enc_sha256, messages.file_length
				WHERE ? AND messages.media_type != '' AND messages.url != ''
					AND length(messages.media_key) > 0 AND length(messages.file_sha256) > 0
					AND length(messages.file_enc_sha256) > 0 AND messages.file_length > 0
				UNION ALL
				SELECT excluded.media_type, excluded.filename, excluded.url, excluded.media_key,
					excluded.file_sha256, excluded.file_enc_sha256, excluded.file_length
				LIMIT 1
			),
			quoted_message_id = COALESCE(excluded.quoted_message_id, messages.quoted_message_id)`,
		id, chatJID, sender, content, timestamp, isFromMe, mediaType, filename, url, mediaKey, fileSHA256, fileEncSHA256, fileLength, qmid, incomplete,
	)
	return err
}

func stickerAudioBytes(msg *waProto.Message) []byte {
	audio := unwrapMessageContent(msg).GetStickerMessage().GetAudioMessage()
	if audio == nil {
		return nil
	}
	data, err := proto.Marshal(audio)
	if err != nil {
		return nil
	}
	return data
}

func (store *MessageStore) StoreStickerAudio(id, chatJID string, audio []byte) error {
	_, err := store.db.Exec("UPDATE messages SET sticker_audio = ? WHERE id = ? AND chat_jid = ?", audio, id, chatJID)
	return err
}

func (store *MessageStore) LoadStickerAudio(id, chatJID string) (*waProto.AudioMessage, error) {
	var data []byte
	if err := store.db.QueryRow("SELECT sticker_audio FROM messages WHERE id = ? AND chat_jid = ?", id, chatJID).Scan(&data); err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, nil
	}
	audio := &waProto.AudioMessage{}
	if err := proto.Unmarshal(data, audio); err != nil {
		return nil, err
	}
	return audio, nil
}

// MarkMessageDeleted records a "delete for everyone" event by stamping
// deleted_at on the target row. Content is preserved on purpose — the
// local DB is an archive, and the value is in knowing the message was
// retracted, not in erasing what was said.
//
// First-revoke-wins: once deleted_at is set, a later REVOKE does not
// overwrite it. Calling this for a message that does not exist (e.g.
// the bridge missed the original) is a silent no-op, not an error.
func (store *MessageStore) MarkMessageDeleted(messageID, chatJID string, deletedAt time.Time) error {
	_, err := store.db.Exec(
		`UPDATE messages SET deleted_at = ?
		 WHERE id = ? AND chat_jid = ? AND deleted_at IS NULL`,
		deletedAt, messageID, chatJID,
	)
	return err
}

// Get messages from a chat
func (store *MessageStore) GetMessages(chatJID string, limit int) ([]Message, error) {
	rows, err := store.db.Query(
		"SELECT sender, content, timestamp, is_from_me, media_type, filename FROM messages WHERE chat_jid = ? ORDER BY timestamp DESC LIMIT ?",
		chatJID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var messages []Message
	for rows.Next() {
		var msg Message
		var timestamp time.Time
		err := rows.Scan(&msg.Sender, &msg.Content, &timestamp, &msg.IsFromMe, &msg.MediaType, &msg.Filename)
		if err != nil {
			return nil, err
		}
		msg.Time = timestamp
		messages = append(messages, msg)
	}

	return messages, nil
}

// Call storage methods.
//
// WhatsApp calls arrive as a sequence of events: Offer/OfferNotice → Accept →
// Terminate (or Reject → Terminate). We model each call as a single row keyed
// by (call_id, chat_jid), upserted as events arrive. The `result` column
// tracks the call's final state as the event sequence plays out.
//
// State machine:
//   Offer/OfferNotice → result = "in_progress"
//   Accept            → result = "answered"
//   Reject            → result = "rejected"
//   Terminate         → if result == "in_progress" → "missed"
//                       if result == "answered"    → "ended"
//                       otherwise preserve existing (rejected stays rejected)

// StoreCallOffer inserts a new call row when an offer event arrives. Uses
// INSERT OR IGNORE so duplicate offer events (rare but possible) don't clobber
// a call already in a later lifecycle state.
func (store *MessageStore) StoreCallOffer(callID, chatJID, fromJID string, timestamp time.Time, isFromMe bool, callType string, isGroup bool) error {
	_, err := store.db.Exec(
		`INSERT OR IGNORE INTO calls
		 (call_id, chat_jid, from_jid, timestamp, is_from_me, call_type, is_group, result)
		 VALUES (?, ?, ?, ?, ?, ?, ?, 'in_progress')`,
		callID, chatJID, fromJID, timestamp, isFromMe, callType, isGroup,
	)
	return err
}

// MarkCallAnswered records that the offer was accepted.
func (store *MessageStore) MarkCallAnswered(callID, chatJID string) error {
	_, err := store.db.Exec(
		`UPDATE calls SET result = 'answered'
		 WHERE call_id = ? AND chat_jid = ? AND result = 'in_progress'`,
		callID, chatJID,
	)
	return err
}

// MarkCallRejected records that the call was explicitly rejected.
func (store *MessageStore) MarkCallRejected(callID, chatJID string) error {
	_, err := store.db.Exec(
		`UPDATE calls SET result = 'rejected'
		 WHERE call_id = ? AND chat_jid = ? AND result = 'in_progress'`,
		callID, chatJID,
	)
	return err
}

// MarkCallTerminated records the end of a call, computing duration from the
// offer timestamp. Infers final result when the call was still in_progress
// (meaning no accept was seen → the call was missed).
func (store *MessageStore) MarkCallTerminated(callID, chatJID, reason string, endedAt time.Time) error {
	// ROUND before CAST: julianday() arithmetic produces a float and CAST truncates
	// toward zero, so a 90-second call would otherwise record as 89.
	_, err := store.db.Exec(
		`UPDATE calls SET
			ended_at = ?,
			duration_sec = CAST(ROUND((julianday(?) - julianday(timestamp)) * 86400) AS INTEGER),
			reason = ?,
			result = CASE result
				WHEN 'in_progress' THEN 'missed'
				WHEN 'answered'    THEN 'ended'
				ELSE result
			END
		 WHERE call_id = ? AND chat_jid = ?`,
		endedAt, endedAt, reason, callID, chatJID,
	)
	return err
}

// Get all chats
func (store *MessageStore) GetChats() (map[string]time.Time, error) {
	rows, err := store.db.Query("SELECT jid, last_message_time FROM chats ORDER BY last_message_time DESC")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	chats := make(map[string]time.Time)
	for rows.Next() {
		var jid string
		// last_message_time can be NULL — UpdateChatEphemeralSettings can
		// create a chat row from a GroupInfo / ephemeral-setting event
		// before any message has landed for that chat.
		var lastMessageTime sql.NullTime
		err := rows.Scan(&jid, &lastMessageTime)
		if err != nil {
			return nil, err
		}
		if lastMessageTime.Valid {
			chats[jid] = lastMessageTime.Time
		} else {
			chats[jid] = time.Time{}
		}
	}

	return chats, nil
}

// unwrapMessageContent normalizes raw history-sync envelopes using the same
// whatsmeow parser used for live events. Already-unwrapped messages are unchanged.
func unwrapMessageContent(msg *waProto.Message) *waProto.Message {
	msg = (&events.Message{RawMessage: msg}).UnwrapRaw().Message
	if inner := msg.GetAudioStickerMessage().GetMessage(); inner != nil {
		return inner
	}
	return msg
}

// Extract text content from a message.
func extractTextContent(msg *waProto.Message) string {
	msg = unwrapMessageContent(msg)
	if msg == nil {
		return ""
	}

	// Try to get text content
	if text := msg.GetConversation(); text != "" {
		return text
	} else if extendedText := msg.GetExtendedTextMessage(); extendedText != nil {
		return extendedText.GetText()
	}

	// Captions on media messages — surface them as searchable content
	// alongside the media itself. Audio messages don't carry captions.
	if img := msg.GetImageMessage(); img != nil {
		return img.GetCaption()
	}
	if vid := msg.GetVideoMessage(); vid != nil {
		return vid.GetCaption()
	}
	if doc := msg.GetDocumentMessage(); doc != nil {
		return doc.GetCaption()
	}

	// Shared contact cards (vCards) carry no URL/MediaKey — the vCard text is
	// embedded directly in the message rather than fetched from the CDN — so
	// without this branch extractMediaInfo also returns "" for them and the
	// message is silently dropped at the "no content and no media" gate in
	// handleMessage: shared contacts were vanishing entirely.
	if contact := msg.GetContactMessage(); contact != nil {
		if body := formatContactContent(contact.GetDisplayName(), contact.GetVcard()); body != "" {
			return "📇 " + body
		}
	}
	if contacts := msg.GetContactsArrayMessage(); contacts != nil {
		if list := contacts.GetContacts(); len(list) > 0 {
			names := make([]string, 0, len(list))
			for _, c := range list {
				if body := formatContactContent(c.GetDisplayName(), c.GetVcard()); body != "" {
					names = append(names, body)
				}
			}
			if len(names) > 0 {
				return fmt.Sprintf("📇 %d contacts shared: %s", len(names), strings.Join(names, "; "))
			}
		}
	}

	// WhatsApp Business templates arrive hydrated — body lives in
	// HydratedTemplate.HydratedContentText. Without this branch every
	// template-sent message (e.g. WABA Connect Hrms_* notifications)
	// returns "" and the row is silently skipped at the storage gate.
	if tpl := msg.GetTemplateMessage(); tpl != nil {
		if h := tpl.GetHydratedTemplate(); h != nil {
			if t := h.GetHydratedContentText(); t != "" {
				return t
			}
		}
	}
	if btn := msg.GetButtonsMessage(); btn != nil {
		if t := btn.GetContentText(); t != "" {
			return t
		}
		if t := btn.GetText(); t != "" {
			return t
		}
	}
	if ia := msg.GetInteractiveMessage(); ia != nil {
		if body := ia.GetBody(); body != nil {
			if t := body.GetText(); t != "" {
				return t
			}
		}
	}
	if lst := msg.GetListMessage(); lst != nil {
		if t := lst.GetDescription(); t != "" {
			return t
		}
	}
	if br := msg.GetButtonsResponseMessage(); br != nil {
		if t := br.GetSelectedDisplayText(); t != "" {
			return t
		}
	}
	if tbr := msg.GetTemplateButtonReplyMessage(); tbr != nil {
		if t := tbr.GetSelectedDisplayText(); t != "" {
			return t
		}
	}

	return ""
}

// formatContactContent renders a shared contact card as searchable text:
// the display name plus every phone number in the vCard body. All numbers are
// kept (not just the first) because the vCard is the only copy we ever get —
// there is no CDN payload to re-download later. Returns "" when there is
// nothing usable (no display name and no TEL line).
func formatContactContent(displayName, vcard string) string {
	phones := extractVCardPhones(vcard)
	if displayName == "" && len(phones) == 0 {
		return ""
	}
	if len(phones) > 0 {
		return fmt.Sprintf("%s (%s)", displayName, strings.Join(phones, ", "))
	}
	return displayName
}

// extractVCardPhones returns the values of all TEL lines in a vCard blob,
// e.g. "TEL;type=CELL;waid=6281234567890:+62 812-3456-7890" -> "+62 812-3456-7890".
// iPhone-exported vCards wrap properties in groups ("item1.TEL;...:+62 ..."),
// so the property name is compared after stripping any group prefix.
func extractVCardPhones(vcard string) []string {
	var phones []string
	// vCard continuation lines remove the newline and one leading whitespace.
	// Unfold before splitting properties so TEL values cannot be truncated.
	vcard = strings.NewReplacer("\r\n ", "", "\r\n\t", "", "\n ", "", "\n\t", "").Replace(vcard)
	for _, line := range strings.Split(vcard, "\n") {
		line = strings.TrimSpace(line)
		prop := line
		if i := strings.IndexAny(prop, ";:"); i != -1 {
			prop = prop[:i]
		}
		if dot := strings.LastIndex(prop, "."); dot != -1 {
			prop = prop[dot+1:]
		}
		if !strings.EqualFold(prop, "TEL") {
			continue
		}
		if idx := strings.LastIndex(line, ":"); idx != -1 {
			if phone := strings.TrimSpace(line[idx+1:]); phone != "" {
				phones = append(phones, phone)
			}
		}
	}
	return phones
}

// SendMessageResponse represents the response for the send message API
type SendMessageResponse struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
}

// SendMessageRequest represents the request body for the send message API
type SendMessageRequest struct {
	Recipient       string `json:"recipient"`
	Message         string `json:"message"`
	MediaPath       string `json:"media_path,omitempty"`
	QuotedMessageID string `json:"quoted_message_id,omitempty"`
	QuotedSenderJID string `json:"quoted_sender_jid,omitempty"`
	QuotedContent   string `json:"quoted_content,omitempty"`
	// Mentions lists users to @-mention (phone numbers or JIDs). The message
	// text must contain a matching "@<number>" token for each entry, or the
	// mention won't render on recipients' devices.
	Mentions []string `json:"mentions,omitempty"`
}

// MarkReadRequest is the request body for the /api/mark-read endpoint.
type MarkReadRequest struct {
	MessageIDs []string `json:"message_ids"`
	ChatJID    string   `json:"chat_jid"`
	SenderJID  string   `json:"sender_jid,omitempty"`
	Timestamp  string   `json:"timestamp,omitempty"`
}

// ReactRequest is the request body for the /api/react endpoint.
type ReactRequest struct {
	Recipient string  `json:"recipient"`  // chat JID
	MessageID string  `json:"message_id"` // ID of the message being reacted to
	FromMe    bool    `json:"from_me"`    // whether the reacted-to message was sent by us
	SenderJID string  `json:"sender_jid"` // full JID of the reacted-to message's sender
	Emoji     *string `json:"emoji"`      // reaction emoji; empty string removes the reaction
}

type SendStickerRequest struct {
	Recipient string `json:"recipient"`
	MessageID string `json:"message_id"`
	ChatJID   string `json:"chat_jid"`
}

// classifyMediaPath maps a file extension to (whatsmeow upload type, MIME
// type, persist-side category). Single source of truth for the upload path
// (which needs the whatsmeow.MediaType + MIME) and the SQLite persist path
// (which stores the short category string).
func classifyMediaPath(mediaPath string) (whatsmeow.MediaType, string, string) {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(mediaPath), "."))
	switch ext {
	case "jpg", "jpeg":
		return whatsmeow.MediaImage, "image/jpeg", "image"
	case "png":
		return whatsmeow.MediaImage, "image/png", "image"
	case "gif":
		return whatsmeow.MediaImage, "image/gif", "image"
	case "webp":
		return whatsmeow.MediaImage, "image/webp", "image"
	case "ogg":
		return whatsmeow.MediaAudio, "audio/ogg; codecs=opus", "audio"
	case "mp4":
		return whatsmeow.MediaVideo, "video/mp4", "video"
	case "avi":
		return whatsmeow.MediaVideo, "video/avi", "video"
	case "mov":
		return whatsmeow.MediaVideo, "video/quicktime", "video"
	default:
		if m := mime.TypeByExtension("." + ext); m != "" {
			return whatsmeow.MediaDocument, m, "document"
		}
		return whatsmeow.MediaDocument, "application/octet-stream", "document"
	}
}

func webpStickerInfo(data []byte) (animated bool, width, height uint32) {
	if len(data) < 30 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WEBP" || string(data[12:16]) != "VP8X" {
		return false, 0, 0
	}
	readUint24 := func(b []byte) uint32 { return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 }
	return data[20]&0x02 != 0, readUint24(data[24:27]) + 1, readUint24(data[27:30]) + 1
}

// outboundMediaRow derives the columns sendWhatsAppMessage persists for an
// outbound message: the media category (via classifyMediaPath, so it can't
// drift from the upload-side classification), the filename, and the upload
// metadata downloadMedia needs to redownload it later. Returns zero values
// for a plain text message (mediaPath == ""). Split out as its own function
// so it's unit-testable without a live whatsmeow.Client.
func outboundMediaRow(mediaPath string, upload whatsmeow.UploadResponse) (mediaType, filename, url string, mediaKey, fileSHA256, fileEncSHA256 []byte, fileLength uint64) {
	if mediaPath == "" {
		return "", "", "", nil, nil, nil, 0
	}
	_, _, mediaType = classifyMediaPath(mediaPath)
	filename = filepath.Base(mediaPath)
	return mediaType, filename, upload.URL, upload.MediaKey, upload.FileSHA256, upload.FileEncSHA256, upload.FileLength
}

func buildDisappearingMode() *waProto.DisappearingMode {
	return &waProto.DisappearingMode{
		Initiator: waProto.DisappearingMode_CHANGED_IN_CHAT.Enum(),
		Trigger:   waProto.DisappearingMode_CHAT_SETTING.Enum(),
	}
}

func mergeEphemeralContextInfo(existing *waProto.ContextInfo, settings ChatEphemeralSettings) *waProto.ContextInfo {
	if existing == nil {
		existing = &waProto.ContextInfo{}
	}
	existing.Expiration = proto.Uint32(settings.Expiration)
	existing.EphemeralSettingTimestamp = proto.Int64(settings.SettingTimestamp)
	existing.DisappearingMode = buildDisappearingMode()
	return existing
}

func applyChatEphemeralSettings(msg *waProto.Message, settings ChatEphemeralSettings) {
	if msg == nil || settings.Expiration == 0 || settings.SettingTimestamp == 0 {
		return
	}

	switch {
	case msg.ExtendedTextMessage != nil:
		msg.ExtendedTextMessage.ContextInfo = mergeEphemeralContextInfo(msg.ExtendedTextMessage.GetContextInfo(), settings)
	case msg.ImageMessage != nil:
		msg.ImageMessage.ContextInfo = mergeEphemeralContextInfo(msg.ImageMessage.GetContextInfo(), settings)
	case msg.StickerMessage != nil:
		msg.StickerMessage.ContextInfo = mergeEphemeralContextInfo(msg.StickerMessage.GetContextInfo(), settings)
	case msg.AudioMessage != nil:
		msg.AudioMessage.ContextInfo = mergeEphemeralContextInfo(msg.AudioMessage.GetContextInfo(), settings)
	case msg.VideoMessage != nil:
		msg.VideoMessage.ContextInfo = mergeEphemeralContextInfo(msg.VideoMessage.GetContextInfo(), settings)
	case msg.DocumentMessage != nil:
		msg.DocumentMessage.ContextInfo = mergeEphemeralContextInfo(msg.DocumentMessage.GetContextInfo(), settings)
	case msg.Conversation != nil:
		text := msg.GetConversation()
		msg.Conversation = nil
		msg.ExtendedTextMessage = &waProto.ExtendedTextMessage{
			Text:        proto.String(text),
			ContextInfo: mergeEphemeralContextInfo(nil, settings),
		}
	}
}

// extractChatEphemeralFromMessage reads the chat's ephemeral state off an
// inbound message's ContextInfo. Every regular message in an ephemeral chat
// stamps Expiration / EphemeralSettingTimestamp on the sub-message's
// ContextInfo, which lets the bridge backfill chats whose disappearing state
// was set before the bridge ever saw an EPHEMERAL_SETTING toggle or a
// fresh history sync. Returns the zero ChatEphemeralSettings when no
// ContextInfo is present (e.g. plain Conversation, ProtocolMessage).
func extractChatEphemeralFromMessage(msg *waProto.Message) ChatEphemeralSettings {
	if msg == nil {
		return ChatEphemeralSettings{}
	}
	var ctx *waProto.ContextInfo
	switch {
	case msg.ExtendedTextMessage != nil:
		ctx = msg.ExtendedTextMessage.GetContextInfo()
	case msg.ImageMessage != nil:
		ctx = msg.ImageMessage.GetContextInfo()
	case msg.AudioMessage != nil:
		ctx = msg.AudioMessage.GetContextInfo()
	case msg.VideoMessage != nil:
		ctx = msg.VideoMessage.GetContextInfo()
	case msg.DocumentMessage != nil:
		ctx = msg.DocumentMessage.GetContextInfo()
	case msg.StickerMessage != nil:
		ctx = msg.StickerMessage.GetContextInfo()
	case msg.ContactMessage != nil:
		ctx = msg.ContactMessage.GetContextInfo()
	case msg.ContactsArrayMessage != nil:
		ctx = msg.ContactsArrayMessage.GetContextInfo()
	}
	if ctx == nil {
		return ChatEphemeralSettings{}
	}
	return ChatEphemeralSettings{
		Expiration:       ctx.GetExpiration(),
		SettingTimestamp: ctx.GetEphemeralSettingTimestamp(),
	}
}

func updateChatEphemeralSettingsFromProtocolMessage(messageStore *MessageStore, chatJID string, msg *waProto.Message, eventTimestamp int64, logger waLog.Logger) {
	if msg == nil || msg.GetProtocolMessage() == nil {
		return
	}

	protoMsg := msg.GetProtocolMessage()
	if protoMsg.GetType() != waProto.ProtocolMessage_EPHEMERAL_SETTING {
		return
	}

	expiration := protoMsg.GetEphemeralExpiration()
	settingTimestamp := protoMsg.GetEphemeralSettingTimestamp()
	// Fall back to the carrier event's timestamp rather than time.Now() so a
	// late-arriving older event doesn't get stamped "newer than" subsequent
	// updates and then block them via the monotonic WHERE clause in
	// UpdateChatEphemeralSettings.
	if settingTimestamp == 0 {
		settingTimestamp = eventTimestamp
	}

	if err := messageStore.UpdateChatEphemeralSettings(chatJID, expiration, settingTimestamp); err != nil {
		logger.Warnf("Failed to update ephemeral settings for %s: %v", chatJID, err)
	}
}

// handleMessageRevoke records a "delete for everyone" event by stamping
// deleted_at on the target message row. The original content is kept on
// purpose so the local archive can still surface what was retracted.
//
// chatJID is the already-LID-normalised chat from the carrier event;
// using it (rather than Key.RemoteJID, which may carry the raw @lid
// form) keeps the UPDATE aligned with how StoreMessage wrote the row.
func handleMessageRevoke(messageStore *MessageStore, msg *waProto.Message, chatJID string, eventTimestamp int64, logger waLog.Logger) {
	if msg == nil || msg.GetProtocolMessage() == nil {
		return
	}
	protoMsg := msg.GetProtocolMessage()
	if protoMsg.GetType() != waProto.ProtocolMessage_REVOKE {
		return
	}
	key := protoMsg.GetKey()
	if key == nil {
		return
	}
	targetID := key.GetID()
	if targetID == "" {
		return
	}
	deletedAt := time.Unix(eventTimestamp, 0)
	if err := messageStore.MarkMessageDeleted(targetID, chatJID, deletedAt); err != nil {
		logger.Warnf("Failed to mark message %s in %s as deleted: %v", targetID, chatJID, err)
	}
}

// resolveRecipientJID parses a phone number or JID string and resolves PN -> LID
// for personal chats before sending.
func resolveRecipientJID(client *whatsmeow.Client, recipient string) (types.JID, error) {
	var recipientJID types.JID
	var err error

	if strings.Contains(recipient, "@") {
		recipientJID, err = types.ParseJID(recipient)
		if err != nil {
			return types.JID{}, fmt.Errorf("Error parsing JID: %v", err)
		}
	} else {
		recipientJID = types.JID{
			User:   recipient,
			Server: "s.whatsapp.net", // For personal chats
		}
	}

	// For personal chats, resolve phone number JID to LID (Linked Identity).
	// WhatsApp is migrating to LID-based addressing; messages sent to the
	// phone JID silently fail for migrated contacts.
	if recipientJID.Server == types.DefaultUserServer {
		ctx := context.Background()
		lid, lidErr := client.Store.LIDs.GetLIDForPN(ctx, recipientJID)
		if lidErr == nil && !lid.IsEmpty() {
			fmt.Printf("Resolved %s -> %s (LID)\n", recipientJID, lid)
			recipientJID = lid
		} else {
			// Cache miss or cache error — ask the WhatsApp server.
			if lidErr != nil {
				fmt.Printf("Warning: LID cache lookup failed for %s: %v, falling back to server\n", recipientJID, lidErr)
			}
			info, infoErr := client.GetUserInfo(ctx, []types.JID{recipientJID})
			if infoErr != nil {
				fmt.Printf("Warning: server LID lookup failed for %s: %v\n", recipientJID, infoErr)
			} else if userInfo, ok := info[recipientJID]; ok && !userInfo.LID.IsEmpty() {
				fmt.Printf("Resolved %s -> %s (LID via server)\n", recipientJID, userInfo.LID)
				recipientJID = userInfo.LID
			}
		}
	}

	return recipientJID, nil
}

// resolveMentionJIDs maps mention entries (phone numbers or JIDs) to the JID
// strings WhatsApp expects in ContextInfo.MentionedJID. Phone-number entries
// contribute both the phone JID and, when known, its LID form so the mention
// renders regardless of the group's addressing mode. An entry that does not
// parse fails the whole list, so a requested mention is never silently dropped.
func resolveMentionJIDs(client *whatsmeow.Client, mentions []string) ([]string, error) {
	var resolved []string
	for _, mention := range mentions {
		var jid types.JID
		if strings.Contains(mention, "@") {
			parsed, err := types.ParseJID(mention)
			if err != nil {
				return nil, fmt.Errorf("Error parsing mention %q: %v", mention, err)
			}
			jid = parsed
		} else {
			jid = types.JID{User: mention, Server: types.DefaultUserServer}
		}
		resolved = append(resolved, jid.String())
		if jid.Server == types.DefaultUserServer {
			if lid, err := client.Store.LIDs.GetLIDForPN(context.Background(), jid); err == nil && !lid.IsEmpty() {
				resolved = append(resolved, lid.String())
			}
		}
	}
	return resolved, nil
}

// Function to send a WhatsApp message
func sendWhatsAppMessage(client *whatsmeow.Client, messageStore *MessageStore, recipient string, message string, mediaPath string, quotedMsgID string, quotedSenderJID string, quotedContent string, mentions []string, sticker *outboundSticker) (bool, string) {
	if !client.IsConnected() {
		return false, "Not connected to WhatsApp"
	}

	mentionedJIDs, err := resolveMentionJIDs(client, mentions)
	if err != nil {
		return false, err.Error()
	}

	var settingsLookupJID types.JID

	if strings.Contains(recipient, "@") {
		settingsLookupJID, err = types.ParseJID(recipient)
		if err != nil {
			return false, fmt.Sprintf("Error parsing JID: %v", err)
		}
	} else {
		settingsLookupJID = types.JID{
			User:   recipient,
			Server: "s.whatsapp.net", // For personal chats
		}
	}

	// Capture pre-LID-resolution JID for SQLite storage.
	// handleMessage uses resolveLIDChat to map LID→phone for incoming events;
	// for outbound we keep the pre-resolution form so the chat stays unified
	// under @s.whatsapp.net (matches what list_chats / list_messages expect).
	storageJID := settingsLookupJID

	recipientJID, err := resolveRecipientJID(client, recipient)
	if err != nil {
		return false, err.Error()
	}

	msg := &waProto.Message{}

	// Populated below when mediaPath != "", then reused both to build the
	// outgoing proto and to persist media metadata further down.
	var upload whatsmeow.UploadResponse

	// Check if we have media to send
	if mediaPath != "" {
		// Read media file
		mediaData, err := os.ReadFile(mediaPath)
		if err != nil {
			return false, fmt.Sprintf("Error reading media file: %v", err)
		}

		mediaType, mimeType, _ := classifyMediaPath(mediaPath)
		if sticker != nil {
			mediaType, mimeType = whatsmeow.MediaImage, "image/webp"
		}

		// Upload media to WhatsApp servers
		upload, err = client.Upload(context.Background(), mediaData, mediaType)
		if err != nil {
			return false, fmt.Sprintf("Error uploading media: %v", err)
		}

		// Don't log the struct itself — UploadResponse carries the MediaKey
		// and a signed CDN URL with authentication query parameters.
		fmt.Printf("Media uploaded (%d bytes)\n", upload.FileLength)

		// downloadMedia reconstructs DirectPath from the stored URL instead
		// of persisting it directly (no column for it). extractDirectPathFromURL
		// keeps the URL's query string on purpose (the CDN auth tokens); strip
		// it from both sides before comparing so this only fires on an actual
		// mismatch, not the query string that's expected to differ.
		derivedPath, _, _ := strings.Cut(extractDirectPathFromURL(upload.URL), "?")
		directPath, _, _ := strings.Cut(upload.DirectPath, "?")
		if derivedPath != directPath {
			fmt.Printf("Warning: upload path does not match derived download path; redownload of this attachment may fail\n")
		}

		// Create the appropriate message type based on media type
		switch {
		case sticker != nil:
			animated, width, height := webpStickerInfo(mediaData)
			msg.StickerMessage = &waProto.StickerMessage{
				Mimetype:      proto.String(mimeType),
				URL:           &upload.URL,
				DirectPath:    &upload.DirectPath,
				MediaKey:      upload.MediaKey,
				FileEncSHA256: upload.FileEncSHA256,
				FileSHA256:    upload.FileSHA256,
				FileLength:    &upload.FileLength,
				IsAnimated:    proto.Bool(animated),
			}
			if width > 0 && height > 0 {
				msg.StickerMessage.Width = proto.Uint32(width)
				msg.StickerMessage.Height = proto.Uint32(height)
			}
			if len(sticker.audio) > 0 {
				audioUpload, err := client.Upload(context.Background(), sticker.audio, whatsmeow.MediaAudio)
				if err != nil {
					return false, fmt.Sprintf("Error uploading sticker sound: %v", err)
				}
				msg.StickerMessage.Audio = &waE2E.StickerMessage_AudioMessage{AudioMessage: stickerAudioMessage(audioUpload, sticker.audioMeta)}
			}
		case mediaType == whatsmeow.MediaImage:
			msg.ImageMessage = &waProto.ImageMessage{
				Caption:       proto.String(message),
				Mimetype:      proto.String(mimeType),
				URL:           &upload.URL,
				DirectPath:    &upload.DirectPath,
				MediaKey:      upload.MediaKey,
				FileEncSHA256: upload.FileEncSHA256,
				FileSHA256:    upload.FileSHA256,
				FileLength:    &upload.FileLength,
			}
		case mediaType == whatsmeow.MediaAudio:
			// Handle ogg audio files
			var seconds uint32 = 30 // Default fallback
			var waveform []byte = nil

			// Try to analyze the ogg file
			if strings.Contains(mimeType, "ogg") {
				analyzedSeconds, analyzedWaveform, err := analyzeOggOpus(mediaData)
				if err == nil {
					seconds = analyzedSeconds
					waveform = analyzedWaveform
				} else {
					return false, fmt.Sprintf("Failed to analyze Ogg Opus file: %v", err)
				}
			} else {
				fmt.Printf("Not an Ogg Opus file: %s\n", mimeType)
			}

			msg.AudioMessage = &waProto.AudioMessage{
				Mimetype:      proto.String(mimeType),
				URL:           &upload.URL,
				DirectPath:    &upload.DirectPath,
				MediaKey:      upload.MediaKey,
				FileEncSHA256: upload.FileEncSHA256,
				FileSHA256:    upload.FileSHA256,
				FileLength:    &upload.FileLength,
				Seconds:       proto.Uint32(seconds),
				PTT:           proto.Bool(true),
				Waveform:      waveform,
			}
		case mediaType == whatsmeow.MediaVideo:
			msg.VideoMessage = &waProto.VideoMessage{
				Caption:       proto.String(message),
				Mimetype:      proto.String(mimeType),
				URL:           &upload.URL,
				DirectPath:    &upload.DirectPath,
				MediaKey:      upload.MediaKey,
				FileEncSHA256: upload.FileEncSHA256,
				FileSHA256:    upload.FileSHA256,
				FileLength:    &upload.FileLength,
			}
		case mediaType == whatsmeow.MediaDocument:
			msg.DocumentMessage = &waProto.DocumentMessage{
				// outboundFileName, not a manual split on "/": the document
				// filename travels to the recipient, and on Windows the path
				// is already backslash-normalised, so the naive split leaks
				// the whole absolute path. See media_path.go.
				Title:         proto.String(outboundFileName(mediaPath)),
				FileName:      proto.String(outboundFileName(mediaPath)),
				Caption:       proto.String(message),
				Mimetype:      proto.String(mimeType),
				URL:           &upload.URL,
				DirectPath:    &upload.DirectPath,
				MediaKey:      upload.MediaKey,
				FileEncSHA256: upload.FileEncSHA256,
				FileSHA256:    upload.FileSHA256,
				FileLength:    &upload.FileLength,
			}
		default:
			// Unreachable today (classifyMediaPath only returns the four
			// types above), but fail loudly rather than send an empty proto
			// while still persisting media metadata for it.
			return false, fmt.Sprintf("Unsupported media type for %s", mediaPath)
		}
	} else if quotedMsgID != "" || len(mentionedJIDs) > 0 {
		// Quoted reply and/or mentions: use ExtendedTextMessage so we can
		// attach ContextInfo. Only text quoting is supported; quoting media
		// messages is not exposed because the quoted preview on the
		// recipient's device requires the original media's key/URL, which is
		// not available to the API caller.
		ctx := &waProto.ContextInfo{}
		if quotedMsgID != "" {
			ctx.StanzaID = proto.String(quotedMsgID)
			ctx.Participant = proto.String(quotedSenderJID)
			ctx.QuotedMessage = &waProto.Message{Conversation: proto.String(quotedContent)}
		}
		ctx.MentionedJID = mentionedJIDs
		msg.ExtendedTextMessage = &waProto.ExtendedTextMessage{
			Text:        proto.String(message),
			ContextInfo: ctx,
		}
	} else {
		msg.Conversation = proto.String(message)
	}

	// Mentions in media captions live on the media message's own ContextInfo.
	if len(mentionedJIDs) > 0 {
		switch {
		case msg.ImageMessage != nil:
			msg.ImageMessage.ContextInfo = &waProto.ContextInfo{MentionedJID: mentionedJIDs}
		case msg.VideoMessage != nil:
			msg.VideoMessage.ContextInfo = &waProto.ContextInfo{MentionedJID: mentionedJIDs}
		case msg.DocumentMessage != nil:
			msg.DocumentMessage.ContextInfo = &waProto.ContextInfo{MentionedJID: mentionedJIDs}
		}
	}

	// Normalize @lid recipients to phone JID before the lookup. Chats are
	// persisted under @s.whatsapp.net (handleMessage normalizes via
	// resolveLIDChat); without this step, an API caller passing an @lid
	// recipient would silently miss the disappearing-message settings row.
	settings, err := messageStore.GetChatEphemeralSettings(resolveUserJID(client, settingsLookupJID, types.EmptyJID).String())
	if err != nil && err != sql.ErrNoRows {
		return false, fmt.Sprintf("Error loading chat settings: %v", err)
	}
	if err == nil {
		applyChatEphemeralSettings(msg, settings)
	}

	// Send message
	resp, err := client.SendMessage(context.Background(), recipientJID, msg)

	if err != nil {
		return false, fmt.Sprintf("Error sending message: %v", err)
	}

	// whatsmeow does not re-emit events.Message for messages this client
	// itself just sent, so without an explicit StoreMessage call here
	// list_messages / get_last_interaction never see our own outbound
	// traffic until WhatsApp's multi-device sync echoes them back.
	if messageStore != nil && client.Store != nil && client.Store.ID != nil {
		// Normalize @lid recipients to phone JID so outbound rows land in
		// the same chat row as inbound (which handleMessage normalizes via
		// resolveLIDChat). Otherwise sending to an @lid input would
		// fragment the chat under a separate jid.
		persistJID := resolveUserJID(client, storageJID, types.EmptyJID)
		chatJID := persistJID.String()
		senderUser := client.Store.ID.User
		timestamp := resp.Timestamp
		if timestamp.IsZero() {
			timestamp = time.Now()
		}

		mediaType, filename, url, mediaKey, fileSHA256, fileEncSHA256, fileLength := outboundMediaRow(mediaPath, upload)
		if sticker != nil {
			mediaType = "sticker"
		}

		// Pass empty name so StoreChat preserves any existing resolved
		// contact/group name; we don't have one available here and
		// must not clobber names from inbound handling or history sync.
		if chatErr := messageStore.StoreChat(chatJID, "", timestamp); chatErr != nil {
			fmt.Printf("Warning: failed to store outbound chat metadata: %v\n", chatErr)
		}
		if storeErr := messageStore.StoreMessage(
			resp.ID, chatJID, senderUser, message, timestamp, true,
			mediaType, filename, url, mediaKey, fileSHA256, fileEncSHA256, fileLength, quotedMsgID,
		); storeErr != nil {
			fmt.Printf("Warning: failed to persist outbound message: %v\n", storeErr)
		}
	}

	return true, fmt.Sprintf("Message sent to %s", recipient)
}

type outboundSticker struct {
	audio     []byte
	audioMeta *waProto.AudioMessage
}

func stickerAudioMessage(upload whatsmeow.UploadResponse, original *waProto.AudioMessage) *waProto.AudioMessage {
	mimetype := original.GetMimetype()
	if mimetype == "" {
		mimetype = "audio/ogg; codecs=opus"
	}
	return &waProto.AudioMessage{
		Mimetype:          proto.String(mimetype),
		URL:               &upload.URL,
		DirectPath:        &upload.DirectPath,
		MediaKey:          upload.MediaKey,
		FileEncSHA256:     upload.FileEncSHA256,
		FileSHA256:        upload.FileSHA256,
		FileLength:        &upload.FileLength,
		Seconds:           proto.Uint32(max(original.GetSeconds(), 1)),
		MediaKeyTimestamp: proto.Int64(time.Now().Unix()),
	}
}

var downloadStickerAudio = func(client *whatsmeow.Client, audio *waProto.AudioMessage) ([]byte, error) {
	return client.Download(context.Background(), audio)
}

func sendStoredSticker(client *whatsmeow.Client, messageStore *MessageStore, req SendStickerRequest) (bool, string) {
	ok, mediaType, _, path, err := downloadMediaForMessage(client, messageStore, req.MessageID, req.ChatJID)
	if err != nil || !ok {
		return false, fmt.Sprintf("Failed to load sticker: %v", err)
	}
	if mediaType != "sticker" {
		return false, fmt.Sprintf("Message is a %s, not a sticker", mediaType)
	}
	sticker := &outboundSticker{}
	audioMeta, err := messageStore.LoadStickerAudio(req.MessageID, req.ChatJID)
	if err != nil {
		return false, fmt.Sprintf("Failed to load sticker sound: %v", err)
	}
	if audioMeta != nil {
		audio, err := downloadStickerAudio(client, audioMeta)
		if err != nil {
			return false, fmt.Sprintf("Failed to download sticker sound: %v", err)
		}
		sticker.audio, sticker.audioMeta = audio, audioMeta
	}
	return sendWhatsAppMessage(client, messageStore, req.Recipient, "", path, "", "", "", nil, sticker)
}

// Extract quoted message info from ContextInfo
func extractQuotedMessageInfo(msg *waProto.Message) (quotedMessageId string, quotedSender string, quotedContent string) {
	if msg == nil {
		return "", "", ""
	}

	var contextInfo *waProto.ContextInfo

	// Check all message types that can have ContextInfo
	if extText := msg.GetExtendedTextMessage(); extText != nil {
		contextInfo = extText.GetContextInfo()
	} else if img := msg.GetImageMessage(); img != nil {
		contextInfo = img.GetContextInfo()
	} else if vid := msg.GetVideoMessage(); vid != nil {
		contextInfo = vid.GetContextInfo()
	} else if doc := msg.GetDocumentMessage(); doc != nil {
		contextInfo = doc.GetContextInfo()
	} else if aud := msg.GetAudioMessage(); aud != nil {
		contextInfo = aud.GetContextInfo()
	} else if contact := msg.GetContactMessage(); contact != nil {
		contextInfo = contact.GetContextInfo()
	} else if contacts := msg.GetContactsArrayMessage(); contacts != nil {
		contextInfo = contacts.GetContextInfo()
	}

	if contextInfo == nil {
		return "", "", ""
	}

	// Extract quoted message ID (StanzaID)
	if contextInfo.StanzaID != nil {
		quotedMessageId = *contextInfo.StanzaID
	}

	// Extract quoted sender (Participant)
	if contextInfo.Participant != nil {
		quotedSender = *contextInfo.Participant
	}

	// Extract quoted message content
	if quotedMsg := contextInfo.QuotedMessage; quotedMsg != nil {
		quotedContent = extractTextContent(quotedMsg)
	}

	return quotedMessageId, quotedSender, quotedContent
}

// extractMentionedJIDs returns native WhatsApp mention targets from ContextInfo.
func extractMentionedJIDs(msg *waProto.Message) []string {
	if msg == nil {
		return nil
	}

	var contextInfo *waProto.ContextInfo
	if extText := msg.GetExtendedTextMessage(); extText != nil {
		contextInfo = extText.GetContextInfo()
	} else if img := msg.GetImageMessage(); img != nil {
		contextInfo = img.GetContextInfo()
	} else if vid := msg.GetVideoMessage(); vid != nil {
		contextInfo = vid.GetContextInfo()
	} else if doc := msg.GetDocumentMessage(); doc != nil {
		contextInfo = doc.GetContextInfo()
	} else if aud := msg.GetAudioMessage(); aud != nil {
		contextInfo = aud.GetContextInfo()
	} else if contact := msg.GetContactMessage(); contact != nil {
		contextInfo = contact.GetContextInfo()
	} else if contacts := msg.GetContactsArrayMessage(); contacts != nil {
		contextInfo = contacts.GetContextInfo()
	}

	if contextInfo == nil || len(contextInfo.MentionedJID) == 0 {
		return nil
	}

	return append([]string(nil), contextInfo.MentionedJID...)
}

// Extract media info from a message. Filenames embed the message ID so that
// two messages arriving in the same second do not collide on a single file.
func extractMediaInfo(msg *waProto.Message, msgTimestamp time.Time, msgID string) (mediaType string, filename string, url string, mediaKey []byte, fileSHA256 []byte, fileEncSHA256 []byte, fileLength uint64) {
	msg = unwrapMessageContent(msg)
	if msg == nil {
		return "", "", "", nil, nil, nil, 0
	}

	// Use message timestamp for filename, fallback to current time if zero
	ts := msgTimestamp
	if ts.IsZero() {
		ts = time.Now()
	}
	tsStr := ts.Format("20060102_150405")
	suffix := tsStr
	if msgID != "" {
		suffix = tsStr + "_" + msgID
	}

	// Check for image message
	if img := msg.GetImageMessage(); img != nil {
		return "image", "image_" + suffix + ".jpg",
			img.GetURL(), img.GetMediaKey(), img.GetFileSHA256(), img.GetFileEncSHA256(), img.GetFileLength()
	}

	// Check for video message
	if vid := msg.GetVideoMessage(); vid != nil {
		return "video", "video_" + suffix + ".mp4",
			vid.GetURL(), vid.GetMediaKey(), vid.GetFileSHA256(), vid.GetFileEncSHA256(), vid.GetFileLength()
	}

	// Check for audio message
	if aud := msg.GetAudioMessage(); aud != nil {
		return "audio", "audio_" + suffix + ".ogg",
			aud.GetURL(), aud.GetMediaKey(), aud.GetFileSHA256(), aud.GetFileEncSHA256(), aud.GetFileLength()
	}

	// Check for document message
	if doc := msg.GetDocumentMessage(); doc != nil {
		filename := doc.GetFileName()
		if filename == "" {
			filename = "document_" + suffix
		}
		return "document", filename,
			doc.GetURL(), doc.GetMediaKey(), doc.GetFileSHA256(), doc.GetFileEncSHA256(), doc.GetFileLength()
	}

	// Sticker message: WebP image, no caption, same URL+MediaKey+SHA shape as other media.
	// On the wire stickers surface as type="media" with an <enc mediatype="sticker"> payload, e.g.:
	//   <message id="..." type="media">
	//     <enc mediatype="sticker" type="msg" v="2"><!-- 660 bytes --></enc>
	//   </message>
	if stk := msg.GetStickerMessage(); stk != nil {
		return "sticker", "sticker_" + suffix + ".webp",
			stk.GetURL(), stk.GetMediaKey(), stk.GetFileSHA256(), stk.GetFileEncSHA256(), stk.GetFileLength()
	}

	// Business template / interactive messages carry their attachment in a header
	// (e.g. e-invoices sent as a document template). Treat it like a plain document.
	var headerDoc *waProto.DocumentMessage
	if tpl := msg.GetTemplateMessage(); tpl != nil {
		headerDoc = tpl.GetHydratedTemplate().GetDocumentMessage()
		if headerDoc == nil {
			headerDoc = tpl.GetHydratedFourRowTemplate().GetDocumentMessage()
		}
	}
	if headerDoc == nil {
		headerDoc = msg.GetInteractiveMessage().GetHeader().GetDocumentMessage()
	}
	if headerDoc != nil {
		return extractMediaInfo(&waProto.Message{DocumentMessage: headerDoc}, msgTimestamp, msgID)
	}

	return "", "", "", nil, nil, nil, 0
}

// resolveLIDChat resolves a LID-based chat JID to its phone-based equivalent
// so that incoming and outgoing messages are stored under the same chat entry.
// The senderAlt/recipientAlt fields carry the phone JID on live messages;
// for history sync these will be empty and the function falls back to the
// whatsmeow LID store (populated during live message handling).
func resolveLIDChat(client *whatsmeow.Client, chat, senderAlt, recipientAlt types.JID, isFromMe bool) types.JID {
	if chat.Server != types.HiddenUserServer {
		return chat
	}

	// For incoming DMs the phone JID is in SenderAlt;
	// for outgoing DMs it is in RecipientAlt.
	var alt types.JID
	if !isFromMe && !senderAlt.IsEmpty() && senderAlt.Server == types.DefaultUserServer {
		alt = senderAlt.ToNonAD()
	} else if isFromMe && !recipientAlt.IsEmpty() && recipientAlt.Server == types.DefaultUserServer {
		alt = recipientAlt.ToNonAD()
	}

	if !alt.IsEmpty() {
		fmt.Printf("Resolved LID chat %s -> %s (from message alt)\n", chat, alt)
		return alt
	}

	// Fallback: query the whatsmeow LID-PN mapping store. Guarded like
	// resolveUserJID so a client without a store (tests, early startup)
	// degrades to the unresolved LID instead of a nil dereference.
	if client != nil && client.Store != nil && client.Store.LIDs != nil {
		pn, err := client.Store.LIDs.GetPNForLID(context.Background(), chat)
		if err == nil && !pn.IsEmpty() {
			fmt.Printf("Resolved LID chat %s -> %s (from LID store)\n", chat, pn.ToNonAD())
			return pn.ToNonAD()
		}
	}

	fmt.Printf("Warning: could not resolve LID chat %s to phone JID\n", chat)
	return chat
}

// isSelfReadReceipt reports whether a receipt means WE read the chat (on this
// or another device), as opposed to another user reading our outgoing message.
// A DM self-read arrives as read-self; a group self-read arrives as a plain
// read whose participant is us (IsFromMe). See types.ReceiptType docs.
func isSelfReadReceipt(receipt *events.Receipt) bool {
	return receipt.Type == types.ReceiptTypeReadSelf ||
		(receipt.Type == types.ReceiptTypeRead && receipt.IsFromMe)
}

// resolveUserJID resolves a single user JID (sender or participant) to its
// phone-based equivalent. Unlike resolveLIDChat it takes a single hint alt
// JID (either SenderAlt for the peer in a DM or the user's own phone JID
// for outgoing messages) so it can never accidentally substitute the
// recipient's identity for the sender's. Falls back to the whatsmeow
// LID-PN store, then returns the original JID if no mapping is known.
func resolveUserJID(client *whatsmeow.Client, j, alt types.JID) types.JID {
	j = j.ToNonAD()
	if j.Server != types.HiddenUserServer {
		return j
	}
	if !alt.IsEmpty() && alt.Server == types.DefaultUserServer {
		return alt.ToNonAD()
	}
	if client != nil && client.Store != nil && client.Store.LIDs != nil {
		if pn, err := client.Store.LIDs.GetPNForLID(context.Background(), j); err == nil && !pn.IsEmpty() {
			return pn.ToNonAD()
		}
	}
	return j
}

// senderAltForMessage returns the best phone-JID hint for the sender of a
// message: SenderAlt for incoming, the user's own phone JID for outgoing.
// Falls through to EmptyJID if no hint is available, in which case
// resolveUserJID will fall back to the LID store.
func senderAltForMessage(client *whatsmeow.Client, info types.MessageInfo) types.JID {
	if info.IsFromMe {
		if client != nil && client.Store != nil && client.Store.ID != nil {
			return client.Store.ID.ToNonAD()
		}
		return types.EmptyJID
	}
	if !info.SenderAlt.IsEmpty() && info.SenderAlt.Server == types.DefaultUserServer {
		return info.SenderAlt.ToNonAD()
	}
	return types.EmptyJID
}

// Handle regular incoming messages with media support
// origMsgTime remembers the true send-time of messages that first arrived
// undecryptable (e.g. after an offline gap, when our session lacked the sender
// key). WhatsApp re-sends such messages after a retry receipt, but the re-sent
// copy carries a fresh `t` (the resend time) rather than the original send time.
// The first (undecryptable) delivery *does* carry the original `t`, so we cache
// it here and reuse it when the decrypted retry finally lands — otherwise those
// messages get stored with reconnect-time and corrupt recency ordering.
var (
	origMsgTimeMu sync.Mutex
	origMsgTime   = make(map[string]time.Time)
)

// rememberOriginalTimestamp records the earliest timestamp seen for a message ID.
// A resend's `t` is always >= the original, so the earliest is the true one.
func rememberOriginalTimestamp(id string, ts time.Time) {
	if id == "" || ts.IsZero() {
		return
	}
	origMsgTimeMu.Lock()
	defer origMsgTimeMu.Unlock()
	if existing, ok := origMsgTime[id]; !ok || ts.Before(existing) {
		origMsgTime[id] = ts
	}
	// Soft cap so a burst of never-retried undecryptable messages can't grow this
	// map unbounded. Entries are normally consumed on successful decrypt.
	if len(origMsgTime) > 5000 {
		for k := range origMsgTime {
			delete(origMsgTime, k)
			if len(origMsgTime) <= 4000 {
				break
			}
		}
	}
}

// takeOriginalTimestamp returns and removes the cached original timestamp for id.
func takeOriginalTimestamp(id string) (time.Time, bool) {
	origMsgTimeMu.Lock()
	defer origMsgTimeMu.Unlock()
	ts, ok := origMsgTime[id]
	if ok {
		delete(origMsgTime, id)
	}
	return ts, ok
}

func handleMessage(client *whatsmeow.Client, messageStore *MessageStore, msg *events.Message, logger waLog.Logger) {
	// Resolve LID-based chats to phone-based JIDs so that incoming
	// and outgoing messages land in the same chat entry.
	resolvedChat := resolveLIDChat(client, msg.Info.Chat, msg.Info.SenderAlt, msg.Info.RecipientAlt, msg.Info.IsFromMe)
	chatJID := resolvedChat.String()
	// Resolve the *sender* with a sender-specific alt so that outgoing-from-self
	// messages don't get tagged with the recipient's phone number, and incoming
	// messages from LID-only peers get rewritten to their phone user-part when
	// the LID store has a mapping.
	resolvedSender := resolveUserJID(client, msg.Info.Sender, senderAltForMessage(client, msg.Info))
	sender := resolvedSender.User

	// Get appropriate chat name (pass resolved JID so contact lookup works)
	name := GetChatName(client, messageStore, resolvedChat, chatJID, nil, sender, logger)

	// If contact resolution fails (common for LIDs), PushName is often the best available display name.
	// Only apply for direct messages (not groups) and only when the stored name is the numeric JID user.
	if !msg.Info.IsFromMe && msg.Info.Chat.Server != "g.us" && strings.TrimSpace(msg.Info.PushName) != "" {
		pushName := strings.TrimSpace(msg.Info.PushName)
		if name == "" || name == msg.Info.Chat.User {
			logger.Infof("Updating chat name from PushName for %s: %s -> %s", chatJID, name, pushName)
			name = pushName
		}
	}

	// Recover the true send-time if this message first arrived undecryptable and is
	// now landing via a retry-resend (whose stanza `t` is the resend time, not the
	// original). See origMsgTime / rememberOriginalTimestamp.
	msgTimestamp := msg.Info.Timestamp
	if orig, ok := takeOriginalTimestamp(msg.Info.ID); ok && orig.Before(msgTimestamp) {
		logger.Infof("Using original pre-retry timestamp for %s: %s (resend `t` was %s)",
			msg.Info.ID, orig.Format(time.RFC3339), msgTimestamp.Format(time.RFC3339))
		msgTimestamp = orig
	}

	// last_message_time is advanced only when a message row is actually stored
	// (see StoreChat below). Bumping it here for every stanza let reactions
	// and protocol messages float a chat to the top of list_chats — and, for
	// inbound reactions, flag it unread — without any new message to show.
	updateChatEphemeralSettingsFromProtocolMessage(messageStore, chatJID, msg.Message, msg.Info.Timestamp.Unix(), logger)
	handleMessageRevoke(messageStore, msg.Message, chatJID, msg.Info.Timestamp.Unix(), logger)

	// Backfill ephemeral state from any regular message's ContextInfo.
	// EPHEMERAL_SETTING ProtocolMessages and GroupInfo events only fire on
	// changes, so chats whose disappearing timer was set before the bridge
	// started (or before this code shipped) would otherwise stay invisible
	// to outgoing-message logic.
	if backfill := extractChatEphemeralFromMessage(msg.Message); backfill.SettingTimestamp != 0 {
		if err := messageStore.UpdateChatEphemeralSettings(chatJID, backfill.Expiration, backfill.SettingTimestamp); err != nil {
			logger.Warnf("Failed to backfill ephemeral settings for %s: %v", chatJID, err)
		}
	}

	// Status updates are stored but never forwarded or auto-downloaded.
	isStatus := msg.Info.Chat == types.StatusBroadcastJID
	shouldForward := !isStatus && webhooksEnabled() && (forwardSelfMessages || !msg.Info.IsFromMe)

	// Reactions arrive as their own message stanza rather than message content.
	// Persist them in the messages table as media_type="reaction", with the
	// emoji in `content` and the reacted-to message ID in `filename`, then
	// return — a reaction is not a normal content message. An empty emoji is a
	// valid event meaning "reaction removed"; we store it (so consumers see the
	// removal) rather than dropping it.
	if reaction := msg.Message.GetReactionMessage(); reaction != nil {
		reactedToID := ""
		if key := reaction.GetKey(); key != nil {
			reactedToID = key.GetID()
		}
		if reactedToID != "" {
			emoji := reaction.GetText()
			if err := messageStore.StoreChatName(chatJID, name); err != nil {
				logger.Warnf("Failed to store chat for reaction: %v", err)
			}
			if err := messageStore.StoreMessage(
				msg.Info.ID, chatJID, sender, emoji,
				msgTimestamp, msg.Info.IsFromMe,
				"reaction", reactedToID, "", nil, nil, nil, 0, "",
			); err != nil {
				logger.Warnf("Failed to store reaction: %v", err)
			}
			if shouldForward {
				SendReactionWebhook(sender, chatJID, msg.Info.IsFromMe, msg.Info.ID, reactedToID, emoji)
			}
		}
		return
	}

	// Extract text content
	content := extractTextContent(msg.Message)

	// Extract media info - pass message timestamp + ID for unique filenames.
	// Must be the same (retry-corrected) timestamp we store below: downloadMedia
	// rebuilds the on-disk filename from the stored timestamp.
	mediaType, filename, url, mediaKey, fileSHA256, fileEncSHA256, fileLength := extractMediaInfo(msg.Message, msgTimestamp, msg.Info.ID)

	// Extract quoted message info
	quotedMessageId, quotedSender, quotedContent := extractQuotedMessageInfo(msg.Message)
	mentionedJIDs := extractMentionedJIDs(msg.Message)

	// Skip if there's no content and no media
	if content == "" && mediaType == "" {
		return
	}

	// Advance the chat's last_message_time now that we know a message row will
	// be written, then store the message first so that downloadMedia (which
	// queries the DB by message ID) can find the row when called synchronously.
	err := messageStore.StoreChat(chatJID, name, msgTimestamp)
	if err != nil {
		logger.Warnf("Failed to store chat: %v", err)
	}
	err = messageStore.StoreMessage(
		msg.Info.ID,
		chatJID,
		sender,
		content,
		msgTimestamp,
		msg.Info.IsFromMe,
		mediaType,
		filename,
		url,
		mediaKey,
		fileSHA256,
		fileEncSHA256,
		fileLength,
		quotedMessageId,
	)
	stored := err == nil
	if !stored {
		// The row is what /api/download, get_message_context and mark-read key
		// on; without it the message exists only downstream. Still forward the
		// webhook so the text isn't lost, but say so loudly and skip media
		// downloads, which look the row up by ID and would only fail again.
		logger.Errorf("Failed to store message %s in %s (webhook still sent, media not downloaded): %v",
			msg.Info.ID, chatJID, err)
	}
	if audio := stickerAudioBytes(msg.Message); stored && audio != nil {
		if err := messageStore.StoreStickerAudio(msg.Info.ID, chatJID, audio); err != nil {
			logger.Warnf("Failed to store sticker sound for %s: %v", msg.Info.ID, err)
		}
	}

	var quotedIsFromMe *bool
	if quotedMessageId != "" {
		var lookupErr error
		quotedIsFromMe, lookupErr = messageStore.GetMessageIsFromMe(quotedMessageId, chatJID)
		if lookupErr != nil {
			logger.Warnf("Failed to resolve quoted message origin: %v", lookupErr)
		}
	}

	// The opt-out covers every implicit download, including webhook images.
	shouldDownload := !isStatus && autoDownloadMediaEnabled()

	// Forwarded images download synchronously to include bytes in the webhook.
	// Other media downloads asynchronously for caching when downloads are enabled.
	var imageDownloadPath string
	imageMimeType := msg.Message.GetImageMessage().GetMimetype()
	if mediaType == "image" && url != "" && len(mediaKey) > 0 && shouldForward && stored && shouldDownload {
		logger.Infof("Downloading image media for message %s (synchronous)", msg.Info.ID)
		success, _, _, dlPath, dlErr := downloadMediaForMessage(client, messageStore, msg.Info.ID, chatJID)
		if success && dlErr == nil {
			imageDownloadPath = dlPath
			// Detect MIME type by sniffing the actual file bytes rather than
			// trusting the generated filename extension (always .jpg).
			if f, openErr := os.Open(dlPath); openErr == nil {
				buf := make([]byte, 512)
				if n, readErr := f.Read(buf); readErr == nil || n > 0 {
					imageMimeType = http.DetectContentType(buf[:n])
				}
				_ = f.Close()
			}
			if imageMimeType == "" {
				imageMimeType = "application/octet-stream"
			}
			logger.Infof("✅ Image downloaded: %s (%s)", dlPath, imageMimeType)
		} else {
			logger.Warnf("❌ Image download failed: %v", dlErr)
			// Fall back to async download so media is cached for future MCP tool calls
			scheduleMediaDownload(func() {
				_, _, _, _, _ = downloadMediaForMessage(client, messageStore, msg.Info.ID, chatJID)
			})
		}
	} else if mediaType != "" && url != "" && len(mediaKey) > 0 && stored && shouldDownload {
		// Media that is not included in a webhook payload: async download for caching.
		logger.Infof("Auto-downloading %s media for message %s", mediaType, msg.Info.ID)
		scheduleMediaDownload(func() {
			success, _, _, downloadPath, err := downloadMediaForMessage(client, messageStore, msg.Info.ID, chatJID)
			if success && err == nil {
				logger.Infof("✅ Auto-downloaded media: %s", downloadPath)
			} else {
				logger.Warnf("❌ Auto-download failed: %v", err)
			}
		})
	}

	// Send webhook for incoming messages.
	// Forward self-messages when FORWARD_SELF=true.
	// Always forward image messages (even without a text caption) so the AI vision
	// pipeline can analyse the image content.
	hasText := content != ""
	hasImage := mediaType == "image"

	if shouldForward && (hasText || hasImage) {
		if hasImage {
			SendWebhookWithMedia(
				sender, content, chatJID, msg.Info.IsFromMe,
				quotedMessageId, quotedSender, quotedContent, quotedIsFromMe, mentionedJIDs,
				msg.Info.ID, mediaType, imageMimeType, filename, imageDownloadPath,
			)
		} else {
			SendWebhookWithMessageID(sender, content, chatJID, msg.Info.IsFromMe, quotedMessageId, quotedSender, quotedContent, quotedIsFromMe, mentionedJIDs, msg.Info.ID)
		}
	}

	if err == nil {
		// Log message reception
		timestamp := msg.Info.Timestamp.Format("2006-01-02 15:04:05")
		direction := "←"
		if msg.Info.IsFromMe {
			direction = "→"
		}

		// Log based on message type
		if mediaType != "" {
			fmt.Printf("[%s] %s %s: [%s: %s] %s\n", timestamp, direction, sender, mediaType, filename, content)
		} else if content != "" {
			fmt.Printf("[%s] %s %s: %s\n", timestamp, direction, sender, content)
		}
	}
}

// DownloadMediaRequest represents the request body for the download media API
type DownloadMediaRequest struct {
	MessageID string `json:"message_id"`
	ChatJID   string `json:"chat_jid"`
}

// DownloadMediaResponse represents the response for the download media API
type DownloadMediaResponse struct {
	Success  bool   `json:"success"`
	Message  string `json:"message"`
	Filename string `json:"filename,omitempty"`
	Path     string `json:"path,omitempty"`
}

// Store additional media info in the database
func (store *MessageStore) StoreMediaInfo(id, chatJID, url string, mediaKey, fileSHA256, fileEncSHA256 []byte, fileLength uint64) error {
	_, err := store.db.Exec(
		"UPDATE messages SET url = ?, media_key = ?, file_sha256 = ?, file_enc_sha256 = ?, file_length = ? WHERE id = ? AND chat_jid = ?",
		url, mediaKey, fileSHA256, fileEncSHA256, fileLength, id, chatJID,
	)
	return err
}

// Get media info from the database
func (store *MessageStore) GetMediaInfo(id, chatJID string) (string, string, string, []byte, []byte, []byte, uint64, error) {
	var mediaType, filename, url string
	var mediaKey, fileSHA256, fileEncSHA256 []byte
	var fileLength uint64

	err := store.db.QueryRow(
		"SELECT media_type, filename, url, media_key, file_sha256, file_enc_sha256, file_length FROM messages WHERE id = ? AND chat_jid = ?",
		id, chatJID,
	).Scan(&mediaType, &filename, &url, &mediaKey, &fileSHA256, &fileEncSHA256, &fileLength)

	return mediaType, filename, url, mediaKey, fileSHA256, fileEncSHA256, fileLength, err
}

// MediaDownloader implements the whatsmeow.DownloadableMessage interface
type MediaDownloader struct {
	URL           string
	DirectPath    string
	MediaKey      []byte
	FileLength    uint64
	FileSHA256    []byte
	FileEncSHA256 []byte
	MediaType     whatsmeow.MediaType
}

// GetDirectPath implements the DownloadableMessage interface
func (d *MediaDownloader) GetDirectPath() string {
	return d.DirectPath
}

// GetURL implements the DownloadableMessage interface
func (d *MediaDownloader) GetURL() string {
	return d.URL
}

// GetMediaKey implements the DownloadableMessage interface
func (d *MediaDownloader) GetMediaKey() []byte {
	return d.MediaKey
}

// GetFileLength implements the DownloadableMessage interface
func (d *MediaDownloader) GetFileLength() uint64 {
	return d.FileLength
}

// GetFileSHA256 implements the DownloadableMessage interface
func (d *MediaDownloader) GetFileSHA256() []byte {
	return d.FileSHA256
}

// GetFileEncSHA256 implements the DownloadableMessage interface
func (d *MediaDownloader) GetFileEncSHA256() []byte {
	return d.FileEncSHA256
}

// GetMediaType implements the DownloadableMessage interface
func (d *MediaDownloader) GetMediaType() whatsmeow.MediaType {
	return d.MediaType
}

// hasCompleteMediaInfo reports whether a stored message row carries enough
// media metadata to be downloadable. Extracted so tests can exercise the
// exact predicate downloadMedia enforces, instead of a hand-copied duplicate
// that can silently drift from it.
func hasCompleteMediaInfo(url string, mediaKey, fileSHA256, fileEncSHA256 []byte, fileLength uint64) bool {
	return url != "" && len(mediaKey) != 0 && len(fileSHA256) != 0 && len(fileEncSHA256) != 0 && fileLength != 0
}

// Function to download media from a message
func downloadMedia(client *whatsmeow.Client, messageStore *MessageStore, messageID, chatJID string) (bool, string, string, string, error) {
	// Query the database for the message including timestamp
	var mediaType, url string
	var mediaKey, fileSHA256, fileEncSHA256 []byte
	var fileLength uint64
	var timestamp time.Time
	var err error

	// Get media info AND timestamp from the database
	err = messageStore.db.QueryRow(
		"SELECT media_type, url, media_key, file_sha256, file_enc_sha256, file_length, timestamp FROM messages WHERE id = ? AND chat_jid = ?",
		messageID, chatJID,
	).Scan(&mediaType, &url, &mediaKey, &fileSHA256, &fileEncSHA256, &fileLength, &timestamp)

	if err != nil {
		return false, "", "", "", fmt.Errorf("failed to find message: %v", err)
	}

	// Check if this is a media message
	if mediaType == "" {
		return false, "", "", "", fmt.Errorf("not a media message")
	}

	// Rebuild the path from (timestamp, messageID) — it must match
	// extractMediaInfo and remain inside store/ even for malformed IDs.
	chatDir, localPath, filename, err := mediaDownloadStorePaths(chatJID, mediaType, messageID, timestamp)
	if err != nil {
		return false, "", "", "", err
	}

	// Create directory for the chat if it doesn't exist. Owner-only (0700):
	// downloaded media can include private images/documents/voice notes.
	if err := ensureOwnerOnlyDirectory(chatDir); err != nil {
		return false, "", "", "", fmt.Errorf("failed to create chat directory: %v", err)
	}

	// mediaDownloadStorePaths returns an absolute, store-confined path.
	absPath := localPath

	// Check if file already exists
	if _, err := os.Stat(localPath); err == nil {
		// File exists, return it
		fmt.Printf("📁 File already exists: %s\n", absPath)
		return true, mediaType, filename, absPath, nil
	}

	// If we don't have all the media info we need, we can't download
	if !hasCompleteMediaInfo(url, mediaKey, fileSHA256, fileEncSHA256, fileLength) {
		return false, "", "", "", fmt.Errorf("incomplete media information for download")
	}

	fmt.Printf("Attempting to download media for message %s in chat %s...\n", messageID, chatJID)

	// Extract direct path from URL
	directPath := extractDirectPathFromURL(url)

	// Create a downloader that implements DownloadableMessage
	var waMediaType whatsmeow.MediaType
	switch mediaType {
	case "image":
		waMediaType = whatsmeow.MediaImage
	case "video":
		waMediaType = whatsmeow.MediaVideo
	case "audio":
		waMediaType = whatsmeow.MediaAudio
	case "document":
		waMediaType = whatsmeow.MediaDocument
	case "sticker":
		// whatsmeow derives sticker decryption keys from the image HKDF info string
		// (see download.go: classToMediaType maps "StickerMessage" -> MediaImage).
		waMediaType = whatsmeow.MediaImage
	default:
		return false, "", "", "", fmt.Errorf("unsupported media type: %s", mediaType)
	}

	downloader := &MediaDownloader{
		URL:           url,
		DirectPath:    directPath,
		MediaKey:      mediaKey,
		FileLength:    fileLength,
		FileSHA256:    fileSHA256,
		FileEncSHA256: fileEncSHA256,
		MediaType:     waMediaType,
	}

	// Download the media using whatsmeow client
	mediaData, err := downloadMediaData(client, downloader)
	if err != nil {
		return false, "", "", "", fmt.Errorf("failed to download media: %v", err)
	}

	// Save the downloaded media to file. Owner-only (0600), same reasoning
	// as the chat directory above.
	if err := writeOwnerOnlyFile(localPath, mediaData); err != nil {
		return false, "", "", "", fmt.Errorf("failed to save media file: %v", err)
	}

	fmt.Printf("Successfully downloaded %s media to %s (%d bytes)\n", mediaType, absPath, len(mediaData))
	return true, mediaType, filename, absPath, nil
}

// downloadMediaData lets media persistence tests avoid a network request.
var downloadMediaData = func(client *whatsmeow.Client, downloader *MediaDownloader) ([]byte, error) {
	return client.Download(context.Background(), downloader)
}

// downloadMediaForMessage allows message-handling tests to verify whether a
// download blocks event processing without changing production behavior.
var downloadMediaForMessage = downloadMedia

// scheduleMediaDownload launches background caching work. Keeping the launch
// separate lets tests verify whether work was scheduled without timing sleeps.
var scheduleMediaDownload = func(download func()) { go download() }

// Extract direct path from a WhatsApp media URL
func extractDirectPathFromURL(url string) string {
	// The direct path is typically in the URL, we need to extract it
	// Example URL: https://mmg.whatsapp.net/v/t62.7118-24/13812002_698058036224062_3424455886509161511_n.enc?ccb=11-4&oh=...

	// Find the path part after the domain
	parts := strings.SplitN(url, ".net/", 2)
	if len(parts) < 2 {
		return url // Return original URL if parsing fails
	}

	// Keep the query string: it carries the CDN auth tokens (oh=/oe=).
	// whatsmeow's Download rebuilds the URL as host + directPath + "&hash=..."
	// and the CDN returns 403 if the auth params are missing.
	return "/" + parts[1]
}

// Start a REST API server to expose the WhatsApp client functionality.
//
// Auth: every handler is wrapped in withAuth, which enforces both a
// bearer-token check and a Host-header allow-list (loopback only). See
// auth.go for the rationale.
//
// Outbound media: req.MediaPath in /api/send is validated against
// allowedMediaRoots before sendWhatsAppMessage ever sees it. See
// media_path.go.
func newRESTMux(client *whatsmeow.Client, messageStore *MessageStore, port int, token string, allowedMediaRoots []string, connections ...*connectionManager) *http.ServeMux {
	allowedHosts := buildAllowedHosts(port)
	auth := func(h http.HandlerFunc) http.HandlerFunc {
		return withAuth(token, allowedHosts, h)
	}
	mux := http.NewServeMux()
	if len(connections) > 0 {
		connections[0].register(mux, auth)
	}

	// On-demand history sync endpoint (see history_ondemand.go)
	registerHistoryEndpoint(mux, auth, client, messageStore)

	// Health check endpoint
	mux.HandleFunc("/api/health", auth(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		status := map[string]interface{}{
			"status":    "ok",
			"connected": client.IsConnected(),
			"timestamp": time.Now().Unix(),
		}
		if len(connections) > 0 {
			snapshot := connections[0].snapshot()
			status["connected"] = snapshot.Connected
			status["state"] = snapshot.State
			status["paired"] = snapshot.Paired
			status["message"] = snapshot.Message
			status["lastError"] = snapshot.LastError
		}
		if !status["connected"].(bool) {
			status["status"] = "disconnected"
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_ = json.NewEncoder(w).Encode(status)
	}))

	// Handler for sending messages
	mux.HandleFunc("/api/send", auth(func(w http.ResponseWriter, r *http.Request) {
		// Only allow POST requests
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		fmt.Printf("→ /api/send from=%q user_agent=%q\n", r.RemoteAddr, r.UserAgent())

		// Parse the request body
		var req SendMessageRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Invalid request format", http.StatusBadRequest)
			return
		}

		// Validate request
		if req.Recipient == "" {
			http.Error(w, "Recipient is required", http.StatusBadRequest)
			return
		}

		if req.Message == "" && req.MediaPath == "" {
			http.Error(w, "Message or media path is required", http.StatusBadRequest)
			return
		}

		// Validate and canonicalize media_path against the configured roots
		// before reading. This prevents the bridge from being used as a
		// generic file-read primitive (e.g. media_path=/Users/x/.ssh/id_rsa).
		resolvedMediaPath := req.MediaPath
		if req.MediaPath != "" {
			canonical, mpErr := validateMediaPath(req.MediaPath, allowedMediaRoots)
			if mpErr != nil {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(SendMessageResponse{
					Success: false,
					Message: fmt.Sprintf("media_path rejected: %v", mpErr),
				})
				return
			}
			resolvedMediaPath = canonical
		}

		// Avoid logging req.Message verbatim — it's user content and may
		// contain secrets the user pasted into a chat.
		fmt.Printf("→ /api/send recipient=%q message_len=%d has_media=%v\n",
			req.Recipient, len(req.Message), resolvedMediaPath != "")

		// Send the message
		success, message := sendWhatsAppMessage(client, messageStore, req.Recipient, req.Message, resolvedMediaPath, req.QuotedMessageID, req.QuotedSenderJID, req.QuotedContent, req.Mentions, nil)
		fmt.Printf("← /api/send success=%v status=%q\n", success, message)
		// Set response headers
		w.Header().Set("Content-Type", "application/json")

		// Set appropriate status code
		if !success {
			w.WriteHeader(http.StatusInternalServerError)
		}

		// Send response
		_ = json.NewEncoder(w).Encode(SendMessageResponse{
			Success: success,
			Message: message,
		})
	}))

	// Handler for explicitly sending read receipts for selected messages.
	mux.HandleFunc("/api/mark-read", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		var req MarkReadRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Invalid request format", http.StatusBadRequest)
			return
		}
		if req.ChatJID == "" || len(req.MessageIDs) == 0 {
			http.Error(w, "chat_jid and message_ids are required", http.StatusBadRequest)
			return
		}

		messageIDs := make([]types.MessageID, len(req.MessageIDs))
		for i, id := range req.MessageIDs {
			if strings.TrimSpace(id) == "" {
				http.Error(w, "message_ids must not contain empty values", http.StatusBadRequest)
				return
			}
			messageIDs[i] = types.MessageID(id)
		}

		chatJID, err := types.ParseJID(req.ChatJID)
		if err != nil || chatJID.User == "" || chatJID.Server == "" {
			http.Error(w, "Invalid chat_jid", http.StatusBadRequest)
			return
		}

		senderJID := types.EmptyJID
		if req.SenderJID != "" {
			if strings.Contains(req.SenderJID, "@") {
				senderJID, err = types.ParseJID(req.SenderJID)
			} else {
				senderJID = types.NewJID(strings.TrimSpace(req.SenderJID), types.DefaultUserServer)
			}
			if err != nil || senderJID.User == "" || senderJID.Server == "" {
				http.Error(w, "Invalid sender_jid", http.StatusBadRequest)
				return
			}
		} else if chatJID.Server == types.GroupServer {
			http.Error(w, "sender_jid is required for group read receipts", http.StatusBadRequest)
			return
		}

		readAt := time.Now()
		if req.Timestamp != "" {
			readAt, err = time.Parse(time.RFC3339, req.Timestamp)
			if err != nil {
				http.Error(w, "timestamp must be RFC 3339", http.StatusBadRequest)
				return
			}
		}

		w.Header().Set("Content-Type", "application/json")
		if !client.IsConnected() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(SendMessageResponse{
				Success: false,
				Message: "WhatsApp client is not connected. Please wait for reconnection.",
			})
			return
		}

		// Validate against the storage (phone-form) chat JID before any
		// external side effect. LID rewrite happens only for the receipt.
		if err := messageStore.ValidateInboundMarkRead(req.ChatJID, req.SenderJID, req.MessageIDs); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		// MCP storage normalizes chats/senders to phone JIDs; MarkRead routes
		// the receipt `to`/`participant` as given, so resolve PN -> LID the
		// same way sendWhatsAppMessage does or migrated contacts silently fail.
		chatJID, err = resolveRecipientJID(client, req.ChatJID)
		if err != nil || chatJID.User == "" || chatJID.Server == "" {
			http.Error(w, "Invalid chat_jid", http.StatusBadRequest)
			return
		}
		if req.SenderJID != "" {
			senderJID, err = resolveRecipientJID(client, req.SenderJID)
			if err != nil || senderJID.User == "" || senderJID.Server == "" {
				http.Error(w, "Invalid sender_jid", http.StatusBadRequest)
				return
			}
		}

		if err := client.MarkRead(context.Background(), messageIDs, readAt, chatJID, senderJID); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(SendMessageResponse{Success: false, Message: err.Error()})
			return
		}

		// Advance the local read marker immediately so list_chats unread
		// clears without waiting for the self-read receipt round-trip.
		localReadAt := readAt
		if ts, ok, tsErr := messageStore.MaxMessageTimestamp(req.ChatJID, req.MessageIDs); tsErr == nil && ok {
			localReadAt = ts
		}
		if err := messageStore.MarkChatRead(req.ChatJID, localReadAt); err != nil {
			// Receipt already sent; log but still report success to the caller.
			fmt.Printf("Warning: failed to persist local read marker for %s: %v\n", req.ChatJID, err)
		}

		_ = json.NewEncoder(w).Encode(SendMessageResponse{Success: true, Message: "Messages marked as read"})
	}))

	// Handler for sending (or removing) emoji reactions
	mux.HandleFunc("/api/react", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req ReactRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Recipient == "" || req.MessageID == "" || req.Emoji == nil {
			http.Error(w, "recipient, message_id, and emoji are required", http.StatusBadRequest)
			return
		}
		chatJID, err := types.ParseJID(req.Recipient)
		if err != nil {
			http.Error(w, fmt.Sprintf("Invalid recipient JID: %v", err), http.StatusBadRequest)
			return
		}
		var senderJID types.JID
		switch {
		case req.FromMe:
			if client.Store.ID == nil {
				http.Error(w, "Not logged in", http.StatusServiceUnavailable)
				return
			}
			senderJID = *client.Store.ID
		case req.SenderJID != "":
			if senderJID, err = types.ParseJID(req.SenderJID); err != nil {
				http.Error(w, fmt.Sprintf("Invalid sender_jid: %v", err), http.StatusBadRequest)
				return
			}
			if senderJID.User == "" || senderJID.Server == "" {
				http.Error(w, "Invalid sender_jid", http.StatusBadRequest)
				return
			}
		default:
			if chatJID.Server == types.GroupServer {
				http.Error(w, "sender_jid is required for group reactions when from_me is false", http.StatusBadRequest)
				return
			}
			senderJID = chatJID
		}
		msg := client.BuildReaction(chatJID, senderJID, req.MessageID, *req.Emoji)
		w.Header().Set("Content-Type", "application/json")
		if _, err := client.SendMessage(context.Background(), chatJID, msg); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	}))

	mux.HandleFunc("/api/send-sticker", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req SendStickerRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Recipient == "" || req.MessageID == "" || req.ChatJID == "" {
			http.Error(w, "recipient, message_id, and chat_jid are required", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		success, message := sendStoredSticker(client, messageStore, req)
		if !success {
			w.WriteHeader(http.StatusInternalServerError)
		}
		_ = json.NewEncoder(w).Encode(SendMessageResponse{Success: success, Message: message})
	}))

	// Handler for downloading media
	mux.HandleFunc("/api/download", auth(func(w http.ResponseWriter, r *http.Request) {
		// Only allow POST requests
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		// Check if connected
		if !client.IsConnected() {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(DownloadMediaResponse{
				Success: false,
				Message: "WhatsApp client is not connected. Please wait for reconnection.",
			})
			return
		}

		// Parse the request body
		var req DownloadMediaRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Invalid request format", http.StatusBadRequest)
			return
		}

		// Validate request
		if req.MessageID == "" || req.ChatJID == "" {
			http.Error(w, "Message ID and Chat JID are required", http.StatusBadRequest)
			return
		}

		// Log download request for debugging
		fmt.Printf("📥 Download request: message_id=%s chat_jid=%s\n", req.MessageID, req.ChatJID)

		// Download the media
		success, mediaType, filename, path, err := downloadMedia(client, messageStore, req.MessageID, req.ChatJID)

		// Set response headers
		w.Header().Set("Content-Type", "application/json")

		// Handle download result
		if !success || err != nil {
			errMsg := "Unknown error"
			if err != nil {
				errMsg = err.Error()
			}

			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(DownloadMediaResponse{
				Success: false,
				Message: fmt.Sprintf("Failed to download media: %s", errMsg),
			})
			return
		}

		// Send successful response
		_ = json.NewEncoder(w).Encode(DownloadMediaResponse{
			Success:  true,
			Message:  fmt.Sprintf("Successfully downloaded %s media", mediaType),
			Filename: filename,
			Path:     path,
		})
	}))

	// Handler for sending typing indicator
	mux.HandleFunc("/api/typing", auth(func(w http.ResponseWriter, r *http.Request) {
		// Only allow POST requests
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		// Parse the request body
		var req struct {
			Recipient string `json:"recipient"`
			IsTyping  bool   `json:"is_typing"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Invalid request format", http.StatusBadRequest)
			return
		}

		// Validate request
		if req.Recipient == "" {
			http.Error(w, "Recipient is required", http.StatusBadRequest)
			return
		}

		// Create JID for recipient
		var recipientJID types.JID
		var err error

		// Check if recipient is a JID
		if strings.Contains(req.Recipient, "@") {
			recipientJID, err = types.ParseJID(req.Recipient)
			if err != nil {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"success": false,
					"message": fmt.Sprintf("Error parsing JID: %v", err),
				})
				return
			}
		} else {
			// Create JID from phone number
			recipientJID = types.JID{
				User:   req.Recipient,
				Server: "s.whatsapp.net",
			}
		}

		// Determine the chat presence state
		var state types.ChatPresence
		if req.IsTyping {
			state = types.ChatPresenceComposing
		} else {
			state = types.ChatPresencePaused
		}

		// Send the chat presence update
		err = client.SendChatPresence(context.Background(), recipientJID, state, types.ChatPresenceMediaText)

		// Set response headers
		w.Header().Set("Content-Type", "application/json")

		// Send response
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"success": false,
				"message": fmt.Sprintf("Failed to send typing indicator: %v", err),
			})
		} else {
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"success": true,
				"message": fmt.Sprintf("Typing indicator set to %v", req.IsTyping),
			})
		}
	}))

	return mux
}

// Requests use the current client after a revoked device is replaced. Existing
// in-flight requests can finish against the already disconnected previous client.
func newManagedRESTMux(client *whatsmeow.Client, messageStore *MessageStore, port int, token string, allowedMediaRoots []string, connection *connectionManager) http.Handler {
	var cacheMu sync.Mutex
	cachedClient := client
	cachedMux := newRESTMux(client, messageStore, port, token, allowedMediaRoots, connection)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		current := connection.client.Load()
		cacheMu.Lock()
		if current != cachedClient {
			cachedClient = current
			cachedMux = newRESTMux(current, messageStore, port, token, allowedMediaRoots, connection)
		}
		handler := cachedMux
		cacheMu.Unlock()
		handler.ServeHTTP(w, r)
	})
}
func startRESTServer(client *whatsmeow.Client, messageStore *MessageStore, port int, token string, allowedMediaRoots []string, connection *connectionManager) {
	handler := newManagedRESTMux(client, messageStore, port, token, allowedMediaRoots, connection)

	// Start the server with proper timeouts. Bind to loopback so the bridge is
	// not reachable from the LAN; MCP clients talk to it over localhost.
	serverAddr := fmt.Sprintf("127.0.0.1:%d", port)
	fmt.Printf("Starting REST API server on %s...\n", serverAddr)

	// Create server with timeouts for stability
	server := &http.Server{
		Addr:         serverAddr,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 60 * time.Second, // Longer for media downloads
		IdleTimeout:  120 * time.Second,
		Handler:      handler,
	}

	// Run server in a goroutine so it doesn't block
	go func() {
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			fmt.Printf("REST API server error: %v\n", err)
		}
	}()
}

func webhookStartupMessage(forwardSelf bool) string {
	if !webhooksEnabled() {
		return "WEBHOOK_ENABLED=false: outbound webhooks disabled"
	}
	if forwardSelf {
		return "FORWARD_SELF enabled: forwarding self messages to webhook"
	}
	return "FORWARD_SELF disabled: self messages will NOT be forwarded"
}

// pairingQROutcome reports how a pairing QR channel ended.
type pairingQROutcome int

const (
	// pairingQRChannelClosed means the channel drained without a verdict.
	pairingQRChannelClosed pairingQROutcome = iota
	// pairingQRSucceeded means the phone completed the handshake.
	pairingQRSucceeded
	// pairingQRTimedOut means the server ran out of codes to offer.
	pairingQRTimedOut
)

// renderPairingQRCodes drains a pairing QR channel and writes every code the
// server offers to w, delegating the actual rendering to renderQR.
//
// Every code has to be rendered, not just the first one. Since WhatsApp's 2026
// companion-registration change the server answers a scan with a
// companion_reg_refresh notification; whatsmeow then rotates the ADV secret
// and emits a fresh code, and only that rotated code can still complete the
// handshake. Showing just the first code leaves a stale one on screen, so
// every later scan is validated against a secret the server has already
// dropped and the phone reports "check your connection" while pairing never
// completes.
func renderPairingQRCodes(qrChan <-chan whatsmeow.QRChannelItem, w io.Writer, renderQR func(code string, w io.Writer)) pairingQROutcome {
	codes := 0
	for evt := range qrChan {
		switch evt.Event {
		case "code":
			codes++
			// Terminal output is best-effort; keep draining pairing events if a write fails.
			if codes == 1 {
				_, _ = fmt.Fprintln(w, "\nScan this QR code with your WhatsApp app:")
			} else {
				_, _ = fmt.Fprintf(w, "\nQR code refreshed (#%d) - scan this one instead:\n", codes)
			}
			renderQR(evt.Code, w)
			_, _ = fmt.Fprintln(w, "\nWaiting for QR code scan...")
		case "success":
			return pairingQRSucceeded
		case "timeout":
			return pairingQRTimedOut
		}
	}
	return pairingQRChannelClosed
}

func main() {
	flag.Parse()

	// Set up logger with DEBUG level for more detailed logging
	logger := waLog.Stdout("Client", "DEBUG", true)
	logger.Infof("Starting WhatsApp client...")

	logger.Infof("%s", webhookStartupMessage(forwardSelfMessages))

	// Create database connection for storing session data
	dbLog := waLog.Stdout("Database", "INFO", true)

	// Create directory for database if it doesn't exist. Owner-only (0700),
	// same reasoning as NewMessageStore.
	if err := ensureOwnerOnlyDirectory("store"); err != nil {
		logger.Errorf("Failed to create store directory: %v", err)
		return
	}

	if err := createOwnerOnlyDatabase(whatsmeowDBPath); err != nil {
		logger.Errorf("Failed to create session database: %v", err)
		return
	}

	container, err := sqlstore.New(context.Background(), "sqlite3", "file:store/whatsapp.db?_foreign_keys=on", dbLog)
	if err != nil {
		logger.Errorf("Failed to connect to database: %v", err)
		return
	}

	// Get device store - This contains session information
	deviceStore, err := container.GetFirstDevice(context.Background())
	if err != nil {
		if err == sql.ErrNoRows {
			// No device exists, create one
			deviceStore = container.NewDevice()
			logger.Infof("Created new device")
		} else {
			logger.Errorf("Failed to get device: %v", err)
			return
		}
	}

	// Optionally request a full history sync at pair time.
	//
	// whatsmeow's default DeviceProps has RequireFullSync=false, which asks the
	// primary device for "recent" history only (typically ~3 months, decided by
	// the phone). Setting RequireFullSync=true with a large FullSyncDaysLimit
	// flips the handshake to request full-history mode. The phone still decides
	// the actual cap — iPad companion is documented at ~1 year max
	// (https://wabetainfo.com/...). Only meaningful at pair time: for an
	// already-paired session (whatsapp.db present), this is a no-op because no
	// new pair handshake fires.
	//
	// Enable by passing --full-history-pair on the command line BEFORE deleting
	// whatsapp.db and re-scanning the QR code. The flag defaults to false so
	// normal launchd-managed restarts don't accidentally trigger a huge sync.
	if *fullHistoryPairFlag {
		store.DeviceProps.RequireFullSync = proto.Bool(true)
		store.DeviceProps.HistorySyncConfig = &waCompanionReg.DeviceProps_HistorySyncConfig{
			FullSyncDaysLimit:   proto.Uint32(3650),
			FullSyncSizeMbLimit: proto.Uint32(102400),
			StorageQuotaMb:      proto.Uint32(102400),
		}
		logger.Infof("--full-history-pair enabled: requesting full history (days=3650, sizeMb=102400)")
	}

	// Set the linked-device label shown in WhatsApp's "Linked Devices" list.
	// whatsmeow's built-in default is the literal string "whatsmeow", which is
	// opaque to end users who then see an unfamiliar name attached to their
	// account. WHATSAPP_DEVICE_NAME lets an operator show a recognisable label
	// (e.g. a product or company name) instead. Empty/unset keeps the whatsmeow
	// default. This only takes effect at pair time — an already-paired session
	// (whatsapp.db present) keeps the name captured when the QR was scanned; to
	// change it, re-pair. The platform icon (DeviceProps.PlatformType) is left
	// at whatsmeow's default on purpose: this is a labelling convenience, not a
	// way to impersonate an official WhatsApp client.
	if name := resolveDeviceName(); name != "" {
		store.DeviceProps.Os = proto.String(name)
		logger.Infof("Linked-device name set to %q (WHATSAPP_DEVICE_NAME)", name)
	}

	// Create client instance
	client := whatsmeow.NewClient(deviceStore, logger)
	if client == nil {
		logger.Errorf("Failed to create WhatsApp client")
		return
	}

	// Initialize message store
	messageStore, err := NewMessageStore()
	if err != nil {
		logger.Errorf("Failed to initialize message store: %v", err)
		return
	}
	defer func() { _ = messageStore.Close() }()

	if err := messageStore.MigrateLegacyLIDChatsToPhoneJIDs("store/whatsapp.db", logger); err != nil {
		logger.Errorf("Failed to migrate legacy LID chat rows: %v", err)
		return
	}

	if err := messageStore.MigrateLegacyLIDSendersToPhones("store/whatsapp.db", logger); err != nil {
		logger.Errorf("Failed to migrate legacy LID sender rows: %v", err)
		return
	}

	// Resolve the REST API port. Pure env parsing with no dependency on the
	// WhatsApp connection, so it's safe to do this early alongside the token
	// load below — and failing fast here means we don't run a QR-pairing
	// flow only to error out on an invalid port afterwards.
	port := 8080
	if p := os.Getenv("WHATSAPP_BRIDGE_PORT"); p != "" {
		v, err := strconv.Atoi(p)
		if err != nil || v < 1 || v > 65535 {
			logger.Errorf("Invalid WHATSAPP_BRIDGE_PORT=%q, must be 1-65535", p)
			return
		}
		port = v
	}

	// Load (or generate on first run) the bearer token used to authenticate
	// REST callers, and attach it to outbound webhook POSTs so the hub's
	// fail-closed inbound-auth middleware accepts them (see auth.go and
	// webhook.go). This MUST happen before the event handler below is
	// registered: WhatsApp can deliver messages — including a burst of
	// history-sync backlog — as soon as the connection succeeds, and any
	// message handled before this assignment would go out with no bridge
	// token attached.
	bridgeToken, fresh, tokErr := loadOrCreateBridgeToken()
	if tokErr != nil {
		logger.Errorf("Failed to initialize bridge token: %v", tokErr)
		return
	}
	webhookAuthToken = bridgeToken

	// Print the one-time setup banner immediately, before attempting to
	// connect/pair. loadOrCreateBridgeToken() already persisted the token to
	// disk as soon as it generated one; if the banner instead waited until
	// after a successful connection (as it used to), a QR-pairing timeout or
	// early exit would leave a token on disk that was never shown to the
	// user — and loadOrCreateBridgeToken() would report fresh=false on every
	// later run, so the banner would never get a second chance to print it.
	if fresh {
		printTokenBanner(bridgeToken, port)
	}

	connection := newConnectionManager(client.Store.ID != nil)
	client.EnableAutoReconnect = false // The controller handles retries, including sustained keepalive failures.
	connection.client.Store(client)
	connection.connect = func(ctx context.Context) error { return connection.client.Load().ConnectContext(ctx) }
	connection.disconnect = func() { connection.client.Load().Disconnect() }
	connection.socketAlive = func() bool { return connection.client.Load().IsConnected() }
	connection.qrChannel = func(ctx context.Context) (<-chan whatsmeow.QRChannelItem, error) {
		return connection.client.Load().GetQRChannel(ctx)
	}
	var registerEvents func(*whatsmeow.Client)
	connection.preparePairing = func() { connection.replaceDeletedClient(container.NewDevice, registerEvents) }
	if info, err := os.Stdout.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
		connection.renderQR = func(code string) { qrterminal.GenerateHalfBlock(code, qrterminal.L, os.Stdout) }
	}

	// Setup event handling for messages and history sync
	eventHandler := func(client *whatsmeow.Client, evt interface{}) {
		if connection.client.Load() != client {
			return
		}
		connection.handleEvent(evt)
		switch v := evt.(type) {
		case *events.Message:
			// Process regular messages
			handleMessage(client, messageStore, v, logger)

		case *events.UndecryptableMessage:
			// The first (failed) delivery carries the original send-time. WhatsApp
			// re-sends after our retry receipt, but that copy's `t` is the resend
			// time — so stash the original now and reuse it in handleMessage.
			rememberOriginalTimestamp(v.Info.ID, v.Info.Timestamp)

		case *events.HistorySync:
			// Process history sync events
			handleHistorySync(client, messageStore, v, logger)

		case *events.Receipt:
			// Persist read state so consumers can distinguish genuine unread
			// from "latest message is inbound". Only our own reads count.
			if isSelfReadReceipt(v) {
				chatJID := resolveLIDChat(client, v.Chat, v.SenderAlt, v.RecipientAlt, v.IsFromMe).String()
				// Prefer the acknowledged messages' timestamps over the
				// receipt event time so out-of-order delivery cannot advance
				// the marker past an unread message.
				readAt := v.Timestamp
				ids := make([]string, len(v.MessageIDs))
				for i, id := range v.MessageIDs {
					ids[i] = string(id)
				}
				if ts, ok, err := messageStore.MaxMessageTimestamp(chatJID, ids); err != nil {
					logger.Warnf("Failed to look up read receipt message times for %s: %v", chatJID, err)
				} else if ok {
					readAt = ts
				}
				if err := messageStore.MarkChatRead(chatJID, readAt); err != nil {
					logger.Warnf("Failed to mark chat %s read: %v", chatJID, err)
				}
			}

		case *events.GroupInfo:
			if v.Ephemeral != nil {
				expiration := uint32(0)
				if v.Ephemeral.IsEphemeral {
					expiration = v.Ephemeral.DisappearingTimer
				}
				if err := messageStore.UpdateChatEphemeralSettings(v.JID.String(), expiration, v.Timestamp.Unix()); err != nil {
					logger.Warnf("Failed to store group ephemeral settings for %s: %v", v.JID, err)
				}
			}

		case *events.CallOffer:
			// 1:1 incoming call. call_type defaults to "voice"; CallOffer
			// doesn't expose Media directly (it's buried in the binary Data
			// node). Group calls come through CallOfferNotice instead, which
			// DOES expose Media cleanly.
			handleCallOffer(client, messageStore, v.BasicCallMeta, "voice", false, logger)

		case *events.CallOfferNotice:
			// Group calls. v.Media is "audio" or "video"; normalize to our
			// "voice"/"video" convention.
			callType := "voice"
			if v.Media == "video" {
				callType = "video"
			}
			isGroup := v.Type == "group" || !v.BasicCallMeta.GroupJID.IsEmpty()
			handleCallOffer(client, messageStore, v.BasicCallMeta, callType, isGroup, logger)

		case *events.CallAccept:
			if err := messageStore.MarkCallAnswered(v.CallID, callChatJID(v.BasicCallMeta)); err != nil {
				logger.Warnf("Failed to mark call answered: %v", err)
			} else {
				logger.Infof("Call answered: id=%s", v.CallID)
			}

		case *events.CallReject:
			if err := messageStore.MarkCallRejected(v.CallID, callChatJID(v.BasicCallMeta)); err != nil {
				logger.Warnf("Failed to mark call rejected: %v", err)
			} else {
				logger.Infof("Call rejected: id=%s", v.CallID)
			}

		case *events.CallTerminate:
			if err := messageStore.MarkCallTerminated(v.CallID, callChatJID(v.BasicCallMeta), v.Reason, v.Timestamp); err != nil {
				logger.Warnf("Failed to mark call terminated: %v", err)
			} else {
				logger.Infof("Call terminated: id=%s reason=%q", v.CallID, v.Reason)
			}

		case *events.Connected:
			logger.Infof("✓ Successfully connected to WhatsApp servers")

		case *events.LoggedOut:
			logger.Warnf("⚠️  Device logged out, please scan QR code to log in again")

		case *events.ClientOutdated:
			logger.Errorf("❌ Client outdated - please update whatsmeow library")
		}
	}
	registerEvents = func(client *whatsmeow.Client) {
		client.AddEventHandler(func(evt interface{}) { eventHandler(client, evt) })
	}
	registerEvents(client)

	// Resolve the allow-listed roots that media_path values in /api/send must
	// live under. See media_path.go for the rationale.
	allowedMediaRoots, mrErr := resolveMediaRoots()
	if mrErr != nil {
		logger.Errorf("Failed to resolve media roots: %v", mrErr)
		return
	}
	logger.Infof("Allowed media roots: %v", allowedMediaRoots)

	startRESTServer(client, messageStore, port, bridgeToken, allowedMediaRoots, connection)
	connection.start()
	defer connection.close()

	// Create a channel to keep the main goroutine alive
	exitChan := make(chan os.Signal, 1)
	signal.Notify(exitChan, syscall.SIGINT, syscall.SIGTERM)

	fmt.Println("REST server is running. Press Ctrl+C to disconnect and exit.")

	// Wait for termination signal
	<-exitChan

	fmt.Println("Disconnecting...")
	// The deferred controller close cancels attempts and disconnects the client.
}

// isPlaceholderChatName reports whether name is one of the fallbacks GetChatName
// stores when no real display name could be resolved: the bare numeric user-part
// of the JID, or "Group <id>" for groups. Such a value must not be treated as a
// resolved name, otherwise it can never be upgraded once a better one exists.
func isPlaceholderChatName(name string, jid types.JID) bool {
	if name == "" {
		return true
	}
	return name == jid.User || name == fmt.Sprintf("Group %s", jid.User)
}

// isSelfUser reports whether user is the user-part of our own account, in
// either its phone or its LID form. Used to keep our own identity out of
// peer-facing display names.
func isSelfUser(client *whatsmeow.Client, user string) bool {
	if user == "" || client == nil || client.Store == nil {
		return false
	}
	if client.Store.ID != nil && user == client.Store.ID.ToNonAD().User {
		return true
	}
	if !client.Store.LID.IsEmpty() && user == client.Store.LID.ToNonAD().User {
		return true
	}
	return false
}

// GetChatName determines the appropriate name for a chat based on JID and other info
func GetChatName(client *whatsmeow.Client, messageStore *MessageStore, jid types.JID, chatJID string, conversation interface{}, sender string, logger waLog.Logger) string {
	// First, check if chat already exists in database with a real name.
	//
	// A stored name that is merely the numeric JID user-part (or "Group <id>")
	// is one of the fallbacks further down this function, not a name anyone
	// chose. Returning it here would make that fallback permanent: the first
	// message from an unknown peer pins the number, and the chat keeps it even
	// after the contact shows up in whatsmeow's store — which is exactly what
	// happens after a re-pair, when the contact sync repopulates
	// whatsmeow_contacts but nothing ever re-reads it. Treat those as "no name
	// yet" and fall through to resolution instead.
	var existingName string
	err := messageStore.db.QueryRow("SELECT name FROM chats WHERE jid = ?", chatJID).Scan(&existingName)
	// Older bridges also cached our own number as the name of outgoing-first
	// DMs. Repair those on the next event, while preserving actual self chats.
	badSelfName := (jid.Server == types.DefaultUserServer || jid.Server == types.HiddenUserServer) &&
		!isSelfUser(client, jid.User) && isSelfUser(client, existingName)
	if err == nil && existingName != "" && !isPlaceholderChatName(existingName, jid) && !badSelfName {
		// Chat exists with a name, use that
		logger.Infof("Using existing chat name for %s: %s", chatJID, existingName)
		return existingName
	}

	// Need to determine chat name
	var name string

	if jid.Server == "g.us" {
		// This is a group chat
		logger.Infof("Getting name for group: %s", chatJID)

		// Use conversation data if provided (from history sync)
		if conversation != nil {
			// Extract name from conversation if available
			// This uses type assertions to handle different possible types
			var displayName, convName *string
			// Try to extract the fields we care about regardless of the exact type
			v := reflect.ValueOf(conversation)
			if v.Kind() == reflect.Pointer && !v.IsNil() {
				v = v.Elem()

				// Try to find DisplayName field
				if displayNameField := v.FieldByName("DisplayName"); displayNameField.IsValid() && displayNameField.Kind() == reflect.Pointer && !displayNameField.IsNil() {
					dn := displayNameField.Elem().String()
					displayName = &dn
				}

				// Try to find Name field
				if nameField := v.FieldByName("Name"); nameField.IsValid() && nameField.Kind() == reflect.Pointer && !nameField.IsNil() {
					n := nameField.Elem().String()
					convName = &n
				}
			}

			// Use the name we found
			if displayName != nil && *displayName != "" {
				name = *displayName
			} else if convName != nil && *convName != "" {
				name = *convName
			}
		}

		// If we didn't get a name, try group info
		if name == "" {
			groupInfo, err := client.GetGroupInfo(context.Background(), jid)
			if err == nil && groupInfo.Name != "" {
				name = groupInfo.Name
			} else {
				// Fallback name for groups
				name = fmt.Sprintf("Group %s", jid.User)
			}
		}

		logger.Infof("Using group name: %s", name)
	} else {
		// This is an individual contact
		logger.Infof("Getting name for contact: %s", chatJID)

		// Use contact info (full name)
		contact, err := client.Store.Contacts.GetContact(context.Background(), jid)
		if err == nil && contact.FullName != "" {
			name = contact.FullName
		} else {
			name = lookupLocalContactName(client, messageStore, chatJID, logger)

			if name == "" {
				if sender != "" && !isSelfUser(client, sender) {
					name = sender
				} else {
					name = jid.User
				}
			}
		}

		logger.Infof("Using contact name: %s", name)
	}

	return name
}

func lookupLocalContactName(client *whatsmeow.Client, messageStore *MessageStore, chatJID string, logger waLog.Logger) string {
	if client == nil || client.Store == nil || client.Store.ID == nil || messageStore == nil || messageStore.waDB == nil {
		return ""
	}

	var localName string
	err := messageStore.waDB.QueryRow(
		`SELECT COALESCE(
			NULLIF(full_name, ''),
			NULLIF(push_name, ''),
			NULLIF(first_name, ''),
			NULLIF(business_name, ''),
			''
		) FROM whatsmeow_contacts WHERE our_jid = ? AND their_jid = ?`,
		client.Store.ID.String(),
		chatJID,
	).Scan(&localName)
	if err == nil {
		if localName != "" {
			logger.Infof("Using local contact name for %s: %s", chatJID, localName)
		}
		return localName
	}
	if err != sql.ErrNoRows && !strings.Contains(err.Error(), "no such table: whatsmeow_contacts") {
		logger.Warnf("Failed to query local contact name for %s: %v", chatJID, err)
	}
	return ""
}

// callChatJID resolves the chat JID that a call belongs to. For group calls
// this is the group JID; for 1:1 calls it's the call creator's JID — which
// stays stable across the entire lifecycle (Offer → Accept → Terminate).
//
// meta.From is NOT reliable as the chat key: for Accept events that fire
// when the user picks up on their phone, meta.From is the *accepting*
// device's JID (our own), not the other party's. Using From caused Accept
// UPDATEs to miss the row stored at Offer time, so the state machine fell
// through to "missed" when the user answered elsewhere.
//
// meta.CallCreator is populated from the stanza's call-creator attribute,
// which WhatsApp keeps consistent for every event in the call.
func callChatJID(meta types.BasicCallMeta) string {
	if !meta.GroupJID.IsEmpty() {
		return meta.GroupJID.String()
	}
	if !meta.CallCreator.IsEmpty() {
		return meta.CallCreator.ToNonAD().String()
	}
	return meta.From.ToNonAD().String()
}

// handleCallOffer stores a new call row. The isFromMe path is defensive —
// in practice WhatsApp's primary device handles outbound calls without
// notifying linked devices, so events observed here are always inbound and
// isFromMe stays false. We keep the branch anyway in case behavior changes.
func handleCallOffer(client *whatsmeow.Client, messageStore *MessageStore, meta types.BasicCallMeta, callType string, isGroup bool, logger waLog.Logger) {
	chatJID := callChatJID(meta)

	fromJID := ""
	switch {
	case !meta.CallCreator.IsEmpty():
		fromJID = meta.CallCreator.ToNonAD().String()
	case !meta.From.IsEmpty():
		fromJID = meta.From.ToNonAD().String()
	}

	isFromMe := client.Store.ID != nil && fromJID == client.Store.ID.ToNonAD().String()

	if err := messageStore.StoreCallOffer(meta.CallID, chatJID, fromJID, meta.Timestamp, isFromMe, callType, isGroup); err != nil {
		logger.Warnf("Failed to store call offer: %v", err)
		return
	}

	kind := "Call"
	if isGroup {
		kind = "Group call"
	}
	direction := "incoming"
	if isFromMe {
		direction = "outgoing"
	}
	logger.Infof("%s %s: id=%s type=%s from=%s chat=%s",
		kind, direction, meta.CallID, callType, fromJID, chatJID)
}

// historyMessageIsStorable mirrors the skip rule in handleHistorySync's store
// loop: text supported by the shared parser or media produces a
// messages row, so anything else must not influence chat ordering.
func historyMessageIsStorable(msg *waProto.HistorySyncMsg) bool {
	if msg == nil || msg.Message == nil || msg.Message.Message == nil {
		return false
	}
	m := msg.Message.Message
	if extractTextContent(m) != "" {
		return true
	}
	mediaType, _, _, _, _, _, _ := extractMediaInfo(m, time.Time{}, "")
	return mediaType != ""
}

// newestStorableHistoryTimestamp returns the timestamp of the newest message in
// a history-sync conversation that will actually be stored, and false when
// none will. It is the history-sync twin of the live-message rule in
// handleMessage: chats.last_message_time only moves for a stored row.
func newestStorableHistoryTimestamp(messages []*waProto.HistorySyncMsg) (time.Time, bool) {
	var newest time.Time
	found := false
	for _, msg := range messages {
		if !historyMessageIsStorable(msg) {
			continue
		}
		ts := msg.Message.GetMessageTimestamp()
		if ts == 0 {
			continue
		}
		t := time.Unix(int64(ts), 0)
		if !found || t.After(newest) {
			newest, found = t, true
		}
	}
	return newest, found
}

func handleHistorySync(client *whatsmeow.Client, messageStore *MessageStore, historySync *events.HistorySync, logger waLog.Logger) {
	// Log every history sync event with its shape. Different sync types
	// carry different payloads; logging type/chunk/progress makes it easy
	// to reason about what arrived from WhatsApp when debugging.
	logger.Infof("Received history sync: type=%s chunk=%d progress=%d conversations=%d",
		historySync.Data.GetSyncType(),
		historySync.Data.GetChunkOrder(),
		historySync.Data.GetProgress(),
		len(historySync.Data.Conversations),
	)

	syncedCount := 0
	for _, conversation := range historySync.Data.Conversations {
		// Parse JID from the conversation
		if conversation.ID == nil {
			continue
		}

		rawChatJID := *conversation.ID

		// Try to parse the JID
		jid, err := types.ParseJID(rawChatJID)
		if err != nil {
			logger.Warnf("Failed to parse JID %s: %v", rawChatJID, err)
			continue
		}

		// Resolve LID-based chats to phone-based JIDs.
		// History sync doesn't carry SenderAlt, so rely on the
		// LID store mapping populated during live message handling.
		resolved := resolveLIDChat(client, jid, types.EmptyJID, types.EmptyJID, false)
		chatJID := resolved.String()

		// Get appropriate chat name by passing the history sync conversation directly
		name := GetChatName(client, messageStore, resolved, chatJID, conversation, "", logger)

		// Process messages
		messages := conversation.Messages
		if len(messages) > 0 {
			// Update chat with latest message timestamp
			latestMsg := messages[0]
			if latestMsg == nil || latestMsg.Message == nil {
				continue
			}

			// Get timestamp from message info
			ts := latestMsg.Message.GetMessageTimestamp()
			if ts == 0 {
				continue
			}
			timestamp := time.Unix(int64(ts), 0)

			// Advance last_message_time only to the newest message that will
			// actually be stored. The conversation's first entry is often a
			// protocol message (revoke, ephemeral-setting change) that the
			// store loop below skips; using its timestamp floated the chat to
			// the top of list_chats with no row behind it.
			if newest, ok := newestStorableHistoryTimestamp(messages); ok {
				_ = messageStore.StoreChat(chatJID, name, newest)
			}
			// Backfill read state only when WhatsApp explicitly reports unread
			// metadata. Sparse history-sync chunks omit UnreadCount; the
			// generated getter then returns 0 and would permanently mark the
			// chat read under the monotonic merge.
			if conversation.UnreadCount != nil &&
				conversation.GetUnreadCount() == 0 &&
				!conversation.GetMarkedAsUnread() {
				if err := messageStore.MarkChatRead(chatJID, timestamp); err != nil {
					logger.Warnf("Failed to backfill read state for %s: %v", chatJID, err)
				}
			}
			if err := messageStore.UpdateChatEphemeralSettings(
				chatJID,
				conversation.GetEphemeralExpiration(),
				conversation.GetEphemeralSettingTimestamp(),
			); err != nil {
				logger.Warnf("Failed to store history sync ephemeral settings for %s: %v", chatJID, err)
			}

			// Store messages
			for _, msg := range messages {
				if msg == nil || msg.Message == nil {
					continue
				}

				// Preserve the same searchable text as the live-message path,
				// including Business templates and media captions.
				content := extractTextContent(msg.Message.Message)

				// Extract media info - pass message timestamp + ID for unique filenames
				var mediaType, filename, url string
				var mediaKey, fileSHA256, fileEncSHA256 []byte
				var fileLength uint64

				histMsgID := ""
				if msg.Message != nil && msg.Message.Key != nil && msg.Message.Key.ID != nil {
					histMsgID = *msg.Message.Key.ID
				}

				if msg.Message.Message != nil {
					mediaType, filename, url, mediaKey, fileSHA256, fileEncSHA256, fileLength = extractMediaInfo(msg.Message.Message, timestamp, histMsgID)
				}

				// Log the message content for debugging
				logger.Infof("Message content: %v, Media Type: %v", content, mediaType)

				// Skip messages with no content and no media
				if content == "" && mediaType == "" {
					continue
				}

				// Determine sender. History-sync rows do not carry SenderAlt,
				// so any LID-based participant is resolved through the
				// whatsmeow LID store (populated during live message handling).
				// Group senders live in the top-level WebMessageInfo.participant
				// field on modern history syncs; Key.Participant is only a legacy
				// fallback. Participant is only consulted for group/broadcast
				// chats — for one-to-one (phone or LID) and newsletter chats
				// the sender is the chat itself. Same order and gating as
				// whatsmeow's ParseWebMessage.
				var sender string
				isFromMe := false
				if msg.Message.Key != nil {
					if msg.Message.Key.FromMe != nil {
						isFromMe = *msg.Message.Key.FromMe
					}
					var participant string
					if jid.Server != types.DefaultUserServer && jid.Server != types.HiddenUserServer && jid.Server != types.NewsletterServer {
						participant = msg.Message.GetParticipant()
						if participant == "" {
							participant = msg.Message.Key.GetParticipant()
						}
					}
					var rawSender types.JID
					switch {
					case isFromMe && client.Store.ID != nil:
						rawSender = client.Store.ID.ToNonAD()
					case participant != "":
						if parsed, perr := types.ParseJID(participant); perr == nil {
							rawSender = parsed
						} else {
							rawSender = types.JID{User: participant}
						}
					default:
						rawSender = jid
					}
					var alt types.JID
					if isFromMe && client.Store.ID != nil {
						alt = client.Store.ID.ToNonAD()
					}
					sender = resolveUserJID(client, rawSender, alt).User
				} else {
					sender = jid.User
				}

				// Store message
				msgID := ""
				if msg.Message.Key != nil && msg.Message.Key.ID != nil {
					msgID = *msg.Message.Key.ID
				}

				// Get message timestamp
				ts := msg.Message.GetMessageTimestamp()
				if ts == 0 {
					continue
				}
				msgTimestamp := time.Unix(int64(ts), 0)

				err = messageStore.StoreMessage(
					msgID,
					chatJID,
					sender,
					content,
					msgTimestamp,
					isFromMe,
					mediaType,
					filename,
					url,
					mediaKey,
					fileSHA256,
					fileEncSHA256,
					fileLength,
					"", // quoted_message_id: history sync does not carry ContextInfo
				)
				if err != nil {
					logger.Warnf("Failed to store history message: %v", err)
				} else {
					syncedCount++
					if audio := stickerAudioBytes(msg.Message.Message); audio != nil {
						if err := messageStore.StoreStickerAudio(msgID, chatJID, audio); err != nil {
							logger.Warnf("Failed to store sticker sound for %s: %v", msgID, err)
						}
					}
					// Log successful message storage
					if mediaType != "" {
						logger.Infof("Stored message: [%s] %s -> %s: [%s: %s] %s",
							msgTimestamp.Format("2006-01-02 15:04:05"), sender, chatJID, mediaType, filename, content)
					} else {
						logger.Infof("Stored message: [%s] %s -> %s: %s",
							msgTimestamp.Format("2006-01-02 15:04:05"), sender, chatJID, content)
					}
				}
			}
		}
	}

	fmt.Printf("History sync complete. Stored %d messages.\n", syncedCount)
}

// analyzeOggOpus tries to extract duration and generate a simple waveform from an Ogg Opus file
func analyzeOggOpus(data []byte) (duration uint32, waveform []byte, err error) {
	// Try to detect if this is a valid Ogg file by checking for the "OggS" signature
	// at the beginning of the file
	if len(data) < 4 || string(data[0:4]) != "OggS" {
		return 0, nil, fmt.Errorf("not a valid Ogg file (missing OggS signature)")
	}

	// Parse Ogg pages to find the last page with a valid granule position
	var lastGranule uint64
	var sampleRate uint32 = 48000 // Default Opus sample rate
	var preSkip uint16 = 0
	var foundOpusHead bool

	// Scan through the file looking for Ogg pages
	for i := 0; i < len(data); {
		// Check if we have enough data to read Ogg page header
		if i+27 >= len(data) {
			break
		}

		// Verify Ogg page signature
		if string(data[i:i+4]) != "OggS" {
			// Skip until next potential page
			i++
			continue
		}

		// Extract header fields
		granulePos := binary.LittleEndian.Uint64(data[i+6 : i+14])
		pageSeqNum := binary.LittleEndian.Uint32(data[i+18 : i+22])
		numSegments := int(data[i+26])

		// Extract segment table
		if i+27+numSegments >= len(data) {
			break
		}
		segmentTable := data[i+27 : i+27+numSegments]

		// Calculate page size
		pageSize := 27 + numSegments
		for _, segLen := range segmentTable {
			pageSize += int(segLen)
		}

		// Check if we're looking at an OpusHead packet (should be in first few pages)
		if !foundOpusHead && pageSeqNum <= 1 {
			// Look for "OpusHead" marker in this page
			pageData := data[i : i+pageSize]
			headPos := bytes.Index(pageData, []byte("OpusHead"))
			if headPos >= 0 && headPos+12 < len(pageData) {
				// Found OpusHead, extract sample rate and pre-skip
				// OpusHead format: Magic(8) + Version(1) + Channels(1) + PreSkip(2) + SampleRate(4) + ...
				headPos += 8 // Skip "OpusHead" marker
				// PreSkip is 2 bytes at offset 10
				if headPos+12 <= len(pageData) {
					preSkip = binary.LittleEndian.Uint16(pageData[headPos+10 : headPos+12])
					sampleRate = binary.LittleEndian.Uint32(pageData[headPos+12 : headPos+16])
					foundOpusHead = true
					fmt.Printf("Found OpusHead: sampleRate=%d, preSkip=%d\n", sampleRate, preSkip)
				}
			}
		}

		// Keep track of last valid granule position
		if granulePos != 0 {
			lastGranule = granulePos
		}

		// Move to next page
		i += pageSize
	}

	if !foundOpusHead {
		fmt.Println("Warning: OpusHead not found, using default values")
	}

	// Calculate duration based on granule position
	if lastGranule > 0 {
		// Formula for duration: (lastGranule - preSkip) / sampleRate
		durationSeconds := float64(lastGranule-uint64(preSkip)) / float64(sampleRate)
		duration = uint32(math.Ceil(durationSeconds))
		fmt.Printf("Calculated Opus duration from granule: %f seconds (lastGranule=%d)\n",
			durationSeconds, lastGranule)
	} else {
		// Fallback to rough estimation if granule position not found
		fmt.Println("Warning: No valid granule position found, using estimation")
		durationEstimate := float64(len(data)) / 2000.0 // Very rough approximation
		duration = uint32(durationEstimate)
	}

	// Make sure we have a reasonable duration (at least 1 second, at most 300 seconds)
	if duration < 1 {
		duration = 1
	} else if duration > 300 {
		duration = 300
	}

	// Generate waveform
	waveform = placeholderWaveform(duration)

	fmt.Printf("Ogg Opus analysis: size=%d bytes, calculated duration=%d sec, waveform=%d bytes\n",
		len(data), duration, len(waveform))

	return duration, waveform, nil
}

// min returns the smaller of x or y
func min(x, y int) int {
	if x < y {
		return x
	}
	return y
}

// placeholderWaveform generates a synthetic waveform for WhatsApp voice messages
// that appears natural with some variability based on the duration
func placeholderWaveform(duration uint32) []byte {
	// WhatsApp expects a 64-byte waveform for voice messages
	const waveformLength = 64
	waveform := make([]byte, waveformLength)

	// Seed the random number generator for consistent results with the same duration
	rand.Seed(int64(duration))

	// Create a more natural looking waveform with some patterns and variability
	// rather than completely random values

	// Base amplitude and frequency - longer messages get faster frequency
	baseAmplitude := 35.0
	frequencyFactor := float64(min(int(duration), 120)) / 30.0

	for i := range waveform {
		// Position in the waveform (normalized 0-1)
		pos := float64(i) / float64(waveformLength)

		// Create a wave pattern with some randomness
		// Use multiple sine waves of different frequencies for more natural look
		val := baseAmplitude * math.Sin(pos*math.Pi*frequencyFactor*8)
		val += (baseAmplitude / 2) * math.Sin(pos*math.Pi*frequencyFactor*16)

		// Add some randomness to make it look more natural
		val += (rand.Float64() - 0.5) * 15

		// Add some fade-in and fade-out effects
		fadeInOut := math.Sin(pos * math.Pi)
		val = val * (0.7 + 0.3*fadeInOut)

		// Center around 50 (typical voice baseline)
		val = val + 50

		// Ensure values stay within WhatsApp's expected range (0-100)
		if val < 0 {
			val = 0
		} else if val > 100 {
			val = 100
		}

		waveform[i] = byte(val)
	}

	return waveform
}
