package search

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"testing"

	"telegram-ollama-reply-bot/internal/provider"
)

type fixedSearcher struct{ err, authErr error }

func (s fixedSearcher) Search(context.Context, Request) (Result, error) { return Result{}, s.err }
func (s fixedSearcher) ValidateAuth(context.Context) error              { return s.authErr }

func observedRouter(a, b error) (*Router, *[]string) {
	router := &Router{
		providers: []namedSearcher{
			{name: "a", searcher: fixedSearcher{err: a, authErr: a}},
			{name: "b", searcher: fixedSearcher{err: b}},
		},
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	calls := &[]string{}
	router.SetObserver(func(selected []string, name string, err error) {
		outcome := "ok"
		if err != nil {
			outcome = "failed"
		}
		entry := name + " " + outcome + " of"
		for _, s := range selected {
			entry += " " + s
		}
		*calls = append(*calls, entry)
	})

	return router, calls
}

func TestRouterObservesSingleAndChainedSearches(t *testing.T) {
	rejected := provider.NewError("a", provider.ErrorKindAuthFailed)

	router, calls := observedRouter(rejected, nil)
	_, _ = router.For([]string{"a"}).Search(context.Background(), Request{})
	_, _ = router.For([]string{"missing", "a", "b"}).Search(context.Background(), Request{})

	want := []string{"a failed of a", "a failed of a b", "b ok of a b"}
	if !slices.Equal(*calls, want) {
		t.Fatalf("calls = %v, want %v", *calls, want)
	}
}

func TestObservedRouterKeepsItsContract(t *testing.T) {
	failure := errors.New("rejected")
	router, _ := observedRouter(failure, nil)

	if searcher := router.For([]string{"missing"}); searcher != nil {
		t.Fatalf("For with no usable provider = %#v, want nil", searcher)
	}
	// The boot probe reaches the provider through the wrapper.
	validator, ok := router.For([]string{"a"}).(AuthValidator)
	if !ok || !errors.Is(validator.ValidateAuth(context.Background()), failure) {
		t.Fatal("the wrapped searcher lost its auth probe")
	}
}
