package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// Server is the mail API: the projects' mailboxes for the dashboard and
// luna-scripts. Everything is under /internal/v1 behind a bearer token; it
// is never published outside the stack.
type Server struct {
	Store   *Store
	Dovecot *Dovecot
	// Tokens are the bearer tokens that are let in.
	Tokens []string
	// MailRoot is where dovecot keeps the maildirs: MailRoot/<domain>/<box>.
	MailRoot string
	// Hostname is the mail server's name in DNS (what MX points at).
	Hostname string
	// SystemFrom is the mail server's own address (noreply@…), which
	// Luna's own letters are from; empty: there are none.
	SystemFrom string
	// Sendmail hands a letter to the mail server (Sendmail by default).
	Sendmail func(ctx context.Context, from string, rcpt []string, letter []byte) error
	// Limit is how much a mailbox may send (nil: as much as it likes).
	Limit *Limiter
	Log   *slog.Logger

	unseenMu sync.Mutex
	unseenOf map[string]unseenCount // mailbox → its unread count, while the mailbox looks the same
}

type unseenCount struct {
	looks string
	n     int
}

// Handler returns the routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, map[string]any{"status": "ok"}) })
	api := func(pattern string, h func(http.ResponseWriter, *http.Request) error) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if !s.allowed(r) {
				fail(w, http.StatusUnauthorized, "unauthorized", "Missing or invalid service token.")
				return
			}
			if err := h(w, r); err != nil {
				s.refuse(w, r, err)
			}
		})
	}
	const box = "/internal/v1/mailboxes/{box}"
	api("PUT "+box, s.putMailbox)
	api("GET "+box, s.getMailbox)
	api("DELETE "+box, s.deleteMailbox)
	api("GET /internal/v1/apps/{app}/mailbox", s.appMailbox)
	api("PUT /internal/v1/apps/{app}/mailbox", s.ensureMailbox)
	api("POST /internal/v1/system/send", s.system)
	api("POST "+box+"/send", s.send)
	api("POST "+box+"/drafts", s.draft)
	api("GET "+box+"/messages", s.list)
	api("GET "+box+"/messages/{folder}/{uid}", s.read)
	api("GET "+box+"/messages/{folder}/{uid}/raw", s.raw)
	api("GET "+box+"/messages/{folder}/{uid}/attachments/{n}", s.attachment)
	api("POST "+box+"/messages/{folder}/{uid}/flags", s.flags)
	api("POST "+box+"/messages/{folder}/{uid}/move", s.move)
	api("DELETE "+box+"/messages/{folder}/{uid}", s.remove)
	api("POST "+box+"/folders/{folder}/empty", s.empty)
	api("POST "+box+"/messages/{folder}/bulk", s.bulk)
	api("POST /internal/v1/unseen", s.unseen)
	api("GET /internal/v1/dns", s.dns)
	return mux
}

func (s *Server) allowed(r *http.Request) bool {
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || got == "" {
		return false
	}
	for _, t := range s.Tokens {
		if subtle.ConstantTimeCompare([]byte(got), []byte(t)) == 1 {
			return true
		}
	}
	return false
}

// apiError is a refusal with its status.
type apiError struct {
	status  int
	code    string
	message string
}

func (e *apiError) Error() string { return e.message }

func refuse(status int, code, message string) error { return &apiError{status, code, message} }

func (s *Server) refuse(w http.ResponseWriter, r *http.Request, err error) {
	var ae *apiError
	switch {
	case errors.As(err, &ae):
		fail(w, ae.status, ae.code, ae.message)
	case errors.Is(err, ErrNoMailbox):
		fail(w, http.StatusNotFound, "no_mailbox", "No such mailbox.")
	case errors.Is(err, ErrNoLetter):
		fail(w, http.StatusNotFound, "no_letter", "No such letter.")
	case errors.Is(err, ErrTaken):
		fail(w, http.StatusConflict, "taken", "The name is taken.")
	default:
		s.Log.Error("mail api", "method", r.Method, "path", r.URL.Path, "error", err)
		fail(w, http.StatusInternalServerError, "error", "The mail server could not do that.")
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{"error": message, "code": code})
}

// user is the dovecot user of the request's mailbox, which must be one of
// the projects': the people's mailboxes are not reachable through the API.
func (s *Server) user(r *http.Request) (string, error) {
	box := r.PathValue("box")
	if _, ok := s.Store.App(box); !ok {
		return "", ErrNoMailbox
	}
	return s.Store.Address(box), nil
}

// letter reads the folder and the UID of the request.
func letterOf(r *http.Request) (string, int, error) {
	folder := r.PathValue("folder")
	uid, err := strconv.Atoi(r.PathValue("uid"))
	if !folderOK(folder) || err != nil || uid < 1 {
		return "", 0, ErrNoLetter
	}
	return folder, uid, nil
}

func body(r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(nil, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		return refuse(http.StatusBadRequest, "bad_json", "The body is not JSON.")
	}
	return nil
}

func (s *Server) putMailbox(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		App string `json:"app_id"`
	}
	if err := body(r, &in); err != nil {
		return err
	}
	if in.App = strings.ToLower(strings.TrimSpace(in.App)); in.App == "" || len(in.App) > 64 {
		return refuse(http.StatusUnprocessableEntity, "invalid", "app_id names the application the mailbox is for.")
	}
	box := r.PathValue("box")
	if cur, ok := s.Store.Box(in.App); ok && cur != box {
		return refuse(http.StatusConflict, "has_mailbox", "The application has the mailbox "+s.Store.Address(cur)+" already.")
	}
	created, err := s.Store.Put(box, in.App)
	if err != nil {
		if errors.Is(err, ErrTaken) {
			return err
		}
		return refuse(http.StatusUnprocessableEntity, "invalid", err.Error())
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
		s.Log.Info("mailbox made", "mailbox", s.Store.Address(box), "app", in.App)
	}
	writeJSON(w, status, map[string]any{"box": box, "address": s.Store.Address(box), "app_id": in.App})
	return nil
}

func (s *Server) getMailbox(w http.ResponseWriter, r *http.Request) error {
	user, err := s.user(r)
	if err != nil {
		return err
	}
	folders, err := s.Dovecot.Status(r.Context(), user)
	if err != nil {
		return err
	}
	app, _ := s.Store.App(r.PathValue("box"))
	writeJSON(w, 200, map[string]any{"box": r.PathValue("box"), "address": user, "app_id": app, "folders": folders})
	return nil
}

func (s *Server) appMailbox(w http.ResponseWriter, r *http.Request) error {
	box, ok := s.Store.Box(strings.ToLower(r.PathValue("app")))
	if !ok {
		return ErrNoMailbox
	}
	writeJSON(w, 200, map[string]any{"box": box, "address": s.Store.Address(box), "app_id": strings.ToLower(r.PathValue("app"))})
	return nil
}

func (s *Server) deleteMailbox(w http.ResponseWriter, r *http.Request) error {
	box := r.PathValue("box")
	was, err := s.Store.Delete(box)
	if err != nil {
		return err
	}
	if was && boxRe.MatchString(box) && s.MailRoot != "" {
		// The letters go with the mailbox.
		if err := os.RemoveAll(filepath.Join(s.MailRoot, s.Store.Domain, box)); err != nil {
			s.Log.Error("a deleted mailbox's letters were not removed", "mailbox", box, "error", err)
		}
		s.Log.Info("mailbox deleted", "mailbox", s.Store.Address(box))
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) list(w http.ResponseWriter, r *http.Request) error {
	user, err := s.user(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	folder := q.Get("folder")
	if folder == "" {
		folder = "INBOX"
	}
	if !folderOK(folder) {
		return refuse(http.StatusUnprocessableEntity, "invalid", "No such folder.")
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit < 1 || limit > 200 {
		limit = 50
	}
	before, _ := strconv.Atoi(q.Get("before"))
	if len(q.Get("q")) > 200 {
		return refuse(http.StatusUnprocessableEntity, "invalid", "The search is too long.")
	}
	list, total, err := s.Dovecot.List(r.Context(), user, folder, q.Get("q"), before, limit+1)
	if err != nil {
		return err
	}
	out := map[string]any{"folder": folder, "total": total}
	if len(list) > limit {
		list = list[:limit]
		out["next_before"] = list[len(list)-1].UID
	}
	out["messages"] = list
	writeJSON(w, 200, out)
	return nil
}

// open reads and parses the letter of the request.
func (s *Server) open(ctx context.Context, r *http.Request) (user, folder string, uid int, raw []byte, flags string, err error) {
	if user, err = s.user(r); err != nil {
		return
	}
	if folder, uid, err = letterOf(r); err != nil {
		return
	}
	raw, flags, err = s.Dovecot.Raw(ctx, user, folder, uid)
	return
}

func (s *Server) read(w http.ResponseWriter, r *http.Request) error {
	user, folder, uid, raw, flags, err := s.open(r.Context(), r)
	if err != nil {
		return err
	}
	l, err := ParseLetter(raw)
	if err != nil {
		// Not a letter anyone can parse: show it as text rather than nothing.
		l = &Letter{From: []Person{}, To: []Person{}, Text: toUTF8("", raw), Attachments: []Attachment{}}
	}
	sum := Summary{UID: uid, Folder: folder}
	sum.setFlags(flags)
	// Opening a letter reads it, unless asked not to (a preview).
	if !sum.Seen && r.URL.Query().Get("peek") == "" {
		if err := s.Dovecot.Flag(r.Context(), user, folder, uid, `\Seen`, true); err == nil {
			sum.Seen = true
		}
	}
	writeJSON(w, 200, struct {
		UID      int    `json:"uid"`
		Folder   string `json:"folder"`
		Size     int    `json:"size"`
		Seen     bool   `json:"seen"`
		Flagged  bool   `json:"flagged"`
		Answered bool   `json:"answered"`
		Draft    bool   `json:"draft,omitempty"`
		*Letter
	}{uid, folder, len(raw), sum.Seen, sum.Flagged, sum.Answered, sum.Draft, l})
	return nil
}

func (s *Server) raw(w http.ResponseWriter, r *http.Request) error {
	_, _, uid, raw, _, err := s.open(r.Context(), r)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "message/rfc822")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": "letter-" + strconv.Itoa(uid) + ".eml"}))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(raw)
	return nil
}

func (s *Server) attachment(w http.ResponseWriter, r *http.Request) error {
	_, _, _, raw, _, err := s.open(r.Context(), r)
	if err != nil {
		return err
	}
	l, err := ParseLetter(raw)
	n, nerr := strconv.Atoi(r.PathValue("n"))
	if err != nil || nerr != nil || n < 0 || n >= len(l.Attachments) {
		return refuse(http.StatusNotFound, "no_attachment", "No such attachment.")
	}
	a := l.Attachments[n]
	// The type is the sender's word: it is passed on for whoever downloads
	// the file, which is always a download, never a page to show.
	w.Header().Set("Content-Type", a.Type)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": a.Name}))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.Itoa(len(a.data)))
	_, _ = w.Write(a.data)
	return nil
}

func (s *Server) flags(w http.ResponseWriter, r *http.Request) error {
	user, err := s.user(r)
	if err != nil {
		return err
	}
	folder, uid, err := letterOf(r)
	if err != nil {
		return err
	}
	var in struct {
		Seen    *bool `json:"seen"`
		Flagged *bool `json:"flagged"`
	}
	if err := body(r, &in); err != nil {
		return err
	}
	if in.Seen == nil && in.Flagged == nil {
		return refuse(http.StatusUnprocessableEntity, "invalid", "Say what to change: seen or flagged.")
	}
	if in.Seen != nil {
		if err := s.Dovecot.Flag(r.Context(), user, folder, uid, `\Seen`, *in.Seen); err != nil {
			return err
		}
	}
	if in.Flagged != nil {
		if err := s.Dovecot.Flag(r.Context(), user, folder, uid, `\Flagged`, *in.Flagged); err != nil {
			return err
		}
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) move(w http.ResponseWriter, r *http.Request) error {
	user, err := s.user(r)
	if err != nil {
		return err
	}
	folder, uid, err := letterOf(r)
	if err != nil {
		return err
	}
	var in struct {
		Folder string `json:"folder"`
	}
	if err := body(r, &in); err != nil {
		return err
	}
	if !folderOK(in.Folder) || in.Folder == folder {
		return refuse(http.StatusUnprocessableEntity, "invalid", "Name another folder to move the letter to.")
	}
	if err := s.Dovecot.Move(r.Context(), user, folder, uid, in.Folder); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// remove puts a letter into Trash; one that is there already goes for good.
func (s *Server) remove(w http.ResponseWriter, r *http.Request) error {
	user, err := s.user(r)
	if err != nil {
		return err
	}
	folder, uid, err := letterOf(r)
	if err != nil {
		return err
	}
	if folder == "Trash" {
		err = s.Dovecot.Expunge(r.Context(), user, folder, uid)
	} else {
		err = s.Dovecot.Move(r.Context(), user, folder, uid, "Trash")
	}
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) empty(w http.ResponseWriter, r *http.Request) error {
	user, err := s.user(r)
	if err != nil {
		return err
	}
	folder := r.PathValue("folder")
	if folder != "Trash" && folder != "Junk" {
		return refuse(http.StatusUnprocessableEntity, "invalid", "Only Trash and Junk are emptied.")
	}
	if err := s.Dovecot.Empty(r.Context(), user, folder); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// maxBulk bounds the letters of one bulk request.
const maxBulk = 500

// bulk does one thing to several letters of a folder: seen / unseen, flag /
// unflag, move (to "to"), delete (to Trash; from Trash for good).
func (s *Server) bulk(w http.ResponseWriter, r *http.Request) error {
	user, err := s.user(r)
	if err != nil {
		return err
	}
	folder := r.PathValue("folder")
	if !folderOK(folder) {
		return ErrNoLetter
	}
	var in struct {
		UIDs   []int  `json:"uids"`
		Action string `json:"action"`
		To     string `json:"to"`
	}
	if err := body(r, &in); err != nil {
		return err
	}
	seen, uids := map[int]bool{}, []int{}
	for _, u := range in.UIDs {
		if u > 0 && !seen[u] {
			seen[u] = true
			uids = append(uids, u)
		}
	}
	if len(uids) == 0 || len(uids) > maxBulk {
		return refuse(http.StatusUnprocessableEntity, "invalid", fmt.Sprintf("Name 1 to %d letters.", maxBulk))
	}
	ctx := r.Context()
	switch in.Action {
	case "seen", "unseen":
		err = s.Dovecot.FlagSet(ctx, user, folder, uids, `\Seen`, in.Action == "seen")
	case "flag", "unflag":
		err = s.Dovecot.FlagSet(ctx, user, folder, uids, `\Flagged`, in.Action == "flag")
	case "move":
		if !folderOK(in.To) || in.To == folder {
			return refuse(http.StatusUnprocessableEntity, "invalid", "Name another folder to move the letters to.")
		}
		err = s.Dovecot.MoveSet(ctx, user, folder, uids, in.To)
	case "delete":
		if folder == "Trash" {
			err = s.Dovecot.ExpungeSet(ctx, user, folder, uids)
		} else {
			err = s.Dovecot.MoveSet(ctx, user, folder, uids, "Trash")
		}
	default:
		return refuse(http.StatusUnprocessableEntity, "invalid", "The action is seen, unseen, flag, unflag, move or delete.")
	}
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// looks says what a mailbox's INBOX looked like on disk: it changes when a
// letter comes, is read, moved or deleted.
func (s *Server) looks(box string) string {
	var b strings.Builder
	for _, d := range []string{"new", "cur"} {
		if fi, err := os.Stat(filepath.Join(s.MailRoot, s.Store.Domain, box, d)); err == nil {
			b.WriteString(strconv.FormatInt(fi.ModTime().UnixNano(), 36) + ";")
		}
	}
	return b.String()
}

// unseen counts the unread letters in the Inboxes of applications' mailboxes
// (those that have one): the dashboard's badge, asked on every page, so a
// mailbox that looks as it did is not counted again.
func (s *Server) unseen(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Apps []string `json:"apps"`
	}
	if err := body(r, &in); err != nil {
		return err
	}
	if len(in.Apps) > 1000 {
		return refuse(http.StatusUnprocessableEntity, "invalid", "Too many applications.")
	}
	out, total := map[string]int{}, 0
	for _, app := range in.Apps {
		app = strings.ToLower(strings.TrimSpace(app))
		box, ok := s.Store.Box(app)
		if !ok {
			continue
		}
		looks := s.looks(box)
		s.unseenMu.Lock()
		c, hit := s.unseenOf[box]
		s.unseenMu.Unlock()
		if !hit || c.looks != looks || looks == "" {
			c = unseenCount{looks: looks}
			if looks != "" { // no folders yet: nothing came
				folders, err := s.Dovecot.Status(r.Context(), s.Store.Address(box))
				if err != nil {
					return err
				}
				for _, f := range folders {
					if f.Name == "INBOX" {
						c.n = f.Unseen
					}
				}
			}
			s.unseenMu.Lock()
			if s.unseenOf == nil {
				s.unseenOf = map[string]unseenCount{}
			}
			s.unseenOf[box] = c
			s.unseenMu.Unlock()
		}
		out[app] = c.n
		total += c.n
	}
	writeJSON(w, 200, map[string]any{"unseen": out, "total": total})
	return nil
}

// DNSRecord is a record the owner of the mail domain publishes.
type DNSRecord struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Value string `json:"value"`
	// Why says what the record is for.
	Why string `json:"why"`
}

// dkimRecord reads the public half of the signing key from the file
// rspamadm wrote when the key was made (a zone-file entry: quoted pieces
// in brackets).
func dkimRecord(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var v strings.Builder
	rest := string(b)
	for {
		i := strings.IndexByte(rest, '"')
		if i < 0 {
			break
		}
		j := strings.IndexByte(rest[i+1:], '"')
		if j < 0 {
			break
		}
		v.WriteString(rest[i+1 : i+1+j])
		rest = rest[i+j+2:]
	}
	return v.String()
}

// dns lists the DNS records the mail domain needs for its letters to be
// taken by others: where mail for it goes, who may send in its name, the
// key its letters are signed with, and what to do with letters that fail.
func (s *Server) dns(w http.ResponseWriter, r *http.Request) error {
	d := s.Store.Domain
	host := s.Hostname
	if host == "" {
		host = "mail." + d
	}
	recs := []DNSRecord{
		{Type: "MX", Name: d, Value: "10 " + host + ".", Why: "Mail for the domain comes to this server."},
		{Type: "TXT", Name: d, Value: "v=spf1 mx -all", Why: "SPF: only the domain's mail server sends in its name."},
	}
	if key := dkimRecord(filepath.Join(s.Store.Dir, "dkim", d+".luna.txt")); key != "" {
		recs = append(recs, DNSRecord{Type: "TXT", Name: "luna._domainkey." + d, Value: key, Why: "DKIM: the public key the server's letters are signed with."})
	}
	recs = append(recs, DNSRecord{Type: "TXT", Name: "_dmarc." + d, Value: "v=DMARC1; p=quarantine; adkim=s; aspf=s", Why: "DMARC: letters that pass neither SPF nor DKIM go to spam. Start with p=none to only watch."})
	writeJSON(w, 200, map[string]any{"domain": d, "host": host, "dkim": len(recs) == 4, "records": recs})
	return nil
}
