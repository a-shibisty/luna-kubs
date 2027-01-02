package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"net/mail"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"time"
)

// What a letter written through the API may hold.
const (
	maxRecipients = 50
	maxSubject    = 500
	maxLetter     = 25 << 20 // the request, attachments in base64 included
	maxFiles      = 20
)

// Outgoing is a letter to write: what the dashboard's form and the scripts'
// "Send email" fill in.
type Outgoing struct {
	FromName   string   `json:"from_name"`
	To         []string `json:"to"`
	Cc         []string `json:"cc"`
	Bcc        []string `json:"bcc"`
	ReplyTo    string   `json:"reply_to"`
	Subject    string   `json:"subject"`
	Text       string   `json:"text"`
	HTML       string   `json:"html"`
	InReplyTo  string   `json:"in_reply_to"`
	References []string `json:"references"`
	Files      []struct {
		Name    string `json:"name"`
		Type    string `json:"type"`
		Content string `json:"content"` // base64
	} `json:"attachments"`
	// Auto marks a letter no person wrote (a script's): mail programs then
	// do not answer it with their own automatic replies.
	Auto bool `json:"auto"`
	// Depth is the depth of the script's run that writes the letter
	// (luna-scripts). It travels in the letter, and a letter that starts a
	// script elsewhere in Luna starts it one deeper.
	Depth int `json:"depth"`
	// Answers names the letter this one replies to: it gets the "answered"
	// mark once this one is sent.
	Answers *struct {
		Folder string `json:"folder"`
		UID    int    `json:"uid"`
	} `json:"answers"`
	// Draft is the UID of the draft this letter was (in Drafts): it is
	// removed once the letter is sent, or replaced when saved again.
	Draft int `json:"draft"`
}

// oneLine keeps a value in its header line.
func oneLine(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r == '\r' || r == '\n' || r == 0 || r == ' ' || r == '\t' }), " ")
}

// addresses checks a list of addresses; only the address itself is kept.
func addresses(list []string, what string) ([]string, error) {
	out := make([]string, 0, len(list))
	for _, a := range list {
		if a = oneLine(a); a == "" {
			continue
		}
		p, err := mail.ParseAddress(a)
		if err != nil || !strings.Contains(p.Address, "@") || strings.ContainsAny(p.Address, " <>,;\"") || strings.HasPrefix(p.Address, "-") {
			return nil, refuse(http.StatusUnprocessableEntity, "invalid", fmt.Sprintf("%q in %s is not an email address.", a, what))
		}
		out = append(out, p.Address)
	}
	return out, nil
}

// built is a letter ready to go.
type built struct {
	id   string   // Message-ID without the brackets
	rcpt []string // everyone it goes to
	wire []byte   // what is sent (no Bcc)
	copy []byte   // what is kept (with Bcc)
}

func messageID(domain string) string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b) + "@" + domain
}

func wrapID(id string) string { return "<" + strings.Trim(oneLine(id), "<> ") + ">" }

// build writes the letter. draft lets a letter be unfinished (no recipients).
func (o *Outgoing) build(from, domain string, now time.Time, draft bool) (*built, error) {
	to, err := addresses(o.To, "to")
	if err != nil {
		return nil, err
	}
	cc, err := addresses(o.Cc, "cc")
	if err != nil {
		return nil, err
	}
	bcc, err := addresses(o.Bcc, "bcc")
	if err != nil {
		return nil, err
	}
	b := &built{id: messageID(domain)}
	b.rcpt = append(append(append(b.rcpt, to...), cc...), bcc...)
	switch {
	case len(b.rcpt) == 0 && !draft:
		return nil, refuse(http.StatusUnprocessableEntity, "invalid", "The letter has nobody to go to.")
	case len(b.rcpt) > maxRecipients:
		return nil, refuse(http.StatusUnprocessableEntity, "invalid", fmt.Sprintf("A letter goes to %d addresses at most.", maxRecipients))
	case len(o.Subject) > maxSubject:
		return nil, refuse(http.StatusUnprocessableEntity, "invalid", "The subject is too long.")
	case len(o.Files) > maxFiles:
		return nil, refuse(http.StatusUnprocessableEntity, "invalid", fmt.Sprintf("A letter carries %d files at most.", maxFiles))
	}
	var head bytes.Buffer
	line := func(k, v string) {
		if v != "" {
			fmt.Fprintf(&head, "%s: %s\r\n", k, v)
		}
	}
	word := func(s string) string { return mime.QEncoding.Encode("utf-8", oneLine(s)) }
	if name := oneLine(o.FromName); name != "" {
		line("From", (&mail.Address{Name: name, Address: from}).String())
	} else {
		line("From", from)
	}
	line("To", strings.Join(to, ", "))
	line("Cc", strings.Join(cc, ", "))
	if rt := oneLine(o.ReplyTo); rt != "" {
		list, err := addresses([]string{rt}, "reply_to")
		if err != nil {
			return nil, err
		}
		line("Reply-To", list[0])
	}
	line("Subject", word(o.Subject))
	line("Date", now.Format(time.RFC1123Z))
	line("Message-ID", "<"+b.id+">")
	if o.InReplyTo != "" {
		line("In-Reply-To", wrapID(o.InReplyTo))
	}
	var refs []string
	for _, r := range o.References {
		if r = strings.Trim(oneLine(r), "<> "); r != "" && !strings.ContainsAny(r, " <>") && len(refs) < 30 {
			refs = append(refs, "<"+r+">")
		}
	}
	line("References", strings.Join(refs, " "))
	if o.Auto {
		line("Auto-Submitted", "auto-generated")
		if o.Depth >= 0 && o.Depth < 1000 {
			line("X-Luna-Depth", strconv.Itoa(o.Depth))
		}
	}
	line("MIME-Version", "1.0")

	// The body: text and HTML as alternatives, files after them.
	var body bytes.Buffer
	boundary := func() string {
		r := make([]byte, 15)
		_, _ = rand.Read(r)
		return "luna-" + strings.ToLower(base32.StdEncoding.EncodeToString(r))
	}
	part := func(w *bytes.Buffer, ctype string, extra string, data []byte) {
		fmt.Fprintf(w, "Content-Type: %s\r\n%sContent-Transfer-Encoding: base64\r\n\r\n", ctype, extra)
		enc := base64.StdEncoding.EncodeToString(data)
		for len(enc) > 76 {
			w.WriteString(enc[:76] + "\r\n")
			enc = enc[76:]
		}
		w.WriteString(enc + "\r\n")
	}
	var content bytes.Buffer // the text part(s), with their own headers
	switch {
	case o.HTML != "" && o.Text != "":
		bd := boundary()
		fmt.Fprintf(&content, "Content-Type: multipart/alternative; boundary=%q\r\n\r\n--%s\r\n", bd, bd)
		part(&content, "text/plain; charset=utf-8", "", []byte(o.Text))
		fmt.Fprintf(&content, "--%s\r\n", bd)
		part(&content, "text/html; charset=utf-8", "", []byte(o.HTML))
		fmt.Fprintf(&content, "--%s--\r\n", bd)
	case o.HTML != "":
		part(&content, "text/html; charset=utf-8", "", []byte(o.HTML))
	default:
		part(&content, "text/plain; charset=utf-8", "", []byte(o.Text))
	}
	if len(o.Files) == 0 {
		body.Write(content.Bytes())
	} else {
		bd := boundary()
		fmt.Fprintf(&body, "Content-Type: multipart/mixed; boundary=%q\r\n\r\n--%s\r\n", bd, bd)
		body.Write(content.Bytes())
		for i, f := range o.Files {
			data, err := base64.StdEncoding.DecodeString(strings.Map(func(r rune) rune {
				if r == '\n' || r == '\r' || r == ' ' {
					return -1
				}
				return r
			}, f.Content))
			if err != nil {
				return nil, refuse(http.StatusUnprocessableEntity, "invalid", fmt.Sprintf("Attachment %d is not base64.", i+1))
			}
			// A name is a name: no folders, nothing to break a header with.
			name := path.Base(strings.ReplaceAll(oneLine(f.Name), "\\", "/"))
			if name == "" || name == "." || name == "/" {
				name = "file-" + strconv.Itoa(i+1)
			}
			ctype, _, err := mime.ParseMediaType(oneLine(f.Type))
			if err != nil || !strings.Contains(ctype, "/") {
				ctype = "application/octet-stream"
			}
			fmt.Fprintf(&body, "--%s\r\n", bd)
			part(&body, mime.FormatMediaType(ctype, map[string]string{"name": name}),
				"Content-Disposition: "+mime.FormatMediaType("attachment", map[string]string{"filename": name})+"\r\n", data)
		}
		fmt.Fprintf(&body, "--%s--\r\n", bd)
	}
	b.wire = append(append([]byte{}, head.Bytes()...), body.Bytes()...)
	if len(bcc) > 0 {
		line("Bcc", strings.Join(bcc, ", "))
	}
	b.copy = append(head.Bytes(), body.Bytes()...)
	return b, nil
}

// Sendmail hands a letter to the mail server next door (postfix's sendmail),
// which queues it: from is the envelope's sender, where bounces come back.
func Sendmail(ctx context.Context, from string, rcpt []string, letter []byte) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sendmail", append([]string{"-i", "-f", from, "--"}, rcpt...)...)
	cmd.Stdin = bytes.NewReader(letter)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("sendmail: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// outgoing reads a letter from the request.
func outgoing(w http.ResponseWriter, r *http.Request) (*Outgoing, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxLetter)
	var o Outgoing
	if err := json.NewDecoder(r.Body).Decode(&o); err != nil {
		if strings.Contains(err.Error(), "request body too large") {
			return nil, refuse(http.StatusRequestEntityTooLarge, "too_large", "The letter with its files is over 25 MB.")
		}
		return nil, refuse(http.StatusBadRequest, "bad_json", "The body is not JSON.")
	}
	return &o, nil
}

// keep saves a written letter into a folder and returns its UID there.
func (s *Server) keep(ctx context.Context, user, folder string, b *built, flags ...string) (int, error) {
	if err := s.Dovecot.Save(ctx, user, folder, b.copy); err != nil {
		return 0, err
	}
	uid, err := s.Dovecot.Find(ctx, user, folder, b.id)
	if err != nil || uid == 0 {
		return 0, err
	}
	for _, f := range flags {
		_ = s.Dovecot.Flag(ctx, user, folder, uid, f, true)
	}
	return uid, nil
}

// maySend counts the letter against the mailbox's sending limit; over it,
// the answer is 429 with Retry-After.
func (s *Server) maySend(w http.ResponseWriter, mailbox string, recipients int) error {
	ok, wait := s.Limit.Take(mailbox, recipients)
	if ok {
		return nil
	}
	s.Log.Warn("a letter was not sent: the mailbox has sent as much as it may", "mailbox", mailbox, "recipients", recipients, "wait", wait.Round(time.Second).String())
	w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
	return refuse(http.StatusTooManyRequests, "sending_limit", "This mailbox has sent as many letters as it may for now; try again in "+waitWords(wait)+".")
}

// send sends a letter from the mailbox and keeps it in Sent.
func (s *Server) send(w http.ResponseWriter, r *http.Request) error {
	user, err := s.user(r)
	if err != nil {
		return err
	}
	o, err := outgoing(w, r)
	if err != nil {
		return err
	}
	b, err := o.build(user, s.Store.Domain, time.Now(), false)
	if err != nil {
		return err
	}
	if err := s.maySend(w, user, len(b.rcpt)); err != nil {
		return err
	}
	if err := s.Sendmail(r.Context(), user, b.rcpt, b.wire); err != nil {
		s.Log.Error("a letter was not taken by the mail server", "mailbox", user, "error", err)
		return refuse(http.StatusBadGateway, "not_sent", "The mail server did not take the letter.")
	}
	// The letter is on its way: what follows must not make it look unsent.
	out := map[string]any{"message_id": b.id, "folder": "Sent", "recipients": len(b.rcpt)}
	if uid, err := s.keep(r.Context(), user, "Sent", b, `\Seen`); err != nil {
		s.Log.Error("a sent letter was not kept in Sent", "mailbox", user, "error", err)
	} else {
		out["uid"] = uid
	}
	if a := o.Answers; a != nil && folderOK(a.Folder) && a.UID > 0 {
		_ = s.Dovecot.Flag(r.Context(), user, a.Folder, a.UID, `\Answered`, true)
	}
	if o.Draft > 0 {
		_ = s.Dovecot.Expunge(r.Context(), user, "Drafts", o.Draft)
	}
	s.Log.Info("letter sent", "mailbox", user, "recipients", len(b.rcpt), "bytes", len(b.wire))
	writeJSON(w, http.StatusAccepted, out)
	return nil
}

// draft keeps an unfinished letter in Drafts (in place of its earlier self).
func (s *Server) draft(w http.ResponseWriter, r *http.Request) error {
	user, err := s.user(r)
	if err != nil {
		return err
	}
	o, err := outgoing(w, r)
	if err != nil {
		return err
	}
	b, err := o.build(user, s.Store.Domain, time.Now(), true)
	if err != nil {
		return err
	}
	uid, err := s.keep(r.Context(), user, "Drafts", b, `\Seen`, `\Draft`)
	if err != nil {
		return err
	}
	if o.Draft > 0 && o.Draft != uid {
		_ = s.Dovecot.Expunge(r.Context(), user, "Drafts", o.Draft)
	}
	writeJSON(w, http.StatusOK, map[string]any{"folder": "Drafts", "uid": uid, "message_id": b.id})
	return nil
}

// ensureMailbox gives an application its mailbox, making one under a name of
// the API's choosing if it has none. Whoever needs a project's address calls
// this: the dashboard when Messages is opened, luna-scripts before a script
// sends its first letter.
func (s *Server) ensureMailbox(w http.ResponseWriter, r *http.Request) error {
	app := strings.ToLower(strings.TrimSpace(r.PathValue("app")))
	if app == "" || len(app) > 64 {
		return refuse(http.StatusUnprocessableEntity, "invalid", "No application named.")
	}
	status := http.StatusOK
	box, ok := s.Store.Box(app)
	for try := 0; !ok; try++ {
		if try == 5 {
			return fmt.Errorf("no free name for a mailbox")
		}
		raw := make([]byte, 10)
		_, _ = rand.Read(raw)
		name := strings.ToLower(base32.StdEncoding.EncodeToString(raw))[:10]
		created, err := s.Store.Put(name, app)
		if err == ErrTaken {
			// Someone's name, or the same application got its mailbox
			// from another request just now.
			box, ok = s.Store.Box(app)
			continue
		}
		if err != nil {
			return err
		}
		box, ok = name, true
		if created {
			status = http.StatusCreated
			s.Log.Info("mailbox made", "mailbox", s.Store.Address(box), "app", app)
		}
	}
	writeJSON(w, status, map[string]any{"box": box, "address": s.Store.Address(box), "app_id": app})
	return nil
}

// system sends a letter from the mail server's own mailbox
// (MAIL_USERNAME@MAIL_DOMAIN, "noreply"): what Luna itself writes to people —
// a link to set a new password — and not a project. It is not kept anywhere.
func (s *Server) system(w http.ResponseWriter, r *http.Request) error {
	if s.SystemFrom == "" {
		return refuse(http.StatusNotFound, "no_system_mailbox", "The mail server has no mailbox of its own.")
	}
	o, err := outgoing(w, r)
	if err != nil {
		return err
	}
	o.Auto, o.Bcc, o.Answers, o.Draft = true, nil, nil, 0
	b, err := o.build(s.SystemFrom, s.Store.Domain, time.Now(), false)
	if err != nil {
		return err
	}
	if err := s.maySend(w, s.SystemFrom, len(b.rcpt)); err != nil {
		return err
	}
	if err := s.Sendmail(r.Context(), s.SystemFrom, b.rcpt, b.wire); err != nil {
		s.Log.Error("a letter was not taken by the mail server", "mailbox", s.SystemFrom, "error", err)
		return refuse(http.StatusBadGateway, "not_sent", "The mail server did not take the letter.")
	}
	s.Log.Info("system letter sent", "recipients", len(b.rcpt), "bytes", len(b.wire))
	writeJSON(w, http.StatusAccepted, map[string]any{"message_id": b.id, "recipients": len(b.rcpt)})
	return nil
}
