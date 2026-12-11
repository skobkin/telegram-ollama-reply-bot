package tooluse

import (
	"slices"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/content/search"
)

const (
	policyFreeHeader      = "Use freely whenever useful:"
	policyOnRequestHeader = "Use only when a user asks for this action:"
)

func policyFor(names ...string) string {
	definitions := make([]Definition, 0, len(names))
	for _, name := range names {
		definitions = append(definitions, Definition{Name: name, InvocationPolicy: InvocationPolicyDiscretionary})
	}

	return buildToolPolicy(definitions, adminconfig.URLFetchUnrestricted)
}

// discretionary_paid stays a valid MCP setting, but the model must not be
// told that a tool costs money: small models then avoid calling it at all.
func TestPolicyGroupsPaidToolsWithDiscretionaryOnes(t *testing.T) {
	policy := buildToolPolicy([]Definition{
		{Name: "plain", Description: "do not duplicate", InvocationPolicy: InvocationPolicyDiscretionary},
		{Name: "billed", InvocationPolicy: InvocationPolicyDiscretionaryPaid},
		{Name: "action", InvocationPolicy: InvocationPolicyExplicitRequestOnly},
		{Name: "unset"},
	}, adminconfig.URLFetchUnrestricted)

	for _, want := range []string{
		policyFreeHeader + "\n- plain\n- billed\n\n",
		policyOnRequestHeader + "\n- action\n- unset",
		"retry with corrected arguments",
	} {
		if !strings.Contains(policy, want) {
			t.Fatalf("policy lacks %q:\n%s", want, policy)
		}
	}
	for _, banned := range []string{"paid", "cost", "do not duplicate"} {
		if strings.Contains(policy, banned) {
			t.Fatalf("policy contains %q:\n%s", banned, policy)
		}
	}
}

// Guidance may only name tools the model can actually call in this turn.
func TestPolicyGuidanceNamesOnlyAdvertisedTools(t *testing.T) {
	const (
		search = "call search_web instead of answering from memory or declining"
		open   = "Open promising results with fetch_url_content"
		links  = "never guess a page's content from its URL or title"
		recent = "Use list_recent_links to find a link mentioned earlier"
	)
	sentences := []string{search, open, links, recent}

	for _, tc := range []struct {
		name  string
		tools []string
		want  []string
	}{
		{name: "neither", tools: []string{"probe", "list_recent_links"}},
		{name: "search only", tools: []string{"search_web"}, want: []string{search}},
		{name: "fetch only", tools: []string{"fetch_url_content"}, want: []string{links}},
		{name: "all", tools: []string{"search_web", "fetch_url_content", "list_recent_links"}, want: sentences},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := policyFor(tc.tools...)
			for _, sentence := range sentences {
				if got, want := strings.Contains(policy, sentence), slices.Contains(tc.want, sentence); got != want {
					t.Fatalf("sentence %q present=%v, want %v:\n%s", sentence, got, want, policy)
				}
			}
		})
	}
}

// Only tools that visibly act in the chat wait for a user request; reading and
// searching are left to the model.
func TestBuiltinToolsRequiringExplicitRequest(t *testing.T) {
	registry := newRegistry(&Runtime{searchSource: search.Static(&stubSearcher{})})

	var explicit []string
	for _, definition := range registry.DefaultDefinitions() {
		if definition.InvocationPolicy != InvocationPolicyDiscretionary {
			explicit = append(explicit, definition.Name)
		}
	}

	want := []string{"send_poll", "send_quiz", "send_dice", "add_schedule_item", "remove_schedule_item", "update_schedule_item"}
	if !slices.Equal(explicit, want) {
		t.Fatalf("non-discretionary builtins = %v, want %v", explicit, want)
	}
}
