package chatmigrate

import (
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/stretchr/testify/assert"
)

func TestMigratedAt(t *testing.T) {
	assert.Equal(t, time.Unix(1_700_000_000, 0), migratedAt(&tgbotapi.Message{Date: 1_700_000_000}),
		"the date of the migration message, so a redelivered update records the same time")

	before := time.Now()
	fallback := migratedAt(&tgbotapi.Message{})
	assert.False(t, fallback.Before(before))
	assert.False(t, fallback.After(time.Now()))
}
