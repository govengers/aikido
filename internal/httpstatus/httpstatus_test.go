package httpstatus_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/govengers/aikido/internal/httpstatus"
	"github.com/govengers/aikido/llm"
)

func TestSentinel(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		status int
		want   error
	}{
		{http.StatusUnauthorized, llm.ErrAuthentication},
		{http.StatusPaymentRequired, llm.ErrAuthentication},
		{http.StatusForbidden, llm.ErrAuthentication},
		{http.StatusTooManyRequests, llm.ErrRateLimited},
		{http.StatusRequestTimeout, llm.ErrServerError},
		{http.StatusBadRequest, llm.ErrInvalidRequest},
		{http.StatusNotFound, llm.ErrInvalidRequest},
		{http.StatusUnprocessableEntity, llm.ErrInvalidRequest},
		{http.StatusInternalServerError, llm.ErrServerError},
		{http.StatusServiceUnavailable, llm.ErrServerError},
		{http.StatusCreated, llm.ErrServerError},
		{http.StatusFound, llm.ErrServerError},
	}
	for _, testCase := range testCases {
		if got := httpstatus.Sentinel(testCase.status); !errors.Is(got, testCase.want) {
			t.Errorf("Sentinel(%d) = %v, want %v", testCase.status, got, testCase.want)
		}
	}
}
