package welcome

import (
	"fmt"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/nekomeowww/fo"
	"go.uber.org/fx"
	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/internal/models/chathistories"
	"github.com/nekomeowww/insights-bot/internal/models/logs"
	"github.com/nekomeowww/insights-bot/internal/models/tgchats"
	"github.com/nekomeowww/insights-bot/pkg/bots/tgbot"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/logger"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
)

func NewModules() fx.Option {
	return fx.Options(
		fx.Provide(NewHandlers()),
	)
}

type NewHandlersParams struct {
	fx.In

	TgChats       *tgchats.Model
	ChatHistories *chathistories.Model
	Logs          *logs.Model
	Logger        *logger.Logger
	I18n          *i18n.I18n
}

type Handlers struct {
	tgchats       *tgchats.Model
	chatHistories *chathistories.Model
	logs          *logs.Model
	logger        *logger.Logger
	i18n          *i18n.I18n
}

func NewHandlers() func(param NewHandlersParams) *Handlers {
	return func(param NewHandlersParams) *Handlers {
		return &Handlers{
			tgchats:       param.TgChats,
			chatHistories: param.ChatHistories,
			logs:          param.Logs,
			logger:        param.Logger,
			i18n:          param.I18n,
		}
	}
}

func (h *Handlers) Install(dispatcher *tgbot.Dispatcher) {
	dispatcher.OnMyChatMember(tgbot.NewHandler(h.handleChatMember))
}

func (h *Handlers) handleChatMember(c *tgbot.Context) (tgbot.Response, error) {
	if c.Update.MyChatMember == nil {
		return nil, nil
	}
	if telegram.MemberStatus(c.Update.MyChatMember.NewChatMember.Status) == telegram.MemberStatusLeft {
		h.handleBotLeftChat(c.Update.MyChatMember.Chat.ID)
		return nil, nil
	}
	if telegram.MemberStatus(c.Update.MyChatMember.NewChatMember.Status) == telegram.MemberStatusMember {
		h.handleBotJoinChat(c)
		return nil, nil
	}

	return nil, nil
}

func (h *Handlers) handleBotLeftChat(chatID int64) {
	may := fo.
		NewMay0().
		Use(fo.WithLogFuncHandler(func(a ...any) {
			h.logger.Error(fmt.Sprint(a...), zap.Int64("chat_id", chatID))
		}))

	may.Invoke(func() error {
		err := h.tgchats.DeleteAllSubscribersByChatID(chatID)
		if err != nil {
			return fmt.Errorf("failed to delete all subscribers by chat id %d: %w", chatID, err)
		}

		h.logger.Info("deleted all subscribers by chat id", zap.Int64("chat_id", chatID))

		return nil
	}())
	may.Invoke(func() error {
		err := h.tgchats.DeleteOneFeatureFlagByChatID(chatID)
		if err != nil {
			return fmt.Errorf("failed to delete one feature flag by chat id %d: %w", chatID, err)
		}

		h.logger.Info("deleted all feature flags by chat id", zap.Int64("chat_id", chatID))

		return nil
	}())
	may.Invoke(func() error {
		err := h.tgchats.DeleteOneOptionByChatID(chatID)
		if err != nil {
			return fmt.Errorf("failed to delete one option by chat id %d: %w", chatID, err)
		}

		h.logger.Info("deleted all chat options by chat id", zap.Int64("chat_id", chatID))

		return nil
	}())
	may.Invoke(func() error {
		err := h.chatHistories.DeleteAllChatHistoriesByChatID(chatID)
		if err != nil {
			return fmt.Errorf("failed to delete all chat histories by chat id %d: %w", chatID, err)
		}

		h.logger.Info("deleted all chat histories by chat id", zap.Int64("chat_id", chatID))

		return nil
	}())
	may.Invoke(func() error {
		err := h.chatHistories.DeleteAllRecapLanguageVariantsByChatID(chatID)
		if err != nil {
			return fmt.Errorf("failed to delete all recap language variants by chat id %d: %w", chatID, err)
		}

		h.logger.Info("deleted all recap language variants by chat id", zap.Int64("chat_id", chatID))

		return nil
	}())
	may.Invoke(func() error {
		err := h.logs.PruneAllLogsContentForChatID(chatID)
		if err != nil {
			return fmt.Errorf("failed to prune all related content for chat id %d: %w", chatID, err)
		}

		h.logger.Info("pruned all related metrics logs for chat id", zap.Int64("chat_id", chatID))

		return nil
	}())

	h.logger.Info("pruned all related content for chat id", zap.Int64("chat_id", chatID))
}

func (h *Handlers) handleBotJoinChat(c *tgbot.Context) {
	chatID := c.Update.MyChatMember.Chat.ID
	chatType := telegram.ChatType(c.Update.MyChatMember.Chat.Type)
	chatTitle := c.Update.MyChatMember.Chat.Title

	// The welcome is for groups only: unblocking the bot in a private chat
	// also reports the member status, and must not receive it.
	if !isGroupChat(chatType) {
		return
	}

	hasJoinedBefore, err := h.tgchats.HasJoinedGroupsBefore(chatID, chatTitle)
	if err != nil {
		h.logger.Error("failed to check if bot has joined groups before",
			zap.Error(err),
			zap.Int64("chat_id", chatID),
			zap.String("chat_title", chatTitle),
			zap.String("chat_type", string(chatType)),
		)

		return
	}
	if hasJoinedBefore {
		return
	}

	// New groups start in English until an admin changes the UI language.
	// Writing the row also marks the group as joined, so a later member
	// status change does not send the welcome again. The inviter's own
	// Telegram language is deliberately not stored.
	err = h.tgchats.SetUILanguage(chatID, chatType, chatTitle, i18n.DefaultUILanguage)
	if err != nil {
		h.logger.Error("failed to initialize UI language for groups",
			zap.Error(err),
			zap.Int64("chat_id", chatID),
			zap.String("chat_title", chatTitle),
			zap.String("chat_type", string(chatType)),
		)
	}

	// c.Language() resolves groups through tgchats.ResolveUILanguage, and
	// keeps the sender's own language when the update is a private chat.
	msg := tgbotapi.NewMessage(
		chatID,
		h.i18n.TWithLanguage(
			c.Language(),
			welcomeMessageKey(chatType),
			i18n.M{
				"Username": c.Bot.Self.UserName,
			},
		),
	)

	msg.ParseMode = tgbotapi.ModeHTML

	c.Bot.MaySend(msg)
}

func isGroupChat(chatType telegram.ChatType) bool {
	return chatType == telegram.ChatTypeGroup || chatType == telegram.ChatTypeSuperGroup
}

// welcomeMessageKey picks the supergroup welcome for supergroups and the
// normal group welcome, which explains the missing message links, otherwise.
func welcomeMessageKey(chatType telegram.ChatType) string {
	if chatType == telegram.ChatTypeSuperGroup {
		return "modules.telegram.welcome.messageSuperGroup"
	}

	return "modules.telegram.welcome.messageNormalGroup"
}
