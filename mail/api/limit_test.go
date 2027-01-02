package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"
)

func TestLimiter(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	l := &Limiter{Hour: 10, Day: 25, System: "noreply@example.com", SystemTimes: 3, Now: func() time.Time { return now }}
	take := func(box string, n int, want bool) time.Duration {
		t.Helper()
		ok, wait := l.Take(box, n)
		if ok != want {
			t.Fatalf("%s at %s: %d recipients: ok = %v, want %v (wait %s)", box, now.Format("15:04"), n, ok, want, wait)
		}
		return wait
	}
	// The hour: ten recipients, however the letters split them.
	take("a@example.com", 4, true)
	now = now.Add(10 * time.Minute)
	take("A@Example.com ", 6, true) // the same mailbox
	if wait := take("a@example.com", 1, false); wait != 50*time.Minute {
		t.Fatalf("wait = %s, want 50m (the first four leave the hour then)", wait)
	}
	// A refused letter is not counted; another mailbox has its own count.
	take("a@example.com", 1, false)
	take("b@example.com", 10, true)
	// Once the first letter is an hour old there is room for four, not five.
	now = now.Add(50 * time.Minute)
	take("a@example.com", 5, false)
	take("a@example.com", 4, true)
	// The day: 25 in all, even with the hours respected.
	now = now.Add(2 * time.Hour)
	take("a@example.com", 10, true) // 24 today
	now = now.Add(2 * time.Hour)
	if wait := take("a@example.com", 2, false); wait < 18*time.Hour || wait > 21*time.Hour {
		t.Fatalf("wait = %s, want until the first letters are a day old", wait)
	}
	take("a@example.com", 1, true) // 25
	now = now.Add(21 * time.Hour)
	take("a@example.com", 10, true)
	// The server's own mailbox may send three times as much.
	for i := 0; i < 3; i++ {
		take("noreply@example.com", 10, true)
	}
	take("noreply@example.com", 1, false)
	// A letter into an empty window goes even when it is over the limit alone.
	take("c@example.com", 50, true)
	take("c@example.com", 1, false)
	// No limits: everything goes; a nil limiter too.
	free := &Limiter{}
	for i := 0; i < 1000; i++ {
		if ok, _ := free.Take("a@example.com", 50); !ok {
			t.Fatal("no limit set, and a letter was refused")
		}
	}
	if ok, _ := (*Limiter)(nil).Take("a@example.com", 1); !ok {
		t.Fatal("a nil limiter refused")
	}
	if waitWords(30*time.Second) != "a minute" || waitWords(49*time.Minute+10*time.Second) != "50 minutes" || waitWords(19*time.Hour+30*time.Minute) != "20 hours" {
		t.Fatalf("words: %q %q %q", waitWords(30*time.Second), waitWords(49*time.Minute+10*time.Second), waitWords(19*time.Hour+30*time.Minute))
	}
}

// Postfix asks over a connection it keeps: one request after another.
func TestPolicy(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	l := &Limiter{Hour: 3, Day: 100}
	go l.Policy(ctx, ln, slog.New(slog.NewTextHandler(io.Discard, nil)))
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	r := bufio.NewReader(conn)
	ask := func(attrs ...string) string {
		t.Helper()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := fmt.Fprint(conn, strings.Join(attrs, "\n")+"\n\n"); err != nil {
			t.Fatal(err)
		}
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if blank, _ := r.ReadString('\n'); blank != "\n" {
			t.Fatalf("after %q came %q, not an empty line", line, blank)
		}
		return strings.TrimSuffix(line, "\n")
	}
	letter := func(user, count string) []string {
		return []string{"request=smtpd_access_policy", "protocol_state=END-OF-MESSAGE", "protocol_name=ESMTP", "client_address=10.0.0.7", "sender=noreply@example.com", "recipient=", "recipient_count=" + count, "sasl_method=PLAIN", "sasl_username=" + user, "size=1204"}
	}
	// Mail coming in has no login: never counted, never refused.
	for i := 0; i < 5; i++ {
		if got := ask(letter("", "1")...); got != "action=DUNNO" {
			t.Fatalf("incoming: %q", got)
		}
	}
	if got := ask(letter("Noreply@example.com", "2")...); got != "action=DUNNO" {
		t.Fatalf("first: %q", got)
	}
	// Other stages of the same letter are not counted.
	stage := letter("noreply@example.com", "1")
	stage[1] = "protocol_state=RCPT"
	if got := ask(stage...); got != "action=DUNNO" {
		t.Fatalf("RCPT: %q", got)
	}
	if got := ask(letter("noreply@example.com", "1")...); got != "action=DUNNO" {
		t.Fatalf("second: %q", got)
	}
	got := ask(letter("noreply@example.com", "1")...)
	if !strings.HasPrefix(got, "action=450 4.7.1 This mailbox has sent as many letters as it may for now; try again in ") {
		t.Fatalf("over the limit: %q", got)
	}
	// Someone else's letters still go; something that is not a policy request is passed.
	if got := ask(letter("other@example.com", "3")...); got != "action=DUNNO" {
		t.Fatalf("another mailbox: %q", got)
	}
	if got := ask("request=junk", "sasl_username=noreply@example.com", "protocol_state=END-OF-MESSAGE"); got != "action=DUNNO" {
		t.Fatalf("junk: %q", got)
	}
}

// The API counts against the same limit, and says when to try again.
func TestSendLimit(t *testing.T) {
	w := newWorld(t)
	sent := 0
	w.s.Sendmail = func(context.Context, string, []string, []byte) error { sent++; return nil }
	w.s.SystemFrom = "noreply@" + testDomain
	w.s.Limit = &Limiter{Hour: 3, Day: 100, System: w.s.SystemFrom, SystemTimes: 2}
	box := w.want(w.call("PUT", "/apps/11111111-1111-4111-8111-111111111111/mailbox", nil), 201).json(t)["box"].(string)
	letter := func(to ...string) map[string]any { return map[string]any{"to": to, "subject": "Hello", "text": "Hi"} }
	w.want(w.call("POST", "/mailboxes/"+box+"/send", letter("a@example.org", "b@example.org")), 202)
	w.want(w.call("POST", "/mailboxes/"+box+"/send", letter("c@example.org")), 202)
	over := w.want(w.call("POST", "/mailboxes/"+box+"/send", letter("d@example.org")), 429)
	if body := over.json(t); body["code"] != "sending_limit" || over.header.Get("Retry-After") == "" || !strings.Contains(fmt.Sprint(body["error"]), "try again in") {
		t.Fatalf("over the limit: %v, Retry-After %q", body, over.header.Get("Retry-After"))
	}
	// A letter that is refused for what it is does not use the limit up, and a draft is not sending.
	w.want(w.call("POST", "/mailboxes/"+box+"/send", map[string]any{"to": []string{"not an address"}, "text": "x"}), 422)
	// The server's own letters have their own, larger count.
	for i := 0; i < 6; i++ {
		w.want(w.call("POST", "/system/send", letter("user@example.org")), 202)
	}
	w.want(w.call("POST", "/system/send", letter("user@example.org")), 429)
	if sent != 8 {
		t.Fatalf("%d letters reached sendmail, want 8", sent)
	}
}
