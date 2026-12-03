package summarize

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestRateLimitExceededTemplateData(t *testing.T) {
	data := rateLimitExceededTemplateData(30*time.Second, 5*time.Second)
	assert.Equal(t, int64(30), data["Seconds"])
	assert.Equal(t, int64(5), data["SecondsToBeWaited"])

	// Redis may report an expired or missing TTL; never ask to wait 0 seconds.
	data = rateLimitExceededTemplateData(30*time.Second, 0)
	assert.Equal(t, int64(1), data["SecondsToBeWaited"])
}
