// Package httpstatus maps the HTTP status of a provider's refusal onto the
// llm error sentinels, the same way for every provider client.
package httpstatus

import (
	"net/http"

	"github.com/govengers/aikido/llm"
)

// Sentinel is the llm sentinel for an answer with an unexpected status:
// llm.ErrAuthentication for 401, 402 (no credits) and 403, llm.ErrRateLimited
// for 429, llm.ErrServerError for 408, 5xx and any status that is no error at
// all, llm.ErrInvalidRequest for every other 4xx.
func Sentinel(status int) error {
	switch {
	case status == http.StatusUnauthorized, status == http.StatusPaymentRequired, status == http.StatusForbidden:
		return llm.ErrAuthentication
	case status == http.StatusTooManyRequests:
		return llm.ErrRateLimited
	case status == http.StatusRequestTimeout, status >= http.StatusInternalServerError:
		return llm.ErrServerError
	case status >= http.StatusBadRequest:
		return llm.ErrInvalidRequest
	default:
		return llm.ErrServerError
	}
}
