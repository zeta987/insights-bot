package chathistories

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"entgo.io/ent/dialect/sql"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/google/uuid"
	"github.com/samber/lo"
	lop "github.com/samber/lo/parallel"
	"go.uber.org/fx"
	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/ent"
	"github.com/nekomeowww/insights-bot/ent/chathistories"
	"github.com/nekomeowww/insights-bot/internal/configs"
	"github.com/nekomeowww/insights-bot/internal/datastore"
	"github.com/nekomeowww/insights-bot/internal/thirdparty/openai"
	"github.com/nekomeowww/insights-bot/pkg/bots/tgbot"
	"github.com/nekomeowww/insights-bot/pkg/linkprev"
	"github.com/nekomeowww/insights-bot/pkg/logger"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
)

type FromPlatform int

const (
	FromPlatformTelegram FromPlatform = iota
)

type RecapType int

const (
	RecapTypeForGroup RecapType = iota
	RecapTypeForPrivateForwarded
)

type NewModelParams struct {
	fx.In

	Lifecycle fx.Lifecycle

	Config *configs.Config
	Logger *logger.Logger
	Ent    *datastore.Ent
	OpenAI openai.Client
	Redis  *datastore.Redis
}

type Model struct {
	config   *configs.Config
	logger   *logger.Logger
	ent      *datastore.Ent
	openAI   openai.Client
	linkprev *linkprev.Client
	redis    *datastore.Redis
	// media is nil unless media understanding is enabled.
	media *mediaEnricher
	// historyWriteMu is the lock of lockHistoryWrites when there is no media
	// enricher; with one, its writeMu is used instead.
	historyWriteMu sync.Mutex
}

func NewModel() func(NewModelParams) (*Model, error) {
	return func(param NewModelParams) (*Model, error) {
		model := &Model{
			config:   param.Config,
			logger:   param.Logger,
			ent:      param.Ent,
			openAI:   param.OpenAI,
			linkprev: linkprev.NewClient(),
			redis:    param.Redis,
		}

		if model.mediaEnabled() {
			model.media = newMediaEnricher(model)

			if param.Lifecycle != nil {
				param.Lifecycle.Append(fx.Hook{
					OnStart: func(context.Context) error {
						model.media.start()
						return nil
					},
					OnStop: model.media.stop,
				})
			}
		}

		return model, nil
	}
}

// SetTelegramFileSource gives media enrichment the bot client it downloads
// files and looks up custom emoji with. The bot is built after this model, so
// it cannot be injected.
func (m *Model) SetTelegramFileSource(source TelegramFileSource) {
	if m.media != nil {
		m.media.setSource(source)
	}
}

func (m *Model) ExtractTextFromMessage(message *tgbotapi.Message) string {
	text := lo.Ternary(message.Caption != "", message.Caption, message.Text)
	entities := messageTextEntities(message)
	customEmojiLabels := m.cachedCustomEmojiLabels(messageChatID(message), entities)

	type MarkdownLink struct {
		Markdown []uint16
		Start    int
		End      int
	}

	textUTF16 := utf16.Encode([]rune(text))
	links := lop.Map(entities, func(entity tgbotapi.MessageEntity, i int) MarkdownLink {
		startIndex := entity.Offset
		endIndex := startIndex + entity.Length
		var title string
		var href string

		switch entity.Type {
		case "custom_emoji":
			// Keep the fallback emoji and add what the custom emoji shows.
			label := customEmojiLabels[tgbot.CustomEmojiID(entity)]
			if label == "" || startIndex < 0 || endIndex > len(textUTF16) {
				return MarkdownLink{[]uint16{}, -1, -1}
			}

			fallback := string(utf16.Decode(textUTF16[startIndex:endIndex]))

			return MarkdownLink{utf16.Encode([]rune(fallback + "〔" + label + "〕")), startIndex, endIndex}
		case "url":
			href = string(utf16.Decode(textUTF16[startIndex:endIndex]))

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			meta, err := m.linkprev.Preview(ctx, href)
			if err != nil {
				m.logger.Error("🔗Failed to generate link preview", zap.String("url", href), zap.Error(err))
				return MarkdownLink{[]uint16{}, -1, -1}
			}

			title = lo.Ternary(meta.Title != "", meta.Title, meta.OpenGraph.Title)
		case "text_link":
			href = entity.URL
			title = string(utf16.Decode(textUTF16[startIndex:endIndex]))
		default:
			return MarkdownLink{[]uint16{}, -1, -1}
		}

		if utf8.RuneCountInString(title) > 200 {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()

			resp, err := m.openAI.SummarizeAny(ctx, title)
			if err != nil {
				m.logger.Error("🔗Failed to summarize title", zap.String("url", href), zap.Error(err), zap.String("title", title))
				return MarkdownLink{[]uint16{}, -1, -1}
			}
			if len(resp.Choices) != 0 {
				title = resp.Choices[0].Message.Content
			}
		}

		unescaped, err := url.QueryUnescape(href)
		if err == nil {
			href = unescaped
		}

		md := fmt.Sprintf("[%s](%s)", title, href)
		mdUTF16 := utf16.Encode([]rune(md))

		return MarkdownLink{mdUTF16, startIndex, endIndex}
	})

	for i := len(links) - 1; i >= 0; i-- {
		if links[i].Start == -1 {
			continue
		}

		temp := append(links[i].Markdown, textUTF16[links[i].End:]...)
		textUTF16 = append(textUTF16[:links[i].Start], temp...)
	}

	return string(utf16.Decode(textUTF16))
}

func (m *Model) extractTextWithSummarization(message *tgbotapi.Message) (string, error) {
	text := m.ExtractTextFromMessage(message)
	if text == "" {
		return "", nil
	}
	if utf8.RuneCountInString(text) >= 300 {
		resp, err := m.openAI.SummarizeOneChatHistory(context.Background(), text)
		if err != nil {
			return "", err
		}
		if len(resp.Choices) == 0 {
			return "", nil
		}

		return resp.Choices[0].Message.Content, nil
	}

	return text, nil
}

// extractTextFromMessage returns the text recorded for a message, with media
// markers and custom emoji labels that are already cached. It never schedules
// media enrichment.
func (m *Model) extractTextFromMessage(message *tgbotapi.Message) (string, error) {
	text, _, err := m.composeHistoryText(message, false)
	if err == nil && text == "" && message != nil {
		m.logger.Warn("message text is empty")
	}

	return text, err
}

func (m *Model) assignReplyMessageDataForChatHistory(entity *ent.ChatHistoriesCreate, message *tgbotapi.Message) error {
	if message.ReplyToMessage == nil {
		return nil
	}

	repliedToText, _, err := m.composeHistoryText(message.ReplyToMessage, false)
	if err != nil {
		return err
	}
	if repliedToText != "" {
		entity.
			SetRepliedToMessageID(int64(message.ReplyToMessage.MessageID)).
			SetRepliedToUserID(message.ReplyToMessage.From.ID).
			SetRepliedToFullName(tgbot.FullNameFromFirstAndLastName(message.ReplyToMessage.From.FirstName, message.ReplyToMessage.From.LastName)).
			SetRepliedToUsername(message.ReplyToMessage.From.UserName).
			SetRepliedToText(repliedToText).
			SetRepliedToChatType(message.ReplyToMessage.Chat.Type)
	}

	return nil
}

func (m *Model) SaveOneTelegramChatHistory(message *tgbotapi.Message) error {
	if message == nil {
		return nil
	}

	text, needsMedia, err := m.composeHistoryText(message, true)
	if err != nil {
		return err
	}
	if text == "" {
		m.logger.Warn("message text is empty")
		return nil
	}

	telegramChatHistoryCreate := m.ent.ChatHistories.
		Create().
		SetChatID(message.Chat.ID).
		SetChatType(message.Chat.Type).
		SetChatTitle(message.Chat.Title).
		SetMessageID(int64(message.MessageID)).
		SetUserID(message.From.ID).
		SetUsername(message.From.UserName).
		SetFullName(tgbot.FullNameFromFirstAndLastName(message.From.FirstName, message.From.LastName)).
		SetFromPlatform(int(FromPlatformTelegram)).
		SetChattedAt(time.Unix(int64(message.Date), 0).UnixMilli()).
		SetText(text)

	err = m.assignReplyMessageDataForChatHistory(telegramChatHistoryCreate, message)
	if err != nil {
		return err
	}

	// Save stamps updated_at, so stamping and committing under the write lock
	// keeps a recap window from missing a row stamped before its snapshot; see
	// FindRecapWindow.
	unlock := m.lockHistoryWrites()
	telegramChatHistory, err := telegramChatHistoryCreate.Save(context.TODO())

	unlock()

	if err != nil {
		return err
	}

	m.logger.Debug("saved one telegram chat history",
		zap.String("id", telegramChatHistory.ID.String()),
		zap.Int64("chat_id", telegramChatHistory.ChatID),
		zap.Int64("message_id", telegramChatHistory.MessageID),
		zap.String("text", strings.ReplaceAll(telegramChatHistory.Text, "\n", " ")),
	)

	if needsMedia && m.media != nil {
		m.media.enqueue(message)
	}

	return nil
}

// UpdateOneTelegramChatHistory records an edit of a message. The text the
// message had before the edit must never reach a recap: the stored text is
// replaced at once, the rows are marked edited so earlier recaps of them are
// not reused, and an edit that leaves nothing to record turns the message
// into a tombstone. The /recap_forwarded batch of a private chat keeps its
// own copy, which is replaced or removed the same way.
//
// Composing the text to record can take seconds: link titles are fetched,
// and long texts are summarized. A provisional text made without either
// replaces the earlier one first, so recaps read meanwhile already miss what
// the edit replaced, and the composed text replaces it after, unless it is
// the provisional text that was already stored.
func (m *Model) UpdateOneTelegramChatHistory(message *tgbotapi.Message) error {
	if message == nil || message.Chat == nil {
		return nil
	}
	// Live location updates arrive as edits many times a minute. A message
	// with nothing recordable was never stored, so there is nothing to do.
	if !m.mayHaveBeenRecorded(message) {
		return nil
	}

	chatID, messageID := message.Chat.ID, int64(message.MessageID)
	since := m.editableSince(message.Chat)

	provisional := m.provisionalHistoryText(message)
	if provisional == "" {
		return m.tombstoneEdit(message, nil)
	}

	// The composed text below replaces the provisional one, so a failure here
	// only leaves the earlier text visible a little longer.
	batchHeld, err := m.syncPrivateForwardedReplayEdit(message, provisional)
	batchSynced := err == nil

	if err != nil {
		m.logger.Warn("failed to sync the provisional text of an edit to the private forwarded replay batch",
			zap.Int64("chat_id", chatID),
			zap.Int64("message_id", messageID),
			zap.Error(err),
		)
	}

	queued, held, err := m.writeEditedHistory(message, since, provisional)
	stored := err == nil

	if err != nil {
		m.logger.Warn("failed to store the provisional text of an edit",
			zap.Int64("chat_id", chatID),
			zap.Int64("message_id", messageID),
			zap.Error(err),
		)
	}

	// Edits reach the bot from every chat it is in, also from groups with
	// recaps off and from private chats without a /recap_forwarded session,
	// where nothing is recorded. Composing such an edit would send its text,
	// links and media to models for nothing, so it ends here once both writes
	// above have shown that nothing of the message is stored.
	if stored && batchSynced && !held && !batchHeld {
		return nil
	}

	// Replies keep a copy of the message rendered without the forwarded-from
	// prefix, so one composition serves both.
	replyText, needsMedia, err := m.composeHistoryText(message, false)
	if err != nil {
		// The earlier text must not outlive the edit, even when the new one
		// cannot be recorded.
		return m.tombstoneEdit(message, err)
	}
	if replyText == "" {
		return m.tombstoneEdit(message, nil)
	}

	var batchErr error
	if composedEditNeedsWrite(provisional, replyText, batchSynced) {
		_, batchErr = m.syncPrivateForwardedReplayEdit(message, replyText)
	}

	// A queued media job holds this version since the provisional write, so
	// skipping the write keeps queued as that write reported it.
	if composedEditNeedsWrite(provisional, replyText, stored) {
		queued, _, err = m.writeEditedHistory(message, since, replyText)
		if err != nil {
			return errors.Join(err, batchErr)
		}
	}

	m.logger.Debug("updated one message",
		zap.Int64("chat_id", chatID),
		zap.Int64("message_id", messageID),
		zap.String("text", strings.ReplaceAll(forwardPrefixed(message, replyText), "\n", " ")),
	)

	if needsMedia && !queued && m.media != nil {
		m.media.enqueue(message)
	}

	return batchErr
}

// composedEditNeedsWrite reports whether the composed text of an edit still
// has to be written after the provisional text: unless writing the
// provisional text succeeded and the composed text is the same, as it is for
// a message without links, long text or new media descriptions.
func composedEditNeedsWrite(provisional, composed string, provisionalWritten bool) bool {
	return !provisionalWritten || composed != provisional
}

// provisionalHistoryText is the text an edited message is recorded with until
// its text is composed, rendered without the forwarded-from prefix like
// composeHistoryText: the marker of its media, without a description, and its
// text or caption as sent. Making it calls nothing over the network. It is
// empty only when composeHistoryText has nothing to record either.
func (m *Model) provisionalHistoryText(message *tgbotapi.Message) string {
	parts := make([]string, 0, 2)

	if m.mediaEnabled() {
		if media := m.messageMediaPart(message); media != nil {
			parts = append(parts, media.render(""))
		}
	}

	parts = append(parts, lo.Ternary(message.Caption != "", message.Caption, message.Text))

	return strings.TrimSpace(strings.Join(lo.Compact(parts), " "))
}

// writeEditedHistory stores replyText, with the forwarded-from prefix, as the
// edited text of message in the rows sent after since; see
// storeEditedHistory, whose report of whether anything of the message is
// stored it passes on. It also reports whether a queued media enrichment job
// holds the message: the job then rewrites the text from this version.
func (m *Model) writeEditedHistory(message *tgbotapi.Message, since int64, replyText string) (queued bool, held bool, err error) {
	unlock := m.lockHistoryWrites()
	defer unlock()

	// Handing the version to a queued job before writing keeps the job from
	// writing the text of an earlier version over this one.
	queued = m.media != nil && m.media.replaceIfQueued(message)

	held, err = m.storeEditedHistory(message.Chat.ID, int64(message.MessageID), since, forwardPrefixed(message, replyText), replyText)

	return queued, held, err
}

// editableSince returns the time, in Unix milliseconds, after which the rows
// of chat were sent in chat itself: the migration time of a supergroup
// upgraded from a basic group, whose carried-over rows keep basic group
// message IDs that can name another message of the supergroup, and 0 for
// every other chat.
func (m *Model) editableSince(chat *tgbotapi.Chat) int64 {
	if chat == nil || !chat.IsSuperGroup() {
		return 0
	}

	migration, err := m.FindChatMigration(context.Background(), chat.ID)
	if err != nil {
		// Writing to a carried-over row by mistake is better than keeping
		// the earlier text of the edited message.
		m.logger.Warn("failed to read the migration marker of a chat, writing to every row of the message",
			zap.Int64("chat_id", chat.ID),
			zap.Error(err),
		)

		return 0
	}
	if migration == nil {
		return 0
	}

	return migration.MigratedAt
}

// tombstoneEdit turns an edited message into a tombstone, in the database and
// in the /recap_forwarded batch, because the edit left nothing to record or
// its text could not be composed, as composeErr tells.
func (m *Model) tombstoneEdit(message *tgbotapi.Message, composeErr error) error {
	chatID, messageID := message.Chat.ID, int64(message.MessageID)

	if composeErr == nil {
		m.logger.Debug("edited message has nothing to record, tombstoning it",
			zap.Int64("chat_id", chatID),
			zap.Int64("message_id", messageID),
		)
	}

	_, batchErr := m.syncPrivateForwardedReplayEdit(message, "")

	return errors.Join(
		composeErr,
		batchErr,
		m.TombstoneTelegramChatHistories(chatID, []int64{messageID}),
	)
}

// mayHaveBeenRecorded reports whether a stored copy of message can exist: it
// has text, a caption, or media that composeHistoryText records when media
// understanding is on. Every attachment that can carry a caption is such
// media, so the answer does not depend on media understanding, and an edit
// that removes a caption still clears the stored one.
func (m *Model) mayHaveBeenRecorded(message *tgbotapi.Message) bool {
	return message.Text != "" || message.Caption != "" || m.messageMediaPart(message) != nil
}

// writeHistoryText stores the enriched text of a message. Enrichment is not
// an edit, so updated_at is left alone, and a tombstone is never written to:
// a removed message must not come back. Rows carried over from a basic group
// are left alone too; see editableSince.
func (m *Model) writeHistoryText(message *tgbotapi.Message, text string) error {
	err := m.ent.ChatHistories.
		Update().
		Where(
			chathistories.ChatID(message.Chat.ID),
			chathistories.MessageID(int64(message.MessageID)),
			chathistories.TextNEQ(""),
			sentSince(m.editableSince(message.Chat)),
		).
		SetText(text).
		Exec(context.Background())
	if err != nil {
		return err
	}

	m.logger.Debug("updated one message",
		zap.Int64("chat_id", message.Chat.ID),
		zap.Int("message_id", message.MessageID),
		zap.String("text", strings.ReplaceAll(text, "\n", " ")),
	)

	return nil
}

func (m *Model) DeleteAllChatHistoriesByChatID(chatID int64) error {
	_, err := m.ent.ChatHistories.
		Delete().
		Where(chathistories.ChatID(chatID)).
		Exec(context.Background())
	if err != nil {
		return err
	}

	return nil
}

func (m *Model) MigrateChatHistoriesOfChatFromChatIDToChatID(fromChatID, toChatID int64) error {
	affectedRows, err := m.ent.ChatHistories.
		Update().
		Where(chathistories.ChatID(fromChatID)).
		SetChatID(toChatID).
		SetChatType(string(telegram.ChatTypeSuperGroup)).
		Save(context.Background())
	if err != nil {
		return err
	}

	m.logger.Info("successfully migrated options of chat",
		zap.Int64("from_chat_id", fromChatID),
		zap.Int64("to_chat_id", toChatID),
		zap.Int("affected_rows", affectedRows),
	)

	return nil
}

// RecapWindow is the messages a recap is written from, with the time they
// were read.
type RecapWindow struct {
	// Histories are the recordable messages of the window, in message order.
	Histories []*ent.ChatHistories
	// SnapshotAt is the time in Unix milliseconds the window was read at. It
	// becomes the created_at of a recap of the window: every edit or removal
	// of a message that the read did not see is stamped at or after it, so
	// the recap is not reused once one lands; see noMessageEditedSinceRecap.
	// A zero SnapshotAt never allows reuse.
	SnapshotAt int64
	// DroppedMessageIDs are the message IDs, sorted and distinct, of the
	// messages VerifyRecapWindow left out because Telegram reported them
	// deleted. Their stored rows keep their text, so an earlier recap whose
	// message range contains one of them is never reused for this window.
	DroppedMessageIDs []int64
}

// FindRecapWindow reads the recordable messages of a chat sent within before,
// with the time of the read. Tombstones, the empty rows left by edits with
// nothing to record, are left out.
//
// Every insert, edit and tombstone of a stored message stamps updated_at and
// commits under lockHistoryWrites. The read holds that lock too and takes its
// snapshot before the query starts, so a write the read cannot see is stamped
// at or after the snapshot, however long the query or the write takes.
func (m *Model) FindRecapWindow(chatID int64, before time.Duration) (RecapWindow, error) {
	unlock := m.lockHistoryWrites()
	defer unlock()

	return m.findRecapWindowLocked(chatID, before)
}

// findRecapWindowLocked is FindRecapWindow for callers that hold
// lockHistoryWrites.
func (m *Model) findRecapWindowLocked(chatID int64, before time.Duration) (RecapWindow, error) {
	m.logger.Info("querying chat histories", zap.Int64("chat_id", chatID))

	now := time.Now()

	histories, err := m.ent.ChatHistories.
		Query().
		Where(
			chathistories.ChatID(chatID),
			chathistories.ChattedAtGT(now.Add(-before).UnixMilli()),
			chathistories.TextNEQ(""),
		).
		Order(
			chathistories.ByMessageID(sql.OrderAsc()),
		).
		All(context.TODO())
	if err != nil {
		return RecapWindow{Histories: make([]*ent.ChatHistories, 0)}, err
	}

	return RecapWindow{Histories: histories, SnapshotAt: now.UnixMilli()}, nil
}

// MessageVerifier finds recorded messages that were deleted on Telegram. It
// has the method of messageverify.Verifier, which implements it; that package
// imports this one.
type MessageVerifier interface {
	// RemoveDeleted returns the histories whose messages Telegram did not
	// report deleted, in their order, and changes nothing that is stored.
	// When checking fails it returns its input unchanged with the error.
	RemoveDeleted(ctx context.Context, chatID int64, chatType telegram.ChatType, histories []*ent.ChatHistories) ([]*ent.ChatHistories, error)
}

// VerifyRecapWindow leaves out of window the messages verifier reports
// deleted on Telegram. Call it right after FindRecapWindow read window, and
// pass on what it returns to everything that reads the window afterwards:
// looking for recaps to reuse, summarizing and condensing. A nil verifier
// keeps every message.
//
// The messages are left out of this window only; their stored rows are not
// changed, so the next window checks them again. The message IDs of the rows
// left out are kept in DroppedMessageIDs, which keeps earlier recaps that
// may carry their text from being reused. The snapshot stays the time of the
// read. Errors are logged, not returned: when checking fails the window is
// kept as it is.
func (m *Model) VerifyRecapWindow(ctx context.Context, verifier MessageVerifier, chatID int64, chatType telegram.ChatType, window RecapWindow) RecapWindow {
	if verifier == nil || len(window.Histories) == 0 {
		return window
	}

	kept, err := verifier.RemoveDeleted(ctx, chatID, chatType, window.Histories)
	if err != nil {
		m.logger.Warn("failed to check a recap window for messages deleted on telegram",
			zap.Int64("chat_id", chatID),
			zap.String("chat_type", string(chatType)),
			zap.Error(err),
		)

		return window
	}

	dropped := droppedMessageIDs(window.Histories, kept)
	if len(dropped) == 0 {
		return window
	}

	dropped = append(dropped, window.DroppedMessageIDs...)
	slices.Sort(dropped)

	return RecapWindow{
		Histories:         kept,
		SnapshotAt:        window.SnapshotAt,
		DroppedMessageIDs: slices.Compact(dropped),
	}
}

// droppedMessageIDs returns the message IDs of the rows of histories that are
// not in kept, sorted and distinct. Rows are matched by identity, not by
// message ID: a row carried over from a basic group may share its ID with a
// message of the supergroup that was left out, and that ID must count as
// dropped.
func droppedMessageIDs(histories, kept []*ent.ChatHistories) []int64 {
	isKept := lo.SliceToMap(kept, func(history *ent.ChatHistories) (*ent.ChatHistories, bool) { return history, true })

	var dropped []int64

	for _, history := range histories {
		if history != nil && !isKept[history] {
			dropped = append(dropped, history.MessageID)
		}
	}

	slices.Sort(dropped)

	return slices.Compact(dropped)
}

func formatFullNameAndUsername(fullName, username string) string {
	if utf8.RuneCountInString(fullName) >= 10 && username != "" {
		return username
	}

	return strings.ReplaceAll(fullName, "#", "")
}

func buildRichRecapPrompt(histories []*ent.ChatHistories) (string, map[int64]int64) {
	virtualToReal := make(map[int64]int64, len(histories))
	prompt, _ := appendRichRecapPrompt(histories, virtualToReal, 1)

	return prompt, virtualToReal
}

// appendRichRecapPrompt formats histories for the recap model with virtual
// message IDs starting at nextVirtualID, records them in virtualToReal, and
// returns the next unused virtual ID.
func appendRichRecapPrompt(histories []*ent.ChatHistories, virtualToReal map[int64]int64, nextVirtualID int64) (string, int64) {
	lines := make([]string, 0, len(histories))

	for _, message := range histories {
		messageVirtualID := nextVirtualID
		virtualToReal[messageVirtualID] = message.MessageID
		nextVirtualID++

		if message.RepliedToMessageID == 0 {
			lines = append(lines, fmt.Sprintf(
				"msgId:%d: %s sent: %s",
				messageVirtualID,
				formatFullNameAndUsername(message.FullName, message.Username),
				message.Text,
			))
			continue
		}

		repliedToVirtualID := nextVirtualID
		virtualToReal[repliedToVirtualID] = message.RepliedToMessageID
		nextVirtualID++
		repliedToContext := fmt.Sprintf(
			"%s sent msgId:%d",
			formatFullNameAndUsername(message.RepliedToFullName, message.RepliedToUsername),
			repliedToVirtualID,
		)
		lines = append(lines, fmt.Sprintf(
			"msgId:%d: %s replying to [%s]: %s",
			messageVirtualID,
			formatFullNameAndUsername(message.FullName, message.Username),
			repliedToContext,
			message.Text,
		))
	}

	return strings.Join(lines, "\n"), nextVirtualID
}

// RecapWindowSummary holds the generated detailed recap of a window, including
// both resolved summaries and pre-resolution texts with their virtual-to-real
// Telegram message ID map so multilingual pre-translation can run before
// {{tg-ref:...}} expansion.
type RecapWindowSummary struct {
	LogID               uuid.UUID
	Summaries           []string
	UnresolvedSummaries []string
	VirtualToReal       map[int64]int64
	Trace               *openai.RecapExecutionTrace
}

// SummarizeRecapWindow summarizes the messages of window in language (canonical
// code, defaulting to "en") and saves the recap, stamped with the time the
// window was read; see RecapWindow.SnapshotAt.
func (m *Model) SummarizeRecapWindow(chatID int64, chatType telegram.ChatType, window RecapWindow, language string) (uuid.UUID, []string, *openai.RecapExecutionTrace, error) {
	summary, err := m.summarizeChatHistoriesAt(window.SnapshotAt, chatID, chatType, window.Histories, window.DroppedMessageIDs, language)
	if err != nil {
		return uuid.Nil, []string{}, summary.Trace, err
	}

	return summary.LogID, summary.Summaries, summary.Trace, nil
}

// SummarizeRecapWindowWithReferences summarizes the messages of window in
// language and returns both resolved summaries and pre-resolution texts with
// their virtual-to-real Telegram message ID map for multilingual
// pre-translation before {{tg-ref:...}} expansion.
func (m *Model) SummarizeRecapWindowWithReferences(chatID int64, chatType telegram.ChatType, window RecapWindow, language string) (*RecapWindowSummary, error) {
	return m.summarizeChatHistoriesAt(window.SnapshotAt, chatID, chatType, window.Histories, window.DroppedMessageIDs, language)
}

// summarizeChatHistoriesAt summarizes histories in language and saves the recap
// with created_at snapshotAt, the time histories were read. A recap is reused
// only while none of its messages has updated_at at or after its created_at, so
// stamping the read time, instead of the time the recap was saved, keeps
// edits made while the recap was generated from leaving pre-edit text
// reusable. dropped are the sorted message IDs the window left out; a recap
// whose range contains one is saved without a range, so it is never reused.
func (m *Model) summarizeChatHistoriesAt(snapshotAt int64, chatID int64, chatType telegram.ChatType, histories []*ent.ChatHistories, dropped []int64, language string) (*RecapWindowSummary, error) {
	canonicalLanguage := canonicalRecapLanguage(language)
	chatHistories, virtualToReal := buildRichRecapPrompt(histories)
	summarizations, statusUsage, recapTrace, err := m.summarizeChatHistories(chatID, chatHistories, canonicalLanguage)
	if err != nil {
		return &RecapWindowSummary{Trace: recapTrace}, err
	}

	resolvedSummaries := make([]string, 0, len(summarizations))
	unresolvedSummaries := make([]string, 0, len(summarizations))
	for _, summarization := range summarizations {
		sanitized := SanitizeDetailedRecapMarkdown(summarization)
		resolved := strings.TrimSpace(ResolveRichRecapReferences(sanitized, chatID, chatType, virtualToReal))
		if resolved != "" {
			resolvedSummaries = append(resolvedSummaries, resolved)
			// Undo pipe escaping so downstream SanitizeDetailedRecapMarkdown
			// on default and translated variants never double-escapes pipes.
			unresolvedSummaries = append(unresolvedSummaries, strings.ReplaceAll(sanitized, `\|`, "|"))
		}
	}

	modelName := m.recapModelName(recapTrace)
	firstMessageID, lastMessageID := reusableMessageIDRange(histories, dropped)

	saved, err := m.ent.LogChatHistoriesRecap.
		Create().
		SetChatID(chatID).
		SetRecapInputs(chatHistories).
		SetRecapOutputs(strings.Join(resolvedSummaries, "\n\n")).
		SetCompletionTokenUsage(statusUsage.CompletionTokens).
		SetPromptTokenUsage(statusUsage.PromptTokens).
		SetTotalTokenUsage(statusUsage.TotalTokens).
		SetFromPlatform(int(FromPlatformTelegram)).
		SetRecapType(int(RecapTypeForGroup)).
		SetModelName(modelName).
		SetLanguage(canonicalLanguage).
		SetFirstMessageID(firstMessageID).
		SetLastMessageID(lastMessageID).
		SetCreatedAt(snapshotAt).
		Save(context.Background())
	if err != nil {
		return &RecapWindowSummary{Trace: recapTrace}, err
	}

	return &RecapWindowSummary{
		LogID:               saved.ID,
		Summaries:           resolvedSummaries,
		UnresolvedSummaries: unresolvedSummaries,
		VirtualToReal:       virtualToReal,
		Trace:               recapTrace,
	}, nil
}

// recapModelName is the model recorded for a recap generated with trace.
func (m *Model) recapModelName(trace *openai.RecapExecutionTrace) string {
	if trace == nil {
		return m.openAI.GetModelName()
	}

	if trace.Generation.BackupUsed && trace.Generation.BackupSucceeded {
		if trace.Generation.BackupUsedModel != "" {
			return trace.Generation.BackupUsedModel
		}
		if trace.Generation.BackupModel != "" {
			return trace.Generation.BackupModel
		}
	} else if trace.Generation.PrimaryUsedModel != "" {
		return trace.Generation.PrimaryUsedModel
	}

	return m.openAI.GetModelName()
}

// messageIDRange returns the smallest and largest message IDs in histories,
// or zeros when histories is empty.
func messageIDRange(histories []*ent.ChatHistories) (int64, int64) {
	if len(histories) == 0 {
		return 0, 0
	}

	first, last := histories[0].MessageID, histories[0].MessageID
	for _, history := range histories[1:] {
		first = min(first, history.MessageID)
		last = max(last, history.MessageID)
	}

	return first, last
}

// reusableMessageIDRange is the message range a recap of histories records
// for later reuse. A recap that left out a message inside that range would
// claim to cover it, so a later recap reusing it would lose the message even
// after Telegram reports it present again. Such a recap gets no range (0, 0),
// which keeps it out of reuse.
func reusableMessageIDRange(histories []*ent.ChatHistories, dropped []int64) (int64, int64) {
	first, last := messageIDRange(histories)
	for _, id := range dropped {
		if id >= first && id <= last {
			return 0, 0
		}
	}

	return first, last
}

func (m *Model) GetOpenAIModelName() string {
	return m.openAI.GetModelName()
}

func (m *Model) GetSarcasticCondensedModelName() string {
	return m.openAI.GetSarcasticCondensedModelName()
}
