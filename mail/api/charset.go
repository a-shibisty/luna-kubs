package main

import (
	"bytes"
	"io"
	"mime"
	"strings"
	"unicode/utf8"
)

// charsetAliases are other names of the charsets in highHalves.
var charsetAliases = map[string]string{
	"cp1251": "windows-1251", "win-1251": "windows-1251", "windows1251": "windows-1251",
	"cp1252": "windows-1252", "cp1250": "windows-1250",
	"koi8r": "koi8-r", "koi8u": "koi8-u", "koi8": "koi8-r",
	"iso8859-5": "iso-8859-5", "iso_8859-5": "iso-8859-5", "iso8859-2": "iso-8859-2", "iso_8859-2": "iso-8859-2",
	"iso8859-15": "iso-8859-15", "iso_8859-15": "iso-8859-15", "latin9": "iso-8859-15",
}

// toUTF8 turns text of a charset into UTF-8. Unknown charsets are read as
// UTF-8 when the bytes are that, and as Latin-1 otherwise: something to
// read is better than nothing.
func toUTF8(charset string, b []byte) string {
	cs := strings.ToLower(strings.TrimSpace(charset))
	if a, ok := charsetAliases[cs]; ok {
		cs = a
	}
	switch cs {
	case "", "utf-8", "utf8", "us-ascii", "ascii":
		if utf8.Valid(b) {
			return string(b)
		}
		return strings.ToValidUTF8(string(b), "\uFFFD")
	case "iso-8859-1", "latin1", "iso8859-1", "iso_8859-1":
		return latin1(b)
	}
	if table, ok := highHalves[cs]; ok {
		var sb strings.Builder
		sb.Grow(len(b) * 2)
		for _, c := range b {
			if c < 0x80 {
				sb.WriteByte(c)
			} else {
				sb.WriteRune(table[c-0x80])
			}
		}
		return sb.String()
	}
	if utf8.Valid(b) {
		return string(b)
	}
	return latin1(b)
}

func latin1(b []byte) string {
	var sb strings.Builder
	sb.Grow(len(b) * 2)
	for _, c := range b {
		sb.WriteRune(rune(c))
	}
	return sb.String()
}

// words decodes the encoded words of a header (=?charset?q?…?=).
var words = &mime.WordDecoder{CharsetReader: func(charset string, r io.Reader) (io.Reader, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return bytes.NewReader([]byte(toUTF8(charset, b))), nil
}}

// header decodes a header's value for reading; what cannot be decoded is
// shown as it is.
func header(v string) string {
	if s, err := words.DecodeHeader(v); err == nil {
		v = s
	}
	return strings.Join(strings.Fields(toUTF8("", []byte(v))), " ")
}
