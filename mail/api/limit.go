package main

import (
	"bufio"
	"context"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Limiter is how much a mailbox may send: so many recipients an hour and a
// day, whichever way the letters leave — through this API or through the
// submission port after a login (Postfix asks Policy below). A stolen
// password or a script gone wrong then sends a handful of letters, not a
// flood that puts the whole domain on the block lists.
//
// The counts are kept in memory: a restart of the container forgets them.
type Limiter struct {
	// Hour and Day are recipients per mailbox; 0 is no limit.
	Hour, Day int
	// System is the mail server's own mailbox (noreply@…): Luna's letters to
	// everyone's users go through it, so it may send SystemTimes as much.
	System      string
	SystemTimes int
	Now         func() time.Time

	mu   sync.Mutex
	sent map[string][]sending
}

type sending struct {
	at time.Time
	n  int
}

// Take counts n recipients of one letter against the mailbox. It reports
// false, and how long to wait, when the letter is over the hour's or the
// day's limit; nothing is counted then. A letter into an empty window always
// goes, so a limit below one letter's recipients does not shut a mailbox.
func (l *Limiter) Take(mailbox string, n int) (bool, time.Duration) {
	if l == nil || (l.Hour <= 0 && l.Day <= 0) {
		return true, 0
	}
	if n < 1 {
		n = 1
	}
	mailbox = strings.ToLower(strings.TrimSpace(mailbox))
	times := 1
	if mailbox != "" && mailbox == l.System && l.SystemTimes > 1 {
		times = l.SystemTimes
	}
	now := time.Now()
	if l.Now != nil {
		now = l.Now()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sent == nil {
		l.sent = map[string][]sending{}
	}
	// Forget what is older than a day.
	list := l.sent[mailbox]
	for len(list) > 0 && !list[0].at.After(now.Add(-24*time.Hour)) {
		list = list[1:]
	}
	var wait time.Duration
	for _, w := range []struct {
		limit int
		span  time.Duration
	}{{l.Hour * times, time.Hour}, {l.Day * times, 24 * time.Hour}} {
		if w.limit <= 0 {
			continue
		}
		used, from := 0, now.Add(-w.span)
		for _, s := range list {
			if s.at.After(from) {
				used += s.n
			}
		}
		if used == 0 || used+n <= w.limit {
			continue
		}
		// Room is there once enough of the oldest letters leave the window.
		over := used + n - w.limit
		for _, s := range list {
			if !s.at.After(from) {
				continue
			}
			over -= s.n
			if d := s.at.Add(w.span).Sub(now); over <= 0 {
				if d > wait {
					wait = d
				}
				break
			}
		}
		if wait <= 0 {
			wait = time.Minute
		}
	}
	if wait > 0 {
		l.sent[mailbox] = list
		return false, wait
	}
	l.sent[mailbox] = append(list, sending{now, n})
	return true, 0
}

// waitWords is the wait for a person: "5 minutes", "2 hours".
func waitWords(d time.Duration) string {
	if m := int(d.Minutes()) + 1; m < 90 {
		if m == 1 {
			return "a minute"
		}
		return strconv.Itoa(m) + " minutes"
	}
	return strconv.Itoa(int(d.Hours())+1) + " hours"
}

// Policy answers Postfix's policy requests (main.cf:
// smtpd_end_of_data_restrictions = check_policy_service inet:127.0.0.1:10031):
// a letter of a logged-in sender is counted against the sender's mailbox
// and put off (450) when the mailbox has sent as much as it may. Letters
// without a login — mail coming in — are not its business.
//
// The protocol (Postfix's SMTPD_POLICY_README): "name=value" lines, an empty
// line ends a request; the answer is "action=…" and an empty line. A
// connection carries many requests.
func (l *Limiter) Policy(ctx context.Context, ln net.Listener, log *slog.Logger) {
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Error("the sending limit's listener", "error", err)
			time.Sleep(time.Second)
			continue
		}
		go l.policyConn(conn, log)
	}
}

func (l *Limiter) policyConn(conn net.Conn, log *slog.Logger) {
	defer conn.Close()
	r := bufio.NewReaderSize(conn, 64<<10)
	req := map[string]string{}
	for {
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Minute))
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		if line != "" {
			if k, v, ok := strings.Cut(line, "="); ok && len(req) < 100 {
				req[k] = v
			}
			continue
		}
		action := l.policy(req, log)
		req = map[string]string{}
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if _, err := fmt.Fprintf(conn, "action=%s\n\n", action); err != nil {
			return
		}
	}
}

// policy is the answer to one request.
func (l *Limiter) policy(req map[string]string, log *slog.Logger) string {
	user := strings.ToLower(strings.TrimSpace(req["sasl_username"]))
	if req["request"] != "smtpd_access_policy" || user == "" || req["protocol_state"] != "END-OF-MESSAGE" {
		return "DUNNO"
	}
	n, _ := strconv.Atoi(req["recipient_count"])
	if ok, wait := l.Take(user, n); !ok {
		log.Warn("a letter was put off: the mailbox has sent as much as it may", "mailbox", user, "recipients", n, "wait", wait.Round(time.Second).String())
		return "450 4.7.1 This mailbox has sent as many letters as it may for now; try again in " + waitWords(wait)
	}
	return "DUNNO"
}
