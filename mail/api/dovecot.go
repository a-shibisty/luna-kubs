package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Folders are the folders of every mailbox, in the order shown, with what
// each is for. There are no folders of a person's own making yet.
var Folders = []struct{ Name, Role string }{
	{"INBOX", "inbox"}, {"Sent", "sent"}, {"Drafts", "drafts"}, {"Archive", "archive"}, {"Junk", "junk"}, {"Trash", "trash"},
}

func folderOK(name string) bool {
	for _, f := range Folders {
		if f.Name == name {
			return true
		}
	}
	return false
}

// Errors of the store.
var (
	ErrNoMailbox = errors.New("no such mailbox")
	ErrNoLetter  = errors.New("no such letter")
)

// Dovecot reaches the mailboxes through doveadm, which runs in the same
// container as dovecot: no logins, no network.
type Dovecot struct {
	// Bin is the doveadm program; Conf its configuration file (dovecot's
	// own when empty).
	Bin, Conf string
	Timeout   time.Duration
}

// run calls doveadm; json asks for its JSON output.
func (d *Dovecot) run(ctx context.Context, stdin []byte, json bool, args ...string) ([]byte, error) {
	timeout := d.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var full []string
	if d.Conf != "" {
		full = append(full, "-c", d.Conf)
	}
	if json {
		full = append(full, "-f", "json")
	}
	bin := d.Bin
	if bin == "" {
		bin = "doveadm"
	}
	var out, errb bytes.Buffer
	var err error
	for try := 0; ; try++ {
		out.Reset()
		errb.Reset()
		cmd := exec.CommandContext(ctx, bin, append(full, args...)...)
		if stdin != nil {
			cmd.Stdin = bytes.NewReader(stdin)
		}
		cmd.Stdout, cmd.Stderr = &out, &errb
		if err = cmd.Run(); err == nil {
			return out.Bytes(), nil
		}
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 67 { // EX_NOUSER
			break
		}
		// dovecot rereads its table of users once a second at most: a
		// mailbox made a moment ago may not be known to it yet.
		if try == 1 {
			return nil, ErrNoMailbox
		}
		select {
		case <-ctx.Done():
			return nil, ErrNoMailbox
		case <-time.After(1100 * time.Millisecond):
		}
	}
	msg := strings.TrimSpace(errb.String())
	if i := strings.LastIndexByte(msg, '\n'); i >= 0 {
		msg = msg[i+1:]
	}
	return nil, fmt.Errorf("doveadm %s: %v: %s", args[0], err, msg)
}

// FolderInfo is a folder with its counts.
type FolderInfo struct {
	Name     string `json:"name"`
	Role     string `json:"role"`
	Messages int    `json:"messages"`
	Unseen   int    `json:"unseen"`
}

// Status returns the folders of a mailbox with their counts.
func (d *Dovecot) Status(ctx context.Context, user string) ([]FolderInfo, error) {
	out, err := d.run(ctx, nil, true, "mailbox", "status", "-u", user, "messages unseen", "*")
	if err != nil {
		return nil, err
	}
	var rows []map[string]string
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil, fmt.Errorf("doveadm mailbox status: %w", err)
	}
	by := map[string]map[string]string{}
	for _, r := range rows {
		by[r["mailbox"]] = r
	}
	list := make([]FolderInfo, 0, len(Folders))
	for _, f := range Folders {
		info := FolderInfo{Name: f.Name, Role: f.Role}
		if r := by[f.Name]; r != nil {
			info.Messages, _ = strconv.Atoi(r["messages"])
			info.Unseen, _ = strconv.Atoi(r["unseen"])
		}
		list = append(list, info)
	}
	return list, nil
}

// Summary is a letter in a list.
type Summary struct {
	UID         int        `json:"uid"`
	Folder      string     `json:"folder"`
	From        []Person   `json:"from"`
	To          []Person   `json:"to"`
	Subject     string     `json:"subject"`
	Date        *time.Time `json:"date,omitempty"`
	Received    time.Time  `json:"received"`
	Size        int        `json:"size"`
	Seen        bool       `json:"seen"`
	Flagged     bool       `json:"flagged"`
	Answered    bool       `json:"answered"`
	Draft       bool       `json:"draft,omitempty"`
	Attachments bool       `json:"attachments"`
	Snippet     string     `json:"snippet"`
}

// uids returns the UIDs of a folder that match a search, ascending.
func (d *Dovecot) uids(ctx context.Context, user, folder, q string) ([]int, error) {
	args := []string{"search", "-u", user, "mailbox", folder}
	if q = strings.TrimSpace(q); q != "" {
		args = append(args, "text", q)
	} else {
		args = append(args, "all")
	}
	out, err := d.run(ctx, nil, false, args...)
	if err != nil {
		return nil, err
	}
	var list []int
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) == 2 {
			if n, err := strconv.Atoi(f[1]); err == nil {
				list = append(list, n)
			}
		}
	}
	sort.Ints(list)
	return list, nil
}

// List returns letters of a folder, newest first: those with a UID below
// before (all when 0), limit at most, that match q. total counts all that
// match.
func (d *Dovecot) List(ctx context.Context, user, folder, q string, before, limit int) (list []Summary, total int, err error) {
	all, err := d.uids(ctx, user, folder, q)
	if err != nil {
		return nil, 0, err
	}
	total = len(all)
	var page []string
	for i := len(all) - 1; i >= 0 && len(page) < limit; i-- {
		if before <= 0 || all[i] < before {
			page = append(page, strconv.Itoa(all[i]))
		}
	}
	list = []Summary{}
	if len(page) == 0 {
		return list, total, nil
	}
	out, err := d.run(ctx, nil, true, "fetch", "-u", user, "uid flags date.received.unixtime size.virtual body.snippet hdr", "mailbox", folder, "uid", strings.Join(page, ","))
	if err != nil {
		return nil, 0, err
	}
	var rows []map[string]string
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil, 0, fmt.Errorf("doveadm fetch: %w", err)
	}
	for _, r := range rows {
		s := Summary{Folder: folder, From: []Person{}, To: []Person{}, Snippet: strings.TrimSpace(toUTF8("", []byte(r["body.snippet"])))}
		s.UID, _ = strconv.Atoi(r["uid"])
		s.Size, _ = strconv.Atoi(r["size.virtual"])
		if ts, err := strconv.ParseInt(r["date.received.unixtime"], 10, 64); err == nil {
			s.Received = time.Unix(ts, 0).UTC()
		}
		s.setFlags(r["flags"])
		if m, err := mail.ReadMessage(strings.NewReader(r["hdr"] + "\r\n")); err == nil {
			h := headOf(m.Header)
			s.From, s.To, s.Subject, s.Date = h.From, h.To, h.Subject, h.Date
			kind := strings.ToLower(m.Header.Get("Content-Type"))
			s.Attachments = strings.HasPrefix(strings.TrimSpace(kind), "multipart/mixed")
		}
		list = append(list, s)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].UID > list[j].UID })
	return list, total, nil
}

func (s *Summary) setFlags(flags string) {
	for _, f := range strings.Fields(flags) {
		switch strings.ToLower(f) {
		case `\seen`:
			s.Seen = true
		case `\flagged`:
			s.Flagged = true
		case `\answered`:
			s.Answered = true
		case `\draft`:
			s.Draft = true
		}
	}
}

// Raw returns a letter as it is stored, with its flags. It is asked for
// without doveadm's JSON, which replaces the bytes of letters that are not
// UTF-8.
func (d *Dovecot) Raw(ctx context.Context, user, folder string, uid int) ([]byte, string, error) {
	q := []string{"mailbox", folder, "uid", strconv.Itoa(uid)}
	out, err := d.run(ctx, nil, true, append([]string{"fetch", "-u", user, "flags"}, q...)...)
	if err != nil {
		return nil, "", err
	}
	var rows []map[string]string
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil, "", fmt.Errorf("doveadm fetch: %w", err)
	}
	if len(rows) == 0 {
		return nil, "", ErrNoLetter
	}
	raw, err := d.run(ctx, nil, false, append([]string{"fetch", "-u", user, "text"}, q...)...)
	if err != nil {
		return nil, "", err
	}
	raw, ok := bytes.CutPrefix(raw, []byte("text:\n"))
	if !ok {
		return nil, "", ErrNoLetter
	}
	return raw, rows[0]["flags"], nil
}

// one is the query of one letter, after making sure it is there: doveadm
// changes nothing and says nothing when a UID matches no letter.
func (d *Dovecot) one(ctx context.Context, user, folder string, uid int) ([]string, error) {
	q := []string{"mailbox", folder, "uid", strconv.Itoa(uid)}
	out, err := d.run(ctx, nil, false, append([]string{"search", "-u", user}, q...)...)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(string(out)) == "" {
		return nil, ErrNoLetter
	}
	return q, nil
}

// Flag sets or clears a flag (\Seen, \Flagged…) of a letter.
func (d *Dovecot) Flag(ctx context.Context, user, folder string, uid int, flag string, on bool) error {
	q, err := d.one(ctx, user, folder, uid)
	if err != nil {
		return err
	}
	verb := "remove"
	if on {
		verb = "add"
	}
	_, err = d.run(ctx, nil, false, append([]string{"flags", verb, "-u", user, flag}, q...)...)
	return err
}

// Move moves a letter to another folder.
func (d *Dovecot) Move(ctx context.Context, user, folder string, uid int, to string) error {
	q, err := d.one(ctx, user, folder, uid)
	if err != nil {
		return err
	}
	_, err = d.run(ctx, nil, false, append([]string{"move", "-u", user, to}, q...)...)
	return err
}

// Expunge deletes a letter for good.
func (d *Dovecot) Expunge(ctx context.Context, user, folder string, uid int) error {
	q, err := d.one(ctx, user, folder, uid)
	if err != nil {
		return err
	}
	_, err = d.run(ctx, nil, false, append([]string{"expunge", "-u", user}, q...)...)
	return err
}

// Empty deletes every letter of a folder for good.
func (d *Dovecot) Empty(ctx context.Context, user, folder string) error {
	_, err := d.run(ctx, nil, false, "expunge", "-u", user, "mailbox", folder, "all")
	return err
}

// Save puts a letter into a folder.
func (d *Dovecot) Save(ctx context.Context, user, folder string, raw []byte) error {
	_, err := d.run(ctx, raw, false, "save", "-u", user, "-m", folder)
	return err
}

// Find returns the UID of the letter with a Message-ID in a folder (the
// newest, if there are several), or 0.
func (d *Dovecot) Find(ctx context.Context, user, folder, id string) (int, error) {
	out, err := d.run(ctx, nil, false, "search", "-u", user, "mailbox", folder, "header", "Message-ID", "<"+id+">")
	if err != nil {
		return 0, err
	}
	uid := 0
	for _, line := range strings.Split(string(out), "\n") {
		if f := strings.Fields(line); len(f) == 2 {
			if n, err := strconv.Atoi(f[1]); err == nil && n > uid {
				uid = n
			}
		}
	}
	return uid, nil
}

// Mark is a letter's place: its UID and the id of its folder (doveadm's
// search gives the folder's GUID, the same for every letter in it; a
// mailbox made anew under an old name has another). The two together name a
// letter for good.
type Mark struct {
	UID  int
	GUID string
}

// UIDs lists the letters of a folder, oldest first.
func (d *Dovecot) UIDs(ctx context.Context, user, folder string) ([]Mark, error) {
	out, err := d.run(ctx, nil, false, "search", "-u", user, "mailbox", folder, "all")
	if err != nil {
		return nil, err
	}
	var list []Mark
	for _, line := range strings.Split(string(out), "\n") {
		if f := strings.Fields(line); len(f) == 2 {
			if n, err := strconv.Atoi(f[1]); err == nil {
				list = append(list, Mark{UID: n, GUID: f[0]})
			}
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].UID < list[j].UID })
	return list, nil
}

// set is the query of several letters of a folder.
func set(folder string, uids []int) []string {
	parts := make([]string, len(uids))
	for i, u := range uids {
		parts[i] = strconv.Itoa(u)
	}
	return []string{"mailbox", folder, "uid", strings.Join(parts, ",")}
}

// FlagSet marks several letters at once; those that are not there are
// passed over.
func (d *Dovecot) FlagSet(ctx context.Context, user, folder string, uids []int, flag string, on bool) error {
	verb := "remove"
	if on {
		verb = "add"
	}
	_, err := d.run(ctx, nil, false, append([]string{"flags", verb, "-u", user, flag}, set(folder, uids)...)...)
	return err
}

// MoveSet moves several letters to another folder.
func (d *Dovecot) MoveSet(ctx context.Context, user, folder string, uids []int, to string) error {
	_, err := d.run(ctx, nil, false, append([]string{"move", "-u", user, to}, set(folder, uids)...)...)
	return err
}

// ExpungeSet removes several letters for good.
func (d *Dovecot) ExpungeSet(ctx context.Context, user, folder string, uids []int) error {
	_, err := d.run(ctx, nil, false, append([]string{"expunge", "-u", user}, set(folder, uids)...)...)
	return err
}
