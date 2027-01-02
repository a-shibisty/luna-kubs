# luna-mail-api

The API of Luna's mail server for the dashboard's **Messages** section and for
luna-scripts. It runs inside the mail container next to Postfix and Dovecot
(`supervisord.conf`, program `api`), keeps no database — Dovecot's maildirs are
the store — and reaches the letters through `doveadm`. Go, the standard library
only.

Every project (application) gets one address, `<box>@MAIL_DOMAIN`; `<box>` is a
short name the dashboard makes up (6–32 of `a-z0-9`). `<box>+anything@` arrives
in the same mailbox. The mail server's own mailbox (`MAIL_USERNAME`) is not
reachable through the API.

## Settings (environment of the mail container)

| Variable | Default | |
|---|---|---|
| `MAIL_DOMAIN` | required | the domain of the addresses |
| `MAIL_API_TOKENS` | empty | bearer tokens let in, comma-separated, 16+ characters each. Empty: the API is off (the process only waits) |
| `MAIL_API_ADDR` | `:8080` | where it listens. For the stack's own network only — never publish the port |
| `MAIL_ROOT` | `/var/mail/vhosts` | Dovecot's maildirs |
| `MAIL_API_STATE` | `$MAIL_ROOT/.luna` | the lists of mailboxes (below) |
| `MAIL_EVENTS_URL`, `MAIL_EVENTS_TOKEN`, `MAIL_EVENTS_POLL` | empty, empty, `5s` | where new letters are reported (luna-scripts and its events token); empty: they are not |
| `MAIL_RESERVED` | `$MAIL_USERNAME`, postmaster, abuse, … | names that are not for projects |
| `MAIL_SEND_LIMIT_HOUR`, `MAIL_SEND_LIMIT_DAY` | `100`, `500` | recipients a mailbox may send to in an hour and in a day; `0`: no limit |
| `MAIL_SEND_LIMIT_SYSTEM_TIMES` | `10` | how many times as much the server's own mailbox (`MAIL_USERNAME`) may send |
| `MAIL_POLICY_ADDR` | `127.0.0.1:10031` | where Postfix asks about a logged-in sender's letter; `off`: it does not listen |

## New letters are told to luna-scripts

With `MAIL_EVENTS_URL` (luna-scripts' address, `http://luna-scripts:8080`) and `MAIL_EVENTS_TOKEN` (its
events token) the API looks at the projects' mailboxes every `MAIL_EVENTS_POLL` (5s; a mailbox nothing
came to costs one `stat`) and reports each new letter of INBOX once, oldest first, as the event
`mail.message.received` of the mailbox's application — "A letter came" triggers of scripts wait for it.
The event's id is `mail-<the folder's GUID>-<UID>`. A letter luna-scripts could not take is told again
on the next round; one it refuses for good (4xx) is skipped. How far it got is in `watch.json`. Letters
that were in the mailboxes before the first start are not news; a mailbox made later is new from its
first letter. Telling about a letter does not mark it read. A letter sent with `auto` carries
`X-Luna-Depth` (the `depth` of the script's run); a received letter with that header starts scripts one
level deeper.

## The sending limit

A mailbox sends to `MAIL_SEND_LIMIT_HOUR` recipients an hour and `MAIL_SEND_LIMIT_DAY` a day at most,
whichever way the letters leave: `POST …/send` and `POST /system/send` here (over the limit: `429`,
code `sending_limit`, with `Retry-After`), and the submission port after a login — Postfix asks this
service about every such letter (`smtpd_end_of_data_restrictions`, Postfix's policy protocol on
`MAIL_POLICY_ADDR`) and answers the client `450 4.7.1` when the mailbox is over it. The server's own
mailbox, which Luna's letters to everyone's users go through, may send `MAIL_SEND_LIMIT_SYSTEM_TIMES`
as much. A letter into an empty hour always goes. Mail coming in is not counted. A stolen password
or a script gone wrong then sends a handful of letters, not a flood. The counts are in memory: a
restart forgets them. The limit works with `MAIL_API_TOKENS` empty too.

## What it keeps

Three small files on the mail volume, in `/var/mail/vhosts/.luna/`, rewritten
whole on every change:

- `mailboxes` — Dovecot's user table of the projects' mailboxes (a second
  `userdb`; no passwords, nobody logs in as a project);
- `postfix-mailboxes` — Postfix's table of the addresses it takes mail for
  (`virtual_mailbox_maps`); Postfix is reloaded after a change;
- `apps.json` — which application a mailbox belongs to.

## API

Everything is under `/internal/v1` with `Authorization: Bearer <token>`.
Errors are `{"error": "...", "code": "..."}`. Folders are `INBOX`, `Sent`,
`Drafts`, `Archive`, `Junk`, `Trash`. A letter is named by its folder and UID.

| | |
|---|---|
| `PUT /mailboxes/{box}` `{"app_id"}` | make the application's mailbox (201; 200 if it is there; 409 if the name or the application is taken) |
| `GET /mailboxes/{box}` | address, application, folders with `messages` and `unseen` |
| `DELETE /mailboxes/{box}` | delete it with its letters |
| `GET /apps/{app}/mailbox` | the mailbox of an application |
| `PUT /apps/{app}/mailbox` | the mailbox of an application, made under a random 10-character name if it has none (201 / 200). What the dashboard and luna-scripts call |
| `GET /mailboxes/{box}/messages?folder=&q=&limit=&before=` | a page of a folder, newest first; `q` searches headers and text; `next_before` is the next page |
| `GET /mailboxes/{box}/messages/{folder}/{uid}` | the letter: people, subject, `text`, `html`, attachments. Marks it read unless `?peek=1` |
| `GET …/{uid}/attachments/{n}` | an attachment (always a download) |
| `GET …/{uid}/raw` | the letter as it arrived (`.eml`) |
| `POST …/{uid}/flags` `{"seen", "flagged"}` | marks |
| `POST …/{uid}/move` `{"folder"}` | move |
| `DELETE …/{uid}` | to Trash; from Trash, for good |
| `POST /mailboxes/{box}/folders/{folder}/empty` | empty Trash or Junk |
| `POST /mailboxes/{box}/messages/{folder}/bulk` `{"uids", "action", "to"}` | one thing for up to 500 letters of a folder: `seen`, `unseen`, `flag`, `unflag`, `move` (to `to`), `delete` (to Trash; from Trash for good) |
| `GET /dns` | the DNS records the mail domain needs: MX, SPF, the DKIM key (`luna._domainkey`), DMARC — for whoever runs the deployment |
| `POST /unseen` `{"apps": [...]}` | the unread letters in the Inboxes of the applications that have a mailbox (`unseen` by application, `total`) — the dashboard's badge; a mailbox that looks as it did on disk is not counted again |
| `POST /mailboxes/{box}/send` | send a letter from the mailbox (202): `from_name`, `to`, `cc`, `bcc`, `reply_to`, `subject`, `text`, `html`, `attachments` (`name`, `type`, `content` in base64), `in_reply_to`, `references`, `auto` (a script's letter: `Auto-Submitted`), `answers` `{folder, uid}` (gets the "answered" mark), `draft` (the UID in Drafts to remove). A copy is kept in Sent (`uid` in the answer) |
| `POST /system/send` | a letter of Luna itself (the dashboard's "set a new password"), from the mail server's own mailbox `MAIL_USERNAME@MAIL_DOMAIN`: `from_name`, `to`, `subject`, `text`, `html`. Marked automatic, kept nowhere |
| `POST /mailboxes/{box}/drafts` | keep an unfinished letter in Drafts (same body; `draft` replaces the earlier one); answers its `uid` |

A letter goes to 50 addresses at most, carries 20 files at most and is 25 MB at
most with them. The address it is from is always the mailbox's; only the name
is the caller's. Header values cannot add headers. Sending hands the letter to
the Postfix next door (`sendmail`): 202 means Postfix queued it, not that it
was delivered — where outgoing port 25 is closed it stays in the queue.

`html` is the sender's HTML as it is: whoever shows it must not run it (the
dashboard shows it in a sandboxed frame).

## Tests

`go test ./...` starts a real Dovecot in a temporary folder and delivers
letters over LMTP, as Postfix does. It needs `dovecot` with LMTP installed, a
user `vmail`, and root — which is the mail image; elsewhere the tests that
need it are skipped.

## Known limits

- Dovecot rereads its user table once a second at most: a letter that arrives
  within a second after a mailbox was deleted may still be taken.
- No spam filter, no DKIM signing yet.
