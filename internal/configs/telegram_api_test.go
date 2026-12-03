package configs

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseTelegramAPICredentials(t *testing.T) {
	for _, tc := range []struct {
		name   string
		env    map[string]string
		wantID int
		hash   string
	}{
		{name: "Enabled", env: map[string]string{EnvTelegramAPIID: " 12345 ", EnvTelegramAPIHash: " 0123abcd "}, wantID: 12345, hash: "0123abcd"},
		{name: "Unset", env: map[string]string{}},
		{name: "HashOnly", env: map[string]string{EnvTelegramAPIHash: "0123abcd"}, hash: "0123abcd"},
		{name: "IDOnly", env: map[string]string{EnvTelegramAPIID: "12345"}, wantID: 12345},
		{name: "NotANumber", env: map[string]string{EnvTelegramAPIID: "my-app", EnvTelegramAPIHash: "0123abcd"}, hash: "0123abcd"},
		{name: "Negative", env: map[string]string{EnvTelegramAPIID: "-5", EnvTelegramAPIHash: "0123abcd"}, hash: "0123abcd"},
		{name: "Zero", env: map[string]string{EnvTelegramAPIID: "0", EnvTelegramAPIHash: "0123abcd"}, hash: "0123abcd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			apiID, apiHash := parseTelegramAPICredentials(func(key string) string { return tc.env[key] })

			assert.Equal(t, tc.wantID, apiID)
			assert.Equal(t, tc.hash, apiHash)
		})
	}
}

func TestNewConfigReadsTelegramAPICredentials(t *testing.T) {
	t.Setenv(EnvTelegramAPIID, "777")
	t.Setenv(EnvTelegramAPIHash, "feedface")

	config, err := NewConfig()()
	require.NoError(t, err)
	assert.Equal(t, 777, config.Telegram.APIID)
	assert.Equal(t, "feedface", config.Telegram.APIHash)

	t.Setenv(EnvTelegramAPIID, "not-a-number")

	config, err = NewConfig()()
	require.NoError(t, err, "a bad API ID never fails startup")
	assert.Zero(t, config.Telegram.APIID)
}
