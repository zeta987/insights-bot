package recap

import (
	"github.com/nekomeowww/insights-bot/ent/feedbackchathistoriesrecapsreactions"
	"github.com/nekomeowww/insights-bot/ent/feedbacksummarizationsreactions"
	"github.com/nekomeowww/insights-bot/pkg/types/tgchat"
)

type ConfigureRecapToggleActionData struct {
	Status bool  `json:"status"`
	ChatID int64 `json:"chatId"`
	FromID int64 `json:"fromId"`
}

type ConfigureRecapAssignModeActionData struct {
	Mode   tgchat.AutoRecapSendMode `json:"mode"`
	ChatID int64                    `json:"chatId"`
	FromID int64                    `json:"fromId"`
}

type ConfigureRecapCompleteActionData struct {
	ChatID int64 `json:"chatId"`
	FromID int64 `json:"fromId"`
}

// ConfigureRecapLanguageActionData selects the UI language of a group from
// the /configure_recap menu or the /language panel. Panel names the panel
// to re-render in the new language.
type ConfigureRecapLanguageActionData struct {
	Language string `json:"language"`
	ChatID   int64  `json:"chatId"`
	FromID   int64  `json:"fromId"`
	Panel    string `json:"panel"`
}

type ConfigureAutoRecapRatesPerDayActionData struct {
	Rates  int   `json:"rates"`
	ChatID int64 `json:"chatId"`
	FromID int64 `json:"fromId"`
}

type FeedbackRecapReactionActionData struct {
	ChatID int64                                     `json:"chatId"`
	LogID  string                                    `json:"logId"`
	Type   feedbackchathistoriesrecapsreactions.Type `json:"type"`
}

type FeedbackSummarizationReactionActionData struct {
	ChatID int64                                `json:"chatId"`
	LogID  string                               `json:"logId"`
	Type   feedbacksummarizationsreactions.Type `json:"type"`
}

type ConfigureRecapPinMessageData struct {
	Status bool  `json:"status"`
	ChatID int64 `json:"chatId"`
}
