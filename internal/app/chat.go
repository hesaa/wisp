package app

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"image"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/lxn/win"
	"go.mau.fi/whatsmeow"
	"golang.org/x/sys/windows"

	"wa-go/internal/linkify"
	"wa-go/internal/linkpreview"
	"wa-go/internal/media"
	"wa-go/internal/notify"
	"wa-go/internal/store"
	"wa-go/internal/ui"
	"wa-go/internal/whatsapp"
)

// gifHTTP downloads picked GIFs, through the proxy in Settings.
var gifHTTP = newGIFClient(ui.GIFTransport, time.Minute)

// showChatPane shows the chat and the input bar, the details view, or the empty state.
func (a *App) showChatPane(open bool) {
	a.empty.SetVisible(!open)
	a.chat.SetVisible(open && !a.viewing && !a.showingInfo)
	a.bar.SetVisible(open && !a.viewing && !a.showingInfo)
	if a.info != nil {
		a.info.SetVisible(open && a.showingInfo)
	}
}

// saveCurrentDraft saves any typed text in the input bar as the draft for the open chat.
func (a *App) saveCurrentDraft() {
	if a.v.open.jid == "" || a.bar == nil || a.v.isNotMember(a.v.open) {
		return
	}
	text := a.bar.Text()
	a.v.setDraft(a.v.open, text)
	a.side.Model().SetDraft(a.v.open.jid, text)
}

// isGroupNotMemberDB reports whether c's latest system notice in the local database records
// that the user was removed from or left the group.
func (a *App) isGroupNotMemberDB(c chatRef) bool {
	if a.db == nil || !isGroup(c.jid) {
		return false
	}
	body, ok, err := a.db.LatestSystemMessage(c.acct, c.jid)
	if err != nil || !ok {
		return false
	}
	lower := strings.ToLower(body)
	return strings.Contains(lower, "removed you") ||
		strings.Contains(lower, "no longer a member") ||
		strings.Contains(lower, "you left")
}

// closeActiveChat closes the active conversation and shows the empty pane.
func (a *App) closeActiveChat() {
	if a.locked || a.page != pageChats || a.v.open.jid == "" {
		return
	}
	a.saveCurrentDraft()
	a.closeMedia()
	a.closeInfo()
	a.bar.Reset()
	a.v.openChat(chatRef{})
	a.side.Model().Select("")
	a.showChatPane(false)
	if !a.sideVisible {
		a.sideVisible = true
		a.side.SetVisible(true)
		a.rail.SetNav(ui.NavChats)
	}
	a.side.FocusSearch()
}

// canOpenChat is whether openChat may open jid: any JID of the active account counts, known to the
// chat list or not (a number never chatted with opens blank), but nothing opens behind the lock.
func (a *App) canOpenChat(acct, jid string) bool {
	return !a.locked && acct != "" && jid != "" && acct == a.v.active
}

// openChat opens acct's chat jid (named name, or as the chat list names it): its newest page loads
// off the UI thread, and it is marked read. Opening the open chat again only reads it and focuses
// the input box, so a draft survives.
func (a *App) openChat(acct, jid, name string) {
	if !a.canOpenChat(acct, jid) {
		return
	}
	c := chatRef{acct, jid}
	a.side.Model().Select(jid)
	a.closeMedia()
	a.closeInfo()
	_ = notify.ClearChatToasts("Wisp.App", jid, acct)
	if isGroup(c.jid) && !a.v.isNotMember(c) && a.isGroupNotMemberDB(c) {
		a.v.setNotMember(c, true)
	}
	if c == a.v.open {
		if a.chatUnread(jid) > 0 {
			a.markChatRead(c)
		}
		if !a.v.isNotMember(c) {
			a.bar.Focus()
		}
		return
	}
	if name == "" {
		name = a.chatName(acct, jid)
	}
	a.saveCurrentDraft()
	a.bar.Reset() // before the switch: it may still tell the chat being left that typing stopped
	if a.v.isNotMember(c) {
		a.v.clearDraft(c)
		a.side.Model().SetDraft(c.jid, "")
		a.bar.SetReadOnlyNotice("You can't send messages to this group because you're no longer a member.")
	} else {
		a.bar.SetReadOnlyNotice("")
		if d := a.v.draft(c); d != "" {
			a.bar.SetDraft(d)
			a.side.Model().SetDraft(c.jid, d)
		}
		a.bar.Focus()
	}
	a.loadMentions(c)
	a.loadChat(c, name)
	a.showChatPane(true)
}

// loadChat shows c in the chat view from its newest page, read off the UI thread once disappeared
// messages are gone, and marks it read. The input bar is left alone.
func (a *App) loadChat(c chatRef, name string) {
	gen := a.v.openChat(c)
	previews := a.cfg[ui.KeyLinkPreviews] != "false" // read here: cfg belongs to the UI thread
	go func() {
		purged := a.purgeExpired()
		page, err := a.db.GetChatMessages(c.acct, c.jid, 0)
		dropMissingMedia(page)
		a.cachedPreviews(page, previews)
		a.mw.Synchronize(func() {
			if purged {
				for _, acct := range a.rail.Model().Accounts() {
					a.reloadList(acct)
				}
			}
			if !a.v.firstPageShown(gen) {
				return // another chat, or this one again, was opened meanwhile
			}
			logErr("open chat", err) // shown empty then
			a.chat.SetChat(c.acct, c.jid, name, isGroup(c.jid), page)
			for _, m := range a.v.pending {
				a.chat.Upsert(m)
			}
			a.v.pending = nil
			if a.foreground() { // not read behind the lock page, nor while hidden
				a.markChatRead(c)
			}
		})
	}()
}

// purgeExpired deletes the disappearing messages whose time is up, with their downloads, and
// reports whether any went. Off the UI thread.
func (a *App) purgeExpired() bool {
	paths, n, err := a.db.PurgeExpired(time.Now().Unix())
	logErr("disappearing messages", err)
	for _, p := range paths {
		logErr("disappearing media", a.cache.Remove(p))
	}
	return n > 0
}

// cacheCleared forgets every download and resets avatar timestamps after Clear Cache in Settings,
// and shows the open chat again.
func (a *App) cacheCleared() {
	go func() {
		err := errors.Join(a.db.ClearMediaPaths(), a.db.ResetAvatars(), a.db.ClearLinkPreviews())
		a.mw.Synchronize(func() {
			logErr("forget downloads and avatars", err) // the views still treat a missing file as not downloaded
			if a.avatars != nil {
				a.avatars.Dispose()
			}
			if a.side != nil {
				a.side.Invalidate()
			}
			if a.chat != nil {
				a.chat.Invalidate()
			}
			if a.info != nil {
				a.info.Invalidate()
			}
			if a.rail != nil {
				a.rail.Invalidate()
			}
			if c := a.v.open; c.jid != "" {
				a.loadChat(c, a.chatName(c.acct, c.jid))
			}
		})
	}()
}

// loadPrevious answers the chat view's request for the open chat's next older page. A request the
// view makes while it still shows the chat before is not answered: SetChat resets it.
func (a *App) loadPrevious() {
	c, page, gen, ok := a.v.nextPage()
	previews := a.cfg[ui.KeyLinkPreviews] != "false"
	if !ok {
		return
	}
	go func() {
		msgs, err := a.db.GetChatMessages(c.acct, c.jid, page)
		dropMissingMedia(msgs)
		a.cachedPreviews(msgs, previews)
		a.mw.Synchronize(func() {
			if !a.v.current(gen) {
				return // the chat was closed or opened again meanwhile
			}
			logErr("older messages", err) // answered as the end of the history: no retry loop
			if len(msgs) == 0 {
				a.chat.NoMoreHistory(c.acct, c.jid)
			} else {
				a.chat.PrependPage(c.acct, c.jid, msgs)
			}
		})
	}()
}

// markChatRead marks c read: on screen at once, then in the store, then on WhatsApp for its newest
// unread messages (only the user's own devices hear of it when the account's read receipts are off).
func (a *App) markChatRead(c chatRef) {
	_ = notify.ClearChatToasts("Wisp.App", c.jid, c.acct)
	a.v.writeStarted(c.acct) // until it is stored, a reloaded chat list would bring the badge back
	if a.side.Model().Account() == c.acct {
		a.side.Model().MarkRead(c.jid)
		a.v.unread[c.acct] = a.side.Model().Unread()
		a.showUnread()
	}
	go func() {
		// shortcut: receipts cover the newest page only; read the unread rows by query if >50 unread matters
		page, err := a.db.GetChatMessages(c.acct, c.jid, 0)
		if err == nil {
			err = a.db.MarkChatRead(c.acct, c.jid)
		}
		a.writeDone(c.acct)
		if err != nil {
			logErr("mark read", err)
			return
		}
		a.sendReceipts(c.acct, unreadIncoming(page))
	}()
}

// markMessageRead marks one message read (a message arriving in the chat being looked at, or a
// status that was viewed), with a read receipt (read-self when the account's are off).
func (a *App) markMessageRead(m store.Message) {
	a.v.writeStarted(m.AccountID)
	go func() {
		err := a.db.UpdateMessageStatus(m.AccountID, m.ChatJID, []string{m.ID}, store.StatusRead)
		a.writeDone(m.AccountID)
		if err != nil {
			logErr("mark read", err)
			return
		}
		a.sendReceipts(m.AccountID, []store.Message{m})
	}()
}

// writeDone tells the UI thread a mark-read write of acct ended (off the UI thread); a chat list
// reload dropped meanwhile runs now.
func (a *App) writeDone(acct string) {
	a.mw.Synchronize(func() {
		if a.v.writeDone(acct) {
			a.reloadList(acct)
		}
	})
}

// sendReceipts tells WhatsApp msgs of acct were read: the senders too while acct's read receipts
// are on; otherwise, or when that setting cannot be read, only the user's own devices (read-self),
// which keeps them in sync without revealing anything. Off the UI thread.
func (a *App) sendReceipts(acct string, msgs []store.Message) {
	if len(msgs) == 0 {
		return
	}
	v, err := ui.Setting(a.db, acct, ui.KeyReadReceipts)
	logErr("read receipts setting (own devices only)", err)
	ctx, cancel := context.WithTimeout(context.Background(), netTimeout)
	defer cancel()
	logErr("read receipts", a.mgr.MarkRead(ctx, msgs, selfOnlyReceipts(v, err)))
}

// needMedia downloads a message's media for the chat view or the status viewer, once at a time per
// message, and hands the file to whichever of them still shows it.
func (a *App) needMedia(m store.Message) {
	k := mediaKey{m.AccountID, m.ChatJID, m.ID}
	ctx, cancel := context.WithTimeout(context.Background(), mediaTimeout)
	if !a.inflight.start(k, cancel) {
		cancel()
		return
	}
	if a.v.loaded && a.v.open == (chatRef{m.AccountID, m.ChatJID}) {
		a.chat.SetDownloading(m.ID, true)
	}
	go func() {
		path, err := a.mgr.DownloadMediaProgress(ctx, m, func(pct int) {
			a.mw.Synchronize(func() {
				if a.v.loaded && a.v.open == (chatRef{m.AccountID, m.ChatJID}) {
					a.chat.SetDownloadProgress(m.ID, pct)
					if a.viewing {
						a.media.SetDownloadProgress(m.ID, pct)
					}
				}
			})
		})
		cancel()
		a.mw.Synchronize(func() {
			a.inflight.done(k)
			shown := a.v.loaded && a.v.open == (chatRef{m.AccountID, m.ChatJID}) // IDs repeat across accounts
			if err != nil {
				if !errors.Is(err, context.Canceled) {
					logErr("download "+m.ID, err)
				}
				if shown {
					a.chat.SetDownloading(m.ID, false)
				}
				if shown && a.viewing {
					a.media.SetDownloadError(m.ID, err)
				}
				return
			}
			if shown {
				a.chat.SetMediaPath(m.ID, path)
				if a.viewing {
					a.media.SetMediaPath(m.ID, path)
				}
			}
			if a.statusSet != nil && a.statusAcct == m.AccountID && m.ChatJID == statusBroadcast {
				a.statusSet(m.ID, path)
			}
		})
	}()
}

// cancelMedia stops the download of m's media, if it runs.
func (a *App) cancelMedia(m store.Message) {
	a.inflight.stop(mediaKey{m.AccountID, m.ChatJID, m.ID})
}

// openMedia opens a chat's media message: photos, stickers and videos in the media view, which asks
// for their download itself; anything else in its Windows program, once downloaded.
func (a *App) openMedia(m store.Message) {
	if a.locked {
		return // nothing is shown, opened or sent behind the lock page
	}
	switch {
	case targetFor(m) != targetExternal:
		msgs := a.chat.Messages()
		i := slices.IndexFunc(msgs, func(x store.Message) bool { return x.ID == m.ID })
		if i < 0 {
			return
		}
		a.closeInfo()
		a.viewing = true
		a.chat.SetVisible(false)
		a.bar.SetVisible(false)
		a.media.SetVisible(true)
		a.media.Open(msgs, i, a.mediaSender)
	case m.MediaPath == "" || media.Missing(m.MediaPath):
		a.needMedia(m)
	default:
		a.openFile(m.MediaPath)
	}
}

// closeMedia closes the media view, dropping its picture, and shows the chat again where it was.
func (a *App) closeMedia() {
	if !a.viewing {
		return
	}
	a.viewing = false
	a.media.Close()
	a.media.SetVisible(false)
	a.chat.SetVisible(true)
	a.bar.SetVisible(true)
	if !a.locked && a.mw.Visible() && !win.IsIconic(a.mw.Handle()) { // not into a window off screen
		a.chat.Focus()
	}
}

// mediaSender names who sent m, for the media view.
func (a *App) mediaSender(m store.Message) string {
	switch {
	case m.FromMe:
		return "You"
	case isGroup(m.ChatJID):
		return a.label(m.AccountID, m.SenderJID)
	}
	return a.label(m.AccountID, m.ChatJID)
}

// openTypesKey is the app-global setting listing the file types (".mod .xyz") opened without asking.
const openTypesKey = "open_types"

// openFile opens a downloaded file with its Windows program. A type the cache opens only when asked
// is asked about first, unless remembered; a file the cache refuses to open is reported.
func (a *App) openFile(path string) {
	if a.locked {
		return // nothing is shown, opened or sent behind the lock page
	}
	err := a.cache.OpenInDefaultApp(path, false)
	var unlisted *media.UnlistedError
	if errors.As(err, &unlisted) {
		types, _, terr := a.db.GetSetting("", openTypesKey)
		logErr("read open types", terr)
		known := slices.Contains(strings.Fields(types), unlisted.Ext)
		if !known {
			ok, remember, cerr := ui.ConfirmRemember(a.front(), a.pal, "Open this file?",
				"This file has the "+unlisted.Ext+" extension. Are you sure you want to open it?", "Open", "Remember for this file type")
			if logErr("ask to open", cerr); !ok || a.locked {
				return
			}
			if remember {
				logErr("save open types", a.db.SetSetting("", openTypesKey, strings.TrimSpace(types+" "+unlisted.Ext)))
			}
		}
		err = a.cache.OpenInDefaultApp(path, true)
	}
	if err != nil {
		logErr("open media", err)
		a.alert("This file was not opened: " + err.Error())
	}
}

// send sends text to the open chat; the stored message comes back as a MessageEvent. Failed, the
// text goes back in the box if its chat is still open and nothing new was typed.
func (a *App) send(text string) {
	if a.locked || a.v.isNotMember(a.v.open) {
		return // nothing is shown, opened or sent behind the lock page
	}
	c := a.v.open
	if m, ok := a.bar.TakeEdit(); ok {
		a.sendEdit(c, m, text)
		return
	}
	a.v.clearDraft(c)
	a.side.Model().SetDraft(c.jid, "")
	reply := a.takeReply()
	wire, mentions := a.bar.WireMentions(text) // @Name as typed becomes @<number> on the wire
	var preview *whatsapp.LinkPreview
	if p := a.bar.ActiveLinkPreview(); p != nil && a.cfg[ui.KeyLinkPreviews] != "false" {
		preview = &whatsapp.LinkPreview{MatchedText: p.URL, CanonicalURL: p.Canonical, Title: p.Title, Description: p.Desc, Thumb: p.Thumb}
	}
	a.sendOff("Message not sent", func(ctx context.Context) error {
		_, err := a.mgr.SendTextWithPreview(ctx, c.acct, c.jid, wire, reply, mentions, preview)
		if isNotInGroup(err) {
			a.mw.Synchronize(func() {
				a.setGroupNotMember(c)
			})
			return nil
		}
		return err
	}, netTimeout, func() {
		if a.v.isNotMember(c) {
			return
		}
		if a.v.open == c {
			a.bar.Restore(text)
			if _, replying := a.bar.ReplyTarget(); reply != nil && !replying {
				a.bar.SetReply(*reply, a.replyAuthor(*reply))
			}
		} else {
			a.v.setDraft(c, text)
			a.side.Model().SetDraft(c.jid, text)
		}
	})
}

// takeReply is the message the input bar's next one replies to (nil for none), no longer pending.
func (a *App) takeReply() *store.Message {
	m, ok := a.bar.ReplyTarget()
	if !ok {
		return nil
	}
	a.bar.ClearReply()
	return &m
}

// reply starts a reply to m of the open chat in the input bar.
func (a *App) reply(m store.Message) {
	if a.locked || !replyAllowed(m, a.v.open, a.v.loaded) {
		return // nothing is shown, opened or sent behind the lock page
	}
	a.bar.SetReply(m, a.replyAuthor(m))
	a.bar.Focus()
}

// react sets the user's reaction to m of the open chat to emoji ("" takes it back). The bubble
// follows when the manager stores it (whatsapp.ReactionEvent).
func (a *App) react(m store.Message, emoji string) {
	if a.locked || !replyAllowed(m, a.v.open, a.v.loaded) {
		return
	}
	a.sendOff("Reaction not sent", func(ctx context.Context) error { return a.mgr.React(ctx, m, emoji) }, netTimeout, nil)
}

// startEdit puts the user's own message m of the open chat in the input bar to be edited.
func (a *App) startEdit(m store.Message) {
	if a.locked || !replyAllowed(m, a.v.open, a.v.loaded) {
		return
	}
	a.bar.SetEdit(m)
	a.bar.Focus()
}

// sendEdit makes text the new text of the user's message m in chat c; a failed edit goes back in
// the bar while c stays open. The bubble follows when the manager stores it (whatsapp.RevisedEvent).
// shortcut: plain text only; @mentions and link previews of the new text are not sent.
func (a *App) sendEdit(c chatRef, m store.Message, text string) {
	a.sendOff("Message not edited", func(ctx context.Context) error { return a.mgr.Edit(ctx, m, text) }, netTimeout, func() {
		if a.v.open == c {
			a.bar.SetEdit(m)
			a.bar.SetDraft(text)
		}
	})
}

// forwardMessages asks for a chat of the same account and forwards msgs there, oldest first, one
// after another so they arrive in order. The open chat stays open.
func (a *App) forwardMessages(msgs []store.Message) {
	if a.locked || len(msgs) == 0 {
		return
	}
	acct := msgs[0].AccountID
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), netTimeout)
		contacts, err := a.mgr.Contacts(ctx, acct)
		cancel()
		a.mw.Synchronize(func() {
			logErr("contacts", err) // the picker still lists the chats
			if acct != a.v.active || a.locked {
				return
			}
			logErr("forward", ui.RunNewChat(a.mw, a.pal, "Forward to", a.side.Model().Chats(), contacts, func(jid string) {
				a.sendOff("Message not forwarded", func(ctx context.Context) error {
					var errs []error
					for _, m := range msgs {
						if _, err := a.mgr.Forward(ctx, m, jid); err != nil {
							errs = append(errs, err)
						}
					}
					return errors.Join(errs...)
				}, netTimeout*time.Duration(len(msgs)), nil)
			}))
		})
	}()
}

// deleteMessage deletes m, after asking, for everyone or only from the user's own devices.
func (a *App) deleteMessage(m store.Message, everyone bool) {
	if a.locked || !replyAllowed(m, a.v.open, a.v.loaded) {
		return
	}
	question, text := "Delete for me?", "The message is removed from your devices. Others in the chat still see it."
	if everyone {
		question, text = "Delete for everyone?", "Everyone in the chat sees \"This message was deleted\" in its place."
	}
	ok, err := ui.Confirm(a.mw, a.pal, question, text, "Delete")
	if logErr("delete confirm", err); !ok {
		return
	}
	a.sendOff("Message not deleted", func(ctx context.Context) error {
		if everyone {
			return a.mgr.Revoke(ctx, m)
		}
		return a.mgr.DeleteForMe(ctx, m)
	}, netTimeout, nil)
}

// replyAuthor names m's sender for the reply banner.
func (a *App) replyAuthor(m store.Message) string {
	if m.FromMe {
		return "yourself"
	}
	stored := ""
	if !isGroup(m.ChatJID) {
		stored = a.chatName(m.AccountID, m.ChatJID)
	}
	return a.dir(m.AccountID).Name(m.SenderJID, stored)
}

// hasMessage reports whether the open chat has message id stored, for a jump to a reply's original.
// shortcut: one primary-key lookup on the UI thread per click on a quote; move it off the thread if
// it ever stalls.
func (a *App) hasMessage(id string) bool {
	_, ok, err := a.db.GetMessage(a.v.open.acct, a.v.open.jid, id)
	logErr("quoted message", err)
	return ok
}

// loadMentions gives the input bar the members of group c to offer for a mention, named by the
// directory. The manager keeps a looked-up group's participants in memory, so this asks the network
// once per group; it runs again when the people directory changes (names, joins, leaves).
func (a *App) loadMentions(c chatRef) {
	if !isGroup(c.jid) || a.mgr == nil {
		return
	}
	bg := a.bg
	if bg == nil {
		bg = context.Background()
	}
	go func() {
		ctx, cancel := context.WithTimeout(bg, netTimeout)
		defer cancel()
		jids, err := a.mgr.GroupParticipants(ctx, c.acct, c.jid)
		a.mw.Synchronize(func() {
			if err != nil {
				logErr("group members", err)
				if isNotInGroup(err) {
					a.setGroupNotMember(c)
				}
				return
			}
			if a.v.isNotMember(c) {
				a.v.setNotMember(c, false)
				if a.v.open == c && !a.locked {
					a.bar.SetReadOnlyNotice("")
				}
			}
			if a.v.open == c && !a.locked {
				a.bar.SetGroupParticipants(mentionMembers(jids, c.acct, a.dir(c.acct)))
			}
		})
	}()
}

// attach sends picked or pasted files to the open chat, one after another in their order, and calls
// done (may be nil) when it is through. A pending reply goes with the first. The first failure
// stops it: the files after it are not sent.
func (a *App) attach(files []ui.Attachment, done func()) {
	c := a.v.open
	if a.locked || c.jid == "" || a.v.isNotMember(c) {
		if done != nil {
			done()
		}
		return // nothing is shown, opened or sent behind the lock page
	}
	reply := a.takeReply()
	a.sendOff("File not sent", func(ctx context.Context) error {
		if done != nil {
			defer done()
		}
		for i, f := range files {
			if _, err := a.mgr.SendMedia(ctx, c.acct, c.jid, f.Path, f.Caption, reply); err != nil {
				if isNotInGroup(err) {
					a.mw.Synchronize(func() {
						a.setGroupNotMember(c)
					})
					return nil
				}
				if rest := len(files) - i - 1; rest > 0 {
					return fmt.Errorf("%s: %w (%d more not sent)", filepath.Base(f.Path), err, rest)
				}
				return fmt.Errorf("%s: %w", filepath.Base(f.Path), err)
			}
			reply = nil
		}
		return nil
	}, time.Duration(len(files))*mediaTimeout, nil)
}

// sendGIF downloads a picked GIPHY MP4 (allowlist checked again, size capped) and sends it to the
// open chat as a GIF.
func (a *App) sendGIF(mp4URL string) {
	if a.locked || a.v.isNotMember(a.v.open) {
		return // nothing is shown, opened or sent behind the lock page
	}
	c := a.v.open
	a.sendOff("GIF not sent", func(ctx context.Context) error {
		tmp, err := fetchGIF(ctx, gifHTTP, mp4URL, maxGIFBytes)
		if err != nil {
			return err
		}
		defer func() { logErr("remove GIF", os.Remove(tmp)) }()
		_, err = a.mgr.SendGIF(ctx, c.acct, c.jid, tmp, nil, 0, 0)
		return err
	}, mediaTimeout, nil)
}

// sendOff runs send off the UI thread and reports its failure to the user as what, after failed
// (UI thread; may be nil).
func (a *App) sendOff(what string, send func(ctx context.Context) error, timeout time.Duration, failed func()) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		err := send(ctx)
		cancel()
		if err != nil {
			log.Printf("app: %s: %v", what, err)
			a.mw.Synchronize(func() {
				if failed != nil {
					failed()
				}
				a.alert(what + ": " + err.Error())
			})
		}
	}()
}

// typing tells the open chat the user is typing (or stopped), unless ghost typing is on or the user
// appears offline.
func (a *App) typing(composing bool) {
	if a.locked || a.v.isNotMember(a.v.open) {
		return // nothing is shown, opened or sent behind the lock page
	}
	c := a.v.open
	if c.jid == "" || !typingOn(a.cfg[ui.KeyGhostTyping], a.cfg[ui.KeyAppearOffline]) {
		return
	}
	a.queueTyping(func(ctx context.Context) error { return a.mgr.SetTyping(ctx, c.acct, c.jid, composing) })
}

// newChat fetches the active account's contacts off the UI thread, then shows the New Chat picker.
func (a *App) newChat() {
	if a.locked {
		return // nothing is shown, opened or sent behind the lock page
	}
	acct := a.v.active
	if acct == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), netTimeout)
		contacts, err := a.mgr.Contacts(ctx, acct)
		cancel()
		a.mw.Synchronize(func() {
			logErr("contacts", err) // the picker still lists the chats
			if acct != a.v.active || a.locked {
				return
			}
			logErr("new chat", ui.RunNewChat(a.mw, a.pal, "New chat", a.side.Model().Chats(), contacts, func(jid string) {
				a.openChat(acct, jid, contactName(contacts, jid))
			}))
		})
	}()
}

func contactName(contacts []whatsapp.Contact, jid string) string {
	for _, c := range contacts {
		if c.JID == jid {
			return c.Name
		}
	}
	return ""
}

// openStory shows sender's status updates of the last 24 hours in the status viewer.
func (a *App) openStory(sender string) {
	if a.locked {
		return // nothing is shown, opened or sent behind the lock page
	}
	acct, name := a.v.active, ""
	for _, s := range a.stories {
		if s.SenderJID == sender {
			name = s.Name
		}
	}
	go func() {
		msgs, err := a.db.StatusMessages(acct, sender, time.Now().Add(-24*time.Hour).Unix())
		dropMissingMedia(msgs)
		a.mw.Synchronize(func() {
			logErr("status updates", err)
			if acct != a.v.active || len(msgs) == 0 || a.statusSet != nil || a.locked {
				return
			}
			a.statusAcct = acct
			logErr("status viewer", ui.RunStatusView(a.mw, a.pal, sender, name, msgs, ui.StatusCallbacks{
				OnNeedMedia: a.needMedia, OnOpenMedia: a.openFile, OnViewed: a.markMessageRead,
				Opened: func(set func(id, path string)) { a.statusSet = set },
			}))
			a.statusSet = nil
		})
	}()
}

// senderName names a group member in the chat view.
func (a *App) senderName(jid string) string { return a.chatName(a.v.active, jid) }

// openInfo opens the details view for the currently open chat.
func (a *App) openInfo() {
	c := a.v.open
	if c.jid == "" || a.info == nil {
		return
	}
	a.closeMedia()
	a.showingInfo = true
	a.showChatPane(true)
	name, _ := a.db.ChatName(c.acct, c.jid)
	if name == "" {
		name = a.chatName(c.acct, c.jid)
	}
	chat := store.Chat{JID: c.jid, Name: name}
	a.info.Open(chat, a.dir(c.acct))
	a.loadInfo(c.jid)
}

// closeInfo closes the details view and shows the chat again.
func (a *App) closeInfo() {
	if !a.showingInfo {
		return
	}
	a.infoGen++
	a.showingInfo = false
	if a.info != nil {
		a.info.Close()
	}
	if c := a.v.open; c.jid != "" {
		a.showChatPane(true)
	}
}

// loadInfo fetches contact or group details asynchronously.
func (a *App) loadInfo(jid string) {
	c := a.v.open
	if c.jid != jid || a.mgr == nil {
		return
	}
	a.infoGen++
	gen := a.infoGen
	acct := c.acct
	isGroup := strings.HasSuffix(jid, "@g.us")

	go func() {
		bg := a.bg
		if bg == nil {
			bg = context.Background()
		}
		ctx, cancel := context.WithTimeout(bg, 20*time.Second)
		defer cancel()

		if isGroup {
			details, err := a.mgr.GroupDetails(ctx, acct, jid)
			a.mw.Synchronize(func() {
				if gen != a.infoGen || !a.showingInfo || a.v.open.jid != jid {
					return
				}
				if err != nil {
					a.info.SetError(jid)
					return
				}
				var members []ui.InfoMember
				for _, m := range details.Members {
					members = append(members, ui.InfoMember{JID: m.JID, Admin: m.Admin})
				}
				a.info.SetGroup(jid, ui.GroupInfo{
					Description: details.Description,
					Members:     members,
				})
			})
		} else {
			about, err := a.mgr.About(ctx, acct, jid)
			a.mw.Synchronize(func() {
				if gen != a.infoGen || !a.showingInfo || a.v.open.jid != jid {
					return
				}
				if err != nil {
					a.info.SetError(jid)
					return
				}
				a.info.SetAbout(jid, about)
			})
		}

		// Also query full profile picture
		pic, ok, err := a.mgr.ProfilePicture(ctx, acct, jid, "", true)
		if err == nil && ok && pic.URL != "" {
			data, err := a.mgr.FetchPicture(ctx, pic.URL)
			if err == nil && len(data) > 0 {
				img, _, err := image.Decode(bytes.NewReader(data))
				if err == nil {
					a.mw.Synchronize(func() {
						if gen == a.infoGen && a.showingInfo && a.v.open.jid == jid {
							a.info.SetPicture(jid, img)
						}
					})
				}
			}
		}
	}()
}

func isNotInGroup(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, whatsmeow.ErrNotInGroup) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not participating in that group") ||
		strings.Contains(msg, "not-authorized") ||
		strings.Contains(msg, "not in group") ||
		strings.Contains(msg, "forbidden") ||
		strings.Contains(msg, "server returned error 401") ||
		strings.Contains(msg, "server returned error 403")
}

// setGroupNotMember puts the chat into non-member state: disables message composer, shows
// the read-only banner matching WhatsApp, and ensures a removal system notice is displayed.
func (a *App) setGroupNotMember(c chatRef) {
	a.v.setNotMember(c, true)
	a.v.clearDraft(c)
	if a.side != nil && a.side.Model() != nil {
		a.side.Model().SetDraft(c.jid, "")
	}
	if a.v.open == c && a.bar != nil {
		a.bar.Reset()
		a.bar.SetReadOnlyNotice("You can't send messages to this group because you're no longer a member.")
	}
	if a.db == nil {
		return
	}
	go func() {
		hasSystem := false
		now := time.Now().Unix()
		if msgs, err := a.db.GetChatMessages(c.acct, c.jid, 0); err == nil {
			if len(msgs) > 0 { // newest first: the notice goes last without moving the chat up the list
				now = msgs[0].Timestamp
			}
			for _, m := range msgs {
				if m.Type == "system" && (strings.Contains(m.Body, "removed you") || strings.Contains(m.Body, "no longer a member") || strings.Contains(m.Body, "You left")) {
					hasSystem = true
					break
				}
			}
		}
		if !hasSystem {
			// who removed the user and when is unknown here (the GroupInfo event, which knows, wrote no notice)
			notice := store.NotMemberNotice
			sysMsg := store.Message{
				AccountID: c.acct,
				ChatJID:   c.jid,
				ID:        fmt.Sprintf("sys_%d", time.Now().UnixNano()),
				Type:      "system",
				Body:      notice,
				Timestamp: now,
				Status:    store.StatusRead,
			}
			_, _ = a.db.InsertMessage(sysMsg)
			a.mw.Synchronize(func() {
				if a.v.open == c {
					a.chat.Upsert(sysMsg)
				}
				a.side.Model().ApplyMessage(sysMsg)
			})
		}
	}()
}

// linkNoneTTL is how long a fetch that found no preview is remembered before it is tried again.
const linkNoneTTL = 24 * time.Hour

// openableURL is raw when it is an http(s) URL with a host: the only links handed to the shell.
func openableURL(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", false
	}
	return u.String(), true
}

// openLink opens an http(s) link in the default browser.
func (a *App) openLink(raw string) {
	if a.locked {
		return
	}
	u, ok := openableURL(raw)
	if !ok {
		return
	}
	verb, target := windows.StringToUTF16Ptr("open"), windows.StringToUTF16Ptr(u)
	logErr("open link", windows.ShellExecute(0, verb, target, nil, nil, windows.SW_SHOWNORMAL))
}

// onUI runs fn on the UI thread (directly when there is no window, as in tests).
func (a *App) onUI(fn func()) {
	if a.mw == nil {
		fn()
		return
	}
	a.mw.Synchronize(fn)
}

// votePoll submits the user's selected options for poll m.
func (a *App) votePoll(m store.Message, optionNames []string) {
	if a.locked || !replyAllowed(m, a.v.open, a.v.loaded) {
		return
	}
	a.sendOff("Vote not sent", func(ctx context.Context) error { return a.mgr.VotePoll(ctx, m, optionNames) }, netTimeout, nil)
}

// previewGroupInvite fetches group metadata for a GroupInviteMessage off the UI thread.
func (a *App) previewGroupInvite(groupJID, inviterJID, code string, exp int64, done func(whatsapp.GroupPreview, error)) {
	acct := a.v.active
	if a.locked || a.mgr == nil || acct == "" {
		done(whatsapp.GroupPreview{}, errors.New("offline"))
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(a.bg, netTimeout)
		defer cancel()
		p, err := a.mgr.PreviewGroupInvite(ctx, acct, groupJID, inviterJID, code, exp)
		a.onUI(func() { done(p, err) })
	}()
}

// joinGroupInvite accepts a GroupInviteMessage off the UI thread and opens the group chat.
func (a *App) joinGroupInvite(groupJID, inviterJID, code string, exp int64, name string) {
	a.joinGroupAsync(name, func(ctx context.Context, acct string) (string, error) {
		return a.mgr.JoinGroupInvite(ctx, acct, groupJID, inviterJID, code, exp, name)
	})
}

// previewGroupLink fetches group metadata for a chat.whatsapp.com invite code off the UI thread.
func (a *App) previewGroupLink(code string, done func(whatsapp.GroupPreview, error)) {
	acct := a.v.active
	if a.locked || a.mgr == nil || acct == "" {
		done(whatsapp.GroupPreview{}, errors.New("offline"))
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(a.bg, netTimeout)
		defer cancel()
		p, err := a.mgr.PreviewGroupLink(ctx, acct, code)
		a.onUI(func() { done(p, err) })
	}()
}

// joinGroupLink joins a group from a chat.whatsapp.com invite code and opens the group chat.
func (a *App) joinGroupLink(code, name string) {
	a.joinGroupAsync(name, func(ctx context.Context, acct string) (string, error) {
		return a.mgr.JoinGroupLink(ctx, acct, code, name)
	})
}

func (a *App) joinGroupAsync(name string, join func(ctx context.Context, acct string) (string, error)) {
	acct := a.v.active
	if a.locked || a.mgr == nil || acct == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(a.bg, netTimeout)
		defer cancel()
		joinedJID, err := join(ctx, acct)
		a.onUI(func() {
			if err != nil {
				log.Printf("app: join group: %v", err)
				a.alert("Could not join group: " + err.Error())
				return
			}
			a.reloadList(acct)
			a.openChat(acct, joinedJID, name)
		})
	}()
}

// resolvePhone answers whether raw is a WhatsApp number: at once for a known chat or contact, else
// by asking WhatsApp off the UI thread. done runs on the UI thread; nothing is asked behind the lock.
func (a *App) resolvePhone(raw string, done func(registered bool, display, jid string)) {
	acct := a.v.active
	e164, jid, ok := linkify.NormalizePhone(raw, acct)
	if !ok {
		done(false, "", "")
		return
	}
	_, chat := a.v.names[acct][jid]
	if _, person := a.dir(acct).Person(jid); chat || person {
		done(true, cmp.Or(a.chatName(acct, jid), e164), jid)
		return
	}
	if a.locked || a.mgr == nil {
		done(false, "", "")
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(a.bg, netTimeout)
		defer cancel()
		res, err := a.mgr.CheckPhones(ctx, acct, []string{e164})
		logErr("check phone", err)
		st := res[e164]
		a.onUI(func() { done(err == nil && st.Registered, e164, cmp.Or(st.JID, jid)) })
	}()
}

// previewLookup is the preview of link: from the cache (found, or not found within linkNoneTTL),
// else fetched when canFetch and cached either way. ok is false when there is nothing to show.
func previewLookup(ctx context.Context, db *store.DB, link string, canFetch bool,
	fetch func(context.Context, string) (linkpreview.Result, error)) (p store.LinkPreview, ok bool) {
	c, hit, err := db.GetLinkPreview(link)
	logErr("link preview cache", err)
	if hit && (c.Status == "ok" || time.Since(time.Unix(c.FetchedAt, 0)) < linkNoneTTL) {
		return c, c.Status == "ok"
	}
	if !canFetch {
		return store.LinkPreview{}, false
	}
	res, err := fetch(ctx, link)
	p = store.LinkPreview{URL: link, Status: "none", FetchedAt: time.Now().Unix()}
	if err == nil && res.Found {
		p.Status, p.Canonical, p.Title, p.Desc, p.Thumb = "ok", res.CanonicalURL, res.Title, res.Description, res.Thumb
	}
	if err == nil { // a failed fetch is retried next time
		logErr("link preview cache", db.PutLinkPreview(p))
	}
	return p, p.Status == "ok"
}

// linkSlots bounds the link preview lookups under way at once.
var linkSlots = make(chan struct{}, 2)

// needPreview fetches the preview of link off the UI thread and hands it to deliver (UI thread)
// when there is one; asks for a link already being looked up wait for that lookup. Nothing is
// fetched or shown with the setting off, behind the lock, or (for chat messages) while the window
// is hidden.
func (a *App) needPreview(link string, composer bool, deliver func(store.LinkPreview)) {
	if link == "" || a.cfg[ui.KeyLinkPreviews] == "false" || a.locked || (!composer && !a.fetchAllowed()) {
		return
	}
	if waiting, busy := a.linkWait[link]; busy {
		a.linkWait[link] = append(waiting, deliver)
		return
	}
	if a.linkWait == nil {
		a.linkWait = map[string][]func(store.LinkPreview){}
	}
	a.linkWait[link] = []func(store.LinkPreview){deliver}
	fetch := a.fetchLink // settingChanged swaps it on the UI thread
	go func() {
		linkSlots <- struct{}{}
		ctx, cancel := context.WithTimeout(a.bg, netTimeout)
		p, ok := previewLookup(ctx, a.db, link, true, fetch)
		cancel()
		<-linkSlots
		a.onUI(func() {
			waiting := a.linkWait[link]
			delete(a.linkWait, link)
			if ok && !a.locked && a.cfg[ui.KeyLinkPreviews] != "false" {
				for _, deliver := range waiting {
					deliver(p)
				}
			}
		})
	}()
}

// cachedPreviews fills msgs from the preview cache (off the UI thread) so reopened chats show them at once.
func (a *App) cachedPreviews(msgs []store.Message, on bool) {
	if !on {
		return
	}
	for i := range msgs {
		m := &msgs[i]
		if m.LinkTitle != "" || m.LinkDesc != "" || len(m.LinkThumb) > 0 || (m.Type != "" && m.Type != "text") {
			continue
		}
		if link := linkify.FirstURL(m.Body); link != "" {
			p, hit, err := a.db.GetLinkPreview(link)
			logErr("link preview cache", err)
			if hit && p.Status == "ok" {
				m.LinkURL, m.LinkCanonical, m.LinkTitle, m.LinkDesc, m.LinkThumb = link, p.Canonical, p.Title, p.Desc, p.Thumb
			}
		}
	}
}
