package markdown

import (
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestNeutralizeRemoteMedia(t *testing.T) {
	// ^ stands for the inserted zero-width space.
	cases := []struct{ name, in, want string }{
		{"inline image", `![](https://h/p.jpg "c")`, `!^[](https://h/p.jpg "c")`},
		{"image with alt", `a ![x](http://h/p) b`, `a !^[x](http://h/p) b`},
		{"reference image", "![x][r]\n\n[r]: https://h/p", "!^[x][r]\n\n[r]: https://h/p"},
		{"shortcut reference", "![r]", "!^[r]"},
		{"nested brackets", `![a [b] c](https://h/p)`, `!^[a [b] c](https://h/p)`},
		{"linked image", `[![x](https://h/p)](https://h)`, `[!^[x](https://h/p)](https://h)`},
		{"newline in destination", "![x](\nhttps://h/p)", "!^[x](\nhttps://h/p)"},
		{"escaped bracket", `!\[x](https://h/p)`, `!^\[x](https://h/p)`},
		{"escaped bang", `\![x](https://h/p)`, `\!^[x](https://h/p)`},
		{"double bang", `!![x](https://h/p)`, `!!^[x](https://h/p)`},
		{"code span", "`![icon](file.png)`", "`!^[icon](file.png)`"},
		{"img", `<img src="https://h/p"/>`, `<^img src="https://h/p"/>`},
		{"upper case", `<IMG SRC="https://h/p">`, `<^IMG SRC="https://h/p">`},
		{"img slash", `<img/src=https://h/p>`, `<^img/src=https://h/p>`},
		{"img newline", "<img\nsrc=\"https://h/p\">", "<^img\nsrc=\"https://h/p\">"},
		{"image alias", `<image src="https://h/p">`, `<^image src="https://h/p">`},
		{"video", `<video src="https://h/v"></video>`, `<^video src="https://h/v"></video>`},
		{"audio", `<Audio src="https://h/a">`, `<^Audio src="https://h/a">`},
		{"document", `<tg-document src="https://h/d">`, `<^tg-document src="https://h/d">`},
		{"collage", `<tg-collage><img src="https://h/p"/></tg-collage>`, `<tg-collage><^img src="https://h/p"/></tg-collage>`},
		{"second src", `<img src="tg://emoji?id=1" src="https://h/p"/>`, `<^img src="tg://emoji?id=1" src="https://h/p"/>`},
		{"emoji then more", `<img src="tg://emoji?id=1https://h/p"/>`, `<^img src="tg://emoji?id=1https://h/p"/>`},
		{"emoji extra query", `![a](tg://emoji?id=1&u=https://h)`, `!^[a](tg://emoji?id=1&u=https://h)`},
		{"emoji with title", `![a](tg://emoji?id=1 "t")`, `!^[a](tg://emoji?id=1 "t")`},
		{"other tg link", `![a](tg://photo?id=1)`, `!^[a](tg://photo?id=1)`},
		{"nested tg alt", `![![a](tg://emoji?id=1)](https://h/p)`, `!^[![a](tg://emoji?id=1)](https://h/p)`},
		{"escaped close in alt", `![a\](tg://emoji?id=1)](https://h/p)`, `!^[a\](tg://emoji?id=1)](https://h/p)`},
		{"code span in alt", "![a`](tg://emoji?id=1)`](https://h/p)", "!^[a`](tg://emoji?id=1)`](https://h/p)"},
		{"html in alt", `![a<b t="](tg://emoji?id=1)">](https://h/p)`, `!^[a<b t="](tg://emoji?id=1)">](https://h/p)`},
		{"math in alt", `![a$](tg://emoji?id=1)$](https://h/p)`, `!^[a$](tg://emoji?id=1)$](https://h/p)`},
		{"autolink in alt", `![www.h.com/](tg://emoji?id=1)](https://h/p)`, `!^[www.h.com/](tg://emoji?id=1)](https://h/p)`},
		{"bare www in alt", `![WWW.h](tg://emoji?id=1)`, `!^[WWW.h](tg://emoji?id=1)`},
		{"html alt with markup", `<img src="tg://emoji?id=1" alt="![x](https://h)"/>`, `<^img src="tg://emoji?id=1" alt="!^[x](https://h)"/>`},
		{"image source", `<video><source src="https://h/v">`, `<video><^source src="https://h/v">`},
		{"tag at the end", `a <img`, `a <^img`},
		{"tag then quote", `<img"src=https://h/p>`, `<^img"src=https://h/p>`},
		{"tag then non-ASCII", "<img\u00a0src=https://h/p>", "<^img\u00a0src=https://h/p>"},
		{"CRLF", "a\r\n![x](https://h/p)\r\nb\r\n", "a\n!^[x](https://h/p)\nb\n"},
		{"hidden bang", "!\u202a[x](https://h/p)", "!^[x](https://h/p)"},
		{"hidden in tag", "<i\u202cmg src=https://h/p>", "<^img src=https://h/p>"},
		{"two embeds", `![a](https://h/1)<img src=https://h/2>`, `!^[a](https://h/1)<^img src=https://h/2>`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := strings.ReplaceAll(tc.want, "^", "\u200b")
			got := NeutralizeRemoteMedia(tc.in)
			if got != want {
				t.Fatalf("NeutralizeRemoteMedia(%q) = %q, want %q", tc.in, got, want)
			}
			if again := NeutralizeRemoteMedia(got); again != got {
				t.Fatalf("not idempotent: %q then %q", got, again)
			}
		})
	}
}

func TestNeutralizeRemoteMedia_LeavesOtherTextUnchanged(t *testing.T) {
	for _, text := range []string{
		"",
		"Hello! [link](https://h/p) and https://h/p, a[0] != b, ! [x]",
		"![](tg://emoji?id=5368324170671202286)",
		"![Image: 👍](tg://emoji?id=5368324170671202286)",
		"![22:45 tomorrow](tg://time?unix=1647531900&format=wDT)",
		"![now](tg://time?unix=1647531900)",
		`<img src="tg://emoji?id=5368324170671202286" alt=""/>`,
		`<img src="tg://emoji?id=5368324170671202286" alt="👍">`,
		`<img src="tg://emoji?id=5368324170671202286"/>`,
		"List<Image> vector<ImageView> Promise<Video> Option<Audio> #include <image.h> <video_id> <audio-file> <img2> <img> <Source> <imgur>",
		`<a href="https://h">x</a> <tg-map lat="1" long="2"/> <details><summary>s</summary></details> a < img`,
	} {
		if got := NeutralizeRemoteMedia(text); got != text {
			t.Errorf("NeutralizeRemoteMedia(%q) = %q, want unchanged", text, got)
		}
	}
}

// tdlibClean is a port of clean_input_string in TDLib's td/telegram/misc.cpp
// (commit 61f2c63), which the Bot API server applies to the Rich Markdown
// source before Telegram parses it. The length limit is left out.
func tdlibClean(t *testing.T, text string) string {
	t.Helper()
	if !utf8.ValidString(text) {
		t.Fatalf("TDLib rejects invalid UTF-8: %q", text)
	}

	out := make([]byte, 0, len(text))
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case c == '\r':
		case c <= 32 && c != '\n':
			out = append(out, ' ')
		case c == 0xe2 && i+2 < len(text) && text[i+1] == 0x80 && text[i+2] >= 0xa8 && text[i+2] <= 0xae:
			i += 2
		case c == 0xcc && i+1 < len(text) && (text[i+1] == 0xb3 || text[i+1] == 0xbf || text[i+1] == 0x8a):
			i++
		default:
			out = append(out, c)
		}
	}
	// replace_offending_characters: runs of direction marks.
	mark := func(p int) bool {
		return p+2 < len(out) && out[p] == 0xe2 && out[p+1] == 0x80 && (out[p+2] == 0x8e || out[p+2] == 0x8f)
	}
	for p := 0; p < len(out); p++ {
		if mark(p) {
			for mark(p + 3) {
				out[p+2] = 0x8c
				p += 3
			}
			p += 2
		}
	}

	return string(out)
}

var (
	testExemptForms = regexp.MustCompile(`!\[[^\[\]\\]*\]\(tg://(?:emoji\?id=[0-9]+|time\?unix=[0-9]+(?:&format=[A-Za-z]*)?)\)` +
		`|<img src="tg://emoji\?id=[0-9]+"(?: alt="[^"<\[]*")? ?/?>`)
	testEmbed = regexp.MustCompile(`!\\*\[|<(?i:img|image|video|audio|tg-document|source)[^A-Za-z0-9_.>-]`)
)

func embeds(text string) bool {
	return testEmbed.MatchString(testExemptForms.ReplaceAllString(text, ""))
}

// No character TDLib deletes or turns into a space, wherever it stands, may
// leave an embed in what Telegram parses.
func TestNeutralizeRemoteMedia_SurvivesTDLibCleaning(t *testing.T) {
	deleted := []string{"\r", "\u2028", "\u2029", "\u202a", "\u202b", "\u202c", "\u202d", "\u202e", "\u030a", "\u0333", "\u033f"}
	chars := append([]string{}, deleted...)
	for c := rune(0); c <= 32; c++ {
		chars = append(chars, string(c))
	}
	chars = append(chars, "\u200b", "\u200e", "\u200f\u200f", "\r\u202a")

	forms := []string{
		`![x](https://h/p)`, `![x][r]`, `!\[x](https://h/p)`, `!\\[x](https://h/p)`,
		`<img src=https://h/p>`, `<img/src=https://h/p>`, `<IMG SRC="https://h/p"/>`, `<image src=https://h/p>`,
		`<video src=https://h/v>`, `<audio src=https://h/a>`, `<tg-document src=https://h/d>`, `<source src=https://h/v>`,
		`![a](tg://emoji?id=1)`, `![a](tg://time?unix=1&format=wDT)`, `<img src="tg://emoji?id=1" alt="a"/>`,
		`![![a](tg://emoji?id=1)](https://h/p)`, `<img src="tg://emoji?id=1" src="https://h/p">`,
	}
	for _, form := range forms {
		for at := 0; at <= len(form); at++ {
			for _, char := range chars {
				in := form[:at] + char + form[at:]
				got := NeutralizeRemoteMedia(in)
				if parsed := tdlibClean(t, got); embeds(parsed) {
					t.Fatalf("%q: Telegram would parse %q", in, parsed)
				}
				if again := NeutralizeRemoteMedia(got); again != got {
					t.Fatalf("%q: not idempotent: %q then %q", in, got, again)
				}
			}
		}
	}

	// The port and the detector do find the embeds the input hides.
	for _, char := range deleted {
		for _, in := range []string{"!" + char + "[x](https://h/p)", "<i" + char + "mg src=https://h/p>"} {
			if !embeds(tdlibClean(t, in)) {
				t.Fatalf("the check misses %q", in)
			}
		}
	}
}

// Invalid bytes reach Telegram as U+FFFD and must not hide a sequence that
// TDLib deletes.
func TestNeutralizeRemoteMedia_InvalidUTF8(t *testing.T) {
	got := NeutralizeRemoteMedia("!\xe2\r\x80\xaa[x](https://h/p)")
	if !utf8.ValidString(got) || embeds(tdlibClean(t, got)) {
		t.Fatalf("got %q", got)
	}
}
