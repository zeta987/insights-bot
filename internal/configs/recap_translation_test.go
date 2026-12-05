package configs

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNewConfigRecapTranslationModelDefaultsAndOverrides(t *testing.T) {
	t.Run("defaults to gemini-3.5-flash-lite with empty backup", func(t *testing.T) {
		t.Setenv(EnvRecapTranslationModelName, "")
		t.Setenv(EnvRecapTranslationModelNameBackup, "")

		cfg, err := NewConfig()()
		require.NoError(t, err)
		require.Equal(t, DefaultRecapTranslationModelName, cfg.OpenAI.RecapTranslationModelName)
		require.Equal(t, "gemini-3.5-flash-lite", cfg.OpenAI.RecapTranslationModelName)
		require.Empty(t, cfg.OpenAI.RecapTranslationModelNameBackup)
	})

	t.Run("reads trimmed custom model and comma-separated backups", func(t *testing.T) {
		t.Setenv(EnvRecapTranslationModelName, "  gemini-3.5-flash  ")
		t.Setenv(EnvRecapTranslationModelNameBackup, "  gpt-5-mini, gemini-3.5-pro  ")

		cfg, err := NewConfig()()
		require.NoError(t, err)
		require.Equal(t, "gemini-3.5-flash", cfg.OpenAI.RecapTranslationModelName)
		require.Equal(t, "gpt-5-mini, gemini-3.5-pro", cfg.OpenAI.RecapTranslationModelNameBackup)
	})

	t.Run("whitespace-only model falls back to default", func(t *testing.T) {
		t.Setenv(EnvRecapTranslationModelName, "   ")
		t.Setenv(EnvRecapTranslationModelNameBackup, "   ")

		cfg, err := NewConfig()()
		require.NoError(t, err)
		require.Equal(t, "gemini-3.5-flash-lite", cfg.OpenAI.RecapTranslationModelName)
		require.Empty(t, cfg.OpenAI.RecapTranslationModelNameBackup)
	})
}
