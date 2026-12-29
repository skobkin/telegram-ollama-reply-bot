package llm

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"

	openai "github.com/sashabaranov/go-openai"
)

// providerError is the part of a failed backend request that is safe for logs
// and Sentry at normal levels. Providers quote request content in error
// bodies, so no message or body text is kept, and the cause is dropped rather
// than wrapped (Sentry walks error chains).
type providerError struct {
	status   int
	kind     string
	code     string
	sentinel error
}

// providerIdentifier matches a machine-readable error type or code. Anything
// else in those fields is treated as free text and left out.
var providerIdentifier = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

func classifyProviderError(err error) error {
	// Raised by the backend adapter itself, and matched by the tool runtime.
	if errors.Is(err, ErrNoChoices) {
		return errors.Join(ErrLlmBackendRequestFailed, ErrNoChoices)
	}

	result := &providerError{}
	switch {
	case errors.Is(err, context.Canceled):
		result.sentinel = context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		result.sentinel = context.DeadlineExceeded
	}

	result.status = httpStatusOf(err)
	var apiErr *openai.APIError
	if errors.As(err, &apiErr) {
		result.kind = identifierOf(apiErr.Type)
		switch code := apiErr.Code.(type) {
		case string:
			result.code = identifierOf(code)
		case int:
			result.code = strconv.Itoa(code)
		}
	}

	return result
}

// httpStatusOf returns the HTTP status of a failed backend request, 0 when
// the backend gave no answer. A body the client cannot fully parse arrives as
// a RequestError wrapping an APIError without a status, so both are consulted.
func httpStatusOf(err error) int {
	status := 0
	var requestErr *openai.RequestError
	if errors.As(err, &requestErr) {
		status = requestErr.HTTPStatusCode
	}
	var apiErr *openai.APIError
	if errors.As(err, &apiErr) && apiErr.HTTPStatusCode != 0 {
		status = apiErr.HTTPStatusCode
	}

	return status
}

func identifierOf(value string) string {
	if !providerIdentifier.MatchString(value) {
		return ""
	}

	return value
}

func (e *providerError) Error() string {
	var details []string
	if e.status != 0 {
		details = append(details, "status "+strconv.Itoa(e.status))
	}
	if e.kind != "" {
		details = append(details, "type "+e.kind)
	}
	if e.code != "" {
		details = append(details, "code "+e.code)
	}

	switch {
	case len(details) > 0:
	case e.sentinel != nil:
		details = []string{e.sentinel.Error()}
	default:
		details = []string{"request failed"}
	}

	return ErrLlmBackendRequestFailed.Error() + ": " + strings.Join(details, ", ")
}

func (e *providerError) Unwrap() []error {
	if e.sentinel == nil {
		return []error{ErrLlmBackendRequestFailed}
	}

	return []error{ErrLlmBackendRequestFailed, e.sentinel}
}
