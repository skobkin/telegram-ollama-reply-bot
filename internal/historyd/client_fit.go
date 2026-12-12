package historyd

import (
	"slices"
	"strings"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"telegram-ollama-reply-bot/internal/state"
)

// The client brings a request within what the daemon accepts (validate.go)
// instead of having it rejected: the fit functions cut sizes and reply depth,
// repairUTF8 replaces invalid bytes. Neither changes what the caller passed
// in. Sizes are measured as they will be after the repair, which can grow a
// string.

// replacement stands for each run of invalid UTF-8 bytes after repairUTF8.
const replacement = string(utf8.RuneError)

// fitMessage returns m with every text and image description, quoted messages
// included, within the daemon's bounds and only the nearest maxReplyDepth
// quoted messages, and reports whether anything was cut. The quoted messages
// it keeps are copies; what it never changes (reactions, image metadata,
// attachment) is shared with m.
func fitMessage(m state.Message) (state.Message, bool) {
	cut := false
	cur := &m
	for depth := 0; ; depth++ {
		text, textCut := fitText(cur.Text, maxMessageTextBytes)
		image, imageCut := fitText(cur.Image, maxImageDescriptionBytes)
		cur.Text, cur.Image = text, image
		cut = cut || textCut || imageCut
		if cur.ReplyTo == nil {
			return m, cut
		}
		if depth == maxReplyDepth {
			cur.ReplyTo = nil

			return m, true
		}
		quoted := *cur.ReplyTo
		cur.ReplyTo = &quoted
		cur = &quoted
	}
}

// fitText cuts s at a rune boundary so that it takes at most maxBytes once
// repaired, and reports whether it cut. It does not repair s itself.
func fitText(s string, maxBytes int) (string, bool) {
	size, inInvalid := 0, false
	for i := 0; i < len(s); {
		r, width := utf8.DecodeRuneInString(s[i:])
		invalid := r == utf8.RuneError && width == 1
		switch {
		case !invalid:
			size += width
		case !inInvalid:
			size += len(replacement)
		}
		if size > maxBytes {
			return s[:i], true
		}
		inInvalid = invalid
		i += width
	}

	return s, false
}

// fitURLs returns the URLs RememberSearchURLs accepts: those within
// maxURLBytes (a cut URL is another URL, so a long one is dropped), the newest
// maxURLs of them. As in the engine, empty ones are skipped and a repeated one
// counts once, at its last occurrence.
func fitURLs(urls []string) []string {
	var out []string
	seen := make(map[string]struct{})
	for i := len(urls) - 1; i >= 0 && len(out) < maxURLs; i-- {
		u := urls[i]
		if _, dup := seen[u]; dup || u == "" {
			continue
		}
		if _, long := fitText(u, maxURLBytes); long {
			continue
		}
		seen[u] = struct{}{}
		out = append(out, u)
	}
	slices.Reverse(out)

	return out
}

// repairUTF8 returns m itself when every string in it is valid UTF-8, and
// otherwise a copy with the invalid bytes of every string, however deeply
// nested, replaced by U+FFFD. The copy matters: converters may share the
// caller's slices with the request.
func repairUTF8(m proto.Message) proto.Message {
	if m == nil || stringsValid(m.ProtoReflect()) {
		return m
	}
	out := proto.Clone(m)
	repairStrings(out.ProtoReflect())

	return out
}

// repairStrings repairs every string stringsValid looks at, in place.
func repairStrings(m protoreflect.Message) {
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case fd.IsList():
			list := v.List()
			for i := range list.Len() {
				list.Set(i, repairValue(fd, list.Get(i)))
			}
		case fd.IsMap():
			repairMap(fd, v.Map())
		default:
			m.Set(fd, repairValue(fd, v))
		}

		return true
	})
}

// repairMap rebuilds a map: a repaired key is a different key, and a map must
// not gain keys while it is ranged over.
func repairMap(fd protoreflect.FieldDescriptor, entries protoreflect.Map) {
	type entry struct {
		key   protoreflect.MapKey
		value protoreflect.Value
	}
	all := make([]entry, 0, entries.Len())
	entries.Range(func(k protoreflect.MapKey, v protoreflect.Value) bool {
		all = append(all, entry{k, v})

		return true
	})
	for _, e := range all {
		entries.Clear(e.key)
	}
	for _, e := range all {
		key := repairValue(fd.MapKey(), e.key.Value()).MapKey()
		entries.Set(key, repairValue(fd.MapValue(), e.value))
	}
}

// repairValue returns one singular value of the field's kind with its strings
// repaired; a message is repaired in place.
func repairValue(fd protoreflect.FieldDescriptor, v protoreflect.Value) protoreflect.Value {
	switch fd.Kind() {
	case protoreflect.StringKind:
		return protoreflect.ValueOfString(strings.ToValidUTF8(v.String(), replacement))
	case protoreflect.MessageKind, protoreflect.GroupKind:
		repairStrings(v.Message())
	}

	return v
}
