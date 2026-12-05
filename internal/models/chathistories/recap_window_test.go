package chathistories

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nekomeowww/insights-bot/ent"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
)

func historyTexts(histories []*ent.ChatHistories) []string {
	return lo.Map(histories, func(history *ent.ChatHistories, _ int) string { return history.Text })
}

// waitForResult returns what arrives on results, failing the test after a
// while.
func waitForResult[T any](t *testing.T, results <-chan T, what string) T {
	t.Helper()

	select {
	case result := <-results:
		return result
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)

		var zero T

		return zero
	}
}

// requireBlocked fails the test when something arrives on results soon: the
// sender is expected to wait for the history write lock.
func requireBlocked[T any](t *testing.T, results <-chan T, what string) {
	t.Helper()

	select {
	case <-results:
		t.Fatalf("%s did not wait for the history write lock", what)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestRecapWindowWaitsForAnEditInProgress(t *testing.T) {
	f := newReuseTestFixture(t)
	f.storeHistories()

	// An earlier recap carries the text message 103 had before the edit.
	f.saveRecap(101, 105, "## 舊話題\n\n- 秘密A [1]("+f.link(103)+")", writtenAt(time.Now().Add(-10*time.Minute)))

	// The edit stamps and commits while it holds the write lock, however long
	// that takes; the window read waits for it.
	unlock := f.model.lockHistoryWrites()

	windows := make(chan RecapWindow, 1)

	go func() {
		window, err := f.model.FindRecapWindow(f.chatID, time.Hour)
		assert.NoError(t, err)

		windows <- window
	}()

	requireBlocked(t, windows, "the window read")
	held, err := f.model.storeEditedHistory(f.chatID, 103, 0, "rewritten", "rewritten")
	require.NoError(t, err)
	require.True(t, held)

	editedAt := storedHistory(t, f.chatID, 103).UpdatedAt

	unlock()

	window := waitForResult(t, windows, "the window read")
	assert.GreaterOrEqual(t, window.SnapshotAt, editedAt)
	assert.Contains(t, historyTexts(window.Histories), "rewritten")
	assert.NotContains(t, historyTexts(window.Histories), "message 103")

	f.setWindow(window)
	assert.Empty(t, candidateIDs(t, f), "the recap of the earlier text is not reused")
}

func TestEditDuringAWindowReadIsStampedAfterItsSnapshot(t *testing.T) {
	f := newReuseTestFixture(t)
	f.storeHistories()

	// The read holds the write lock, as a slow query would.
	unlock := f.model.lockHistoryWrites()

	window, err := f.model.findRecapWindowLocked(f.chatID, time.Hour)
	require.NoError(t, err)
	require.Contains(t, historyTexts(window.Histories), "message 103")

	edits := make(chan error, 1)

	go func() { edits <- f.model.UpdateOneTelegramChatHistory(newEditTestMessage(f.chatID, 103, "rewritten")) }()

	requireBlocked(t, edits, "the edit")
	unlock()
	require.NoError(t, waitForResult(t, edits, "the edit"))

	assert.GreaterOrEqual(t, storedHistory(t, f.chatID, 103).UpdatedAt, window.SnapshotAt)

	f.openAI.SummarizeChatHistoriesReturns(completion("## 話題\n\n- 結論 {{tg-ref:3}}"), nil)

	logID, _, _, err := f.model.SummarizeRecapWindow(f.chatID, telegram.ChatTypeSuperGroup, window, i18n.DefaultUILanguage)
	require.NoError(t, err)
	assert.Equal(t, window.SnapshotAt, f.savedRecap(logID).CreatedAt)

	f.reloadHistories()
	assert.Empty(t, candidateIDs(t, f), "the recap of the earlier text is not reused")
}

func TestRecapOfMessagesStoredJustBeforeTheReadIsReusable(t *testing.T) {
	f := newReuseTestFixture(t)

	// Messages recorded the usual way carry the default updated_at, the time
	// they were stored.
	for _, history := range f.histories {
		require.NoError(t, f.model.SaveOneTelegramChatHistory(newEditTestMessage(f.chatID, int(history.MessageID), history.Text)))
	}

	cleanupMediaChat(t, f.chatID)

	storedAt := lo.Max(lo.Map(lo.RangeFrom(101, 15), func(id int, _ int) int64 { return storedHistory(t, f.chatID, id).UpdatedAt }))
	for time.Now().UnixMilli() <= storedAt {
		time.Sleep(time.Millisecond)
	}

	f.reloadHistories()
	require.Len(t, f.histories, 15)
	assert.Less(t, f.snapshotAt-storedAt, time.Second.Milliseconds(), "the messages were stored less than a second before the read")

	f.openAI.SummarizeChatHistoriesReturns(completion("## 話題\n\n- 結論 {{tg-ref:1}}"), nil)

	logID, _, _, err := f.model.SummarizeRecapWindow(f.chatID, telegram.ChatTypeSuperGroup, f.window(), i18n.DefaultUILanguage)
	require.NoError(t, err)

	f.reloadHistories()
	assert.Equal(t, []string{logID.String()}, candidateIDs(t, f))
}

// fakeVerifier reports deleted as deleted on Telegram, the way
// messageverify.Service does: it leaves them out and changes nothing stored.
type fakeVerifier struct {
	deleted []int64
	// checkErr makes checking fail.
	checkErr error
	calls    int
}

func (v *fakeVerifier) RemoveDeleted(_ context.Context, _ int64, _ telegram.ChatType, histories []*ent.ChatHistories) ([]*ent.ChatHistories, error) {
	v.calls++

	if v.checkErr != nil {
		return histories, v.checkErr
	}

	return lo.Reject(histories, func(history *ent.ChatHistories, _ int) bool { return lo.Contains(v.deleted, history.MessageID) }), nil
}

func windowMessageIDsOf(window RecapWindow) []int64 {
	return lo.Map(window.Histories, func(history *ent.ChatHistories, _ int) int64 { return history.MessageID })
}

func TestVerifyRecapWindowLeavesOutDeletedMessagesWithoutChangingThem(t *testing.T) {
	f := newReuseTestFixture(t)
	f.storeHistories()
	f.reloadHistories()

	first := f.window()
	stored := storedHistory(t, f.chatID, 103)
	verifier := &fakeVerifier{deleted: []int64{110, 103}}

	verified := f.model.VerifyRecapWindow(context.Background(), verifier, f.chatID, telegram.ChatTypeSuperGroup, first)

	assert.Equal(t, 1, verifier.calls)
	assert.Equal(t, lo.Without(lo.RangeFrom[int64](101, 15), 103, 110), windowMessageIDsOf(verified))
	assert.Equal(t, []int64{103, 110}, verified.DroppedMessageIDs)
	assert.Equal(t, first.SnapshotAt, verified.SnapshotAt, "the snapshot stays the time of the read")

	// The rows are left as they are, so the next window checks them again.
	after := storedHistory(t, f.chatID, 103)
	assert.Equal(t, stored.Text, after.Text)
	assert.Equal(t, stored.UpdatedAt, after.UpdatedAt)
	assert.Equal(t, lo.RangeFrom[int64](101, 15), windowMessageIDs(t, f.chatID))
}

func TestDroppedMessageIDsMatchesRowsNotMessageIDs(t *testing.T) {
	row := func(messageID int64) *ent.ChatHistories { return &ent.ChatHistories{MessageID: messageID} }

	// Message 3 has two rows, as edits and media rewrites may keep. Row
	// carried5 was carried over from a basic group and shares its ID with
	// message 5 of the supergroup, which was left out.
	first3, second3, carried5, sent5, kept6 := row(3), row(3), row(5), row(5), row(6)
	histories := []*ent.ChatHistories{first3, second3, carried5, sent5, kept6, nil}

	assert.Equal(t, []int64{3, 5}, droppedMessageIDs(histories, []*ent.ChatHistories{carried5, kept6}))
	assert.Empty(t, droppedMessageIDs(histories, histories))
}

func TestVerifyRecapWindowKeepsTheWindowWhenCheckingFails(t *testing.T) {
	f := newReuseTestFixture(t)
	f.storeHistories()
	f.reloadHistories()

	first := f.window()
	verifier := &fakeVerifier{deleted: []int64{103}, checkErr: errors.New("FLOOD_WAIT beyond the budget")}

	verified := f.model.VerifyRecapWindow(context.Background(), verifier, f.chatID, telegram.ChatTypeSuperGroup, first)

	assert.Equal(t, first, verified)
	assert.Nil(t, verified.DroppedMessageIDs)
	assert.Equal(t, "message 103", storedHistory(t, f.chatID, 103).Text)
}

func TestVerifyRecapWindowCanEmptyTheWindow(t *testing.T) {
	f := newReuseTestFixture(t)

	verifier := &fakeVerifier{deleted: lo.RangeFrom[int64](101, 15)}

	verified := f.model.VerifyRecapWindow(context.Background(), verifier, f.chatID, telegram.ChatTypeSuperGroup, f.window())

	assert.Empty(t, verified.Histories)
	assert.Equal(t, lo.RangeFrom[int64](101, 15), verified.DroppedMessageIDs)
}

func TestVerifyRecapWindowWithoutAVerifierOrMessages(t *testing.T) {
	f := newReuseTestFixture(t)
	verifier := &fakeVerifier{deleted: []int64{103}}

	assert.Equal(t, f.window(), f.model.VerifyRecapWindow(context.Background(), nil, f.chatID, telegram.ChatTypeSuperGroup, f.window()))

	empty := RecapWindow{SnapshotAt: f.snapshotAt}
	assert.Equal(t, empty, f.model.VerifyRecapWindow(context.Background(), verifier, f.chatID, telegram.ChatTypeSuperGroup, empty))
	assert.Zero(t, verifier.calls)

	// Nothing deleted leaves the window as it was read.
	nothingDeleted := &fakeVerifier{deleted: []int64{999}}
	assert.Equal(t, f.window(), f.model.VerifyRecapWindow(context.Background(), nothingDeleted, f.chatID, telegram.ChatTypeSuperGroup, f.window()))
	assert.Equal(t, 1, nothingDeleted.calls)
}

func TestMessageStoredDuringAWindowReadIsStampedAfterItsSnapshot(t *testing.T) {
	chatID := newEditTestChat(t)
	require.NoError(t, model.SaveOneTelegramChatHistory(newEditTestMessage(chatID, 1, "first")))

	unlock := model.lockHistoryWrites()

	window, err := model.findRecapWindowLocked(chatID, time.Hour)
	require.NoError(t, err)

	saves := make(chan error, 1)

	go func() { saves <- model.SaveOneTelegramChatHistory(newEditTestMessage(chatID, 2, "second")) }()

	requireBlocked(t, saves, "the insert")
	unlock()
	require.NoError(t, waitForResult(t, saves, "the insert"))

	assert.Equal(t, []string{"first"}, historyTexts(window.Histories))
	assert.GreaterOrEqual(t, storedHistory(t, chatID, 2).UpdatedAt, window.SnapshotAt)
}
