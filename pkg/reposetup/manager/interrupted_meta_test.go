package manager

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRetryableInterruptedMetadata(t *testing.T) {
	for _, testCase := range []struct {
		name string
		meta string
		want bool
	}{
		{name: "canonical", meta: `{"io.giantswarm.muster/interrupted":{"retryable":true}}`, want: true},
		{name: "legacy ignored", meta: `{"giantswarm.io/interrupted":{"retryable":true}}`},
		{name: "canonical takes precedence", meta: `{"io.giantswarm.muster/interrupted":{"retryable":false},"giantswarm.io/interrupted":{"retryable":true}}`},
		{name: "legacy shape ignored", meta: `{"io.giantswarm.muster/interrupted":{"retryable":true},"giantswarm.io/interrupted":true}`, want: true},
		{name: "unrelated metadata", meta: `{"com.example/error":{"retryable":true}}`},
		{name: "malformed", meta: `{"io.giantswarm.muster/interrupted":true}`},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			result := toolResult{IsError: true, Meta: json.RawMessage(testCase.meta)}
			require.Equal(t, testCase.want, result.retryableInterrupted())
			result.IsError = false
			require.False(t, result.retryableInterrupted())
		})
	}
}
