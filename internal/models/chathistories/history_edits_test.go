package chathistories

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/samber/lo"
	goopenai "github.com/sashabaranov/go-openai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nekomeowww/insights-bot/ent"
	"github.com/nekomeowww/insights-bot/ent/chathistories"
	"github.com/nekomeowww/insights-bot/internal/thirdparty/openai"
	"github.com/nekomeowww/insights-bot/internal/thirdparty/openai/openaimock"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
)

func newEditTestMessage(chatID int64, messageID int, text string) *tgbotapi.Message {
	return &tgbotapi.Message{
		MessageID: messageID,
		From:      &tgbotapi.User{ID: 42, FirstName: "Tester"},
		Chat:      &tgbotapi.Chat{ID: chatID, Type: "supergroup", Title: "edit test"},
		Date:      int(time.Now().Unix()),
		Text:      text,
	}
}

// editTestChats keeps chat IDs apart when the clock does not move between
// two calls.
var editTestChats atomic.Int64

func newEditTestChat(t *testing.T) int64 {
	t.Helper()

	chatID := -time.Now().UnixNano() - editTestChats.Add(1)
	cleanupMediaChat(t, chatID)

	return chatID
}

func storedHistory(t *testing.T, chatID int64, messageID int) *ent.ChatHistories {
	t.Helper()

	history, err := model.ent.ChatHistories.Query().
		Where(chathistories.ChatID(chatID), chathistories.MessageID(int64(messageID))).
		Only(context.Background())
	require.NoError(t, err)

	return history
}

// markHistoriesUpdatedAt sets updated_at of every row of a chat, so a test can
// tell which later writes marked a row edited.
func markHistoriesUpdatedAt(t *testing.T, chatID, updatedAt int64) {
	t.Helper()

	_, err := model.ent.ChatHistories.Update().
		Where(chathistories.ChatID(chatID)).
		SetUpdatedAt(updatedAt).
		Save(context.Background())
	require.NoError(t, err)
}

func countHistories(t *testing.T, chatID int64) int {
	t.Helper()

	count, err := model.ent.ChatHistories.Query().Where(chathistories.ChatID(chatID)).Count(context.Background())
	require.NoError(t, err)

	return count
}

func windowMessageIDs(t *testing.T, chatID int64) []int64 {
	t.Helper()

	window, err := model.FindRecapWindow(chatID, time.Hour)
	require.NoError(t, err)

	return lo.Map(window.Histories, func(history *ent.ChatHistories, _ int) int64 { return history.MessageID })
}

func TestUpdateOneTelegramChatHistoryTombstonesAnEditWithNothingToRecord(t *testing.T) {
	chatID := newEditTestChat(t)

	// Media understanding is off, so the caption is all that is recorded.
	photo := newEditTestMessage(chatID, 1, "")
	photo.Photo = []tgbotapi.PhotoSize{{FileID: "cat.jpg", FileUniqueID: uniqueMediaID(), Width: 800, Height: 600}}
	photo.Caption = "secret caption"
	require.NoError(t, model.SaveOneTelegramChatHistory(photo))

	reply := newEditTestMessage(chatID, 2, "nice")
	reply.ReplyToMessage = photo
	require.NoError(t, model.SaveOneTelegramChatHistory(reply))
	require.NoError(t, model.SaveOneTelegramChatHistory(newEditTestMessage(chatID, 3, "unrelated")))
	require.Equal(t, "secret caption", storedHistory(t, chatID, 2).RepliedToText)

	markHistoriesUpdatedAt(t, chatID, 1)

	edited := *photo
	edited.Caption = ""
	edited.EditDate = photo.Date + 10
	require.NoError(t, model.UpdateOneTelegramChatHistory(&edited))

	tombstone := storedHistory(t, chatID, 1)
	assert.Empty(t, tombstone.Text)
	assert.Empty(t, tombstone.RepliedToText)
	assert.Greater(t, tombstone.UpdatedAt, int64(1))

	replyRow := storedHistory(t, chatID, 2)
	assert.Equal(t, "nice", replyRow.Text)
	assert.Empty(t, replyRow.RepliedToText, "replies lose their copy of the removed caption")
	assert.Equal(t, int64(1), replyRow.UpdatedAt)

	assert.Equal(t, []int64{2, 3}, windowMessageIDs(t, chatID))
}

func TestUpdateOneTelegramChatHistoryRefreshesReplyCopiesUntilTombstoned(t *testing.T) {
	chatID := newEditTestChat(t)
	otherChatID := newEditTestChat(t)

	original := newEditTestMessage(chatID, 1, "original")
	require.NoError(t, model.SaveOneTelegramChatHistory(original))

	reply := newEditTestMessage(chatID, 2, "agreed")
	reply.ReplyToMessage = original
	require.NoError(t, model.SaveOneTelegramChatHistory(reply))

	// The same message ID in another chat is a different message.
	elsewhere := newEditTestMessage(otherChatID, 2, "elsewhere")
	elsewhere.ReplyToMessage = newEditTestMessage(otherChatID, 1, "original")
	require.NoError(t, model.SaveOneTelegramChatHistory(elsewhere))

	markHistoriesUpdatedAt(t, chatID, 1)

	edited := *original
	edited.Text = "rewritten"
	require.NoError(t, model.UpdateOneTelegramChatHistory(&edited))

	editedRow := storedHistory(t, chatID, 1)
	assert.Equal(t, "rewritten", editedRow.Text)
	assert.Greater(t, editedRow.UpdatedAt, int64(1))

	replyRow := storedHistory(t, chatID, 2)
	assert.Equal(t, "rewritten", replyRow.RepliedToText)
	assert.Equal(t, int64(1), replyRow.UpdatedAt, "replied_to_text is not part of a recap prompt")
	assert.Equal(t, "original", storedHistory(t, otherChatID, 2).RepliedToText)

	require.NoError(t, model.TombstoneTelegramChatHistories(chatID, []int64{1}))
	assert.Empty(t, storedHistory(t, chatID, 2).RepliedToText)

	markHistoriesUpdatedAt(t, chatID, 1)

	late := edited
	late.Text = "late edit"
	require.NoError(t, model.UpdateOneTelegramChatHistory(&late))

	tombstone := storedHistory(t, chatID, 1)
	assert.Empty(t, tombstone.Text, "a tombstone is final")
	assert.Greater(t, tombstone.UpdatedAt, int64(1), "a late edit still marks the row edited")
	assert.Empty(t, storedHistory(t, chatID, 2).RepliedToText)
}

func TestUpdateOneTelegramChatHistoryOfAnUnrecordedMessage(t *testing.T) {
	chatID := newEditTestChat(t)

	// Media understanding is off, so the caption is all that is recorded.
	unrecorded := newEditTestMessage(chatID, 1, "")
	unrecorded.Photo = []tgbotapi.PhotoSize{{FileID: "cat.jpg", FileUniqueID: uniqueMediaID(), Width: 800, Height: 600}}
	unrecorded.Caption = "sent before the bot joined"

	reply := newEditTestMessage(chatID, 2, "really?")
	reply.ReplyToMessage = unrecorded
	require.NoError(t, model.SaveOneTelegramChatHistory(reply))

	edited := *unrecorded
	edited.Caption = "edited later"
	require.NoError(t, model.UpdateOneTelegramChatHistory(&edited))

	assert.Equal(t, 1, countHistories(t, chatID), "an edit never creates rows")
	assert.Equal(t, "edited later", storedHistory(t, chatID, 2).RepliedToText)

	emptied := *unrecorded
	emptied.Caption = ""
	require.NoError(t, model.UpdateOneTelegramChatHistory(&emptied))

	assert.Equal(t, 1, countHistories(t, chatID))
	assert.Empty(t, storedHistory(t, chatID, 2).RepliedToText)
}

func TestComposedEditNeedsWriteOnlyWhenTheStoredTextDiffers(t *testing.T) {
	assert.False(t, composedEditNeedsWrite("plain edit", "plain edit", true), "the provisional text is already stored")
	assert.True(t, composedEditNeedsWrite("see https://example.com", "see [Example](https://example.com)", true))
	assert.True(t, composedEditNeedsWrite("plain edit", "plain edit", false), "the provisional write failed")
}

func TestUpdateOneTelegramChatHistoryStoresAPlainEdit(t *testing.T) {
	chatID := newEditTestChat(t)

	require.NoError(t, model.SaveOneTelegramChatHistory(newEditTestMessage(chatID, 1, "before")))
	markHistoriesUpdatedAt(t, chatID, 1)

	require.NoError(t, model.UpdateOneTelegramChatHistory(newEditTestMessage(chatID, 1, "after")))

	stored := storedHistory(t, chatID, 1)
	assert.Equal(t, "after", stored.Text, "the provisional text is the composed one")
	assert.Greater(t, stored.UpdatedAt, int64(1))
}

func TestTombstoneTelegramChatHistoriesClearsSeveralMessages(t *testing.T) {
	chatID := newEditTestChat(t)

	messages := lo.Map(lo.RangeFrom(1, 4), func(id int, _ int) *tgbotapi.Message {
		return newEditTestMessage(chatID, id, fmt.Sprintf("message %d", id))
	})
	for _, message := range messages {
		require.NoError(t, model.SaveOneTelegramChatHistory(message))
	}

	reply := newEditTestMessage(chatID, 5, "re: 2")
	reply.ReplyToMessage = messages[1]
	require.NoError(t, model.SaveOneTelegramChatHistory(reply))

	markHistoriesUpdatedAt(t, chatID, 1)

	// Duplicates and a message that was never recorded are fine.
	require.NoError(t, model.TombstoneTelegramChatHistories(chatID, []int64{1, 3, 2, 3, 99}))
	require.NoError(t, model.TombstoneTelegramChatHistories(chatID, nil))

	for _, messageID := range []int{1, 2, 3} {
		tombstone := storedHistory(t, chatID, messageID)
		assert.Empty(t, tombstone.Text)
		assert.Greater(t, tombstone.UpdatedAt, int64(1))
	}

	untouched := storedHistory(t, chatID, 4)
	assert.Equal(t, "message 4", untouched.Text)
	assert.Equal(t, int64(1), untouched.UpdatedAt)

	replyRow := storedHistory(t, chatID, 5)
	assert.Equal(t, "re: 2", replyRow.Text)
	assert.Empty(t, replyRow.RepliedToText)

	assert.Equal(t, 5, countHistories(t, chatID))
	assert.Equal(t, []int64{4, 5}, windowMessageIDs(t, chatID))
}

func TestUpdateOneTelegramChatHistoryTombstonesAnEditItCannotCompose(t *testing.T) {
	summarizeErr := errors.New("summarizer unavailable")
	openAI := &openaimock.MockClient{}
	openAI.SummarizeOneChatHistoryReturns(nil, summarizeErr)

	// The shared model's mock must keep its zero answers for other tests.
	failing := &Model{logger: model.logger, ent: model.ent, openAI: openAI, linkprev: model.linkprev, redis: model.redis}
	chatID := newEditTestChat(t)

	require.NoError(t, failing.SaveOneTelegramChatHistory(newEditTestMessage(chatID, 1, "short secret")))
	require.NoError(t, failing.SaveOneTelegramChatHistory(newEditTestMessage(chatID, 2, "unrelated")))
	require.Zero(t, openAI.SummarizeOneChatHistoryCallCount())

	markHistoriesUpdatedAt(t, chatID, 1)

	// Texts of 300 runes or more are summarized before they are stored.
	err := failing.UpdateOneTelegramChatHistory(newEditTestMessage(chatID, 1, strings.Repeat("長", 300)))
	require.ErrorIs(t, err, summarizeErr)
	assert.Equal(t, 1, openAI.SummarizeOneChatHistoryCallCount())

	tombstone := storedHistory(t, chatID, 1)
	assert.Empty(t, tombstone.Text, "the earlier text does not outlive an edit that cannot be recorded")
	assert.Greater(t, tombstone.UpdatedAt, int64(1))

	untouched := storedHistory(t, chatID, 2)
	assert.Equal(t, "unrelated", untouched.Text)
	assert.Equal(t, int64(1), untouched.UpdatedAt)

	assert.Equal(t, []int64{2}, windowMessageIDs(t, chatID))
}

// updateWithin runs an edit of subject and fails the test when it does not
// return soon, as when it waits for a lock its composition holds.
func updateWithin(t *testing.T, subject *Model, message *tgbotapi.Message) error {
	t.Helper()

	done := make(chan error, 1)

	go func() { done <- subject.UpdateOneTelegramChatHistory(message) }()

	return waitForResult(t, done, "the edit")
}

func TestUpdateOneTelegramChatHistoryHidesTheEarlierTextWhileComposing(t *testing.T) {
	openAI := &openaimock.MockClient{}
	composing := &Model{logger: model.logger, ent: model.ent, openAI: openAI, linkprev: model.linkprev, redis: model.redis}
	chatID := newEditTestChat(t)

	original := newEditTestMessage(chatID, 1, "secret before the edit")
	require.NoError(t, composing.SaveOneTelegramChatHistory(original))

	reply := newEditTestMessage(chatID, 2, "agreed")
	reply.ReplyToMessage = original
	require.NoError(t, composing.SaveOneTelegramChatHistory(reply))

	markHistoriesUpdatedAt(t, chatID, 1)

	// Texts of 300 runes or more are summarized before they are stored; the
	// window is read while that runs.
	longText := strings.Repeat("長", 300)

	var (
		during  RecapWindow
		readErr error
	)

	openAI.SummarizeOneChatHistoryStub = func(context.Context, string) (*goopenai.ChatCompletionResponse, error) {
		during, readErr = composing.FindRecapWindow(chatID, time.Hour)

		return completion("長文摘要"), nil
	}

	edited := *original
	edited.Text = longText
	edited.EditDate = original.Date + 10
	require.NoError(t, updateWithin(t, composing, &edited))
	require.NoError(t, readErr)

	require.Len(t, during.Histories, 2)
	assert.Equal(t, []string{longText, "agreed"}, historyTexts(during.Histories), "the earlier text is gone before the text is composed")
	assert.Equal(t, longText, during.Histories[1].RepliedToText)
	assert.Greater(t, during.Histories[0].UpdatedAt, int64(1))

	editedRow := storedHistory(t, chatID, 1)
	assert.Equal(t, "長文摘要", editedRow.Text)
	assert.GreaterOrEqual(t, editedRow.UpdatedAt, during.SnapshotAt, "a recap of the provisional text is not reused")
	assert.Equal(t, "長文摘要", storedHistory(t, chatID, 2).RepliedToText)
	assert.Equal(t, int64(1), storedHistory(t, chatID, 2).UpdatedAt)
}

func TestUpdateOneTelegramChatHistoryHandsTheProvisionalVersionToAQueuedJob(t *testing.T) {
	mediaModel, mock, _ := newMediaTestModel(t, func(openai.MediaDescriptionRequest) (string, error) { return "一隻橘貓", nil }, nil)
	chatID := newEditTestChat(t)

	// The job is queued with the first version; the enricher is not started.
	message := newMediaTestMessage(chatID, 1)
	message.Photo = []tgbotapi.PhotoSize{{FileID: "cat.jpg", FileUniqueID: uniqueMediaID(), Width: 800, Height: 600}}
	message.Caption = "秘密的第一版"
	require.NoError(t, mediaModel.SaveOneTelegramChatHistory(message))

	edited := *message
	edited.Caption = strings.Repeat("改", 300)
	edited.EditDate = message.Date + 10

	var (
		queuedVersion *tgbotapi.Message
		rowDuring     *ent.ChatHistories
		readErr       error
	)

	mock.SummarizeOneChatHistoryStub = func(context.Context, string) (*goopenai.ChatCompletionResponse, error) {
		mediaModel.media.mu.Lock()
		queuedVersion = mediaModel.media.latest[messageQueueKey(message)]
		mediaModel.media.mu.Unlock()

		rowDuring, readErr = model.ent.ChatHistories.Query().
			Where(chathistories.ChatID(chatID), chathistories.MessageID(1)).
			Only(context.Background())

		return completion("第二版摘要"), nil
	}

	require.NoError(t, updateWithin(t, mediaModel, &edited))
	require.NoError(t, readErr)

	assert.Same(t, &edited, queuedVersion, "the queued job describes the edited version from the provisional write on")
	assert.Equal(t, "[photo] "+strings.Repeat("改", 300), rowDuring.Text)
	assert.Equal(t, "[photo] 第二版摘要", storedHistoryText(t, chatID, 1))
}

func TestMayHaveBeenRecordedDoesNotDependOnMediaUnderstanding(t *testing.T) {
	mediaModel, _, _ := newMediaTestModel(t, func(openai.MediaDescriptionRequest) (string, error) { return "", nil }, nil)

	recordable := map[string]func(*tgbotapi.Message){
		"text":       func(m *tgbotapi.Message) { m.Text = "hi" },
		"caption":    func(m *tgbotapi.Message) { m.Caption = "hi" },
		"photo":      func(m *tgbotapi.Message) { m.Photo = []tgbotapi.PhotoSize{{FileID: "p", Width: 90, Height: 90}} },
		"video":      func(m *tgbotapi.Message) { m.Video = &tgbotapi.Video{FileID: "v"} },
		"animation":  func(m *tgbotapi.Message) { m.Animation = &tgbotapi.Animation{FileID: "a"} },
		"document":   func(m *tgbotapi.Message) { m.Document = &tgbotapi.Document{FileID: "d", FileName: "a.pdf"} },
		"audio":      func(m *tgbotapi.Message) { m.Audio = &tgbotapi.Audio{FileID: "a"} },
		"voice":      func(m *tgbotapi.Message) { m.Voice = &tgbotapi.Voice{FileID: "v"} },
		"sticker":    func(m *tgbotapi.Message) { m.Sticker = &tgbotapi.Sticker{FileID: "s", Emoji: "😂"} },
		"video note": func(m *tgbotapi.Message) { m.VideoNote = &tgbotapi.VideoNote{FileID: "n"} },
	}
	unrecordable := map[string]func(*tgbotapi.Message){
		"live location": func(m *tgbotapi.Message) { m.Location = &tgbotapi.Location{Latitude: 25.03, Longitude: 121.56} },
		"venue":         func(m *tgbotapi.Message) { m.Venue = &tgbotapi.Venue{Title: "Taipei 101"} },
		"poll":          func(m *tgbotapi.Message) { m.Poll = &tgbotapi.Poll{Question: "lunch?"} },
	}

	for _, subject := range []*Model{model, mediaModel} {
		for name, build := range recordable {
			message := newEditTestMessage(-1, 1, "")
			build(message)
			assert.True(t, subject.mayHaveBeenRecorded(message), "%s, media understanding on: %v", name, subject.mediaEnabled())
		}

		for name, build := range unrecordable {
			message := newEditTestMessage(-1, 1, "")
			build(message)
			assert.False(t, subject.mayHaveBeenRecorded(message), "%s, media understanding on: %v", name, subject.mediaEnabled())
		}
	}
}

func TestUpdateOneTelegramChatHistoryIgnoresLiveLocationUpdates(t *testing.T) {
	quiet := &Model{logger: model.logger, ent: model.ent, openAI: &openaimock.MockClient{}, linkprev: model.linkprev, redis: model.redis}
	chatID := newEditTestChat(t)

	// A recorded message shares the ID, so a tombstone would show.
	require.NoError(t, quiet.SaveOneTelegramChatHistory(newEditTestMessage(chatID, 1, "kept")))
	markHistoriesUpdatedAt(t, chatID, 1)

	tick := newEditTestMessage(chatID, 1, "")
	tick.Location = &tgbotapi.Location{Latitude: 25.03, Longitude: 121.56, LivePeriod: 900}
	tick.EditDate = tick.Date + 30

	// Holding the write lock proves the update never waits for it.
	unlock := quiet.lockHistoryWrites()
	defer unlock()

	done := make(chan error, 1)
	go func() { done <- quiet.UpdateOneTelegramChatHistory(tick) }()

	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("a live location update waited for the history write lock")
	}

	row := storedHistory(t, chatID, 1)
	assert.Equal(t, "kept", row.Text)
	assert.Equal(t, int64(1), row.UpdatedAt)
}

func TestEditOfAQueuedMessageIsWrittenAtOnceButEnrichmentIsNotAnEdit(t *testing.T) {
	mediaModel, _, _ := newMediaTestModel(t, func(openai.MediaDescriptionRequest) (string, error) { return "一隻橘貓", nil }, nil)
	chatID := newEditTestChat(t)

	message := newMediaTestMessage(chatID, 1)
	message.Photo = []tgbotapi.PhotoSize{{FileID: "cat.jpg", FileUniqueID: uniqueMediaID(), Width: 800, Height: 600}}
	message.Caption = "第一版"
	require.NoError(t, mediaModel.SaveOneTelegramChatHistory(message))

	markHistoriesUpdatedAt(t, chatID, 1)

	edited := *message
	edited.Caption = "第二版"
	edited.EditDate = message.Date + 10
	require.NoError(t, mediaModel.UpdateOneTelegramChatHistory(&edited))

	row := storedHistory(t, chatID, 1)
	assert.Equal(t, "[photo] 第二版", row.Text)
	assert.Greater(t, row.UpdatedAt, int64(1))

	markHistoriesUpdatedAt(t, chatID, 1)

	mediaModel.media.start()
	t.Cleanup(func() { _ = mediaModel.media.stop(context.Background()) })

	require.Eventually(t, func() bool {
		return storedHistoryText(t, chatID, 1) == "[photo: 一隻橘貓] 第二版"
	}, 10*time.Second, 50*time.Millisecond)
	assert.Equal(t, int64(1), storedHistory(t, chatID, 1).UpdatedAt, "media enrichment is not an edit")
}

func TestMediaEnrichmentNeverRewritesATombstone(t *testing.T) {
	mediaModel, mock, _ := newMediaTestModel(t, func(openai.MediaDescriptionRequest) (string, error) { return "一隻橘貓", nil }, nil)
	chatID := newEditTestChat(t)

	message := newMediaTestMessage(chatID, 1)
	message.Photo = []tgbotapi.PhotoSize{{FileID: "cat.jpg", FileUniqueID: uniqueMediaID(), Width: 800, Height: 600}}
	message.Caption = "removed soon"
	require.NoError(t, mediaModel.SaveOneTelegramChatHistory(message))
	require.NoError(t, mediaModel.TombstoneTelegramChatHistories(chatID, []int64{1}))

	mediaModel.media.start()
	t.Cleanup(func() { _ = mediaModel.media.stop(context.Background()) })

	require.Eventually(t, func() bool {
		mediaModel.media.mu.Lock()
		defer mediaModel.media.mu.Unlock()

		return len(mediaModel.media.latest) == 0
	}, 10*time.Second, 50*time.Millisecond)

	// The job drops its key and writes while holding writeMu, so reading under
	// it sees the write.
	mediaModel.media.writeMu.Lock()
	text := storedHistoryText(t, chatID, 1)
	mediaModel.media.writeMu.Unlock()

	assert.Positive(t, mock.DescribeMediaCallCount(), "the job ran")
	assert.Empty(t, text)
}

// storeHistories records the window messages, each written when it was sent.
func (f *reuseTestFixture) storeHistories() {
	f.t.Helper()

	creates := lo.Map(f.histories, func(history *ent.ChatHistories, _ int) *ent.ChatHistoriesCreate {
		return f.model.ent.ChatHistories.Create().
			SetChatID(history.ChatID).
			SetChatType(history.ChatType).
			SetMessageID(history.MessageID).
			SetUserID(42).
			SetFullName(history.FullName).
			SetText(history.Text).
			SetChattedAt(history.ChattedAt).
			SetCreatedAt(history.ChattedAt).
			SetUpdatedAt(history.ChattedAt)
	})
	require.NoError(f.t, f.model.ent.ChatHistories.CreateBulk(creates...).Exec(context.Background()))
	cleanupMediaChat(f.t, f.chatID)
}

// reloadHistories reads the window back the way a manual recap does.
func (f *reuseTestFixture) reloadHistories() {
	f.t.Helper()

	window, err := f.model.FindRecapWindow(f.chatID, time.Hour)
	require.NoError(f.t, err)

	f.setWindow(window)
}

func (f *reuseTestFixture) edit(messageID int, text string) {
	f.t.Helper()

	require.NoError(f.t, f.model.UpdateOneTelegramChatHistory(newEditTestMessage(f.chatID, messageID, text)))
}

func writtenAt(at time.Time) func(*ent.LogChatHistoriesRecapCreate) {
	return func(create *ent.LogChatHistoriesRecapCreate) { create.SetCreatedAt(at.UnixMilli()) }
}

func TestSummarizeChatHistoriesReusingRecapsSkipsRecapsOfEditedMessages(t *testing.T) {
	f := newReuseTestFixture(t)
	f.storeHistories()

	// Messages 101-115 were sent from 15 to 1 minutes ago.
	now := time.Now()
	f.saveRecap(101, 105, "## 舊話題A\n\n- 秘密A [1]("+f.link(103)+")", writtenAt(now.Add(-10*time.Minute)))
	f.saveRecap(111, 113, "## 舊話題C\n\n- 秘密C [1]("+f.link(112)+")", writtenAt(now.Add(-30*time.Second)))
	untouched := f.saveRecap(106, 110, "## 舊話題B\n\n- 結論B [1]("+f.link(107)+")", writtenAt(now.Add(-5*time.Minute)))

	f.edit(103, "rewritten")
	require.NoError(t, f.model.TombstoneTelegramChatHistories(f.chatID, []int64{112}))
	f.reloadHistories()
	require.Len(t, f.histories, 14)

	candidates, err := f.model.findReusableRecapCandidates(f.chatID, f.histories, i18n.DefaultUILanguage)
	require.NoError(t, err)
	assert.Equal(t, []string{untouched.ID.String()}, lo.Map(candidates, func(candidate *ent.LogChatHistoriesRecap, _ int) string {
		return candidate.ID.String()
	}))

	f.openAI.SummarizeChatHistoriesStub = func(_ context.Context, prompt string, _ string) (*goopenai.ChatCompletionResponse, error) {
		for _, text := range []string{"Zeta sent: rewritten", "message 101", "message 105", "message 111", "message 113", "message 115"} {
			assert.Contains(t, prompt, text)
		}

		for _, text := range []string{"message 103", "message 112", "message 107"} {
			assert.NotContains(t, prompt, text)
		}

		return completion("## 新話題\n\n- 新結論"), nil
	}
	f.openAI.MergeChatHistoriesRecapsStub = func(_ context.Context, parts []string, _ string) (*goopenai.ChatCompletionResponse, error) {
		joined := strings.Join(parts, "\n")
		assert.Contains(t, joined, "結論B")
		assert.NotContains(t, joined, "秘密")

		return completion("## 合併\n\n- 結論B {{tg-ref:1}}\n- 新結論"), nil
	}

	result := f.summarize()

	assert.Equal(t, 1, f.openAI.SummarizeChatHistoriesCallCount())
	assert.Equal(t, 1, f.openAI.MergeChatHistoriesRecapsCallCount())
	require.NotNil(t, result.Reuse)
	assert.Equal(t, 1, result.Reuse.ReusedRecaps)
	assert.Equal(t, 9, result.Reuse.SummarizedMessages)
}

func candidateIDs(t *testing.T, f *reuseTestFixture) []string {
	t.Helper()

	candidates, err := f.model.findReusableRecapCandidates(f.chatID, f.histories, i18n.DefaultUILanguage)
	require.NoError(t, err)

	return lo.Map(candidates, func(candidate *ent.LogChatHistoriesRecap, _ int) string { return candidate.ID.String() })
}

func TestFindReusableRecapCandidatesKeepsRecapsWrittenAfterAnEdit(t *testing.T) {
	f := newReuseTestFixture(t)
	f.storeHistories()

	f.edit(103, "rewritten")
	editedAt := time.UnixMilli(storedHistory(t, f.chatID, 103).UpdatedAt)

	f.saveRecap(101, 105, "## 編輯前", writtenAt(editedAt.Add(-time.Millisecond)))
	// A recap read in the millisecond of the edit may not have seen it.
	f.saveRecap(101, 105, "## 同一毫秒", writtenAt(editedAt))
	after := f.saveRecap(101, 105, "## 編輯後", writtenAt(editedAt.Add(time.Millisecond)))

	f.reloadHistories()

	assert.Equal(t, []string{after.ID.String()}, candidateIDs(t, f))
}

func TestRecapOfMessagesEditedWhileItIsGeneratedIsNotReused(t *testing.T) {
	f := newReuseTestFixture(t)
	f.storeHistories()
	f.reloadHistories()

	// The histories were read before the edit, so the recap carries the
	// earlier text of message 103.
	f.openAI.SummarizeChatHistoriesStub = func(_ context.Context, prompt string, _ string) (*goopenai.ChatCompletionResponse, error) {
		assert.Contains(t, prompt, "message 103")
		f.edit(103, "rewritten")

		return completion("## 話題\n\n- 結論 {{tg-ref:3}}"), nil
	}

	logID, _, _, err := f.model.SummarizeRecapWindow(f.chatID, telegram.ChatTypeSuperGroup, f.window(), i18n.DefaultUILanguage)
	require.NoError(t, err)

	saved := f.savedRecap(logID)
	assert.Equal(t, f.snapshotAt, saved.CreatedAt, "a recap is stamped with the time its window was read")
	assert.LessOrEqual(t, saved.CreatedAt, storedHistory(t, f.chatID, 103).UpdatedAt)

	f.reloadHistories()
	assert.Empty(t, candidateIDs(t, f))
}

func TestRecapAfterAFailedMergeIsStampedWithTheReadTime(t *testing.T) {
	f := newReuseTestFixture(t)
	f.storeHistories()
	f.reloadHistories()

	earlier := f.saveRecap(101, 110, "## 舊話題\n\n- 舊結論", nil)

	f.openAI.SummarizeChatHistoriesReturns(completion("## 話題\n\n- 結論"), nil)

	// The edit lands during the first merge attempt; the retry delay then
	// passes before the fallback summarizes every message.
	f.openAI.MergeChatHistoriesRecapsStub = func(context.Context, []string, string) (*goopenai.ChatCompletionResponse, error) {
		if f.openAI.MergeChatHistoriesRecapsCallCount() == 1 {
			f.edit(112, "rewritten")
		}

		return nil, errors.New("gateway timeout")
	}

	result := f.summarize()
	require.Nil(t, result.Reuse)
	require.Equal(t, recapMergeAttempts, f.openAI.MergeChatHistoriesRecapsCallCount())

	saved := f.savedRecap(result.LogID)
	assert.Equal(t, f.snapshotAt, saved.CreatedAt)
	assert.LessOrEqual(t, saved.CreatedAt, storedHistory(t, f.chatID, 112).UpdatedAt)

	// The earlier recap does not cover message 112, so it stays reusable.
	f.reloadHistories()
	assert.Equal(t, []string{earlier.ID.String()}, candidateIDs(t, f))
}
