package main

import (
	"bytes"
	"encoding/base64"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"strings"
	"time"
)

// Person is a name and an address of a letter.
type Person struct {
	Name    string `json:"name,omitempty"`
	Address string `json:"address"`
}

// Attachment is a file of a letter (or a picture its HTML shows).
type Attachment struct {
	Index     int    `json:"index"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	Size      int    `json:"size"`
	Inline    bool   `json:"inline,omitempty"`
	ContentID string `json:"content_id,omitempty"`
	data      []byte
}

// Letter is a letter read for people.
type Letter struct {
	From        []Person     `json:"from"`
	To          []Person     `json:"to"`
	Cc          []Person     `json:"cc,omitempty"`
	Bcc         []Person     `json:"bcc,omitempty"` // in one's own Sent and Drafts only
	ReplyTo     []Person     `json:"reply_to,omitempty"`
	Subject     string       `json:"subject"`
	Date        *time.Time   `json:"date,omitempty"`
	MessageID   string       `json:"message_id,omitempty"`
	InReplyTo   string       `json:"in_reply_to,omitempty"`
	References  []string     `json:"references,omitempty"`
	Text        string       `json:"text"`
	HTML        string       `json:"html,omitempty"`
	Attachments []Attachment `json:"attachments"`
}

// people reads an address header; what does not parse is kept as a name,
// so the reader still sees who it claims to be from.
func people(h mail.Header, key string) []Person {
	raw := strings.TrimSpace(h.Get(key))
	if raw == "" {
		return nil
	}
	p := mail.AddressParser{WordDecoder: words}
	list, err := p.ParseList(raw)
	if err != nil {
		return []Person{{Name: header(raw)}}
	}
	out := make([]Person, 0, len(list))
	for _, a := range list {
		out = append(out, Person{Name: strings.TrimSpace(a.Name), Address: a.Address})
	}
	return out
}

// ids reads a header of message ids (<a@b> <c@d>).
func ids(v string) []string {
	var out []string
	for _, f := range strings.Fields(v) {
		if f = strings.Trim(f, "<>,"); f != "" {
			out = append(out, f)
		}
	}
	return out
}

// headOf fills what the headers say.
func headOf(h mail.Header) Letter {
	l := Letter{From: people(h, "From"), To: people(h, "To"), Cc: people(h, "Cc"), Bcc: people(h, "Bcc"), ReplyTo: people(h, "Reply-To"),
		Subject: header(h.Get("Subject")), InReplyTo: strings.Join(ids(h.Get("In-Reply-To")), " "), References: ids(h.Get("References")), Attachments: []Attachment{}}
	if l.From == nil {
		l.From = []Person{}
	}
	if l.To == nil {
		l.To = []Person{}
	}
	if id := ids(h.Get("Message-Id")); len(id) > 0 {
		l.MessageID = id[0]
	}
	if t, err := mail.ParseDate(h.Get("Date")); err == nil {
		t = t.UTC()
		l.Date = &t
	}
	return l
}

// maxParts and maxDepth bound what is read of one letter.
const (
	maxParts = 200
	maxDepth = 8
)

// ParseLetter reads a letter: its headers, the text and the HTML a person
// would read, and its attachments.
func ParseLetter(raw []byte) (*Letter, error) {
	m, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	l := headOf(m.Header)
	n := 0
	l.walk(textproto.MIMEHeader(m.Header), m.Body, 0, &n)
	return &l, nil
}

func (l *Letter) walk(h textproto.MIMEHeader, body io.Reader, depth int, n *int) {
	if *n++; *n > maxParts || depth > maxDepth {
		return
	}
	kind, params, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil || kind == "" {
		kind, params = "text/plain", map[string]string{}
	}
	if strings.HasPrefix(kind, "multipart/") && params["boundary"] != "" {
		mr := multipart.NewReader(body, params["boundary"])
		for {
			p, err := mr.NextRawPart()
			if err != nil {
				return
			}
			l.walk(p.Header, p, depth+1, n)
		}
	}
	data, _ := io.ReadAll(decoded(h.Get("Content-Transfer-Encoding"), body))
	disp, dparams, _ := mime.ParseMediaType(h.Get("Content-Disposition"))
	name := dparams["filename"]
	if name == "" {
		name = params["name"]
	}
	name = header(name)
	cid := strings.Trim(strings.TrimSpace(h.Get("Content-Id")), "<>")
	isText := kind == "text/plain" || kind == "text/html"
	if isText && disp != "attachment" && name == "" {
		text := toUTF8(params["charset"], data)
		if kind == "text/plain" && l.Text == "" {
			l.Text = text
			return
		}
		if kind == "text/html" && l.HTML == "" {
			l.HTML = text
			return
		}
	}
	if name == "" {
		name = "attachment"
		if exts, _ := mime.ExtensionsByType(kind); len(exts) > 0 {
			name += exts[0]
		}
	}
	l.Attachments = append(l.Attachments, Attachment{Index: len(l.Attachments), Name: name, Type: kind, Size: len(data),
		Inline: disp == "inline" || (cid != "" && disp != "attachment"), ContentID: cid, data: data})
}

// decoded undoes a part's transfer encoding.
func decoded(encoding string, r io.Reader) io.Reader {
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "base64":
		return base64.NewDecoder(base64.StdEncoding, newlineless{r})
	case "quoted-printable":
		return quotedprintable.NewReader(r)
	}
	return r
}

// newlineless drops line ends (and stray spaces) from base64 text.
type newlineless struct{ r io.Reader }

func (n newlineless) Read(p []byte) (int, error) {
	for {
		c, err := n.r.Read(p)
		j := 0
		for i := 0; i < c; i++ {
			if b := p[i]; b != '\r' && b != '\n' && b != ' ' && b != '\t' {
				p[j] = b
				j++
			}
		}
		if j > 0 || err != nil {
			return j, err
		}
	}
}
