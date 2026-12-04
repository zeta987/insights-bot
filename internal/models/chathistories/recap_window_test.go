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
	require.NoError(t, f.model.storeEditedHistory(f.chatID, 103, "rewritten", "rewritten"))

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

	logID, _, _, err := f.model.SummarizeRecapWindow(f.chatID, telegram.ChatTypeSuperGroup, window)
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

	logID, _, _, err := f.model.SummarizeRecapWindow(f.chatID, telegram.ChatTypeSuperGroup, f.window())
	require.NoError(t, err)

	f.reloadHistories()
	assert.Equal(t, []string{logID.String()}, candidateIDs(t, f))
}

var errTombstoneUnavailable = errors.New("tombstoning is unavailable")

// fakeVerifier reports deleted as deleted on Telegram, the way
// messageverify.Service does.
type fakeVerifier struct {
	deleted []int64
	// tombstoner tombstones the deleted messages; nil makes tombstoning fail.
	tombstoner *Model
	// missTombstones reports tombstoning done without touching any row.
	missTombstones bool
	// checkErr makes checking fail.
	checkErr error
	// whileChecking runs after the deleted messages were tombstoned.
	whileChecking func()
	calls         int
}

func (v *fakeVerifier) RemoveDeleted(_ context.Context, chatID int64, _ telegram.ChatType, histories []*ent.ChatHistories) ([]*ent.ChatHistories, error) {
	v.calls++

	if v.checkErr != nil {
		return histories, v.checkErr
	}

	kept := lo.Reject(histories, func(history *ent.ChatHistories, _ int) bool { return lo.Contains(v.deleted, history.MessageID) })
	if v.tombstoner == nil {
		return kept, errTombstoneUnavailable
	}

	if !v.missTombstones {
		if err := v.tombstoner.TombstoneTelegramChatHistories(chatID, v.deleted); err != nil {
			return kept, err
		}
	}

	if v.whileChecking != nil {
		v.whileChecking()
	}

	return kept, nil
}

func windowMessageIDsOf(window RecapWindow) []int64 {
	return lo.Map(window.Histories, func(history *ent.ChatHistories, _ int) int64 { return history.MessageID })
}

func TestVerifyRecapWindowReadsTheWindowAgainAfterTombstoning(t *testing.T) {
	f := newReuseTestFixture(t)
	f.storeHistories()
	f.reloadHistories()

	first := f.window()
	verifier := &fakeVerifier{
		deleted:    []int64{103, 110},
		tombstoner: f.model,
		// A message sent meanwhile is read with the window, unchecked.
		whileChecking: func() {
			require.NoError(t, f.model.SaveOneTelegramChatHistory(newEditTestMessage(f.chatID, 116, "message 116")))

			// Writes stamped in the millisecond of a snapshot count as later.
			for time.Now().UnixMilli() <= storedHistory(t, f.chatID, 116).UpdatedAt {
				time.Sleep(time.Millisecond)
			}
		},
	}

	verified := f.model.VerifyRecapWindow(context.Background(), verifier, f.chatID, telegram.ChatTypeSuperGroup, time.Hour, first)

	assert.Equal(t, 1, verifier.calls)
	assert.Equal(t, append(lo.Without(lo.RangeFrom[int64](101, 15), 103, 110), 116), windowMessageIDsOf(verified))
	assert.Greater(t, verified.SnapshotAt, storedHistory(t, f.chatID, 103).UpdatedAt, "the snapshot follows the tombstones")

	f.openAI.SummarizeChatHistoriesReturns(completion("## 話題\n\n- 結論 {{tg-ref:1}}"), nil)

	logID, _, _, err := f.model.SummarizeRecapWindow(f.chatID, telegram.ChatTypeSuperGroup, verified)
	require.NoError(t, err)

	f.reloadHistories()
	assert.Equal(t, []string{logID.String()}, candidateIDs(t, f), "a recap of the verified window can be reused")
}

func TestVerifyRecapWindowKeepsTheSnapshotWhenTombstoningFails(t *testing.T) {
	f := newReuseTestFixture(t)
	f.storeHistories()
	f.reloadHistories()

	first := f.window()
	verifier := &fakeVerifier{deleted: []int64{103}}

	verified := f.model.VerifyRecapWindow(context.Background(), verifier, f.chatID, telegram.ChatTypeSuperGroup, time.Hour, first)

	assert.Equal(t, lo.Without(lo.RangeFrom[int64](101, 15), 103), windowMessageIDsOf(verified), "a second read would bring the deleted message back")
	assert.Equal(t, first.SnapshotAt, verified.SnapshotAt)
	assert.Equal(t, "message 103", storedHistory(t, f.chatID, 103).Text)
}

func TestVerifyRecapWindowLeavesOutDeletedMessagesTheTombstonesMissed(t *testing.T) {
	f := newReuseTestFixture(t)
	f.storeHistories()
	f.reloadHistories()

	verifier := &fakeVerifier{deleted: []int64{103}, tombstoner: f.model, missTombstones: true}

	verified := f.model.VerifyRecapWindow(context.Background(), verifier, f.chatID, telegram.ChatTypeSuperGroup, time.Hour, f.window())

	assert.Equal(t, lo.Without(lo.RangeFrom[int64](101, 15), 103), windowMessageIDsOf(verified))
	assert.GreaterOrEqual(t, verified.SnapshotAt, f.snapshotAt, "the window was read again")
}

func TestVerifyRecapWindowKeepsTheWindowWhenCheckingFails(t *testing.T) {
	f := newReuseTestFixture(t)
	f.storeHistories()
	f.reloadHistories()

	first := f.window()
	verifier := &fakeVerifier{deleted: []int64{103}, tombstoner: f.model, checkErr: errors.New("FLOOD_WAIT beyond the budget")}

	verified := f.model.VerifyRecapWindow(context.Background(), verifier, f.chatID, telegram.ChatTypeSuperGroup, time.Hour, first)

	assert.Equal(t, first, verified)
	assert.Equal(t, "message 103", storedHistory(t, f.chatID, 103).Text)
}

func TestVerifyRecapWindowCanEmptyTheWindow(t *testing.T) {
	f := newReuseTestFixture(t)
	f.storeHistories()
	f.reloadHistories()

	verifier := &fakeVerifier{deleted: lo.RangeFrom[int64](101, 15), tombstoner: f.model}

	verified := f.model.VerifyRecapWindow(context.Background(), verifier, f.chatID, telegram.ChatTypeSuperGroup, time.Hour, f.window())

	assert.Empty(t, verified.Histories)
}

func TestVerifyRecapWindowWithoutAVerifierOrMessages(t *testing.T) {
	f := newReuseTestFixture(t)
	verifier := &fakeVerifier{deleted: []int64{103}, tombstoner: f.model}

	assert.Equal(t, f.window(), f.model.VerifyRecapWindow(context.Background(), nil, f.chatID, telegram.ChatTypeSuperGroup, time.Hour, f.window()))

	empty := RecapWindow{SnapshotAt: f.snapshotAt}
	assert.Equal(t, empty, f.model.VerifyRecapWindow(context.Background(), verifier, f.chatID, telegram.ChatTypeSuperGroup, time.Hour, empty))
	assert.Zero(t, verifier.calls)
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
