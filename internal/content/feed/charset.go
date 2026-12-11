package feed

import (
	"bytes"
	"mime"
	"regexp"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html/charset"
)

// prologLimit is how far into a document an XML declaration is looked for.
const prologLimit = 512

// xmlEncodingAttr matches the encoding pseudo-attribute of an XML declaration.
var xmlEncodingAttr = regexp.MustCompile(`\bencoding\s*=`)

// decodeDeclaredCharset converts body to UTF-8 when the HTTP Content-Type names
// another charset and the document does not say otherwise itself, and returns
// body unchanged in every other case. gofeed already honours the encoding in an
// XML declaration, so that case is left to it: the document's own declaration
// wins, which also means nothing is decoded twice. A header charset applies to
//   - XML without an encoding in its declaration (or without a declaration),
//   - JSON, which has no declaration at all.
//
// A byte order mark is authoritative and left alone, and a body that is already
// valid UTF-8 is kept: a misconfigured header must not turn good text into
// mojibake, and text in a legacy single-byte charset is practically never valid
// UTF-8 by accident.
func decodeDeclaredCharset(body []byte, contentType string) []byte {
	label := headerCharset(contentType)
	if label == "" {
		return body
	}
	enc, name := charset.Lookup(label)
	if enc == nil || name == "utf-8" {
		return body
	}

	trimmed := bytes.TrimLeft(body, " \t\r\n")
	if hasByteOrderMark(trimmed) {
		return body
	}
	utf16 := strings.HasPrefix(name, "utf-16")
	if !utf16 && utf8.Valid(body) {
		return body
	}

	switch {
	case utf16:
		// UTF-16 cannot be sniffed by its first byte; the header is all there is.
	case len(trimmed) > 0 && trimmed[0] == '{':
		// JSON Feed: no declaration to defer to.
	case len(trimmed) > 0 && trimmed[0] == '<':
		if declaresXMLEncoding(trimmed) {
			return body
		}
	default:
		return body
	}

	decoded, err := enc.NewDecoder().Bytes(body)
	if err != nil {
		return body
	}

	return decoded
}

// headerCharset is the charset parameter of a Content-Type header, or "".
func headerCharset(contentType string) string {
	if contentType == "" {
		return ""
	}
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return ""
	}

	return strings.TrimSpace(params["charset"])
}

func hasByteOrderMark(b []byte) bool {
	return bytes.HasPrefix(b, []byte{0xEF, 0xBB, 0xBF}) ||
		bytes.HasPrefix(b, []byte{0xFE, 0xFF}) ||
		bytes.HasPrefix(b, []byte{0xFF, 0xFE})
}

// declaresXMLEncoding reports whether the document opens with an XML
// declaration that carries an encoding.
func declaresXMLEncoding(doc []byte) bool {
	if !bytes.HasPrefix(doc, []byte("<?xml")) {
		return false
	}
	head := doc
	if len(head) > prologLimit {
		head = head[:prologLimit]
	}
	end := bytes.Index(head, []byte("?>"))
	if end < 0 {
		end = len(head)
	}

	return xmlEncodingAttr.Match(head[:end])
}
