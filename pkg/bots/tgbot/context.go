package tgbot

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/logger"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
	"github.com/redis/rueidis"
	"go.uber.org/zap"
)

type UpdateType string

const (
	UpdateTypeUnknown            UpdateType = "unknown"
	UpdateTypeMessage            UpdateType = "message"
	UpdateTypeEditedMessage      UpdateType = "edited_message"
	UpdateTypeChannelPost        UpdateType = "channel_post"
	UpdateTypeEditedChannelPost  UpdateType = "edited_channel_post"
	UpdateTypeInlineQuery        UpdateType = "inline_query"
	UpdateTypeChosenInlineResult UpdateType = "chosen_inline_result"
	UpdateTypeCallbackQuery      UpdateType = "callback_query"
	UpdateTypeShippingQuery      UpdateType = "shipping_query"
	UpdateTypePreCheckoutQuery   UpdateType = "pre_checkout_query"
	UpdateTypePoll               UpdateType = "poll"
	UpdateTypePollAnswer         UpdateType = "poll_answer"
	UpdateTypeMyChatMember       UpdateType = "my_chat_member"
	UpdateTypeChatMember         UpdateType = "chat_member"
	UpdateTypeLeftChatMember     UpdateType = "left_chat_member"
	UpdateTypeNewChatMembers     UpdateType = "new_chat_members"
	UpdateTypeChatJoinRequest    UpdateType = "chat_join_request"
	UpdateTypeChatMigrationFrom  UpdateType = "chat_migration_from"
	UpdateTypeChatMigrationTo    UpdateType = "chat_migration_to"
)

// LanguageResolver returns the canonical UI language code (see
// i18n.SupportedUILanguages) of a group, supergroup or channel. The tgbot
// package cannot reach the database, so the application provides it through
// Dispatcher.SetLanguageResolver.
type LanguageResolver func(chatID int64) string

type Context struct {
	Bot    *Bot
	Update tgbotapi.Update
	Logger *logger.Logger
	I18n   *i18n.I18n

	mutex         sync.Mutex
	rueidisClient rueidis.Client

	languageMutex    sync.Mutex
	languageResolver LanguageResolver
	chatLanguages    map[int64]string
	// language, when set, is the UI language of every text of the context,
	// for texts made for no chat in particular, such as the command menu.
	language string

	abort        bool
	updateExtras UpdateExtras

	isCallbackQuery                       bool
	isDirectCallbackQuery                 bool
	directCallbackQueryPrefix             string
	callbackQueryHandlerRoute             string
	callbackQueryHandlerRouteHash         string
	callbackQueryHandlerActionData        string
	callbackQueryHandlerActionDataHash    string
	callbackQueryHandlerActionDataIsEmpty bool
}

func NewContext(bot *tgbotapi.BotAPI, update tgbotapi.Update, logger *logger.Logger, i18n *i18n.I18n, rueidisClient rueidis.Client) *Context {
	return &Context{
		Bot:                                   &Bot{BotAPI: bot, logger: logger, rueidisClient: rueidisClient},
		Update:                                update,
		Logger:                                logger,
		I18n:                                  i18n,
		rueidisClient:                         rueidisClient,
		isCallbackQuery:                       false,
		callbackQueryHandlerRoute:             "",
		callbackQueryHandlerRouteHash:         "",
		callbackQueryHandlerActionData:        "",
		callbackQueryHandlerActionDataHash:    "",
		callbackQueryHandlerActionDataIsEmpty: false,
	}
}

// botUserName is the username of the bot the context belongs to, or empty
// when the context has no bot.
func (c *Context) botUserName() string {
	if c.Bot == nil || c.Bot.BotAPI == nil {
		return ""
	}

	return c.Bot.Self.UserName
}

func (c *Context) UpdateType() UpdateType {
	switch {
	case c.Update.Message != nil:
		switch {
		case c.Update.Message.NewChatMembers != nil:
			return UpdateTypeNewChatMembers
		case c.Update.Message.LeftChatMember != nil:
			return UpdateTypeLeftChatMember
		case c.Update.Message.MigrateFromChatID != 0:
			return UpdateTypeChatMigrationFrom
		case c.Update.Message.MigrateToChatID != 0:
			return UpdateTypeChatMigrationTo
		default:
			return UpdateTypeMessage
		}
	case c.Update.EditedMessage != nil:
		return UpdateTypeEditedMessage
	case c.Update.ChannelPost != nil:
		return UpdateTypeChannelPost
	case c.Update.EditedChannelPost != nil:
		return UpdateTypeEditedChannelPost
	case c.Update.InlineQuery != nil:
		return UpdateTypeInlineQuery
	case c.Update.ChosenInlineResult != nil:
		return UpdateTypeChosenInlineResult
	case c.Update.CallbackQuery != nil:
		return UpdateTypeCallbackQuery
	case c.Update.ShippingQuery != nil:
		return UpdateTypeShippingQuery
	case c.Update.PreCheckoutQuery != nil:
		return UpdateTypePreCheckoutQuery
	case c.Update.Poll != nil:
		return UpdateTypePoll
	case c.Update.PollAnswer != nil:
		return UpdateTypePollAnswer
	case c.Update.MyChatMember != nil:
		return UpdateTypeMyChatMember
	case c.Update.ChatMember != nil:
		return UpdateTypeChatMember
	case c.Update.ChatJoinRequest != nil:
		return UpdateTypeChatJoinRequest
	default:
		return UpdateTypeUnknown
	}
}

func (c *Context) Abort() {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	c.abort = true
}

func (c *Context) IsAborted() bool {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	return c.abort
}

// SetUpdateExtras attaches raw-JSON update metadata (such as Bot API 10.2+
// ephemeral callback fields) to the context.
func (c *Context) SetUpdateExtras(extras UpdateExtras) {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	c.updateExtras = extras
}

// UpdateExtras returns the raw-JSON update metadata attached to the context.
func (c *Context) UpdateExtras() UpdateExtras {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	return c.updateExtras
}

// CallbackEphemeralMessageID returns callback_query.message.ephemeral_message_id
// from raw update JSON, or 0 when the update is not an ephemeral callback.
func (c *Context) CallbackEphemeralMessageID() int64 {
	return c.UpdateExtras().CallbackEphemeralMessageID
}

// CallbackReceiverUser returns callback_query.message.receiver_user from raw
// update JSON, or nil when absent.
func (c *Context) CallbackReceiverUser() *tgbotapi.User {
	return c.UpdateExtras().CallbackReceiverUser
}

// IsEphemeralCallbackQuery reports whether this context carries a callback
// query originating from an ephemeral message (ephemeral_message_id > 0 or
// message_id == 0).
func (c *Context) IsEphemeralCallbackQuery() bool {
	if c.Update.CallbackQuery == nil {
		return false
	}
	if c.CallbackEphemeralMessageID() > 0 {
		return true
	}

	return c.Update.CallbackQuery.Message != nil && c.Update.CallbackQuery.Message.MessageID == 0
}

// CallbackQueryData returns callback_query.data, or an empty string when the
// update is not a callback query.
func (c *Context) CallbackQueryData() string {
	if c.Update.CallbackQuery == nil {
		return ""
	}

	return c.Update.CallbackQuery.Data
}

// DirectCallbackQueryPrefix returns the matched prefix registered via
// Dispatcher.OnDirectCallbackQuery, or an empty string for non-direct updates.
func (c *Context) DirectCallbackQueryPrefix() string {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	return c.directCallbackQueryPrefix
}

// IsDirectCallbackQuery reports whether this context was matched by a route
// registered with Dispatcher.OnDirectCallbackQuery.
func (c *Context) IsDirectCallbackQuery() bool {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	return c.isDirectCallbackQuery
}

// DirectCallbackQueryPayload returns CallbackQueryData with the matched direct
// route prefix stripped, or an empty string for non-direct updates.
func (c *Context) DirectCallbackQueryPayload() string {
	c.mutex.Lock()
	isDirect := c.isDirectCallbackQuery
	prefix := c.directCallbackQueryPrefix
	c.mutex.Unlock()

	if !isDirect {
		return ""
	}

	return strings.TrimPrefix(c.CallbackQueryData(), prefix)
}

// T localizes key with the UI language of this update, see Language.
func (c *Context) T(key string, args ...any) string {
	return c.I18n.TWithLanguage(c.Language(), key, args...)
}

// TForChat localizes key with the UI language of the given group, for
// messages about that group sent elsewhere, such as a private chat with an
// admin. It uses the language resolver, or i18n.DefaultUILanguage when none
// is set.
func (c *Context) TForChat(chatID int64, key string, args ...any) string {
	return c.I18n.TWithLanguage(c.LanguageForChat(chatID), key, args...)
}

// SetLanguageResolver sets how this context resolves the UI language of a
// group, supergroup or channel. The dispatcher calls it for every context
// it creates; tests can call it to inject a fake resolver.
func (c *Context) SetLanguageResolver(resolver LanguageResolver) {
	c.languageMutex.Lock()
	defer c.languageMutex.Unlock()

	c.languageResolver = resolver
	c.chatLanguages = nil
}

// Language returns the canonical UI language code for this update:
//   - groups, supergroups and channels use the chat's language from the
//     language resolver, or i18n.DefaultUILanguage when none is set;
//   - private chats use the sender's Telegram language, normalized with
//     i18n.NormalizeUILanguage;
//   - updates without a chat use i18n.DefaultUILanguage.
//
// The resolver is called lazily and at most once per chat per context.
func (c *Context) Language() string {
	if c.language != "" {
		return c.language
	}

	chat := c.chat()
	if chat == nil {
		return i18n.DefaultUILanguage
	}
	if telegram.ChatType(chat.Type) == telegram.ChatTypePrivate {
		sender := c.sender()
		if sender == nil {
			return i18n.DefaultUILanguage
		}

		return i18n.NormalizeUILanguage(sender.LanguageCode)
	}

	return c.LanguageForChat(chat.ID)
}

// LanguageForChat returns the UI language of a group, supergroup or channel
// through the language resolver, or i18n.DefaultUILanguage when no resolver
// is set or it returns an unsupported code. Results are memoized per
// context.
func (c *Context) LanguageForChat(chatID int64) string {
	c.languageMutex.Lock()
	defer c.languageMutex.Unlock()

	if c.languageResolver == nil {
		return i18n.DefaultUILanguage
	}
	if language, ok := c.chatLanguages[chatID]; ok {
		return language
	}

	language := c.languageResolver(chatID)
	if !i18n.IsSupportedUILanguage(language) {
		if c.Logger != nil {
			c.Logger.Warn("language resolver returned an unsupported UI language, fallback to default",
				zap.Int64("chat_id", chatID),
				zap.String("language", language),
				zap.String("fallback", i18n.DefaultUILanguage),
			)
		}

		language = i18n.DefaultUILanguage
	}
	if c.chatLanguages == nil {
		c.chatLanguages = make(map[int64]string)
	}

	c.chatLanguages[chatID] = language

	return language
}

// InvalidateLanguage drops the memoized UI language of chatID, so the next
// T, TForChat, Language or LanguageForChat call asks the language resolver
// again. Call it right after changing a group's language (for example with
// tgchats.SetUILanguage) when the same context goes on to render text in
// the new language.
func (c *Context) InvalidateLanguage(chatID int64) {
	c.languageMutex.Lock()
	defer c.languageMutex.Unlock()

	delete(c.chatLanguages, chatID)
}

// chat returns the chat of the update without the nil dereferences of
// tgbotapi.Update.FromChat, and also covers member and join request
// updates.
func (c *Context) chat() *tgbotapi.Chat {
	switch {
	case c.Update.Message != nil:
		return c.Update.Message.Chat
	case c.Update.EditedMessage != nil:
		return c.Update.EditedMessage.Chat
	case c.Update.ChannelPost != nil:
		return c.Update.ChannelPost.Chat
	case c.Update.EditedChannelPost != nil:
		return c.Update.EditedChannelPost.Chat
	case c.Update.CallbackQuery != nil:
		if c.Update.CallbackQuery.Message == nil {
			return nil
		}

		return c.Update.CallbackQuery.Message.Chat
	case c.Update.MyChatMember != nil:
		return &c.Update.MyChatMember.Chat
	case c.Update.ChatMember != nil:
		return &c.Update.ChatMember.Chat
	case c.Update.ChatJoinRequest != nil:
		return &c.Update.ChatJoinRequest.Chat
	default:
		return nil
	}
}

// sender returns the user who caused the update, including member and
// join request updates that tgbotapi.Update.SentFrom does not cover.
func (c *Context) sender() *tgbotapi.User {
	if from := c.Update.SentFrom(); from != nil {
		return from
	}

	switch {
	case c.Update.MyChatMember != nil:
		return &c.Update.MyChatMember.From
	case c.Update.ChatMember != nil:
		return &c.Update.ChatMember.From
	case c.Update.ChatJoinRequest != nil:
		return &c.Update.ChatJoinRequest.From
	default:
		return nil
	}
}

func (c *Context) initForDirectCallbackQuery(prefix, data string) {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	c.isCallbackQuery = true
	c.isDirectCallbackQuery = true
	c.directCallbackQueryPrefix = prefix
	c.callbackQueryHandlerRoute = prefix
	c.callbackQueryHandlerActionData = data
	c.callbackQueryHandlerActionDataIsEmpty = false
}

func (c *Context) initForCallbackQuery(route, routeHash, actionDataHash string) {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	c.isCallbackQuery = true
	c.callbackQueryHandlerRoute = route
	c.callbackQueryHandlerRouteHash = routeHash
	c.callbackQueryHandlerActionDataHash = actionDataHash
}

func (c *Context) fetchActionDataForCallbackQueryHandler() error {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	c.callbackQueryHandlerActionDataIsEmpty = true

	if !c.isCallbackQuery {
		return fmt.Errorf("not a callback query")
	}
	if c.callbackQueryHandlerRouteHash == "" {
		return fmt.Errorf("callback query handler route hash is empty")
	}
	if c.callbackQueryHandlerActionDataHash == "" {
		return fmt.Errorf("callback query handler action data hash is empty")
	}
	if c.rueidisClient == nil {
		return fmt.Errorf("rueidis client is nil")
	}

	str, err := c.Bot.fetchCallbackQueryActionData(c.callbackQueryHandlerRoute, c.callbackQueryHandlerActionDataHash)
	if err != nil {
		return err
	}

	c.callbackQueryHandlerActionData = str
	c.callbackQueryHandlerActionDataIsEmpty = false

	return nil
}

func (c *Context) BindFromCallbackQueryData(dst any) error {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	if c.callbackQueryHandlerActionDataIsEmpty {
		return errors.New("empty action data")
	}

	return json.Unmarshal([]byte(c.callbackQueryHandlerActionData), dst)
}

func (c *Context) chatID() int64 {
	chat := c.chat()
	if chat == nil {
		return 0
	}

	return chat.ID
}

func (c *Context) IsBotAdministrator() (bool, error) {
	return c.Bot.IsBotAdministrator(c.chatID())
}

func (c *Context) IsUserMemberStatus(userID int64, status []telegram.MemberStatus) (bool, error) {
	return c.Bot.IsUserMemberStatus(c.chatID(), userID, status)
}

func (c *Context) RateLimitForCommand(chatID int64, command string, rate int64, perDuration time.Duration) (int64, time.Duration, bool, error) {
	return c.Bot.RateLimitForCommand(chatID, command, rate, perDuration)
}

func (c *Context) NewMessage(message string) MessageResponse {
	return NewMessage(c.chatID(), message)
}

func (c *Context) NewMessageReplyTo(message string, replyToMessageID int) MessageResponse {
	return NewMessageReplyTo(c.chatID(), message, replyToMessageID)
}

func (c *Context) NewEditMessageText(messageID int, text string) EditMessageResponse {
	return NewEditMessageText(c.chatID(), messageID, text)
}

func (c *Context) NewEditMessageTextAndReplyMarkup(messageID int, text string, replyMarkup tgbotapi.InlineKeyboardMarkup) EditMessageResponse {
	return NewEditMessageTextAndReplyMarkup(c.chatID(), messageID, text, replyMarkup)
}

func (c *Context) NewEditMessageReplyMarkup(messageID int, replyMarkup tgbotapi.InlineKeyboardMarkup) EditMessageResponse {
	return NewEditMessageReplyMarkup(c.chatID(), messageID, replyMarkup)
}
