package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// New letters of the projects' mailboxes are told to luna-scripts once
// each, in order; old ones are not news, and a letter that was not taken is
// told again.
func TestWatcher(t *testing.T) {
	w := newWorld(t)
	var mu sync.Mutex
	var got []map[string]any
	status := 202
	scripts := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path != "/internal/v1/events" || r.Header.Get("Authorization") != "Bearer events-token-0123456789" {
			rw.WriteHeader(401)
			return
		}
		if status >= 300 {
			rw.WriteHeader(status)
			return
		}
		var ev map[string]any
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &ev)
		got = append(got, ev)
		rw.WriteHeader(status)
	}))
	defer scripts.Close()
	appA, appB := "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	old := "oldbox0001"
	w.want(w.call("PUT", "/mailboxes/"+old, map[string]string{"app_id": appA}), 201)
	if r := w.deliver("ann@example.com", old+"@"+testDomain, "From: ann@example.com\nSubject: from last year\n\nold"); !strings.HasPrefix(r, "250") {
		t.Fatal(r)
	}
	watch := &Watcher{Store: w.s.Store, Dovecot: w.s.Dovecot, MailRoot: w.s.MailRoot, URL: scripts.URL, Token: "events-token-0123456789", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx := context.Background()

	// The first look ever: what is already there is not news.
	watch.Tick(ctx)
	if len(got) != 0 {
		t.Fatalf("old letters were reported: %v", got)
	}
	// A letter comes: one event with the letter in it.
	letter := "From: =?utf-8?b?0JDQvdC90LA=?= <ann@example.com>\nTo: " + old + "+Orders@" + testDomain + "\nSubject: =?utf-8?b?0JfQsNC60LDQtw==?= 42\nMessage-ID: <m1@example.com>\n" +
		"MIME-Version: 1.0\nContent-Type: multipart/mixed; boundary=b\n\n--b\nContent-Type: text/plain; charset=utf-8\n\nHello, script.\n--b\nContent-Type: application/pdf; name=a.pdf\nContent-Transfer-Encoding: base64\n\nJVBERg==\n--b--\n"
	if r := w.deliver("ann@example.com", old+"+Orders@"+testDomain, letter); !strings.HasPrefix(r, "250") {
		t.Fatal(r)
	}
	watch.Tick(ctx)
	watch.Tick(ctx) // nothing new: nothing more
	if len(got) != 1 {
		t.Fatalf("events: %d", len(got))
	}
	ev, d := got[0], got[0]["data"].(map[string]any)
	if ev["app_id"] != appA || ev["type"] != "mail.message.received" || !strings.HasPrefix(ev["id"].(string), "mail-") || len(ev["id"].(string)) < 20 || ev["depth"] != 0.0 {
		t.Fatalf("the event: %v", ev)
	}
	from := d["from"].(map[string]any)
	files := d["attachments"].([]any)
	if d["mailbox"] != old+"@"+testDomain || d["folder"] != "INBOX" || d["uid"] != 2.0 || d["tag"] != "orders" || from["name"] != "Анна" || from["address"] != "ann@example.com" ||
		d["subject"] != "Заказ 42" || d["text"] != "Hello, script." || d["auto"] != false || d["message_id"] != "m1@example.com" || len(files) != 1 || files[0].(map[string]any)["name"] != "a.pdf" {
		t.Fatalf("the letter in the event: %v", d)
	}
	// Telling about a letter does not read it.
	if box := w.want(w.call("GET", "/mailboxes/"+old, nil), 200).json(t)["folders"].([]any)[0].(map[string]any); box["unseen"] != 2.0 {
		t.Fatalf("the watcher read the letters: %v", box)
	}

	// A mailbox made after the first look: everything that comes to it is news.
	made := w.want(w.call("PUT", "/apps/"+appB+"/mailbox", nil), 201).json(t)["box"].(string)
	time.Sleep(1100 * time.Millisecond) // dovecot rereads its users once a second at most
	// A script's letter carries its run's depth; an autoresponder's says it is automatic.
	if r := w.deliver("x@example.com", made+"@"+testDomain, "From: x@example.com\nSubject: by a script\nAuto-Submitted: auto-generated\nX-Luna-Depth: 1\n\nping"); !strings.HasPrefix(r, "250") {
		t.Fatal(r)
	}
	// luna-scripts is away: the letter waits and is told when it is back, then the next.
	status = 503
	watch.Tick(ctx)
	if r := w.deliver("y@example.com", made+"@"+testDomain, "From: y@example.com\nSubject: second\n\npong"); !strings.HasPrefix(r, "250") {
		t.Fatal(r)
	}
	watch.Tick(ctx)
	if len(got) != 1 {
		t.Fatalf("events while luna-scripts was away: %d", len(got))
	}
	status = 202
	watch.Tick(ctx)
	if len(got) != 3 || got[1]["app_id"] != appB || got[1]["depth"] != 2.0 || got[1]["data"].(map[string]any)["auto"] != true || got[1]["data"].(map[string]any)["subject"] != "by a script" ||
		got[2]["data"].(map[string]any)["subject"] != "second" || got[2]["depth"] != 0.0 || got[1]["id"] == got[2]["id"] {
		t.Fatalf("after luna-scripts came back: %v", got[1:])
	}
	// An event luna-scripts refuses for good does not hold the ones after it.
	status = 422
	if r := w.deliver("z@example.com", made+"@"+testDomain, "Subject: refused\n\nx"); !strings.HasPrefix(r, "250") {
		t.Fatal(r)
	}
	watch.Tick(ctx)
	status = 202
	if r := w.deliver("z@example.com", made+"@"+testDomain, "Subject: after the refused one\n\nx"); !strings.HasPrefix(r, "250") {
		t.Fatal(r)
	}
	watch.Tick(ctx)
	if len(got) != 4 || got[3]["data"].(map[string]any)["subject"] != "after the refused one" {
		t.Fatalf("after a refused event: %d", len(got))
	}

	// How far it got is kept: a restarted watcher repeats nothing and misses nothing.
	again := &Watcher{Store: w.s.Store, Dovecot: w.s.Dovecot, MailRoot: w.s.MailRoot, URL: scripts.URL, Token: "events-token-0123456789", Log: watch.Log}
	if r := w.deliver("ann@example.com", old+"@"+testDomain, "Subject: while it was down\n\nx"); !strings.HasPrefix(r, "250") {
		t.Fatal(r)
	}
	again.Tick(ctx)
	if len(got) != 5 || got[4]["data"].(map[string]any)["subject"] != "while it was down" || got[4]["data"].(map[string]any)["tag"] != "" {
		t.Fatalf("after a restart: %d", len(got))
	}
	// A deleted mailbox is forgotten.
	w.want(w.call("DELETE", "/mailboxes/"+made, nil), 204)
	again.Tick(ctx)
	kept, _ := os.ReadFile(filepath.Join(w.s.Store.Dir, "watch.json"))
	if strings.Contains(string(kept), made) || !strings.Contains(string(kept), old) {
		t.Fatalf("watch.json: %s", kept)
	}
}
