package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/mail"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// EventMailReceived is the event luna-scripts gets for a letter that came
// to a project's mailbox ("A letter came" triggers wait for it).
const EventMailReceived = "mail.message.received"

// What of a letter goes into its event (the rest is read through the API).
const (
	eventText = 100 << 10
	eventHTML = 200 << 10
	perTick   = 20 // letters of one mailbox reported in one round
)

// Watcher tells luna-scripts of the letters that come to the projects'
// mailboxes. It looks at the mailboxes every Poll (a mailbox nothing was
// delivered to costs one stat), reports every new letter of INBOX once, in
// the order they came, and remembers how far it got in watch.json; a
// letter luna-scripts could not take is reported again later (luna-scripts
// knows an event by its id, so twice is not two runs).
type Watcher struct {
	Store    *Store
	Dovecot  *Dovecot
	MailRoot string
	// URL and Token: luna-scripts' internal API and its events token.
	URL, Token string
	Poll       time.Duration
	HTTP       *http.Client
	Log        *slog.Logger

	mu     sync.Mutex
	last   map[string]int // mailbox → the UID it has reported up to
	loaded bool
	fresh  bool                // there was no watch.json: nothing is replayed
	stamp  map[string]string   // mailbox → what its folders looked like at the last look
	retry  map[string]struct{} // mailboxes with a letter that was not taken
}

func (w *Watcher) path() string { return filepath.Join(w.Store.Dir, "watch.json") }

func (w *Watcher) load() {
	if w.loaded {
		return
	}
	w.loaded, w.last, w.stamp, w.retry = true, map[string]int{}, map[string]string{}, map[string]struct{}{}
	b, err := os.ReadFile(w.path())
	if errors.Is(err, os.ErrNotExist) {
		w.fresh = true
		return
	}
	if err == nil {
		err = json.Unmarshal(b, &w.last)
	}
	if err != nil {
		w.Log.Error("watch.json cannot be read: the letters already in the mailboxes are not reported again", "error", err)
		w.fresh, w.last = true, map[string]int{}
	}
}

func (w *Watcher) save() {
	b, _ := json.Marshal(w.last)
	tmp := w.path() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err == nil {
		err = os.Rename(tmp, w.path())
		if err != nil {
			w.Log.Error("watch.json was not saved", "error", err)
		}
	}
}

// Run looks at the mailboxes until ctx ends.
func (w *Watcher) Run(ctx context.Context) {
	poll := w.Poll
	if poll < time.Second {
		poll = 5 * time.Second
	}
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		w.Tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// looks says what a mailbox's INBOX looked like: it changes when a letter
// is delivered (new/) or taken in (cur/).
func (w *Watcher) looks(box string) string {
	var b strings.Builder
	for _, d := range []string{"new", "cur"} {
		if fi, err := os.Stat(filepath.Join(w.MailRoot, w.Store.Domain, box, d)); err == nil {
			b.WriteString(strconv.FormatInt(fi.ModTime().UnixNano(), 36) + ";")
		}
	}
	return b.String()
}

// Tick is one round over the mailboxes.
func (w *Watcher) Tick(ctx context.Context) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.load()
	boxes := w.Store.Boxes()
	names := make([]string, 0, len(boxes))
	for b := range boxes {
		names = append(names, b)
	}
	sort.Strings(names)
	changed := false
	for box := range w.last { // mailboxes that are gone
		if _, ok := boxes[box]; !ok {
			delete(w.last, box)
			delete(w.stamp, box)
			delete(w.retry, box)
			changed = true
		}
	}
	for _, box := range names {
		if ctx.Err() != nil {
			break
		}
		user := w.Store.Address(box)
		if _, known := w.last[box]; !known {
			// A mailbox the watcher has not met. On the very first start
			// (no watch.json) it may hold years of letters: they are not
			// news. A mailbox made since then is new, and everything in
			// it is.
			from := 0
			if w.fresh {
				if list, err := w.Dovecot.UIDs(ctx, user, "INBOX"); err == nil && len(list) > 0 {
					from = list[len(list)-1].UID
				}
			}
			w.last[box], changed = from, true
		}
		looks := w.looks(box)
		if _, again := w.retry[box]; !again && looks == w.stamp[box] {
			continue
		}
		list, err := w.Dovecot.UIDs(ctx, user, "INBOX")
		if err != nil {
			if !errors.Is(err, ErrNoMailbox) {
				w.Log.Error("a mailbox could not be looked at", "mailbox", user, "error", err)
			}
			continue
		}
		done, sent := true, 0
		for _, m := range list {
			if m.UID <= w.last[box] {
				continue
			}
			if sent == perTick {
				done = false
				break
			}
			again, err := w.report(ctx, box, boxes[box], m)
			if err != nil {
				w.Log.Error("a letter was not reported to luna-scripts", "mailbox", user, "uid", m.UID, "again", again, "error", err)
			}
			if again {
				done = false
				break
			}
			w.last[box], changed = m.UID, true
			sent++
		}
		if done {
			w.stamp[box] = looks
			delete(w.retry, box)
		} else {
			w.retry[box] = struct{}{}
		}
	}
	w.fresh = false
	if changed {
		w.save()
	}
}

func clip(s string, max int) (string, bool) {
	if len(s) <= max {
		return s, false
	}
	s = s[:max]
	for len(s) > 0 && s[len(s)-1]&0xC0 == 0x80 { // not in the middle of a character
		s = s[:len(s)-1]
	}
	if len(s) > 0 && s[len(s)-1] >= 0xC0 {
		s = s[:len(s)-1]
	}
	return s, true
}

// tagOf finds the +tag of the address a letter was delivered to.
func (w *Watcher) tagOf(box string, h mail.Header, l *Letter) string {
	prefix, suffix := box+"+", "@"+w.Store.Domain
	try := func(addr string) string {
		addr = strings.ToLower(strings.Trim(strings.TrimSpace(addr), "<>"))
		if strings.HasPrefix(addr, prefix) && strings.HasSuffix(addr, suffix) {
			return addr[len(prefix) : len(addr)-len(suffix)]
		}
		return ""
	}
	for _, k := range []string{"Delivered-To", "X-Original-To"} {
		for _, v := range h[k] {
			if t := try(v); t != "" {
				return t
			}
		}
	}
	for _, p := range append(append([]Person{}, l.To...), l.Cc...) {
		if t := try(p.Address); t != "" {
			return t
		}
	}
	return ""
}

// report sends one letter's event. again: luna-scripts may take it later.
func (w *Watcher) report(ctx context.Context, box, app string, m Mark) (again bool, err error) {
	user := w.Store.Address(box)
	raw, _, err := w.Dovecot.Raw(ctx, user, "INBOX", m.UID)
	if errors.Is(err, ErrNoLetter) {
		return false, nil // moved or deleted before we looked: nothing came that is still there
	}
	if err != nil {
		return true, err
	}
	l, perr := ParseLetter(raw)
	if perr != nil {
		l = &Letter{From: []Person{}, To: []Person{}, Text: toUTF8("", raw), Attachments: []Attachment{}}
	}
	var h mail.Header
	if msg, err := mail.ReadMessage(bytes.NewReader(raw)); err == nil {
		h = msg.Header
	}
	// A letter a script sent says how deep its run was: the run this letter
	// starts is one deeper, and luna-scripts stops a chain that gets too long.
	depth := 0
	if d, err := strconv.Atoi(strings.TrimSpace(h.Get("X-Luna-Depth"))); err == nil && d >= 0 && d < 1000 {
		depth = d + 1
	}
	auto := h.Get("Auto-Submitted")
	text, cutText := clip(l.Text, eventText)
	html, cutHTML := clip(l.HTML, eventHTML)
	files := make([]map[string]any, 0, len(l.Attachments))
	for _, a := range l.Attachments {
		files = append(files, map[string]any{"index": a.Index, "name": a.Name, "type": a.Type, "size": a.Size})
	}
	var from any
	if len(l.From) > 0 {
		from = l.From[0]
	}
	data := map[string]any{
		"mailbox": user, "folder": "INBOX", "uid": m.UID, "tag": w.tagOf(box, h, l),
		"from": from, "to": l.To, "cc": l.Cc, "reply_to": l.ReplyTo, "subject": l.Subject, "date": l.Date,
		"message_id": l.MessageID, "in_reply_to": l.InReplyTo, "references": l.References,
		"text": text, "html": html, "truncated": cutText || cutHTML, "attachments": files, "size": len(raw),
		// Written by a program (a script, an autoresponder): answering such
		// letters is how two programs write to each other for ever.
		"auto": auto != "" && !strings.EqualFold(strings.TrimSpace(auto), "no"),
	}
	body, err := json.Marshal(map[string]any{"id": "mail-" + m.GUID + "-" + strconv.Itoa(m.UID), "app_id": app, "type": EventMailReceived, "occurred_at": time.Now().UTC(), "data": data, "depth": depth})
	if err != nil {
		return false, err
	}
	rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodPost, strings.TrimRight(w.URL, "/")+"/internal/v1/events", bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+w.Token)
	req.Header.Set("Content-Type", "application/json")
	client := w.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	res, err := client.Do(req)
	if err != nil {
		return true, err
	}
	defer res.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(res.Body, 2048))
	switch {
	case res.StatusCode >= 200 && res.StatusCode < 300:
		return false, nil
	case res.StatusCode == http.StatusBadRequest, res.StatusCode == http.StatusUnprocessableEntity, res.StatusCode == http.StatusRequestEntityTooLarge:
		// It will never take this one: go on to the next letter.
		return false, fmt.Errorf("luna-scripts refused it: %d %s", res.StatusCode, strings.TrimSpace(string(answer)))
	}
	return true, fmt.Errorf("luna-scripts answered %d", res.StatusCode)
}
