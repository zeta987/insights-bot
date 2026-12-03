package tgchat

import (
	"github.com/nekomeowww/insights-bot/pkg/i18n"
)

type AutoRecapSendMode int

const (
	AutoRecapSendModePublicly                 AutoRecapSendMode = iota
	AutoRecapSendModeOnlyPrivateSubscriptions                   // Only users who subscribed to the recap will receive it
)

// String returns a fixed name for logs. Use Label for text shown to users.
func (a AutoRecapSendMode) String() string {
	switch a {
	case AutoRecapSendModePublicly:
		return "公开"
	case AutoRecapSendModeOnlyPrivateSubscriptions:
		return "私聊"
	default:
		return "其他"
	}
}

// Label returns the name of the send mode shown to users, localized in the
// canonical UI language code language.
func (a AutoRecapSendMode) Label(localizer *i18n.I18n, language string) string {
	switch a {
	case AutoRecapSendModePublicly:
		return localizer.TWithLanguage(language, "modules.telegram.recap.sendModes.publicly")
	case AutoRecapSendModeOnlyPrivateSubscriptions:
		return localizer.TWithLanguage(language, "modules.telegram.recap.sendModes.privateSubscriptions")
	default:
		return localizer.TWithLanguage(language, "modules.telegram.recap.sendModes.unknownMode")
	}
}
