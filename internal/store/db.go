// Package store is the app's own SQLite message store (whatsmeow's session store is separate).
package store

import (
	"database/sql"
	"fmt"
	"net/url"

	_ "modernc.org/sqlite"
)

const schemaVersion = 10

// unread_count is deliberately not stored on chats: it is derived from messages,
// so it cannot drift from the data.
const schemaV1 = `
CREATE TABLE chats (
	account_id      TEXT NOT NULL,
	jid             TEXT NOT NULL,
	name            TEXT NOT NULL DEFAULT '',
	last_message_ts INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (account_id, jid)
);
CREATE TABLE messages (
	account_id   TEXT NOT NULL,
	chat_jid     TEXT NOT NULL,
	id           TEXT NOT NULL,
	sender_jid   TEXT NOT NULL DEFAULT '',
	timestamp    INTEGER NOT NULL,
	message_type TEXT NOT NULL DEFAULT 'text',
	body         TEXT NOT NULL DEFAULT '',
	media_path   TEXT NOT NULL DEFAULT '',
	status       TEXT NOT NULL DEFAULT '',
	from_me      INTEGER NOT NULL DEFAULT 0,
	media_meta   BLOB NOT NULL DEFAULT x'',
	wire_chat_jid   TEXT NOT NULL DEFAULT '',
	wire_sender_jid TEXT NOT NULL DEFAULT '',
	expires_at      INTEGER NOT NULL DEFAULT 0, -- unix seconds a disappearing message goes; 0: never
	PRIMARY KEY (account_id, chat_jid, id)
);
CREATE INDEX messages_page ON messages (account_id, chat_jid, timestamp DESC, id DESC);
CREATE INDEX messages_unread ON messages (account_id, chat_jid) WHERE from_me = 0 AND status <> 'read';
CREATE INDEX messages_expiry ON messages (expires_at) WHERE expires_at > 0;
CREATE TABLE settings (
	account_id TEXT NOT NULL DEFAULT '',
	key        TEXT NOT NULL,
	value      TEXT NOT NULL,
	PRIMARY KEY (account_id, key)
);`

const schemaV2 = `
CREATE TABLE people (
	account_id  TEXT NOT NULL,
	jid         TEXT NOT NULL,
	pn_jid      TEXT NOT NULL DEFAULT '',
	full_name   TEXT NOT NULL DEFAULT '',
	push_name   TEXT NOT NULL DEFAULT '',
	avatar_id   TEXT NOT NULL DEFAULT '',
	avatar_ts   INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (account_id, jid)
);
ALTER TABLE messages ADD COLUMN mentions TEXT NOT NULL DEFAULT '';`

// Additive: rows from before v3 are not replies and keep empty strings.
const schemaV3 = `
ALTER TABLE messages ADD COLUMN quoted_id TEXT NOT NULL DEFAULT '';
ALTER TABLE messages ADD COLUMN quoted_sender TEXT NOT NULL DEFAULT '';
ALTER TABLE messages ADD COLUMN quoted_body TEXT NOT NULL DEFAULT '';
ALTER TABLE messages ADD COLUMN quoted_type TEXT NOT NULL DEFAULT '';`

// Additive: rows from before v4 have empty link preview columns, plus the local preview cache.
const schemaV4 = `
ALTER TABLE messages ADD COLUMN link_url TEXT NOT NULL DEFAULT '';
ALTER TABLE messages ADD COLUMN link_canonical TEXT NOT NULL DEFAULT '';
ALTER TABLE messages ADD COLUMN link_title TEXT NOT NULL DEFAULT '';
ALTER TABLE messages ADD COLUMN link_desc TEXT NOT NULL DEFAULT '';
ALTER TABLE messages ADD COLUMN link_thumb BLOB NOT NULL DEFAULT x'';
CREATE TABLE link_previews (
	url        TEXT PRIMARY KEY,
	status     TEXT NOT NULL DEFAULT '',
	canonical  TEXT NOT NULL DEFAULT '',
	title      TEXT NOT NULL DEFAULT '',
	desc       TEXT NOT NULL DEFAULT '',
	thumb      BLOB NOT NULL DEFAULT x'',
	fetched_at INTEGER NOT NULL DEFAULT 0
);`

// One row per sender per message: their current reaction, newest by ts (unix ms). An emoji of ”
// is a removal, kept so an older reaction arriving late cannot bring it back.
const schemaV5 = `
CREATE TABLE reactions (
	account_id TEXT NOT NULL,
	chat_jid   TEXT NOT NULL,
	message_id TEXT NOT NULL,
	sender_jid TEXT NOT NULL,
	emoji      TEXT NOT NULL,
	ts         INTEGER NOT NULL,
	PRIMARY KEY (account_id, chat_jid, message_id, sender_jid)
);`

// Additive: a chat is archived when WhatsApp's app state says so (synced with the phone).
const schemaV6 = `ALTER TABLE chats ADD COLUMN archived INTEGER NOT NULL DEFAULT 0;`

// NotMemberNotice is the system notice of a group the user is no longer in, when who removed them is unknown.
const NotMemberNotice = "You're no longer a member of this group"

// Data fix: an older build made up "~ Jun - HollaTeam removed you" notices, stamped when the chat was
// opened. They become the plain notice, dated at the chat's newest real message, and their chats go
// back to that time.
const schemaV7 = `
UPDATE messages SET body = 'You''re no longer a member of this group',
	timestamp = COALESCE((SELECT MAX(o.timestamp) FROM messages o WHERE o.account_id = messages.account_id
		AND o.chat_jid = messages.chat_jid AND o.message_type <> 'system'), timestamp)
WHERE message_type = 'system' AND body = '~ Jun - HollaTeam removed you';
UPDATE chats SET last_message_ts = (SELECT MAX(m.timestamp) FROM messages m WHERE m.account_id = chats.account_id AND m.chat_jid = chats.jid)
WHERE EXISTS (SELECT 1 FROM messages m WHERE m.account_id = chats.account_id AND m.chat_jid = chats.jid
	AND m.message_type = 'system' AND m.body = 'You''re no longer a member of this group');`

// Additive: a message is marked edited (by its author) or forwarded (from another chat).
const schemaV8 = `
ALTER TABLE messages ADD COLUMN edited INTEGER NOT NULL DEFAULT 0;
ALTER TABLE messages ADD COLUMN forwarded INTEGER NOT NULL DEFAULT 0;`

// One row per voter per poll: their selected option SHA-256 hex hashes, newest by ts (unix ms).
const schemaV9 = `
CREATE TABLE poll_votes (
	account_id   TEXT NOT NULL,
	chat_jid     TEXT NOT NULL,
	poll_id      TEXT NOT NULL,
	voter_jid    TEXT NOT NULL,
	options_json TEXT NOT NULL DEFAULT '[]',
	ts           INTEGER NOT NULL,
	PRIMARY KEY (account_id, chat_jid, poll_id, voter_jid)
);`

// Preserve the last incoming message's original type, text, and cached path when deleted for everyone.
const schemaV10 = `
ALTER TABLE messages ADD COLUMN deleted_original_type TEXT NOT NULL DEFAULT '';
ALTER TABLE messages ADD COLUMN deleted_original_body TEXT NOT NULL DEFAULT '';
ALTER TABLE messages ADD COLUMN deleted_original_path TEXT NOT NULL DEFAULT '';`

// DB wraps the SQLite handle.
type DB struct{ sql *sql.DB }

// Open opens (creating if needed) the store at path and migrates the schema.
func Open(path string) (*DB, error) {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	sqlDB, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	sqlDB.SetMaxOpenConns(2) // RAM budget
	db := &DB{sql: sqlDB}
	if err := db.migrate(); err != nil {
		sqlDB.Close()
		return nil, fmt.Errorf("store: migrate: %w", err)
	}
	return db, nil
}

// Close closes the database.
func (d *DB) Close() error { return d.sql.Close() }

func (d *DB) migrate() error {
	var v int
	if err := d.sql.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	if v > schemaVersion {
		return fmt.Errorf("the database was made by a newer Wisp (schema %d, this one knows %d): run the newer Wisp, or delete it to start over", v, schemaVersion)
	}
	if v == schemaVersion {
		return nil
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if v < 1 {
		if _, err := tx.Exec(schemaV1); err != nil {
			return err
		}
	}
	if v < 2 {
		if _, err := tx.Exec(schemaV2); err != nil {
			return err
		}
	}
	if v < 3 {
		if _, err := tx.Exec(schemaV3); err != nil {
			return err
		}
	}
	if v < 4 {
		if _, err := tx.Exec(schemaV4); err != nil {
			return err
		}
	}
	if v < 5 {
		if _, err := tx.Exec(schemaV5); err != nil {
			return err
		}
	}
	if v < 6 {
		if _, err := tx.Exec(schemaV6); err != nil {
			return err
		}
	}
	if v < 7 {
		if _, err := tx.Exec(schemaV7); err != nil {
			return err
		}
	}
	if v < 8 {
		if _, err := tx.Exec(schemaV8); err != nil {
			return err
		}
	}
	if v < 9 {
		if _, err := tx.Exec(schemaV9); err != nil {
			return err
		}
	}
	if v < 10 {
		if _, err := tx.Exec(schemaV10); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, schemaVersion)); err != nil {
		return err
	}
	return tx.Commit()
}
