# Wisp

A small, native Windows desktop client for WhatsApp, written in Go. It links to your phone as a
companion device (like WhatsApp Web) and can run several WhatsApp accounts side by side, each on
the account rail at the left. It keeps your chats in a local database and stays light on memory
and CPU; closing the window keeps it running in the tray.

Wisp is an independent project, not made by or affiliated with WhatsApp or Meta.

## Live comparison

Measured side by side on the same Windows 11 x64 machine (8 logical cores) via Windows Performance Counters:

| Metric | Wisp (`wisp.exe`) | WhatsApp Web (`web.whatsapp.com`, 1 tab) |
|---|---|---|
| **Private Working Set (active)** | **48.1 MB** (`73.2 MB` total Working Set) | 523.8 MB (`617.6 MB` total; `674.6 MB` peak) |
| **Private Working Set (tray idle)** | **3.0 MB** (`8.6 MB` total Working Set) | — |
| **Idle CPU** | **0%** | 16.2% settled (107.0 peak in browser Task Manager) |
| **Concurrency** | 25 threads, 0 web workers | 32–33 threads, 9 dedicated web workers |
| **Binary size on disk** | 23.5 MB (`wisp.exe`) + 15.7 MB (`wisp-mcp.exe`) | Full browser runtime + tab cache |

*Note: WhatsApp Web figures count only the single browser tab renderer process, excluding the browser's main and GPU processes.*

## Gallery

| Main Chat & Multi-Account Rail | Built-In Media Viewer | Privacy & Security Settings |
|---|---|---|
| ![Wisp main chat window](docs/images/wisp-chat.png) | ![Wisp media viewer](docs/images/wisp-media.png) | ![Wisp privacy settings](docs/images/wisp-privacy.png) |

## Prerequisites

- Windows 10 or 11, x64
- Go 1.26 or newer (only to build it)

## Build

```bat
scripts\build.bat
```

This writes `wisp.exe` at the repository root. GIF search uses GIPHY; the build embeds a GIPHY API
key taken from the `WISP_GIPHY_KEY` environment variable, or else from a `giphy.key` file at the
repository root (git-ignored; one line, plain ASCII, no BOM). Without either, it builds without a
key and you can enter one later in Settings › Media & Storage.

## Run and link a phone

Start `wisp.exe`. With no account linked, the whole window is the link page: the steps on the left
and a QR code on the right. On your phone open WhatsApp › Settings › Linked devices › Link a device
and point it at the code; the phone then lists it as "Wisp". The code refreshes on its own, and
**Try again** appears when it expires. Add more accounts later with the **+** button on the rail,
which shows the same page with a **Cancel** button. Only one Wisp runs at a time; starting it again
brings the open one to the front.

## App lock

Settings › Privacy & Security has an optional **App lock**, off by default. **Set PIN** asks for a
4–8 digit PIN twice; **Change PIN** and **Turn off** ask for the current one first.

With the lock on, Wisp shows a lock page instead of your chats at start-up, when you restore it
from the tray or from minimised, and when Windows locks. Accounts stay connected while it is locked,
but notifications show only "New message", and you count as not using Wisp, so you don't appear
online. After 5 wrong PINs the box is disabled for 30 seconds, doubling after every further 5.

**Forgot your PIN?** **Reset Wisp** on the lock page, after a confirmation, logs out every account,
deletes the chats, sessions, downloaded media and settings from this PC, which also removes the PIN
and turns the app lock off, and starts Wisp afresh on the link page. It keeps `wisp.log`. If the logout can't reach WhatsApp, the phone may still list the device:
remove it under Linked devices.

The lock hides Wisp's window; it doesn't encrypt Wisp's files.

## Media and copying

Photos, stickers, videos and GIFs open inside Wisp: a single click (or Enter) on one opens it.
Videos and GIFs with embedded thumbnails show in-line preview bubbles with a play indicator or
a "GIF" badge; clicking opens the media viewer.
← and → step through the chat's photos and videos; Esc goes back to the chat. Zoom a photo with the
mouse wheel, Ctrl + and Ctrl −, or a double-click; 0 fits it again. On a video, Space plays and
pauses, Shift+← and Shift+→ skip 5 seconds, and m mutes. **Copy** (or Ctrl+C) copies a displayed
photo or sticker to the clipboard, **Save as…** keeps a copy, and **Open with…** opens it in its
usual program. Audio and documents open in their usual program, on double-click or Enter.

Drag across message text to select it, then Ctrl+C to copy; Esc clears the selection. Ctrl+click,
Shift+click or Shift+↑↓ pick whole messages, and Ctrl+C copies them. Right-click, the Menu key or
Shift+F10 opens a menu with **Copy** and **Select**. Message copying in the chat list is text only.

## People, pictures and details

Wisp unifies names across the app: your phonebook contact names take precedence, followed by
push names (`~Name`) and formatted phone numbers (`+62...`). When WhatsApp's privacy hides a
member's number (LID) and no name is known, they appear as `Unknown`.

- **Mentions**: `@Name` mentions in chat bubbles resolve against known names and appear highlighted
  in the accent colour.
- **Pictures**: Profile photos and group avatars are fetched on demand in the background, cached
  locally, refreshed weekly, and kept in a memory LRU. Group chats show 28 px sender avatars next
  to incoming message runs.
- **Details view**: Click a chat's header (or press Enter/Space when focused on it) to see full
  contact or group info: large photo, about/description, and member lists with admin badges.
  Click any group member to start a direct chat; Esc returns to messages.
- **Notification sounds**: Settings › Notifications offers sound choices (**Default**, **Message**,
  **Mail**, **Reminder**, **SMS**) using Windows notification WAVs, with a preview on selection.

## Your data

Everything lives in `%LOCALAPPDATA%\Wisp\`:

| Path         | What                                                 |
|--------------|------------------------------------------------------|
| `wisp.db`    | your chats, messages, people directory and settings  |
| `session.db` | the linked-device sessions (keys)                    |
| `cache\`     | downloaded media and cached profile photos (avatars) |
| `wisp.log`   | a small log, without message text or keys            |

Settings › Media & Storage can clear the cache, which removes downloaded media and cached avatars
without affecting your message history.

To start over, quit Wisp from the tray (Exit), then delete that folder. Also remove the device
under Linked devices on your phone (or use Log out in Settings first).

## Privacy

- **Online status**: your accounts show online only while Wisp is the window you are using. Switch
  to another program and they go offline after about 10 seconds; minimising, closing to the tray,
  locking the PC or quitting takes them offline at once.
- **Appear offline** (Settings) keeps you offline all the time and also hides your typing.
- **Ghost typing** (Settings) never shows you as typing.
- **Read receipts**: with read receipts off in Privacy, reading a chat or a status here tells only
  your own devices (so they stay in sync); senders see no blue ticks.
- **Disappearing messages** are honoured locally: they and their downloaded media are deleted from
  this PC when their time is up (checked at start-up and whenever a chat opens), and replies you send
  in such a chat disappear too.
- Downloaded files are marked as coming from the Internet, so Windows and Office open them with the
  usual protections.

## Known limitations

- No voice or video calls, and you cannot post a status (you can view them).
- Reactions are not shown.
- In right-to-left and shaped scripts (Arabic, Hebrew, Indic) the selection highlight may sit
  slightly off the text.
- The GIPHY key built into `wisp.exe` can be extracted from the file: do not share builds made with
  your personal key.
- Old mentions in imported message history resolve only for contacts known to the directory.
- Group members with a hidden number (LID) and no known name show as `Unknown`.
- GIFs do not animate in the chat message list (click to play in the media viewer).

## Roadmap: Further Optimization & Cross-Platform

- **Release Direct2D/DirectWrite on extended tray idle:** Free Direct2D/DirectWrite render-target resources after prolonged tray idle to shrink active-to-tray private commit further beyond GDI bitmap and Go heap trimming.
- **Tighter layout & scroll allocations:** Pool temporary text-measurement and virtualization buffers to keep GC pressure flat while scrolling large threads.
- **Cross-platform support (Linux & macOS):** Wisp's core (`whatsmeow`, pure-Go SQLite, media caching, and `wisp-mcp`) already contains no Windows-only logic. Isolating the Win32 UI, tray, notifications, and app-lock hooks behind a platform UI interface will allow native Linux (GTK/Wayland) and macOS (AppKit) frontends on the same Go core without falling back to Electron.
