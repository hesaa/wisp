package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
)

const (
	// PageSize is the number of messages per page.
	PageSize = 50
	// BatchSize is the number of rows committed per transaction on bulk insert.
	BatchSize = 100

	StatusReceived  = "received" // incoming, not yet read locally
	StatusSent      = "sent"
	StatusDelivered = "delivered"
	StatusRead      = "read"

	// statusBroadcastJID holds WhatsApp stories: stored and read by chat JID, never listed as a chat.
	statusBroadcastJID = "status@broadcast"
)

// Message is one stored message. Incoming messages are unread until Status is StatusRead.
type Message struct {
	ID        string
	ChatJID   string
	AccountID string
	SenderJID string
	Timestamp int64 // unix seconds
	Type      string
	Body      string
	MediaPath string
	Status    string
	FromMe    bool
	MediaMeta []byte // marshaled media sub-message (keys + embedded thumbnail) for on-demand download
	// Chat and sender exactly as received (an LID or a phone number), for addressing read receipts
	// back the way the server expects; empty when unknown (history, own messages).
	WireChatJID, WireSenderJID string
	ExpiresAt                  int64  // unix seconds a disappearing message goes (PurgeExpired); 0: never
	Mentions                   string // space-separated JIDs
	// The message this one replies to; all empty when it is not a reply.
	QuotedID, QuotedSender, QuotedBody, QuotedType string
	// Link preview metadata (from ExtendedTextMessage or composer); empty when absent.
	LinkURL, LinkCanonical, LinkTitle, LinkDesc string
	LinkThumb                                   []byte
	Reactions                                   []Reaction // current reactions, one per sender
	PollVotes                                   []PollVote // current poll votes, one per voter
	Edited                                      bool       // its author changed its text after sending
	Forwarded                                   bool       // sent on from another chat
	DeletedOriginalType                         string     // original message_type saved on incoming delete-for-everyone
	DeletedOriginalBody                         string     // original body/caption saved on incoming delete-for-everyone
	DeletedOriginalPath                         string     // original cached MediaPath saved on incoming delete-for-everyone
}

// Reaction is one sender's emoji on a message. As an update (SetReactions), an empty Emoji removes
// the sender's reaction.
type Reaction struct {
	ChatJID, MessageID string // only set on updates
	SenderJID, Emoji   string
	TS                 int64 // unix ms the sender reacted; only set on updates
}

// PollVote is one voter's current selections on a poll message (OptionHashes are lowercase hex SHA-256).
type PollVote struct {
	ChatJID, PollID string // only set on updates
	VoterJID        string
	OptionHashes    []string
	TS              int64 // unix ms the voter voted; only set on updates
}

// Chat is a sidebar row.
type Chat struct {
	JID           string
	Name          string
	LastMessageTS int64
	Snippet       string
	Unread        int
	LastType      string
	LastSender    string
	LastFromMe    bool
	LastMeta      []byte
	// The newest reaction in the chat when it came after the last message (the list shows it then);
	// ReactEmoji is "" for none. ReactType and ReactBody are of the message it reacts to, "" when
	// that is not stored.
	ReactEmoji, ReactSender, ReactType, ReactBody string
	ReactFromMe                                   bool
	Archived                                      bool
}

// InsertMessagesBatch stores msgs in transactions of BatchSize rows. Messages already
// stored (same account, chat, id) are ignored. Chats are created/bumped as needed
// (never for status@broadcast).
func (d *DB) InsertMessagesBatch(msgs []Message) error {
	for start := 0; start < len(msgs); start += BatchSize {
		end := min(start+BatchSize, len(msgs))
		if _, err := d.insertChunk(msgs[start:end]); err != nil {
			return err
		}
	}
	return nil
}

// InsertMessage stores one message like InsertMessagesBatch and reports whether it was new
// (false for a redelivered duplicate).
func (d *DB) InsertMessage(m Message) (bool, error) {
	n, err := d.insertChunk([]Message{m})
	return n == 1, err
}

// insertChunk inserts msgs in one transaction and returns how many were new.
func (d *DB) insertChunk(msgs []Message) (int64, error) {
	tx, err := d.sql.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	ins, err := tx.Prepare(`INSERT OR IGNORE INTO messages
		(account_id, chat_jid, id, sender_jid, timestamp, message_type, body, media_path, status, from_me, media_meta,
		 wire_chat_jid, wire_sender_jid, expires_at, mentions, quoted_id, quoted_sender, quoted_body, quoted_type,
		 link_url, link_canonical, link_title, link_desc, link_thumb, forwarded,
		 deleted_original_type, deleted_original_body, deleted_original_path)
		VALUES (?,?,?,?,?,?,?,?,?,?,COALESCE(?, x''),?,?,?,?,?,?,?,?,?,?,?,?,COALESCE(?, x''),?,?,?,?)`) // COALESCE: a nil []byte binds as NULL
	if err != nil {
		return 0, err
	}
	defer ins.Close()
	// A redelivered message whose stored copy was "unsupported" replaces it: an app that learned the
	// kind since shows it. Its status and media path stay; it is not counted as new.
	upgrade, err := tx.Prepare(`UPDATE messages SET message_type = ?4, body = ?5, media_meta = COALESCE(?6, x''),
		expires_at = ?7, mentions = ?8, quoted_id = ?9, quoted_sender = ?10, quoted_body = ?11, quoted_type = ?12,
		link_url = ?13, link_canonical = ?14, link_title = ?15, link_desc = ?16, link_thumb = COALESCE(?17, x''), forwarded = ?18
		WHERE account_id = ?1 AND chat_jid = ?2 AND id = ?3 AND message_type = 'unsupported'`)
	if err != nil {
		return 0, err
	}
	defer upgrade.Close()
	chat, err := tx.Prepare(`INSERT INTO chats (account_id, jid, last_message_ts) VALUES (?,?,?)
		ON CONFLICT(account_id, jid) DO UPDATE SET last_message_ts = MAX(last_message_ts, excluded.last_message_ts)`)
	if err != nil {
		return 0, err
	}
	defer chat.Close()
	var inserted int64
	for _, m := range msgs {
		res, err := ins.Exec(m.AccountID, m.ChatJID, m.ID, m.SenderJID, m.Timestamp, m.Type, m.Body, m.MediaPath, m.Status, m.FromMe, m.MediaMeta,
			m.WireChatJID, m.WireSenderJID, m.ExpiresAt, m.Mentions, m.QuotedID, m.QuotedSender, m.QuotedBody, m.QuotedType,
			m.LinkURL, m.LinkCanonical, m.LinkTitle, m.LinkDesc, m.LinkThumb, m.Forwarded,
			m.DeletedOriginalType, m.DeletedOriginalBody, m.DeletedOriginalPath)
		if err != nil {
			return 0, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		inserted += n
		if n == 0 && m.Type != "unsupported" {
			if _, err := upgrade.Exec(m.AccountID, m.ChatJID, m.ID, m.Type, m.Body, m.MediaMeta,
				m.ExpiresAt, m.Mentions, m.QuotedID, m.QuotedSender, m.QuotedBody, m.QuotedType,
				m.LinkURL, m.LinkCanonical, m.LinkTitle, m.LinkDesc, m.LinkThumb, m.Forwarded); err != nil {
				return 0, err
			}
		}
		if m.ChatJID == statusBroadcastJID {
			continue
		}
		if _, err := chat.Exec(m.AccountID, m.ChatJID, m.Timestamp); err != nil {
			return 0, err
		}
	}
	return inserted, tx.Commit()
}

// DeleteUnsupported removes a stored "unsupported" message that turned out not to be chat content
// (an encrypted edit, a history notice, ...); any other stored message is left alone.
func (d *DB) DeleteUnsupported(accountID, chatJID, id string) error {
	_, err := d.sql.Exec(`DELETE FROM messages WHERE account_id = ? AND chat_jid = ? AND id = ? AND message_type = 'unsupported'`,
		accountID, chatJID, id)
	return err
}

// DeleteMessage removes a stored message and its reactions (delete for me) and reports whether it
// was stored.
func (d *DB) DeleteMessage(accountID, chatJID, id string) (bool, error) {
	tx, err := d.sql.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`DELETE FROM messages WHERE account_id = ? AND chat_jid = ? AND id = ?`, accountID, chatJID, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec(`DELETE FROM reactions WHERE account_id = ? AND chat_jid = ? AND message_id = ?`, accountID, chatJID, id); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`DELETE FROM poll_votes WHERE account_id = ? AND chat_jid = ? AND poll_id = ?`, accountID, chatJID, id); err != nil {
		return false, err
	}
	return n > 0, tx.Commit()
}

// UnsupportedTimelines returns every message of the chats of accountID that hold an "unsupported"
// message, by chat, newest first; status broadcasts are left out.
func (d *DB) UnsupportedTimelines(accountID string) ([]Message, error) {
	rows, err := d.sql.Query(`SELECT `+messageCols+` FROM messages
		WHERE account_id = ?1 AND chat_jid <> ?2 AND chat_jid IN
			(SELECT chat_jid FROM messages WHERE account_id = ?1 AND message_type = 'unsupported')
		ORDER BY chat_jid, timestamp DESC, id DESC`, accountID, statusBroadcastJID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanMessages(rows)
}

// GetChatMessages returns one page (0-based) of a chat, newest first. A page past the end is empty.
func (d *DB) GetChatMessages(accountID, chatJID string, page int) ([]Message, error) {
	if page < 0 {
		page = 0
	}
	rows, err := d.sql.Query(`SELECT `+messageCols+`
		FROM messages WHERE account_id = ? AND chat_jid = ?
		ORDER BY timestamp DESC, id DESC LIMIT ? OFFSET ?`, accountID, chatJID, PageSize, page*PageSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanMessages(rows)
}

// GetMessage returns one stored message of accountID; ok is false when it is not stored.
func (d *DB) GetMessage(accountID, chatJID, id string) (m Message, ok bool, err error) {
	rows, err := d.sql.Query(`SELECT `+messageCols+` FROM messages WHERE account_id = ? AND chat_jid = ? AND id = ?`,
		accountID, chatJID, id)
	if err != nil {
		return m, false, err
	}
	defer rows.Close()
	ms, err := scanMessages(rows)
	if err != nil || len(ms) == 0 {
		return m, false, err
	}
	return ms[0], true, nil
}

const messageCols = `id, chat_jid, account_id, sender_jid, timestamp, message_type, body, media_path, status, from_me, media_meta,
		wire_chat_jid, wire_sender_jid, expires_at, mentions, quoted_id, quoted_sender, quoted_body, quoted_type,
		link_url, link_canonical, link_title, link_desc, link_thumb, edited, forwarded,
		deleted_original_type, deleted_original_body, deleted_original_path,
		(SELECT group_concat(r.sender_jid || char(31) || r.emoji, char(30)) FROM reactions r
			WHERE r.account_id = messages.account_id AND r.chat_jid = messages.chat_jid AND r.message_id = messages.id
			AND r.emoji <> ''),
		(SELECT group_concat(v.voter_jid || char(31) || v.options_json, char(30)) FROM poll_votes v
			WHERE v.account_id = messages.account_id AND v.chat_jid = messages.chat_jid AND v.poll_id = messages.id
			AND v.options_json <> '[]')`

func scanMessages(rows *sql.Rows) ([]Message, error) {
	out := []Message{}
	for rows.Next() {
		var m Message
		var reactions, pollVotes sql.NullString
		if err := rows.Scan(&m.ID, &m.ChatJID, &m.AccountID, &m.SenderJID, &m.Timestamp, &m.Type, &m.Body, &m.MediaPath, &m.Status, &m.FromMe, &m.MediaMeta,
			&m.WireChatJID, &m.WireSenderJID, &m.ExpiresAt, &m.Mentions, &m.QuotedID, &m.QuotedSender, &m.QuotedBody, &m.QuotedType,
			&m.LinkURL, &m.LinkCanonical, &m.LinkTitle, &m.LinkDesc, &m.LinkThumb, &m.Edited, &m.Forwarded,
			&m.DeletedOriginalType, &m.DeletedOriginalBody, &m.DeletedOriginalPath, &reactions, &pollVotes); err != nil {
			return nil, err
		}
		for r := range strings.SplitSeq(reactions.String, rowSep) {
			if sender, emoji, ok := strings.Cut(r, fieldSep); ok {
				m.Reactions = append(m.Reactions, Reaction{SenderJID: sender, Emoji: emoji})
			}
		}
		for v := range strings.SplitSeq(pollVotes.String, rowSep) {
			if voter, rawJSON, ok := strings.Cut(v, fieldSep); ok {
				var hashes []string
				if json.Unmarshal([]byte(rawJSON), &hashes) == nil && len(hashes) > 0 {
					m.PollVotes = append(m.PollVotes, PollVote{VoterJID: voter, OptionHashes: hashes})
				}
			}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

var statusRank = map[string]int{StatusReceived: 0, StatusSent: 1, StatusDelivered: 2, StatusRead: 3}

// rankSQL must mirror statusRank; stored statuses outside it (e.g. ”) rank lowest.
const rankSQL = `CASE status WHEN 'received' THEN 0 WHEN 'sent' THEN 1 WHEN 'delivered' THEN 2 WHEN 'read' THEN 3 ELSE -1 END`

// UpdateMessageStatus raises the status of specific messages (delivery/read receipts).
// Status never moves backwards (a late "delivered" cannot undo "read"); an unknown status is an error.
func (d *DB) UpdateMessageStatus(accountID, chatJID string, ids []string, status string) error {
	rank, ok := statusRank[status]
	if !ok {
		return fmt.Errorf("store: unknown message status %q", status)
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	st, err := tx.Prepare(`UPDATE messages SET status = ? WHERE account_id = ? AND chat_jid = ? AND id = ? AND (` + rankSQL + `) < ?`)
	if err != nil {
		return err
	}
	defer st.Close()
	for _, id := range ids {
		if _, err := st.Exec(status, accountID, chatJID, id, rank); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SetMediaPath records where a message's downloaded media was cached.
func (d *DB) SetMediaPath(accountID, chatJID, id, path string) error {
	_, err := d.sql.Exec(`UPDATE messages SET media_path = ? WHERE account_id = ? AND chat_jid = ? AND id = ?`, path, accountID, chatJID, id)
	return err
}

// MessageSender returns the sender JID of a stored message, or "" when it is not stored.
func (d *DB) MessageSender(accountID, chatJID, id string) (string, error) {
	var sender string
	err := d.sql.QueryRow(`SELECT sender_jid FROM messages WHERE account_id = ? AND chat_jid = ? AND id = ?`,
		accountID, chatJID, id).Scan(&sender)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return sender, err
}

// ReviseMessage rewrites a stored message's body after an edit. A non-empty msgType (a
// delete-for-everyone) also replaces its type, clears its mentions, and unlinks its media (keys and
// cached path; the cached file stays on disk). When an incoming message is revoked for everyone,
// its original type, body, and cached media path are preserved in deleted_original_* so the user can
// still inspect them. The link preview becomes link, the edit's own (zero for none), so no card
// outlives the text it was made for. It reports whether the row changed.
func (d *DB) ReviseMessage(accountID, chatJID, id, msgType, body, mentions string, link LinkPreview) (bool, error) {
	res, err := d.sql.Exec(`UPDATE messages SET body = ?4,
		edited = CASE WHEN ?5 = '' THEN 1 ELSE edited END,
		deleted_original_type = CASE WHEN ?5 = 'revoked' AND from_me = 0 AND message_type <> 'revoked' THEN message_type ELSE deleted_original_type END,
		deleted_original_body = CASE WHEN ?5 = 'revoked' AND from_me = 0 AND message_type <> 'revoked' THEN body ELSE deleted_original_body END,
		deleted_original_path = CASE WHEN ?5 = 'revoked' AND from_me = 0 AND message_type <> 'revoked' THEN media_path ELSE deleted_original_path END,
		message_type = COALESCE(NULLIF(?5, ''), message_type),
		media_meta = CASE WHEN ?5 = '' THEN media_meta ELSE x'' END,
		media_path = CASE WHEN ?5 = '' THEN media_path ELSE '' END,
		mentions = CASE WHEN ?5 = '' THEN ?11 ELSE '' END,
		link_url = ?6, link_canonical = ?7, link_title = ?8, link_desc = ?9, link_thumb = COALESCE(?10, x'')
		WHERE account_id = ?1 AND chat_jid = ?2 AND id = ?3
		AND (body <> ?4 OR message_type <> COALESCE(NULLIF(?5, ''), message_type) OR mentions <> CASE WHEN ?5 = '' THEN ?11 ELSE '' END)`,
		accountID, chatJID, id, body, msgType, link.URL, link.Canonical, link.Title, link.Desc, link.Thumb, mentions)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// SetReactions records reaction updates of accountID, each replacing its sender's reaction to its
// message unless the stored one is newer. The message need not be stored (yet). It returns how
// many changed.
func (d *DB) SetReactions(accountID string, rs []Reaction) (int64, error) {
	tx, err := d.sql.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	up, err := tx.Prepare(`INSERT INTO reactions (account_id, chat_jid, message_id, sender_jid, emoji, ts) VALUES (?,?,?,?,?,?)
		ON CONFLICT DO UPDATE SET emoji = excluded.emoji, ts = excluded.ts
		WHERE excluded.ts >= reactions.ts AND (excluded.emoji <> reactions.emoji OR excluded.ts > reactions.ts)`)
	if err != nil {
		return 0, err
	}
	defer up.Close()
	var changed int64
	for _, r := range rs {
		res, err := up.Exec(accountID, r.ChatJID, r.MessageID, r.SenderJID, r.Emoji, r.TS)
		if err != nil {
			return 0, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		changed += n
	}
	return changed, tx.Commit()
}

// SetPollVotes records poll vote updates of accountID, each replacing its voter's selections unless
// the stored vote is newer. Returns how many rows changed.
func (d *DB) SetPollVotes(accountID string, vs []PollVote) (int64, error) {
	if len(vs) == 0 {
		return 0, nil
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	up, err := tx.Prepare(`INSERT INTO poll_votes (account_id, chat_jid, poll_id, voter_jid, options_json, ts) VALUES (?,?,?,?,?,?)
		ON CONFLICT DO UPDATE SET options_json = excluded.options_json, ts = excluded.ts
		WHERE excluded.ts >= poll_votes.ts AND (excluded.options_json <> poll_votes.options_json OR excluded.ts > poll_votes.ts)`)
	if err != nil {
		return 0, err
	}
	defer up.Close()
	var changed int64
	for _, v := range vs {
		raw, err := json.Marshal(v.OptionHashes)
		if err != nil {
			return 0, err
		}
		if v.OptionHashes == nil {
			raw = []byte("[]")
		}
		res, err := up.Exec(accountID, v.ChatJID, v.PollID, v.VoterJID, string(raw), v.TS)
		if err != nil {
			return 0, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		changed += n
	}
	return changed, tx.Commit()
}

// MarkChatRead marks all incoming messages in the chat as read.
func (d *DB) MarkChatRead(accountID, chatJID string) error {
	return d.MarkChatReadUntil(accountID, chatJID, math.MaxInt64)
}

// MarkChatReadUntil marks the chat's incoming messages up to until (unix seconds) as read: the chat
// was read on another device then, and later messages stay unread.
func (d *DB) MarkChatReadUntil(accountID, chatJID string, until int64) error {
	_, err := d.sql.Exec(`UPDATE messages SET status = 'read' WHERE account_id = ? AND chat_jid = ? AND from_me = 0
		AND status <> 'read' AND timestamp <= ?`, accountID, chatJID, until)
	return err
}

// ClearMediaPaths forgets every download (after the media cache was cleared), so the media shows as
// downloadable again.
func (d *DB) ClearMediaPaths() error {
	_, err := d.sql.Exec(`UPDATE messages SET media_path = '' WHERE media_path <> ''`)
	return err
}

// PurgeExpired deletes every disappearing message whose time ran out by now (unix seconds), of every
// account. It returns the cached media files they pointed at, for the caller to delete, and how many
// messages went.
func (d *DB) PurgeExpired(now int64) (paths []string, n int64, err error) {
	tx, err := d.sql.Begin()
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT media_path FROM messages WHERE expires_at > 0 AND expires_at <= ? AND media_path <> ''`, now)
	if err != nil {
		return nil, 0, err
	}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			rows.Close()
			return nil, 0, err
		}
		paths = append(paths, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	res, err := tx.Exec(`DELETE FROM messages WHERE expires_at > 0 AND expires_at <= ?`, now)
	if err != nil {
		return nil, 0, err
	}
	if n, err = res.RowsAffected(); err != nil {
		return nil, 0, err
	}
	return paths, n, tx.Commit()
}

// ChatExpiration returns the disappearing-messages timer of a chat in seconds (0: off), as its newest
// message carries it.
// shortcut: a timer change shows from the next message on; store the chat's timer from
// EPHEMERAL_SETTING / group info if sends right after a change must follow it.
func (d *DB) ChatExpiration(accountID, chatJID string) (int64, error) {
	var exp int64
	err := d.sql.QueryRow(`SELECT CASE WHEN expires_at > 0 THEN expires_at - timestamp ELSE 0 END FROM messages
		WHERE account_id = ? AND chat_jid = ? ORDER BY timestamp DESC, id DESC LIMIT 1`, accountID, chatJID).Scan(&exp)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return exp, err
}

// ChatName returns a chat's stored name, "" when it has none or is not stored.
func (d *DB) ChatName(accountID, jid string) (string, error) {
	var name string
	err := d.sql.QueryRow(`SELECT name FROM chats WHERE account_id = ? AND jid = ?`, accountID, jid).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return name, err
}

// UpsertChat sets a chat's name and last-message time (time never moves backwards).
// An empty name keeps the existing one.
func (d *DB) UpsertChat(accountID, jid, name string, lastMessageTS int64) error {
	_, err := d.sql.Exec(`INSERT INTO chats (account_id, jid, name, last_message_ts) VALUES (?,?,?,?)
		ON CONFLICT(account_id, jid) DO UPDATE SET
			name = CASE WHEN excluded.name <> '' THEN excluded.name ELSE name END,
			last_message_ts = MAX(last_message_ts, excluded.last_message_ts)`, accountID, jid, name, lastMessageTS)
	return err
}

// SetArchived records whether a chat is archived, creating the chat if needed (the archive state
// can arrive before its messages).
func (d *DB) SetArchived(accountID, jid string, archived bool) error {
	_, err := d.sql.Exec(`INSERT INTO chats (account_id, jid, archived) VALUES (?,?,?)
		ON CONFLICT(account_id, jid) DO UPDATE SET archived = excluded.archived`, accountID, jid, archived)
	return err
}

// NameChatIfUnnamed names a chat (creating it if needed) only when it has no name yet; for weak
// names such as push names, which must not replace a better one.
func (d *DB) NameChatIfUnnamed(accountID, jid, name string) error {
	_, err := d.sql.Exec(`INSERT INTO chats (account_id, jid, name) VALUES (?,?,?)
		ON CONFLICT(account_id, jid) DO UPDATE SET name = CASE WHEN name = '' THEN excluded.name ELSE name END`,
		accountID, jid, name)
	return err
}

// AccountIDs returns distinct account IDs present in chats or messages.
func (d *DB) AccountIDs() ([]string, error) {
	rows, err := d.sql.Query(`SELECT DISTINCT account_id FROM chats UNION SELECT DISTINCT account_id FROM messages ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if id != "" {
			out = append(out, id)
		}
	}
	return out, rows.Err()
}

// DeleteChat removes a chat and all of its stored messages, reactions, and poll votes.
func (d *DB) DeleteChat(accountID, chatJID string) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`DELETE FROM poll_votes WHERE account_id = ? AND chat_jid = ?`,
		`DELETE FROM reactions WHERE account_id = ? AND chat_jid = ?`,
		`DELETE FROM messages WHERE account_id = ? AND chat_jid = ?`,
		`DELETE FROM chats WHERE account_id = ? AND jid = ?`,
	} {
		if _, err := tx.Exec(q, accountID, chatJID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Story is a contact with recent status updates, for the stories strip.
type Story struct {
	SenderJID string
	Name      string // the sender's chat name; "" when there is none
	LastTS    int64  // newest status update, unix seconds
}

// RecentStories returns the distinct senders of the account's status updates at or after since (unix
// seconds), newest first. The user's own updates are left out.
func (d *DB) RecentStories(accountID string, since int64) ([]Story, error) {
	rows, err := d.sql.Query(`SELECT m.sender_jid, MAX(m.timestamp) AS ts,
		COALESCE((SELECT c.name FROM chats c WHERE c.account_id = m.account_id AND c.jid = m.sender_jid), '')
		FROM messages m WHERE m.account_id = ? AND m.chat_jid = ? AND m.from_me = 0 AND m.timestamp >= ?
		GROUP BY m.sender_jid ORDER BY ts DESC, m.sender_jid`, accountID, statusBroadcastJID, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Story{}
	for rows.Next() {
		var s Story
		if err := rows.Scan(&s.SenderJID, &s.LastTS, &s.Name); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// maxStatusMessages caps one sender's stories returned by StatusMessages.
const maxStatusMessages = 50

// StatusMessages returns one sender's status updates in the account at or after since (unix
// seconds), oldest first; when there are more than maxStatusMessages, the newest ones.
func (d *DB) StatusMessages(accountID, senderJID string, since int64) ([]Message, error) {
	rows, err := d.sql.Query(`SELECT * FROM (SELECT `+messageCols+` FROM messages
		WHERE account_id = ? AND chat_jid = ? AND sender_jid = ? AND timestamp >= ?
		ORDER BY timestamp DESC, id DESC LIMIT ?) ORDER BY timestamp, id`,
		accountID, statusBroadcastJID, senderJID, since, maxStatusMessages)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanMessages(rows)
}

// ListChats returns the account's chats newest first, with snippet and derived unread count.
func (d *DB) ListChats(accountID string) ([]Chat, error) {
	rows, err := d.sql.Query(`SELECT c.jid, c.name, c.last_message_ts,
		COALESCE((SELECT body FROM messages m WHERE m.account_id = c.account_id AND m.chat_jid = c.jid
			ORDER BY timestamp DESC, id DESC LIMIT 1), ''),
		(SELECT COUNT(*) FROM messages m WHERE m.account_id = c.account_id AND m.chat_jid = c.jid
			AND m.from_me = 0 AND m.status <> 'read'), -- a literal, so messages_unread applies
		COALESCE((SELECT message_type FROM messages m WHERE m.account_id = c.account_id AND m.chat_jid = c.jid
			ORDER BY timestamp DESC, id DESC LIMIT 1), ''),
		COALESCE((SELECT sender_jid FROM messages m WHERE m.account_id = c.account_id AND m.chat_jid = c.jid
			ORDER BY timestamp DESC, id DESC LIMIT 1), ''),
		COALESCE((SELECT from_me FROM messages m WHERE m.account_id = c.account_id AND m.chat_jid = c.jid
			ORDER BY timestamp DESC, id DESC LIMIT 1), 0),
		COALESCE((SELECT media_meta FROM messages m WHERE m.account_id = c.account_id AND m.chat_jid = c.jid
			ORDER BY timestamp DESC, id DESC LIMIT 1), x''),
		COALESCE((SELECT r.emoji || char(31) || r.sender_jid || char(31) || COALESCE(t.message_type, '') || char(31) || COALESCE(t.body, '')
			FROM reactions r LEFT JOIN messages t ON t.account_id = r.account_id AND t.chat_jid = r.chat_jid AND t.id = r.message_id
			WHERE r.account_id = c.account_id AND r.chat_jid = c.jid AND r.emoji <> '' AND r.ts >= c.last_message_ts * 1000
			ORDER BY r.ts DESC LIMIT 1), ''),
		c.archived
		FROM chats c WHERE c.account_id = ? AND NOT (c.archived AND c.last_message_ts = 0) -- archived, never a message here
		ORDER BY c.last_message_ts DESC, c.jid`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Chat{}
	for rows.Next() {
		var c Chat
		var react string
		if err := rows.Scan(&c.JID, &c.Name, &c.LastMessageTS, &c.Snippet, &c.Unread,
			&c.LastType, &c.LastSender, &c.LastFromMe, &c.LastMeta, &react, &c.Archived); err != nil {
			return nil, err
		}
		if f := strings.SplitN(react, fieldSep, 4); len(f) == 4 {
			c.ReactEmoji, c.ReactSender, c.ReactType, c.ReactBody = f[0], f[1], f[2], f[3]
			c.ReactFromMe = strings.HasPrefix(c.ReactSender, accountID+"@")
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// LatestSystemMessage returns the body of the newest system message in chatJID, if any.
func (d *DB) LatestSystemMessage(accountID, chatJID string) (body string, ok bool, err error) {
	row := d.sql.QueryRow(`SELECT body FROM messages WHERE account_id = ? AND chat_jid = ? AND message_type = 'system'
		ORDER BY timestamp DESC, id DESC LIMIT 1`, accountID, chatJID)
	err = row.Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return body, true, nil
}

// MessageFilter specifies criteria for querying message logs for debugging.
type MessageFilter struct {
	AccountID string
	ChatJID   string
	Type      string // "text", "image", etc., or "" for all
	Query     string // substring search in body, sender_jid, chat_jid, or id
	Since     int64  // unix seconds; 0 means no lower bound
	Until     int64  // unix seconds; 0 means no upper bound
	Received  bool   // true to only show received messages (from_me = 0)
	Limit     int    // max rows, defaults to 100
}

// QueryMessageLogs returns messages matching filter ordered by timestamp DESC.
func (d *DB) QueryMessageLogs(f MessageFilter) ([]Message, error) {
	query := `SELECT account_id, chat_jid, id, sender_jid, timestamp, message_type, body,
		media_path, status, from_me, media_meta, wire_chat_jid, wire_sender_jid, expires_at,
		mentions, quoted_id, quoted_sender, quoted_body, quoted_type,
		link_url, link_canonical, link_title, link_desc, link_thumb
		FROM messages WHERE 1=1`
	var args []any

	if f.AccountID != "" {
		query += " AND account_id = ?"
		args = append(args, f.AccountID)
	}
	if f.ChatJID != "" {
		query += " AND chat_jid = ?"
		args = append(args, f.ChatJID)
	}
	if f.Received {
		query += " AND from_me = 0"
	}
	if f.Type == "media" {
		query += " AND message_type IN ('image', 'video', 'audio', 'document', 'sticker')"
	} else if f.Type != "" && f.Type != "all" {
		query += " AND message_type = ?"
		args = append(args, f.Type)
	}
	if f.Since > 0 {
		query += " AND timestamp >= ?"
		args = append(args, f.Since)
	}
	if f.Until > 0 {
		query += " AND timestamp <= ?"
		args = append(args, f.Until)
	}
	if f.Query != "" {
		pattern := "%" + f.Query + "%"
		query += " AND (body LIKE ? OR sender_jid LIKE ? OR chat_jid LIKE ? OR id LIKE ?)"
		args = append(args, pattern, pattern, pattern, pattern)
	}
	query += " ORDER BY timestamp DESC"
	limit := f.Limit
	if limit <= 0 {
		limit = 100
	}
	query += " LIMIT ?"
	args = append(args, limit)

	rows, err := d.sql.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Message
	for rows.Next() {
		var m Message
		var fromMe int
		if err := rows.Scan(&m.AccountID, &m.ChatJID, &m.ID, &m.SenderJID, &m.Timestamp, &m.Type,
			&m.Body, &m.MediaPath, &m.Status, &fromMe, &m.MediaMeta, &m.WireChatJID, &m.WireSenderJID,
			&m.ExpiresAt, &m.Mentions, &m.QuotedID, &m.QuotedSender, &m.QuotedBody, &m.QuotedType,
			&m.LinkURL, &m.LinkCanonical, &m.LinkTitle, &m.LinkDesc, &m.LinkThumb); err != nil {
			return nil, err
		}
		m.FromMe = fromMe != 0
		out = append(out, m)
	}
	return out, rows.Err()
}

// Separators of the reactions column of messageCols: char(30) between reactions, char(31) between
// a sender and their emoji.
const rowSep, fieldSep = string(rune(30)), string(rune(31))
