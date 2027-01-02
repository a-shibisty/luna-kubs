package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
)

func TestSend(t *testing.T) {
	w := newWorld(t)
	type sent struct {
		from   string
		rcpt   []string
		letter []byte
	}
	var out []sent
	w.s.Sendmail = func(_ context.Context, from string, rcpt []string, letter []byte) error {
		out = append(out, sent{from, rcpt, letter})
		return nil
	}
	appA, appB := "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"

	// An application gets its mailbox by asking; asking again gives the same.
	w.want(w.call("GET", "/apps/"+appA+"/mailbox", nil), 404)
	made := w.want(w.call("PUT", "/apps/"+appA+"/mailbox", nil), 201).json(t)
	a := made["box"].(string)
	if len(a) != 10 || made["address"] != a+"@"+testDomain {
		t.Fatalf("made: %v", made)
	}
	if again := w.want(w.call("PUT", "/apps/"+appA+"/mailbox", nil), 200).json(t); again["box"] != a {
		t.Fatalf("again: %v", again)
	}
	b := w.want(w.call("PUT", "/apps/"+appB+"/mailbox", nil), 201).json(t)["box"].(string)
	from, to := a+"@"+testDomain, b+"@"+testDomain

	// What is refused.
	for name, bad := range map[string]map[string]any{
		"nobody":      {"subject": "x", "text": "y"},
		"not address": {"to": []string{"not an address"}, "text": "y"},
		"option":      {"to": []string{"-oQ/tmp@example.com"}, "text": "y"},
		"bad file":    {"to": []string{to}, "attachments": []map[string]string{{"name": "a", "content": "***"}}},
		"crowd":       {"to": strings.Split(strings.Repeat("a@example.com,", 51), ",")},
	} {
		if res := w.call("POST", "/mailboxes/"+a+"/send", bad); res.status != 422 {
			t.Fatalf("%s: %d %s", name, res.status, res.body)
		}
	}
	w.want(w.call("POST", "/mailboxes/nosuchbox1/send", map[string]any{"to": []string{to}}), 404)
	if len(out) != 0 {
		t.Fatalf("refused letters were sent: %d", len(out))
	}

	// A letter with everything.
	pdf := []byte("%PDF-1.4 \x00\x01 not a real pdf")
	res := w.want(w.call("POST", "/mailboxes/"+a+"/send", map[string]any{
		"from_name":   "Магазин «Ромашка»\r\nBcc: evil@example.com",
		"to":          []string{"Борис <" + to + ">"},
		"cc":          []string{"cc@example.org"},
		"bcc":         []string{"hidden@example.org"},
		"reply_to":    "help@example.org",
		"subject":     "Ваш заказ №42\r\nX-Injected: yes",
		"text":        "Добрый день!\nЗаказ готов.",
		"html":        "<p>Добрый день!</p>",
		"in_reply_to": "<earlier@example.org>",
		"references":  []string{"first@example.org", "<earlier@example.org>"},
		"attachments": []map[string]string{{"name": "../../счёт.pdf", "type": "application/pdf", "content": base64.StdEncoding.EncodeToString(pdf)}},
	}), 202).json(t)
	if len(out) != 1 || out[0].from != from || fmt.Sprint(out[0].rcpt) != fmt.Sprint([]string{to, "cc@example.org", "hidden@example.org"}) {
		t.Fatalf("handed to the mail server: %+v", out)
	}
	wire := out[0].letter
	if bytes.Contains(wire, []byte("hidden@example.org")) || bytes.Contains(wire, []byte("\nX-Injected")) || bytes.Contains(wire, []byte("\nBcc:")) {
		t.Fatalf("the letter on the wire:\n%s", wire)
	}
	for _, line := range bytes.Split(wire, []byte("\r\n")) {
		if len(line) > 998 {
			t.Fatalf("a line of %d bytes", len(line))
		}
	}
	// The copy in Sent: read, with the hidden recipients.
	if res["folder"] != "Sent" || res["uid"] != 1.0 || res["recipients"] != 3.0 {
		t.Fatalf("answer: %v", res)
	}
	kept := w.want(w.call("GET", "/mailboxes/"+a+"/messages/Sent/1", nil), 200).json(t)
	if kept["seen"] != true || kept["subject"] != "Ваш заказ №42 X-Injected: yes" || kept["message_id"] != res["message_id"] ||
		kept["bcc"].([]any)[0].(map[string]any)["address"] != "hidden@example.org" {
		t.Fatalf("kept: %v", kept)
	}

	// The other side gets what was written (the wire letter, delivered as postfix would).
	if r := w.deliver(from, to, string(wire)); !strings.HasPrefix(r, "250") {
		t.Fatalf("delivery: %q", r)
	}
	got := w.want(w.call("GET", "/mailboxes/"+b+"/messages/INBOX/1", nil), 200).json(t)
	f := got["from"].([]any)[0].(map[string]any)
	if f["address"] != from || f["name"] != "Магазин «Ромашка» Bcc: evil@example.com" || got["text"] != "Добрый день!\nЗаказ готов." || got["html"] != "<p>Добрый день!</p>" ||
		got["in_reply_to"] != "earlier@example.org" || fmt.Sprint(got["references"]) != "[first@example.org earlier@example.org]" ||
		got["reply_to"].([]any)[0].(map[string]any)["address"] != "help@example.org" || got["bcc"] != nil {
		t.Fatalf("received: %v", got)
	}
	att := got["attachments"].([]any)[0].(map[string]any)
	file := w.want(w.call("GET", "/mailboxes/"+b+"/messages/INBOX/1/attachments/0", nil), 200)
	if att["name"] != "счёт.pdf" || att["type"] != "application/pdf" || !bytes.Equal(file.body, pdf) {
		t.Fatalf("attachment: %v, %d bytes", att, len(file.body))
	}

	// A reply from a draft: the draft is saved twice (one stays), then sent
	// (none stays); the letter answered gets its mark.
	d1 := w.want(w.call("POST", "/mailboxes/"+b+"/drafts", map[string]any{"subject": "Re: Ваш заказ", "text": "Спаси"}), 200).json(t)
	d2 := w.want(w.call("POST", "/mailboxes/"+b+"/drafts", map[string]any{"to": []string{from}, "subject": "Re: Ваш заказ", "text": "Спасибо!", "draft": d1["uid"]}), 200).json(t)
	drafts := w.want(w.call("GET", "/mailboxes/"+b+"/messages?folder=Drafts", nil), 200).json(t)
	if row := drafts["messages"].([]any); len(row) != 1 || row[0].(map[string]any)["uid"] != d2["uid"] || row[0].(map[string]any)["draft"] != true {
		t.Fatalf("drafts: %v", drafts)
	}
	w.want(w.call("POST", "/mailboxes/"+b+"/send", map[string]any{"to": []string{from}, "subject": "Re: Ваш заказ", "text": "Спасибо!", "draft": d2["uid"],
		"answers": map[string]any{"folder": "INBOX", "uid": 1}}), 202)
	if drafts = w.want(w.call("GET", "/mailboxes/"+b+"/messages?folder=Drafts", nil), 200).json(t); drafts["total"] != 0.0 {
		t.Fatalf("drafts after sending: %v", drafts)
	}
	if got = w.want(w.call("GET", "/mailboxes/"+b+"/messages/INBOX/1?peek=1", nil), 200).json(t); got["answered"] != true {
		t.Fatalf("the answered letter: %v", got)
	}
	if len(out) != 2 || out[1].from != to || !bytes.Contains(out[1].letter, []byte("Content-Type: text/plain; charset=utf-8")) {
		t.Fatalf("the reply: %+v", out)
	}

	// Luna's own letters go from the mail server's mailbox, marked as automatic, and are kept nowhere.
	w.want(w.call("POST", "/system/send", map[string]any{"to": []string{"dev@example.com"}, "subject": "New password", "text": "The link"}), 404)
	w.s.SystemFrom = "noreply@" + testDomain
	n := len(out)
	w.want(w.call("POST", "/system/send", map[string]any{"from_name": "Luna", "to": []string{"dev@example.com"}, "bcc": []string{"spy@example.com"}, "subject": "New password", "text": "The link"}), 202)
	if len(out) != n+1 || out[n].from != "noreply@"+testDomain || fmt.Sprint(out[n].rcpt) != "[dev@example.com]" || !bytes.Contains(out[n].letter, []byte("Auto-Submitted: auto-generated")) ||
		!bytes.Contains(out[n].letter, []byte("From: \"Luna\" <noreply@"+testDomain+">")) {
		t.Fatalf("the system letter: %+v\n%s", out[n].rcpt, out[n].letter)
	}
	w.want(w.call("POST", "/system/send", map[string]any{"subject": "x", "text": "y"}), 422)

	// The mail server does not take the letter: said so, nothing kept in Sent.
	w.s.Sendmail = func(context.Context, string, []string, []byte) error { return fmt.Errorf("queue down") }
	w.want(w.call("POST", "/mailboxes/"+a+"/send", map[string]any{"to": []string{to}, "text": "x"}), 502)
	if sentBox := w.want(w.call("GET", "/mailboxes/"+a+"/messages?folder=Sent", nil), 200).json(t); sentBox["total"] != 1.0 {
		t.Fatalf("Sent after a failure: %v", sentBox)
	}
}
