package tgchats

import (
	"errors"
	"fmt"

	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
)

// ErrUnsupportedUILanguage is returned by SetUILanguage for codes outside
// i18n.SupportedUILanguages.
var ErrUnsupportedUILanguage = errors.New("unsupported UI language")

// ResolveUILanguage returns the UI language of a group or supergroup, read
// from the feature_language column of its feature flags. Only the exact
// canonical codes ("en", "zh-TW", "zh-CN") are honored. Empty values,
// legacy inviter language codes such as "zh-hans" or "ru", missing rows and
// lookup errors all resolve to i18n.DefaultUILanguage.
func (m *Model) ResolveUILanguage(chatID int64) string {
	// An empty title keeps this read from turning into a title update.
	featureFlags, err := m.findOneFeatureFlagForGroups(chatID, "")
	if err != nil {
		m.logger.Error("failed to find feature flags for resolving UI language, fallback to default",
			zap.Int64("chat_id", chatID),
			zap.String("fallback", i18n.DefaultUILanguage),
			zap.Error(err),
		)

		return i18n.DefaultUILanguage
	}
	if featureFlags == nil || !i18n.IsSupportedUILanguage(featureFlags.FeatureLanguage) {
		return i18n.DefaultUILanguage
	}

	return featureFlags.FeatureLanguage
}

// SetUILanguage stores the UI language of a group or supergroup, creating
// its feature flags row when needed. lang must be one of the canonical codes
// in i18n.SupportedUILanguages, otherwise ErrUnsupportedUILanguage is
// returned. Like the other group feature flag setters, it does nothing for
// chat types other than group and supergroup.
func (m *Model) SetUILanguage(chatID int64, chatType telegram.ChatType, chatTitle string, lang string) error {
	if !i18n.IsSupportedUILanguage(lang) {
		return fmt.Errorf("%w: %q", ErrUnsupportedUILanguage, lang)
	}

	return m.SetLanguageForGroups(chatID, chatType, chatTitle, lang)
}
