package feed

import (
	"strings"
	"testing"

	"golang.org/x/text/encoding/charmap"
)

const (
	cyrillicRSSBody = `<rss version="2.0"><channel><title>Новости</title>
<item><title>Привет, мир</title><link>https://example.ru/1</link><description>Текст заметки</description></item>
</channel></rss>`
	cyrillicJSONBody = `{"version":"https://jsonfeed.org/version/1.1","title":"Новости","items":[{"id":"1","title":"Привет, мир","url":"https://example.ru/1","content_text":"Текст заметки"}]}`
)

func windows1251(t *testing.T, doc string) []byte {
	t.Helper()

	encoded, err := charmap.Windows1251.NewEncoder().String(doc)
	if err != nil {
		t.Fatal(err)
	}

	return []byte(encoded)
}

func requireCyrillic(t *testing.T, doc []byte, contentType string) {
	t.Helper()

	got, err := Parse(doc, Options{ContentType: contentType})
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got.Title != "Новости" || len(got.Items) != 1 || got.Items[0].Title != "Привет, мир" || got.Items[0].Summary != "Текст заметки" {
		t.Fatalf("feed = %+v", got)
	}
}

func TestParseUsesHeaderCharsetWhenDocumentDeclaresNone(t *testing.T) {
	t.Parallel()

	const header = "application/rss+xml; charset=windows-1251"
	for name, prolog := range map[string]string{
		"no prolog":                "",
		"prolog without encoding":  `<?xml version="1.0"?>` + "\n",
		"prolog with standalone":   `<?xml version="1.0" standalone="yes"?>` + "\n",
		"leading whitespace":       "\n  " + `<?xml version="1.0"?>` + "\n",
		"quoted charset parameter": "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ct := header
			if name == "quoted charset parameter" {
				ct = `application/rss+xml; charset="Windows-1251"`
			}
			requireCyrillic(t, windows1251(t, prolog+cyrillicRSSBody), ct)
		})
	}
}

func TestParseUsesHeaderCharsetForJSONFeed(t *testing.T) {
	t.Parallel()

	requireCyrillic(t, windows1251(t, cyrillicJSONBody), "application/feed+json; charset=windows-1251")
}

func TestParseHeaderAliasesResolve(t *testing.T) {
	t.Parallel()

	// "cp1251" is a WHATWG label for windows-1251.
	requireCyrillic(t, windows1251(t, cyrillicRSSBody), "text/xml; charset=cp1251")
}

func TestParseDocumentDeclarationWinsOverHeader(t *testing.T) {
	t.Parallel()

	declared := windows1251(t, `<?xml version="1.0" encoding="windows-1251"?>`+"\n"+cyrillicRSSBody)
	for name, contentType := range map[string]string{
		"no header charset":   "application/rss+xml",
		"no header":           "",
		"conflicting charset": "application/rss+xml; charset=iso-8859-2",
		"utf-8 header":        "application/rss+xml; charset=utf-8",
		"same charset":        "application/rss+xml; charset=windows-1251",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			requireCyrillic(t, declared, contentType)
		})
	}
}

func TestParseUTF8IsUnchanged(t *testing.T) {
	t.Parallel()

	doc := []byte(`<?xml version="1.0"?>` + "\n" + cyrillicRSSBody)
	for _, contentType := range []string{
		"",
		"application/rss+xml",
		"application/rss+xml; charset=utf-8",
		"application/rss+xml; charset=UTF-8",
		// A wrong header must not corrupt text that is already UTF-8.
		"application/rss+xml; charset=windows-1251",
		"application/rss+xml; charset=unknown-charset",
	} {
		t.Run(contentType, func(t *testing.T) {
			t.Parallel()

			requireCyrillic(t, doc, contentType)
		})
	}
}

func TestParseByteOrderMarkBeatsHeader(t *testing.T) {
	t.Parallel()

	doc := append([]byte{0xEF, 0xBB, 0xBF}, cyrillicRSSBody...)
	requireCyrillic(t, doc, "application/rss+xml; charset=windows-1251")
}

func TestDecodeDeclaredCharsetLeavesOtherDocumentsAlone(t *testing.T) {
	t.Parallel()

	plain := windows1251(t, `Новости`)
	if got := decodeDeclaredCharset(plain, "text/plain; charset=windows-1251"); string(got) != string(plain) {
		t.Fatal("a non-XML, non-JSON document was transcoded")
	}
	if got := decodeDeclaredCharset(nil, "text/xml; charset=windows-1251"); len(got) != 0 {
		t.Fatalf("empty body = %q", got)
	}
}

func TestDeclaresXMLEncoding(t *testing.T) {
	t.Parallel()

	for doc, want := range map[string]bool{
		`<?xml version="1.0" encoding="UTF-8"?><rss/>`:                                          true,
		`<?xml version='1.0' encoding = 'windows-1251'?><rss/>`:                                 true,
		`<?xml version="1.0"?><rss/>`:                                                           false,
		`<?xml version="1.0"?><rss><title>encoding="x"</title></rss>`:                           false,
		`<rss encoding="x"/>`:                                                                   false,
		`<?xml version="1.0" standalone="yes"?>` + strings.Repeat("<!-- x -->", 100) + `<rss/>`: false,
	} {
		if got := declaresXMLEncoding([]byte(doc)); got != want {
			t.Errorf("declaresXMLEncoding(%.50q) = %v, want %v", doc, got, want)
		}
	}
}
