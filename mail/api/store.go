package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// boxRe is the part of a project's address before the @: what the
// dashboard makes up for it.
var boxRe = regexp.MustCompile(`^[a-z0-9]{6,32}$`)

// ErrTaken: the name is someone's already (a person's mailbox, or another
// application's).
var ErrTaken = errors.New("the name is taken")

// Store keeps the list of the projects' mailboxes: three small files on
// the mail volume, rewritten whole.
//
//	mailboxes          dovecot's user table (passwd-file; no passwords:
//	                   nobody logs in as a project)
//	postfix-mailboxes  postfix's table of addresses it takes mail for
//	apps.json          which application a mailbox belongs to
type Store struct {
	Dir    string
	Domain string
	// Reserved are names that are not for projects (the people's mailboxes
	// of the mail server).
	Reserved map[string]bool
	// Changed is called after the files changed (postfix is told to read
	// its table again).
	Changed func()

	mu   sync.Mutex
	apps map[string]string // box → application id
}

// Open reads the list, or starts an empty one.
func (s *Store) Open() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return err
	}
	s.apps = map[string]string{}
	b, err := os.ReadFile(filepath.Join(s.Dir, "apps.json"))
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return err
	default:
		if err := json.Unmarshal(b, &s.apps); err != nil {
			return fmt.Errorf("apps.json: %w", err)
		}
	}
	return s.write() // the tables are there from the first start, even empty
}

// Address is a mailbox's address.
func (s *Store) Address(box string) string { return box + "@" + s.Domain }

// App returns the application a mailbox belongs to.
func (s *Store) App(box string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	app, ok := s.apps[box]
	return app, ok
}

// Box returns the mailbox of an application.
func (s *Store) Box(app string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for box, a := range s.apps {
		if a == app {
			return box, true
		}
	}
	return "", false
}

// Boxes returns every mailbox with its application.
func (s *Store) Boxes() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]string, len(s.apps))
	for b, a := range s.apps {
		out[b] = a
	}
	return out
}

// Put makes a mailbox for an application; doing it again changes nothing.
// created reports whether it is new.
func (s *Store) Put(box, app string) (created bool, err error) {
	if !boxRe.MatchString(box) {
		return false, fmt.Errorf("a mailbox's name is 6 to 32 small letters and digits")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Reserved[box] {
		return false, ErrTaken
	}
	if cur, ok := s.apps[box]; ok {
		if cur != app {
			return false, ErrTaken
		}
		return false, nil
	}
	s.apps[box] = app
	if err := s.write(); err != nil {
		delete(s.apps, box)
		return false, err
	}
	s.changed()
	return true, nil
}

// Delete removes a mailbox from the list (its letters are the caller's to
// remove). It reports whether it was there.
func (s *Store) Delete(box string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	app, ok := s.apps[box]
	if !ok {
		return false, nil
	}
	delete(s.apps, box)
	if err := s.write(); err != nil {
		s.apps[box] = app
		return false, err
	}
	s.changed()
	return true, nil
}

func (s *Store) changed() {
	if s.Changed != nil {
		s.Changed()
	}
}

// write stores the three files; each is replaced in one step.
func (s *Store) write() error {
	boxes := make([]string, 0, len(s.apps))
	for b := range s.apps {
		boxes = append(boxes, b)
	}
	sort.Strings(boxes)
	var users, table strings.Builder
	for _, b := range boxes {
		users.WriteString(s.Address(b) + "::::::\n")
		table.WriteString(s.Address(b) + " OK\n")
	}
	apps, err := json.MarshalIndent(s.apps, "", "  ")
	if err != nil {
		return err
	}
	for name, data := range map[string]string{"mailboxes": users.String(), "postfix-mailboxes": table.String(), "apps.json": string(apps) + "\n"} {
		path := filepath.Join(s.Dir, name)
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, []byte(data), 0o644); err != nil {
			return err
		}
		if err := os.Rename(tmp, path); err != nil {
			return err
		}
	}
	return nil
}
