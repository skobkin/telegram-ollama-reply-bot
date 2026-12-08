package bot

import (
	"slices"
	"strings"

	"telegram-ollama-reply-bot/internal/tooluse"

	t "github.com/mymmrac/telego"
)

func extractMessageText(message t.Message) string {
	body := strings.TrimSpace(message.Text)
	entities := message.Entities
	if body == "" {
		body = strings.TrimSpace(message.Caption)
		entities = message.CaptionEntities
	}

	links := appendEntityLinks(nil, entities)
	if len(links) == 0 {
		return body
	}
	if body == "" {
		return strings.Join(links, "\n")
	}

	// Whole links only: a hidden target that is merely a prefix of a visible
	// URL is a different link and must be kept.
	visible := append(strings.Fields(body), tooluse.ExtractHTTPURLs(body)...)

	var sb strings.Builder
	sb.WriteString(body)
	for _, link := range links {
		if slices.Contains(visible, link) {
			continue
		}
		sb.WriteString("\n")
		sb.WriteString(link)
	}

	return sb.String()
}

func appendEntityLinks(dst []string, entities []t.MessageEntity) []string {
	if len(entities) == 0 {
		return dst
	}

	seen := make(map[string]struct{}, len(dst))
	for _, existing := range dst {
		seen[existing] = struct{}{}
	}

	for _, entity := range entities {
		if entity.Type != t.EntityTypeTextLink {
			continue
		}
		link := strings.TrimSpace(entity.URL)
		if link == "" {
			continue
		}
		if _, ok := seen[link]; ok {
			continue
		}
		seen[link] = struct{}{}
		dst = append(dst, link)
	}

	return dst
}
