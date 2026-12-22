package sse_test

import (
	"testing"

	"github.com/govengers/aikido/internal/sse"
)

func TestData(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		name        string
		line        string
		wantPayload string
		wantOK      bool
	}{
		{name: "data line", line: `data: {"id":"x"}`, wantPayload: `{"id":"x"}`, wantOK: true},
		{name: "data without space", line: `data:{"id":"x"}`, wantPayload: `{"id":"x"}`, wantOK: true},
		{name: "carriage return", line: "data: [DONE]\r", wantPayload: "[DONE]", wantOK: true},
		{name: "blank line", line: ""},
		{name: "keepalive comment", line: ": OPENROUTER PROCESSING"},
		{name: "other field", line: "event: message"},
		{name: "empty payload", line: "data:   "},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			payload, ok := sse.Data(testCase.line)
			if payload != testCase.wantPayload || ok != testCase.wantOK {
				t.Errorf("Data(%q) = (%q, %v), want (%q, %v)", testCase.line, payload, ok, testCase.wantPayload, testCase.wantOK)
			}
		})
	}
}
