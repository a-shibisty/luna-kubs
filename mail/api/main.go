// luna-mail-api is the API of Luna's mail server for the dashboard and
// luna-scripts: the mailboxes of the projects (one address each), their
// letters read, searched, moved and deleted. It runs in the mail container
// next to postfix and dovecot, keeps no database of its own — dovecot's
// maildirs are the store — and reaches them through doveadm.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func main() {
	log := slog.New(slog.NewTextHandler(os.Stdout, nil)).With("app", "luna-mail-api")
	domain := strings.ToLower(env("MAIL_DOMAIN", ""))
	var tokens []string
	for _, t := range strings.Split(os.Getenv("MAIL_API_TOKENS"), ",") {
		if t = strings.TrimSpace(t); t != "" {
			if len(t) < 16 {
				log.Error("a token of MAIL_API_TOKENS is shorter than 16 characters")
				os.Exit(1)
			}
			tokens = append(tokens, t)
		}
	}
	if domain == "" {
		log.Error("MAIL_DOMAIN is required")
		os.Exit(1)
	}
	// How much a mailbox may send, through this API and through the
	// submission port alike (limit.go). It serves Postfix even when the API
	// itself is off.
	atoi := func(key string, def int) int {
		n, err := strconv.Atoi(env(key, strconv.Itoa(def)))
		if err != nil || n < 0 {
			log.Error(key + " is not a number")
			os.Exit(1)
		}
		return n
	}
	limit := &Limiter{Hour: atoi("MAIL_SEND_LIMIT_HOUR", 100), Day: atoi("MAIL_SEND_LIMIT_DAY", 500), SystemTimes: atoi("MAIL_SEND_LIMIT_SYSTEM_TIMES", 10)}
	if name := strings.ToLower(strings.TrimSpace(os.Getenv("MAIL_USERNAME"))); name != "" {
		limit.System = name + "@" + domain
	}
	pctx, stopPolicy := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stopPolicy()
	if addr := env("MAIL_POLICY_ADDR", "127.0.0.1:10031"); addr != "off" {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			log.Error("the sending limit cannot listen for postfix", "addr", addr, "error", err)
			os.Exit(1)
		}
		go limit.Policy(pctx, ln, log)
		log.Info("sending limit", "per_hour", limit.Hour, "per_day", limit.Day, "system_times", limit.SystemTimes, "postfix_asks", addr)
	}
	if len(tokens) == 0 {
		// A stack without the Messages section: nothing to serve, and
		// supervisord should not restart this for ever.
		log.Info("MAIL_API_TOKENS is empty: the mail API is off")
		off := make(chan os.Signal, 1)
		signal.Notify(off, syscall.SIGTERM, syscall.SIGINT)
		<-off
		return
	}
	root := env("MAIL_ROOT", "/var/mail/vhosts")
	reload := env("MAIL_API_RELOAD", "postfix reload")
	store := &Store{Dir: env("MAIL_API_STATE", root+"/.luna"), Domain: domain, Reserved: map[string]bool{}}
	for _, name := range strings.Split(env("MAIL_RESERVED", os.Getenv("MAIL_USERNAME")+",postmaster,abuse,root,admin,noreply,no-reply,mailer-daemon"), ",") {
		if name = strings.ToLower(strings.TrimSpace(name)); name != "" {
			store.Reserved[name] = true
		}
	}
	store.Changed = func() {
		// postfix reads its table of addresses when a process starts.
		if f := strings.Fields(reload); len(f) > 0 {
			if out, err := exec.Command(f[0], f[1:]...).CombinedOutput(); err != nil {
				log.Error("postfix was not told of the new list of mailboxes", "error", err, "output", strings.TrimSpace(string(out)))
			}
		}
	}
	if err := store.Open(); err != nil {
		log.Error("the list of mailboxes cannot be opened", "error", err)
		os.Exit(1)
	}
	system := ""
	if name := strings.ToLower(strings.TrimSpace(os.Getenv("MAIL_USERNAME"))); name != "" {
		system = name + "@" + domain
	}
	host, _ := os.Hostname()
	if !strings.Contains(host, ".") {
		host = env("MAIL_HOSTNAME", "")
	}
	srv := &Server{SystemFrom: system, Hostname: env("MAIL_HOSTNAME", host), Store: store, Dovecot: &Dovecot{Conf: os.Getenv("MAIL_API_DOVECONF")}, Tokens: tokens, MailRoot: root, Sendmail: Sendmail, Limit: limit, Log: log}
	// New letters are told to luna-scripts ("A letter came" triggers).
	if url, token := env("MAIL_EVENTS_URL", ""), env("MAIL_EVENTS_TOKEN", ""); url != "" && token != "" {
		poll, _ := time.ParseDuration(env("MAIL_EVENTS_POLL", "5s"))
		watcher := &Watcher{Store: store, Dovecot: srv.Dovecot, MailRoot: root, URL: url, Token: token, Poll: poll, Log: log}
		wctx, stopWatch := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
		defer stopWatch()
		go watcher.Run(wctx)
		log.Info("new letters are reported", "to", url)
	}
	hs := &http.Server{Addr: env("MAIL_API_ADDR", ":8080"), Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = hs.Shutdown(sctx)
	}()
	log.Info("listening", "addr", hs.Addr, "domain", domain)
	if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Error("stopped", "error", err)
		os.Exit(1)
	}
}
