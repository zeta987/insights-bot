package chathistories

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/nekomeowww/insights-bot/internal/thirdparty/openai"
	"github.com/nekomeowww/insights-bot/pkg/bots/tgbot"
	"github.com/nekomeowww/insights-bot/pkg/types/redis"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
	"github.com/redis/rueidis"
	"github.com/samber/lo"
	"go.uber.org/zap"
)

type telegramPrivateForwardedReplayChatHistory struct {
	ChatID           int64  `json:"chat_id"`
	ChatType         string `json:"chat_type"`
	ChatTitle        string `json:"chat_title"`
	MessageID        int    `json:"message_id"`
	ActorID          int64  `json:"actor_id"`
	ActorUsername    string `json:"actor_username"`
	ActorDisplayName string `json:"actor_display_name"`
	Text             string `json:"text"`
	ChattedAt        int64  `json:"chatted_at"`
}

func (m *Model) HasOngoingRecapForwardedFromPrivateMessages(userID int64) (bool, error) {
	getCmd := m.redis.B().
		Get().
		Key(redis.RecapReplayFromPrivateMessageControl1.Format(userID)).
		Build()

	str, err := m.redis.Do(context.Background(), getCmd).ToString()
	if err != nil {
		if rueidis.IsRedisNil(err) {
			return false, nil
		}

		return false, err
	}

	return str == "1", nil
}

func (m *Model) EnabledRecapForwardedFromPrivateMessages(userID int64) error {
	setCmd := m.redis.B().
		Set().
		Key(redis.RecapReplayFromPrivateMessageControl1.Format(userID)).
		Value("1").
		ExSeconds(60 * 60 * 2).
		Build()

	err := m.redis.Do(context.Background(), setCmd).Error()
	if err != nil {
		return err
	}

	return nil
}

func (m *Model) DisableRecapForwardedFromPrivateMessages(userID int64) error {
	delCmd := m.redis.B().
		Del().
		Key(redis.RecapReplayFromPrivateMessageBatch1.Format(userID)).
		Key(redis.RecapReplayFromPrivateMessageControl1.Format(userID)).
		Build()

	err := m.redis.Do(context.Background(), delCmd).Error()
	if err != nil {
		return err
	}

	return nil
}

func (m *Model) SaveOneTelegramPrivateForwardedReplayChatHistory(message *tgbotapi.Message) error {
	has, err := m.HasOngoingRecapForwardedFromPrivateMessages(message.From.ID)
	if err != nil {
		return err
	}
	if !has {
		return nil
	}

	text, err := m.extractTextFromMessage(message)
	if err != nil {
		return err
	}
	if text == "" {
		return nil
	}

	telegramChatHistory := newPrivateForwardedReplayChatHistory(message, text)

	zaddCmd := m.redis.B().
		Zadd().
		Key(redis.RecapReplayFromPrivateMessageBatch1.Format(message.From.ID)).
		ScoreMember().
		ScoreMember(
			float64(telegramChatHistory.ChattedAt),
			string(lo.Must(json.Marshal(telegramChatHistory))),
		).
		Build()

	err = m.redis.Do(context.Background(), zaddCmd).Error()
	if err != nil {
		return err
	}

	expireCmd := m.redis.B().
		Expire().
		Key(redis.RecapReplayFromPrivateMessageControl1.Format(message.From.ID)).
		Seconds(60 * 60 * 2).
		Build()

	err = m.redis.Do(context.Background(), expireCmd).Error()
	if err != nil {
		return err
	}

	expireCmd = m.redis.B().
		Expire().
		Key(redis.RecapReplayFromPrivateMessageBatch1.Format(message.From.ID)).
		Seconds(60 * 60 * 2).
		Build()

	err = m.redis.Do(context.Background(), expireCmd).Error()
	if err != nil {
		return err
	}

	m.logger.Debug("saved one telegram private forwarded replay chat history",
		zap.Int64("chat_id", telegramChatHistory.ChatID),
		zap.Int("message_id", telegramChatHistory.MessageID),
		zap.String("text", strings.ReplaceAll(telegramChatHistory.Text, "\n", " ")),
	)

	return nil
}

// newPrivateForwardedReplayChatHistory is the copy of message, whose recorded
// text is text, that a /recap_forwarded batch keeps.
func newPrivateForwardedReplayChatHistory(message *tgbotapi.Message, text string) telegramPrivateForwardedReplayChatHistory {
	chatActorFullname := tgbot.FullNameFromFirstAndLastName(message.From.FirstName, message.From.LastName)

	telegramChatHistory := telegramPrivateForwardedReplayChatHistory{
		ChatID:           message.Chat.ID,
		ChatType:         message.Chat.Type,
		ChatTitle:        chatActorFullname,
		MessageID:        message.MessageID,
		ActorUsername:    message.From.UserName,
		ActorDisplayName: chatActorFullname,
		ChattedAt:        time.Unix(int64(message.Date), 0).UnixMilli(),
	}

	if message.ForwardFrom != nil {
		telegramChatHistory.ActorID = message.ForwardFrom.ID
		telegramChatHistory.ActorUsername = message.ForwardFrom.UserName
		telegramChatHistory.ActorDisplayName = tgbot.FullNameFromFirstAndLastName(message.ForwardFrom.FirstName, message.ForwardFrom.LastName)
	}
	if message.ForwardFrom == nil && message.ForwardSenderName != "" {
		telegramChatHistory.ActorID = 0
		telegramChatHistory.ActorUsername = message.ForwardSenderName
		telegramChatHistory.ActorDisplayName = message.ForwardSenderName
	}
	if message.ForwardFromChat != nil {
		telegramChatHistory.Text = fmt.Sprintf("[forwarded from %s]: %s", message.ForwardFromChat.Title, text)
	} else {
		telegramChatHistory.Text = text
	}

	return telegramChatHistory
}

// replacePrivateForwardedReplayScript swaps the copy of one message in a
// /recap_forwarded batch in one step, so a concurrent save or edit never
// leaves two versions behind. Members are matched on their decoded
// message_id, and the replacement is encoded by the caller, because cjson
// would round the large chat IDs if it encoded members again. Removing the
// last member deletes the key, so the TTL is put back after the swap.
//
// KEYS[1]: the batch.
// ARGV[1]: the message ID.
// ARGV[2]: the replacement member, or "" to remove the message.
var replacePrivateForwardedReplayScript = rueidis.NewLuaScript(`
local ttl = redis.call('PTTL', KEYS[1])
local members = redis.call('ZRANGE', KEYS[1], 0, -1, 'WITHSCORES')
local messageID = tonumber(ARGV[1])
local score = nil

for i = 1, #members, 2 do
	local ok, decoded = pcall(cjson.decode, members[i])
	if ok and type(decoded) == 'table' and decoded.message_id == messageID then
		score = score or members[i + 1]
		redis.call('ZREM', KEYS[1], members[i])
	end
end

if score == nil then
	return 0
end

if ARGV[2] ~= '' then
	redis.call('ZADD', KEYS[1], score, ARGV[2])
	if ttl > 0 then
		redis.call('PEXPIRE', KEYS[1], ttl)
	end
end

return 1
`)

// syncPrivateForwardedReplayEdit applies an edit of a private message to the
// /recap_forwarded batch of its sender, which keeps its own copy of every
// message sent while the session is on: the copy gets text, or is removed
// when text is empty. Messages of other chats and messages the batch does not
// hold are left alone, and no batch is ever created. It reports whether the
// batch held the message.
func (m *Model) syncPrivateForwardedReplayEdit(message *tgbotapi.Message, text string) (bool, error) {
	if m.redis == nil || message.From == nil || message.Chat == nil || !message.Chat.IsPrivate() {
		return false, nil
	}

	replacement := ""
	if text != "" {
		replacement = string(lo.Must(json.Marshal(newPrivateForwardedReplayChatHistory(message, text))))
	}

	replaced, err := replacePrivateForwardedReplayScript.Exec(
		context.Background(),
		m.redis.Client,
		[]string{redis.RecapReplayFromPrivateMessageBatch1.Format(message.From.ID)},
		[]string{strconv.Itoa(message.MessageID), replacement},
	).AsInt64()
	if err != nil {
		return false, err
	}

	if replaced > 0 {
		m.logger.Debug("synced an edit to the private forwarded replay batch",
			zap.Int64("user_id", message.From.ID),
			zap.Int("message_id", message.MessageID),
			zap.Bool("removed", replacement == ""),
		)
	}

	return replaced > 0, nil
}

func (m *Model) FindPrivateForwardedChatHistories(userID int64) ([]telegramPrivateForwardedReplayChatHistory, error) {
	zrevrangeCmd := m.redis.B().
		Zrevrange().
		Key(redis.RecapReplayFromPrivateMessageBatch1.Format(userID)).
		Start(0).
		Stop(-1).
		Build()

	replayChatHistories, err := m.redis.Client.Do(context.Background(), zrevrangeCmd).AsStrSlice()
	if err != nil {
		if rueidis.IsRedisNil(err) {
			return make([]telegramPrivateForwardedReplayChatHistory, 0), nil
		}

		return make([]telegramPrivateForwardedReplayChatHistory, 0), err
	}
	if len(replayChatHistories) == 0 {
		return make([]telegramPrivateForwardedReplayChatHistory, 0), nil
	}

	replayChatHistories = lo.Reverse(replayChatHistories)

	telegramPrivateForwardedReplayChatHistories := make([]telegramPrivateForwardedReplayChatHistory, 0, len(replayChatHistories))

	for _, h := range replayChatHistories {
		var v telegramPrivateForwardedReplayChatHistory

		err = json.Unmarshal([]byte(h), &v)
		if err != nil {
			return make([]telegramPrivateForwardedReplayChatHistory, 0), err
		}

		telegramPrivateForwardedReplayChatHistories = append(telegramPrivateForwardedReplayChatHistories, v)
	}

	return telegramPrivateForwardedReplayChatHistories, nil
}

func (m *Model) SummarizePrivateForwardedChatHistories(userID int64, histories []telegramPrivateForwardedReplayChatHistory, language string) ([]string, *openai.RecapExecutionTrace, error) {
	canonicalLanguage := canonicalRecapLanguage(language)

	historiesLLMFriendly := make([]string, 0, len(histories))
	for _, message := range histories {
		historiesLLMFriendly = append(historiesLLMFriendly, fmt.Sprintf(
			"msgId:%d: %s sent: %s",
			message.MessageID,
			formatFullNameAndUsername(message.ActorDisplayName, message.ActorUsername),
			message.Text,
		))
	}

	chatHistories := strings.Join(historiesLLMFriendly, "\n")

	summarizations, statusUsage, recapTrace, err := m.summarizeChatHistories(userID, chatHistories, canonicalLanguage)
	if err != nil {
		return make([]string, 0), recapTrace, err
	}

	ss := lo.Filter(lo.Map(summarizations, func(item string, _ int) string {
		sanitized := SanitizeDetailedRecapMarkdown(item)
		return strings.TrimSpace(ResolveRichRecapReferences(sanitized, 0, telegram.ChatTypePrivate, nil))
	}), func(item string, _ int) bool {
		return item != ""
	})

	err = m.ent.LogChatHistoriesRecap.
		Create().
		SetChatID(userID).
		SetRecapInputs(chatHistories).
		SetRecapOutputs(strings.Join(ss, "\n")).
		SetCompletionTokenUsage(statusUsage.CompletionTokens).
		SetPromptTokenUsage(statusUsage.PromptTokens).
		SetTotalTokenUsage(statusUsage.TotalTokens).
		SetFromPlatform(int(FromPlatformTelegram)).
		SetRecapType(int(RecapTypeForPrivateForwarded)).
		SetLanguage(canonicalLanguage).
		Exec(context.Background())
	if err != nil {
		return make([]string, 0), recapTrace, err
	}

	return ss, recapTrace, nil
}
