package configs

import (
	"log"
	"strconv"
	"strings"
)

const (
	// EnvTelegramAPIID and EnvTelegramAPIHash identify the application at
	// my.telegram.org that the bot logs in to MTProto with, to find which
	// recorded group messages were deleted before a recap. Leave either empty
	// to turn that off.
	EnvTelegramAPIID   = "TELEGRAM_API_ID"
	EnvTelegramAPIHash = "TELEGRAM_API_HASH"
)

// parseTelegramAPICredentials reads the MTProto application credentials. An
// API ID that is not a positive number turns the MTProto message verifier off
// instead of failing startup.
func parseTelegramAPICredentials(getEnv func(string) string) (int, string) {
	rawAPIID := strings.TrimSpace(getEnv(EnvTelegramAPIID))
	apiHash := strings.TrimSpace(getEnv(EnvTelegramAPIHash))

	if rawAPIID == "" {
		return 0, apiHash
	}

	apiID, err := strconv.Atoi(rawAPIID)
	if err != nil || apiID <= 0 {
		log.Printf("warning: %s should be a positive number, checking for deleted messages over MTProto is disabled", EnvTelegramAPIID)

		return 0, apiHash
	}

	return apiID, apiHash
}
