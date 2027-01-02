package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	testDomain = "mail.test"
	testToken  = "mail-api-test-token-1"
)

// world is a real dovecot with the container's settings (in a temporary
// folder) and the API over it.
type world struct {
	t    *testing.T
	dir  string
	conf string
	srv  *httptest.Server
	s    *Server
}

// dovecotConf is mail/dovecot/dovecot.conf.template as far as the API and
// delivery go, with paths of the test.
const dovecotConf = `base_dir = %[1]s/run
state_dir = %[1]s/run
protocols = lmtp
log_path = %[1]s/dovecot.log
mail_location = maildir:%[1]s/mail/%%d/%%n
mail_uid = vmail
mail_gid = vmail
first_valid_uid = 1000
recipient_delimiter = +
ssl = no
namespace inbox {
  inbox = yes
  separator = /
  mailbox Sent {
    special_use = \Sent
    auto = subscribe
  }
  mailbox Drafts {
    special_use = \Drafts
    auto = subscribe
  }
  mailbox Archive {
    special_use = \Archive
    auto = subscribe
  }
  mailbox Junk {
    special_use = \Junk
    auto = subscribe
  }
  mailbox Trash {
    special_use = \Trash
    auto = subscribe
  }
}
passdb {
  driver = passwd-file
  args = scheme=SHA512-CRYPT %[1]s/users
}
userdb {
  driver = passwd-file
  args = username_format=%%u %[1]s/users
}
userdb {
  driver = passwd-file
  args = username_format=%%u %[1]s/mail/.luna/mailboxes
}
service lmtp {
  unix_listener lmtp-test {
    mode = 0666
  }
}
`

func newWorld(t *testing.T) *world {
	t.Helper()
	if _, err := exec.LookPath("dovecot"); err != nil {
		t.Skip("dovecot is not installed: the API is tested against the real one")
	}
	if os.Getuid() != 0 {
		t.Skip("starting dovecot needs root")
	}
	if _, err := user.Lookup("vmail"); err != nil {
		t.Skip("there is no user vmail (the mail image makes it)")
	}
	dir, err := os.MkdirTemp("", "lunamail")
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, dir: dir, conf: filepath.Join(dir, "dovecot.conf")}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(dir, "mail", ".luna"), 0o755))
	must(os.MkdirAll(filepath.Join(dir, "run"), 0o755))
	must(os.WriteFile(w.conf, []byte(fmt.Sprintf(dovecotConf, dir)), 0o644))
	// A person's mailbox, as the container's entrypoint makes it.
	must(os.WriteFile(filepath.Join(dir, "users"), []byte("noreply@"+testDomain+":{PLAIN}secret::::::\n"), 0o644))
	must(os.Chmod(dir, 0o755))
	store := &Store{Dir: filepath.Join(dir, "mail", ".luna"), Domain: testDomain, Reserved: map[string]bool{"noreply": true}}
	must(store.Open())
	must(exec.Command("chown", "-R", "vmail:vmail", filepath.Join(dir, "mail")).Run())
	// dovecot's processes keep what they are given as output: a pipe would
	// never close.
	start := exec.Command("dovecot", "-c", w.conf)
	if err := start.Run(); err != nil {
		t.Fatalf("dovecot did not start: %v", err)
	}
	t.Cleanup(func() {
		_ = exec.Command("doveadm", "-c", w.conf, "stop").Run()
		time.Sleep(200 * time.Millisecond)
		if t.Failed() {
			if b, err := os.ReadFile(filepath.Join(dir, "dovecot.log")); err == nil {
				t.Logf("dovecot.log:\n%s", b)
			}
		}
		_ = os.RemoveAll(dir)
	})
	w.s = &Server{Store: store, Dovecot: &Dovecot{Conf: w.conf}, Tokens: []string{testToken}, MailRoot: filepath.Join(dir, "mail"), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	w.srv = httptest.NewServer(w.s.Handler())
	t.Cleanup(w.srv.Close)
	// dovecot answers once its auth process is up.
	for i := 0; i < 50; i++ {
		if _, err := w.s.Dovecot.Status(context.Background(), "noreply@"+testDomain); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	return w
}

type answer struct {
	status int
	body   []byte
	header http.Header
}

func (a answer) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(a.body, &m); err != nil {
		t.Fatalf("not JSON (%d): %s", a.status, a.body)
	}
	return m
}

func (w *world) call(method, path string, body any) answer {
	w.t.Helper()
	return w.as(testToken, method, path, body)
}

func (w *world) as(token, method, path string, body any) answer {
	w.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, w.srv.URL+"/internal/v1"+path, rd)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return answer{res.StatusCode, b, res.Header}
}

func (w *world) want(a answer, status int) answer {
	w.t.Helper()
	if a.status != status {
		w.t.Fatalf("status %d, want %d: %s", a.status, status, a.body)
	}
	return a
}

// deliver hands a letter to dovecot the way postfix does: over LMTP. It
// returns the server's answer to the recipient.
func (w *world) deliver(from, to, letter string) string {
	w.t.Helper()
	c, err := net.Dial("unix", filepath.Join(w.dir, "run", "lmtp-test"))
	if err != nil {
		w.t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(15 * time.Second))
	r := bufio.NewReader(c)
	read := func() string {
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				w.t.Fatalf("lmtp: %v", err)
			}
			if len(line) < 4 || line[3] != '-' {
				return strings.TrimSpace(line)
			}
		}
	}
	say := func(s string) string { fmt.Fprintf(c, "%s\r\n", s); return read() }
	read()
	say("LHLO test")
	say("MAIL FROM:<" + from + ">")
	if rcpt := say("RCPT TO:<" + to + ">"); !strings.HasPrefix(rcpt, "250") {
		say("QUIT")
		return rcpt
	}
	say("DATA")
	fmt.Fprintf(c, "%s\r\n.\r\n", strings.ReplaceAll(strings.ReplaceAll(letter, "\r\n", "\n"), "\n", "\r\n"))
	res := read()
	say("QUIT")
	return res
}

const box = "k7f3q9x2ab"

func TestMailboxes(t *testing.T) {
	w := newWorld(t)
	app := "11111111-1111-4111-8111-111111111111"

	w.want(w.as("", "GET", "/mailboxes/"+box, nil), 401)
	w.want(w.as("another-token-of-16-chars", "PUT", "/mailboxes/"+box, map[string]string{"app_id": app}), 401)
	w.want(w.call("GET", "/mailboxes/"+box, nil), 404)
	// Before the mailbox is made the mail server does not take letters for it.
	if res := w.deliver("ann@example.com", box+"@"+testDomain, "Subject: early\n\nx"); !strings.HasPrefix(res, "550") {
		t.Fatalf("a letter for a mailbox that is not there: %q", res)
	}

	made := w.want(w.call("PUT", "/mailboxes/"+box, map[string]string{"app_id": app}), 201).json(t)
	if made["address"] != box+"@"+testDomain || made["app_id"] != app {
		t.Fatalf("made: %v", made)
	}
	w.want(w.call("PUT", "/mailboxes/"+box, map[string]string{"app_id": app}), 200)
	w.want(w.call("PUT", "/mailboxes/"+box, map[string]string{"app_id": "22222222-2222-4222-8222-222222222222"}), 409)
	w.want(w.call("PUT", "/mailboxes/otherbox01", map[string]string{"app_id": app}), 409) // the application has one
	w.want(w.call("PUT", "/mailboxes/noreply", map[string]string{"app_id": "33333333-3333-4333-8333-333333333333"}), 409)
	for _, bad := range []string{"Short", "has-dash01", "ab", strings.Repeat("a", 33)} {
		w.want(w.call("PUT", "/mailboxes/"+bad, map[string]string{"app_id": "44444444-4444-4444-8444-444444444444"}), 422)
	}
	w.want(w.call("PUT", "/mailboxes/goodname01", map[string]string{}), 422)

	got := w.want(w.call("GET", "/mailboxes/"+box, nil), 200).json(t)
	folders := got["folders"].([]any)
	var names []string
	for _, f := range folders {
		names = append(names, f.(map[string]any)["name"].(string)+":"+f.(map[string]any)["role"].(string))
	}
	if strings.Join(names, " ") != "INBOX:inbox Sent:sent Drafts:drafts Archive:archive Junk:junk Trash:trash" {
		t.Fatalf("folders: %v", names)
	}
	byApp := w.want(w.call("GET", "/apps/"+app+"/mailbox", nil), 200).json(t)
	if byApp["box"] != box {
		t.Fatalf("by application: %v", byApp)
	}
	w.want(w.call("GET", "/apps/99999999-9999-4999-8999-999999999999/mailbox", nil), 404)

	// The tables dovecot and postfix read.
	users, _ := os.ReadFile(filepath.Join(w.dir, "mail", ".luna", "mailboxes"))
	table, _ := os.ReadFile(filepath.Join(w.dir, "mail", ".luna", "postfix-mailboxes"))
	if string(users) != box+"@"+testDomain+"::::::\n" || string(table) != box+"@"+testDomain+" OK\n" {
		t.Fatalf("tables:\n%s\n%s", users, table)
	}

	// Letters arrive: at the address, and at the address with a tag.
	for _, to := range []string{box + "@" + testDomain, box + "+orders@" + testDomain} {
		if res := w.deliver("ann@example.com", to, "From: ann@example.com\nTo: "+to+"\nSubject: hi\n\nHello."); !strings.HasPrefix(res, "250") {
			t.Fatalf("delivery to %s: %q", to, res)
		}
	}
	if res := w.deliver("ann@example.com", "nobody01@"+testDomain, "Subject: x\n\ny"); !strings.HasPrefix(res, "550") {
		t.Fatalf("a letter for nobody: %q", res)
	}
	got = w.want(w.call("GET", "/mailboxes/"+box, nil), 200).json(t)
	if inbox := got["folders"].([]any)[0].(map[string]any); inbox["messages"] != 2.0 || inbox["unseen"] != 2.0 {
		t.Fatalf("inbox after two letters: %v", inbox)
	}

	// A person's mailbox is not the API's to show, though dovecot has it.
	w.want(w.call("GET", "/mailboxes/noreply", nil), 404)
	w.want(w.call("GET", "/mailboxes/noreply/messages", nil), 404)

	// Deleted: the letters go, the address stops taking mail, the name is free again.
	w.want(w.call("DELETE", "/mailboxes/"+box, nil), 204)
	w.want(w.call("DELETE", "/mailboxes/"+box, nil), 204)
	w.want(w.call("GET", "/mailboxes/"+box, nil), 404)
	if _, err := os.Stat(filepath.Join(w.dir, "mail", testDomain, box)); !os.IsNotExist(err) {
		t.Fatalf("the letters of a deleted mailbox are still there: %v", err)
	}
	time.Sleep(1100 * time.Millisecond) // dovecot rereads its users once a second at most
	if res := w.deliver("ann@example.com", box+"@"+testDomain, "Subject: late\n\nx"); !strings.HasPrefix(res, "550") {
		t.Fatalf("a letter for a deleted mailbox: %q", res)
	}
	w.want(w.call("PUT", "/mailboxes/"+box, map[string]string{"app_id": "22222222-2222-4222-8222-222222222222"}), 201)
	if got := w.want(w.call("GET", "/mailboxes/"+box+"/messages", nil), 200).json(t); got["total"] != 0.0 {
		t.Fatalf("a new mailbox under an old name has letters: %v", got)
	}
}

func TestLetters(t *testing.T) {
	w := newWorld(t)
	w.want(w.call("PUT", "/mailboxes/"+box, map[string]string{"app_id": "11111111-1111-4111-8111-111111111111"}), 201)
	to := box + "@" + testDomain
	png := []byte("\x89PNG\r\n\x1a\n not really a picture \x00\x01\x02")
	letters := []string{
		// 1: plain text, a subject in koi8-r
		"From: =?koi8-r?B?4c7OwQ==?= <ann@example.com>\nTo: " + to + "\nSubject: =?koi8-r?B?8NLJ18XU?=\nDate: Fri, 01 Jan 2027 10:00:00 +0200\nMessage-ID: <one@example.com>\n\nHello from Ann. The invoice is attached nowhere.\n",
		// 2: text in windows-1251 sent as 8 bits, HTML, an attachment
		"From: Shop <shop@example.org>\nTo: " + to + "\nCc: Boss <boss@example.org>\nReply-To: help@example.org\nSubject: Order 42\nDate: Fri, 01 Jan 2027 11:00:00 +0000\nMessage-ID: <two@example.org>\n" +
			"In-Reply-To: <one@example.com>\nReferences: <zero@example.com> <one@example.com>\nMIME-Version: 1.0\nContent-Type: multipart/mixed; boundary=\"outer\"\n\n--outer\nContent-Type: multipart/alternative; boundary=\"inner\"\n\n" +
			"--inner\nContent-Type: text/plain; charset=windows-1251\nContent-Transfer-Encoding: 8bit\n\n\xc7\xe0\xea\xe0\xe7 \xe3\xee\xf2\xee\xe2, pineapple.\n" +
			"--inner\nContent-Type: text/html; charset=utf-8\nContent-Transfer-Encoding: quoted-printable\n\n<p>=D0=97=D0=B0=D0=BA=D0=B0=D0=B7 <b>=D0=B3=D0=BE=D1=82=D0=BE=D0=B2</b></p><script>alert(1)</script>\n--inner--\n" +
			"--outer\nContent-Type: image/png; name=\"=?utf-8?q?=D1=87=D0=B5=D0=BA.png?=\"\nContent-Disposition: attachment; filename=\"=?utf-8?q?=D1=87=D0=B5=D0=BA.png?=\"\nContent-Transfer-Encoding: base64\n\n" +
			base64.StdEncoding.EncodeToString(png)[:20] + "\n" + base64.StdEncoding.EncodeToString(png)[20:] + "\n--outer--\n",
		// 3: the newest
		"From: cy@example.net\nTo: " + to + "\nSubject: Third\nDate: Fri, 01 Jan 2027 12:00:00 +0000\n\nShort one.\n",
	}
	for i, l := range letters {
		if res := w.deliver("sender@example.com", to, l); !strings.HasPrefix(res, "250") {
			t.Fatalf("delivery %d: %q", i+1, res)
		}
	}
	msgs := func(query string) (list []map[string]any, all map[string]any) {
		t.Helper()
		all = w.want(w.call("GET", "/mailboxes/"+box+"/messages"+query, nil), 200).json(t)
		for _, m := range all["messages"].([]any) {
			list = append(list, m.(map[string]any))
		}
		return list, all
	}

	// The list: newest first, who it is from, a subject in any charset, a line of the text.
	list, all := msgs("")
	if len(list) != 3 || all["total"] != 3.0 || all["folder"] != "INBOX" || list[0]["subject"] != "Third" || list[2]["subject"] != "Привет" {
		t.Fatalf("list: %v", list)
	}
	first := list[2]["from"].([]any)[0].(map[string]any)
	if first["name"] != "Анна" || first["address"] != "ann@example.com" || list[2]["date"] != "2027-01-01T08:00:00Z" || list[2]["seen"] != false ||
		!strings.HasPrefix(list[2]["snippet"].(string), "Hello from Ann.") || list[2]["attachments"] != false || list[1]["attachments"] != true {
		t.Fatalf("a row: %v\n%v", list[2], list[1])
	}
	// In pages.
	list, all = msgs("?limit=2")
	if len(list) != 2 || all["next_before"] != list[1]["uid"] {
		t.Fatalf("first page: %v", all)
	}
	list, all = msgs(fmt.Sprintf("?limit=2&before=%v", all["next_before"]))
	if _, more := all["next_before"]; len(list) != 1 || more || list[0]["subject"] != "Привет" {
		t.Fatalf("second page: %v", all)
	}
	// Search: in the text whatever its charset, and in the headers.
	for q, want := range map[string]string{"pineapple": "Order 42", "invoice": "Привет", "boss@example.org": "Order 42", "готов": "Order 42"} {
		if list, _ = msgs("?q=" + q); len(list) != 1 || list[0]["subject"] != want {
			t.Fatalf("search %q: %v", q, list)
		}
	}
	if list, all = msgs("?q=nowhere-to-be-found"); len(list) != 0 || all["total"] != 0.0 {
		t.Fatalf("a search for nothing: %v", all)
	}
	w.want(w.call("GET", "/mailboxes/"+box+"/messages?folder=Nope", nil), 422)

	// Reading a letter: everything decoded; it becomes read, unless only peeked at.
	two := w.want(w.call("GET", "/mailboxes/"+box+"/messages/INBOX/2?peek=1", nil), 200).json(t)
	if two["seen"] != false || two["text"] != "Заказ готов, pineapple." || two["html"] != "<p>Заказ <b>готов</b></p><script>alert(1)</script>" || two["subject"] != "Order 42" ||
		two["message_id"] != "two@example.org" || two["in_reply_to"] != "one@example.com" || fmt.Sprint(two["references"]) != "[zero@example.com one@example.com]" {
		t.Fatalf("the letter: %q\n%q", two["text"], two["html"])
	}
	if cc := two["cc"].([]any)[0].(map[string]any); cc["name"] != "Boss" || two["reply_to"].([]any)[0].(map[string]any)["address"] != "help@example.org" {
		t.Fatalf("cc / reply-to: %v", two)
	}
	att := two["attachments"].([]any)
	if a := att[0].(map[string]any); len(att) != 1 || a["name"] != "чек.png" || a["type"] != "image/png" || a["size"] != float64(len(png)) || a["index"] != 0.0 {
		t.Fatalf("attachments: %v", att)
	}
	file := w.want(w.call("GET", "/mailboxes/"+box+"/messages/INBOX/2/attachments/0", nil), 200)
	if !bytes.Equal(file.body, png) || file.header.Get("Content-Type") != "image/png" || !strings.HasPrefix(file.header.Get("Content-Disposition"), "attachment;") || file.header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("the attachment: %d bytes, %v", len(file.body), file.header)
	}
	w.want(w.call("GET", "/mailboxes/"+box+"/messages/INBOX/2/attachments/1", nil), 404)
	raw := w.want(w.call("GET", "/mailboxes/"+box+"/messages/INBOX/2/raw", nil), 200)
	if !bytes.Contains(raw.body, []byte("\xc7\xe0\xea\xe0\xe7")) || raw.header.Get("Content-Type") != "message/rfc822" {
		t.Fatalf("raw: the bytes of the letter were changed")
	}
	if list, _ = msgs(""); list[1]["seen"] != false {
		t.Fatal("a peek read the letter")
	}
	if got := w.want(w.call("GET", "/mailboxes/"+box+"/messages/INBOX/2", nil), 200).json(t); got["seen"] != true {
		t.Fatal("reading did not mark the letter read")
	}
	if got := w.want(w.call("GET", "/mailboxes/"+box, nil), 200).json(t)["folders"].([]any)[0].(map[string]any); got["unseen"] != 2.0 {
		t.Fatalf("unseen after reading one: %v", got)
	}
	w.want(w.call("GET", "/mailboxes/"+box+"/messages/INBOX/99", nil), 404)
	w.want(w.call("GET", "/mailboxes/"+box+"/messages/Nope/1", nil), 404)

	// Marks.
	w.want(w.call("POST", "/mailboxes/"+box+"/messages/INBOX/2/flags", map[string]any{"seen": false, "flagged": true}), 204)
	if list, _ = msgs(""); list[1]["seen"] != false || list[1]["flagged"] != true {
		t.Fatalf("marks: %v", list[1])
	}
	w.want(w.call("POST", "/mailboxes/"+box+"/messages/INBOX/2/flags", map[string]any{}), 422)
	w.want(w.call("POST", "/mailboxes/"+box+"/messages/INBOX/99/flags", map[string]any{"seen": true}), 404)

	// The badge's count, by application; and several letters at once.
	app := "11111111-1111-4111-8111-111111111111"
	count := func() float64 {
		t.Helper()
		return w.want(w.call("POST", "/unseen", map[string]any{"apps": []string{app, "99999999-9999-4999-8999-999999999999"}}), 200).json(t)["unseen"].(map[string]any)[app].(float64)
	}
	if n := count(); n != 3 {
		t.Fatalf("unseen: %v", n)
	}
	w.want(w.call("POST", "/mailboxes/"+box+"/messages/INBOX/bulk", map[string]any{"uids": []int{1, 3, 3, 77}, "action": "seen"}), 204)
	if n := count(); n != 1 {
		t.Fatalf("unseen after two were read: %v", n)
	}
	w.want(w.call("POST", "/mailboxes/"+box+"/messages/INBOX/bulk", map[string]any{"uids": []int{1, 2, 3}, "action": "unseen"}), 204)
	for _, bad := range []map[string]any{{"uids": []int{}, "action": "seen"}, {"uids": []int{1}, "action": "explode"}, {"uids": []int{1}, "action": "move", "to": "INBOX"}, {"uids": []int{1}, "action": "move", "to": "Nope"}} {
		w.want(w.call("POST", "/mailboxes/"+box+"/messages/INBOX/bulk", bad), 422)
	}
	w.want(w.call("POST", "/mailboxes/nosuchbox1/messages/INBOX/bulk", map[string]any{"uids": []int{1}, "action": "seen"}), 404)

	// Moving, deleting (to Trash, then for good), emptying.
	w.want(w.call("POST", "/mailboxes/"+box+"/messages/INBOX/1/move", map[string]any{"folder": "Archive"}), 204)
	w.want(w.call("POST", "/mailboxes/"+box+"/messages/INBOX/1/move", map[string]any{"folder": "Archive"}), 404)
	w.want(w.call("POST", "/mailboxes/"+box+"/messages/INBOX/2/move", map[string]any{"folder": "INBOX"}), 422)
	w.want(w.call("POST", "/mailboxes/"+box+"/messages/INBOX/2/move", map[string]any{"folder": "Elsewhere"}), 422)
	if list, _ = msgs("?folder=Archive"); len(list) != 1 || list[0]["subject"] != "Привет" {
		t.Fatalf("archive: %v", list)
	}
	w.want(w.call("DELETE", "/mailboxes/"+box+"/messages/INBOX/3", nil), 204)
	trash, _ := msgs("?folder=Trash")
	if list, _ = msgs(""); len(list) != 1 || len(trash) != 1 || trash[0]["subject"] != "Third" {
		t.Fatalf("after delete: inbox %v, trash %v", list, trash)
	}
	w.want(w.call("DELETE", fmt.Sprintf("/mailboxes/%s/messages/Trash/%v", box, trash[0]["uid"]), nil), 204)
	if trash, _ = msgs("?folder=Trash"); len(trash) != 0 {
		t.Fatalf("deleted from Trash, still there: %v", trash)
	}
	w.want(w.call("POST", "/mailboxes/"+box+"/messages/INBOX/2/move", map[string]any{"folder": "Junk"}), 204)
	w.want(w.call("POST", "/mailboxes/"+box+"/folders/Junk/empty", nil), 204)
	w.want(w.call("POST", "/mailboxes/"+box+"/folders/INBOX/empty", nil), 422)
	if junk, _ := msgs("?folder=Junk"); len(junk) != 0 {
		t.Fatalf("junk after emptying: %v", junk)
	}

	// Several letters moved and deleted at once.
	for i := 0; i < 3; i++ {
		if res := w.deliver("sender@example.com", to, fmt.Sprintf("Subject: bulk %d\n\nx", i)); !strings.HasPrefix(res, "250") {
			t.Fatal(res)
		}
	}
	list, _ = msgs("")
	ids := []any{list[0]["uid"], list[1]["uid"], list[2]["uid"]}
	w.want(w.call("POST", "/mailboxes/"+box+"/messages/INBOX/bulk", map[string]any{"uids": ids[:2], "action": "move", "to": "Archive"}), 204)
	w.want(w.call("POST", "/mailboxes/"+box+"/messages/INBOX/bulk", map[string]any{"uids": ids[2:], "action": "delete"}), 204)
	arch, _ := msgs("?folder=Archive")
	trash, _ = msgs("?folder=Trash")
	if len(arch) != 3 || len(trash) != 1 || trash[0]["subject"] != "bulk 0" {
		t.Fatalf("after the bulk move and delete: archive %d, trash %v", len(arch), trash)
	}
	w.want(w.call("POST", "/mailboxes/"+box+"/messages/Trash/bulk", map[string]any{"uids": []any{trash[0]["uid"]}, "action": "delete"}), 204)
	if trash, _ = msgs("?folder=Trash"); len(trash) != 0 {
		t.Fatalf("trash after deleting for good: %v", trash)
	}
}

// Letters as they come in the wild, without a mail server.
func TestParseLetter(t *testing.T) {
	l, err := ParseLetter([]byte("From: a@b.example\nSubject: plain\n\nJust text.\n"))
	if err != nil || l.Text != "Just text.\n" || l.HTML != "" || len(l.Attachments) != 0 || l.Date != nil {
		t.Fatalf("plain: %+v %v", l, err)
	}
	// HTML only; a picture the HTML shows; a text file that is an attachment because it has a name.
	l, err = ParseLetter([]byte("From: a@b.example\nContent-Type: multipart/related; boundary=r\n\n--r\nContent-Type: text/html\n\n<img src=\"cid:pic1\">\n--r\nContent-Type: image/gif\nContent-ID: <pic1>\nContent-Transfer-Encoding: base64\n\nR0lGODlh\n--r\n" +
		"Content-Type: text/plain; name=notes.txt\n\nnotes\n--r--\n"))
	if err != nil || l.Text != "" || l.HTML != "<img src=\"cid:pic1\">" || len(l.Attachments) != 2 || !l.Attachments[0].Inline || l.Attachments[0].ContentID != "pic1" ||
		l.Attachments[0].Name != "attachment.gif" || string(l.Attachments[0].data) != "GIF89a" || l.Attachments[1].Name != "notes.txt" || l.Attachments[1].Inline {
		t.Fatalf("related: %+v %v", l, err)
	}
	// A From that is not an address is still shown; a broken boundary does not lose the letter.
	l, err = ParseLetter([]byte("From: Just A Name\nContent-Type: multipart/mixed; boundary=zzz\n\nno parts here\n"))
	if err != nil || len(l.From) != 1 || l.From[0].Name != "Just A Name" || l.From[0].Address != "" {
		t.Fatalf("odd: %+v %v", l, err)
	}
	if got := toUTF8("KOI8-R", []byte("\xf0\xd2\xc9\xd7\xc5\xd4")); got != "Привет" {
		t.Fatalf("koi8-r: %q", got)
	}
	if got := toUTF8("cp1251", []byte("\xcf\xf0\xe8\xe2\xb3\xf2")); got != "Привіт" {
		t.Fatalf("cp1251: %q", got)
	}
	if got := toUTF8("x-unknown", []byte("caf\xe9")); got != "café" {
		t.Fatalf("an unknown charset: %q", got)
	}
}
