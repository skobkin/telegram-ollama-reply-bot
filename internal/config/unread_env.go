package config

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"
)

// envPrefixes are the first path segments of the variables this bot reads,
// and of those it used to read. A set variable under one of them that the
// configuration does not read is reported at startup: it is most likely a
// retired setting (now in the admin menu) or a typo.
var envPrefixes = []string{
	"LLM", "BOT", "STATE", "LOG", "PERSISTENT", "PROVIDERS", "SEARCH",
	"CONTENT", "MCP", "SYSTEMONE", "IMAGE_GENERATION", "SENTRY", "HTTP", "WEB",
}

// unreadEnvExempt are variables under our prefixes that the bot does not
// read but must not report.
//
// REBASE(#231): LOG__LEVEL stays exempt — the history daemon reads it,
// possibly from an env file shared with the bot. Add HISTORYD to
// envPrefixes and STATE__BACKEND / STATE__REMOTE__* to the Config tree
// (they come with historyd's config). Remove this note after the rebase.
var unreadEnvExempt = []string{"LOG__LEVEL"}

// UnreadEnvVars returns the sorted names of the set environment variables
// under the bot's prefixes that the configuration does not read. environ is
// in os.Environ form. Names are matched case-insensitively and blank values
// count as unset, like the loader. Only names are returned, never values:
// the result is safe to log.
func UnreadEnvVars(environ []string) []string {
	tree := envTreeOf(reflect.TypeFor[Config]())

	var unread []string
	for _, entry := range environ {
		name, value, ok := strings.Cut(entry, "=")
		if !ok || strings.TrimSpace(value) == "" || !strings.Contains(name, "__") {
			continue
		}
		upper := strings.ToUpper(name)
		segments := strings.Split(upper, "__")
		if !slices.Contains(envPrefixes, segments[0]) || slices.Contains(unreadEnvExempt, upper) {
			continue
		}
		if !tree.reads(segments) {
			unread = append(unread, upper)
		}
	}
	slices.Sort(unread)

	return slices.Compact(unread)
}

// envNode is one path segment of the configuration tree: a leaf value, a
// struct with named children, a map of structs keyed by any one segment, or
// a map of strings whose key spans any number of segments.
type envNode struct {
	leaf      bool
	children  map[string]*envNode
	wildcard  *envNode
	anySuffix bool
}

var durationType = reflect.TypeFor[time.Duration]()

func envTreeOf(typ reflect.Type) *envNode {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}

	switch {
	case typ == durationType:
		return &envNode{leaf: true}
	case typ.Kind() == reflect.Struct:
		node := &envNode{children: make(map[string]*envNode)}
		for i := range typ.NumField() {
			field := typ.Field(i)
			tag, options, _ := strings.Cut(field.Tag.Get("koanf"), ",")
			if tag == "" && field.Anonymous && options == "squash" {
				// A squashed embedded struct reads its fields at this level.
				maps.Copy(node.children, envTreeOf(field.Type).children)

				continue
			}
			if tag == "" || tag == "-" || !field.IsExported() {
				continue
			}
			node.children[strings.ToUpper(tag)] = envTreeOf(field.Type)
		}

		return node
	case typ.Kind() == reflect.Map:
		elem := typ.Elem()
		for elem.Kind() == reflect.Pointer {
			elem = elem.Elem()
		}
		if elem.Kind() == reflect.Struct && elem != durationType {
			return &envNode{wildcard: envTreeOf(elem)}
		}

		return &envNode{anySuffix: true}
	default:
		return &envNode{leaf: true}
	}
}

// reads reports whether the variable path names a value of the tree.
func (n *envNode) reads(segments []string) bool {
	node := n
	for _, segment := range segments {
		switch {
		case node.children != nil:
			child, ok := node.children[segment]
			if !ok {
				return false
			}
			node = child
		case node.wildcard != nil:
			node = node.wildcard
		case node.anySuffix:
			return true
		default:
			// A leaf with more segments after it.
			return false
		}
	}

	return node.leaf
}
