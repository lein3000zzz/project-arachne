package llm

import (
	"errors"
	"fmt"
	"net/http"
)

var (
	ErrInvalidConfig = errors.New("invalid chat model config")
	ErrRequest       = errors.New("chat request failed")
	ErrQuota         = errors.New("chat provider credits or quota exhausted")
	ErrRateLimit     = errors.New("chat provider rate limit reached")
	ErrAuth          = errors.New("chat provider rejected the API key")
	ErrMalformed     = errors.New("malformed chat response")
	// Neither the server nor the user who asked has a chat model.
	ErrNoModel = errors.New("there is no chat model: the server runs none, and none is set in your settings")
	// A background call gave the model up to foreground work. Nothing failed:
	// the call is to be made again later.
	ErrYielded = errors.New("the call gave way to foreground work on the same model")
)

func statusError(status int, body string) error {
	switch status {
	case http.StatusPaymentRequired:
		return fmt.Errorf("%w: %w: HTTP %d: %s", ErrRequest, ErrQuota, status, body)
	case http.StatusTooManyRequests:
		return fmt.Errorf("%w: %w: HTTP %d: %s", ErrRequest, ErrRateLimit, status, body)
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("%w: %w: HTTP %d: %s", ErrRequest, ErrAuth, status, body)
	default:
		return fmt.Errorf("%w: HTTP %d: %s", ErrRequest, status, body)
	}
}
