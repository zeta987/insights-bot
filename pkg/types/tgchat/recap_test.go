package tgchat

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/logger"
)

func TestAutoRecapSendModeLabel(t *testing.T) {
	l, err := logger.NewLogger(zap.WarnLevel, "tgchat-test", "", nil)
	require.NoError(t, err)

	localizer, err := i18n.NewI18n(i18n.WithLocalesDir(filepath.Join("..", "..", "..", "locales")), i18n.WithLogger(l))
	require.NoError(t, err)

	expected := map[string][3]string{
		i18n.LanguageEnglish:            {"Public", "Private", "Other"},
		i18n.LanguageTraditionalChinese: {"公開", "私訊", "其他"},
		i18n.LanguageSimplifiedChinese:  {"公开", "私聊", "其他"},
	}

	for language, labels := range expected {
		t.Run(language, func(t *testing.T) {
			assert.Equal(t, labels[0], AutoRecapSendModePublicly.Label(localizer, language))
			assert.Equal(t, labels[1], AutoRecapSendModeOnlyPrivateSubscriptions.Label(localizer, language))
			assert.Equal(t, labels[2], AutoRecapSendMode(99).Label(localizer, language))
		})
	}

	// String stays fixed for logs whatever the UI language is.
	assert.Equal(t, "公开", AutoRecapSendModePublicly.String())
	assert.Equal(t, "私聊", AutoRecapSendModeOnlyPrivateSubscriptions.String())
}
