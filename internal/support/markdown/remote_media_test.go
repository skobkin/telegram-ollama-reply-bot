package markdown

import (
	"strings"
	"testing"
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
		`<a href="https://h">x</a> <tg-map lat="1" long="2"/> <details><summary>s</summary></details> a < img`,
	} {
		if got := NeutralizeRemoteMedia(text); got != text {
			t.Errorf("NeutralizeRemoteMedia(%q) = %q, want unchanged", text, got)
		}
	}
}
