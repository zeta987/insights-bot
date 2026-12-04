package chathistories

import (
	"context"
	"errors"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/samber/lo"
	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/ent"
	"github.com/nekomeowww/insights-bot/ent/chathistories"
	"github.com/nekomeowww/insights-bot/ent/predicate"
)

// A tombstone is a stored message whose content was cleared because the
// message was edited until nothing recordable was left, or its edit could
// not be recorded. The row keeps its message ID and gets a fresh updated_at,
// so recaps written before can tell the message changed, while recap windows
// skip it: only tombstones have empty text. Tombstones are final; no later
// edit or media rewrite puts text back into one. Messages Telegram reports
// deleted are not tombstoned, as that report cannot be trusted for good;
// VerifyRecapWindow leaves them out of each recap instead.

// lockHistoryWrites serializes inserts, edits, tombstones and media rewrites
// of stored messages with the reads of recap windows, and returns the unlock
// function. Writes that stamp updated_at do so and commit while holding it.
func (m *Model) lockHistoryWrites() func() {
	if m.media != nil {
		m.media.writeMu.Lock()

		return m.media.writeMu.Unlock
	}

	m.historyWriteMu.Lock()

	return m.historyWriteMu.Unlock
}

// sentSince keeps rows sent after since, in Unix milliseconds, or every row
// when since is 0. An upgraded supergroup keeps the rows carried over from
// its basic group, whose message IDs can name another message of the
// supergroup; writes for a message of the supergroup skip them with the
// migration time as since.
func sentSince(since int64) predicate.ChatHistories {
	if since <= 0 {
		return func(*sql.Selector) {}
	}

	return chathistories.ChattedAtGT(since)
}

// TombstoneTelegramChatHistories clears the stored content of messages of a
// chat: their text, the copy of the message they replied to, and the copy
// replies to them keep. Messages that were never recorded are skipped.
func (m *Model) TombstoneTelegramChatHistories(chatID int64, messageIDs []int64) error {
	return m.tombstoneHistories(chatID, messageIDs, 0)
}

// tombstoneHistories is TombstoneTelegramChatHistories for rows sent after
// since; see sentSince.
func (m *Model) tombstoneHistories(chatID int64, messageIDs []int64, since int64) error {
	messageIDs = lo.Uniq(messageIDs)
	if len(messageIDs) == 0 {
		return nil
	}

	unlock := m.lockHistoryWrites()
	defer unlock()

	var tombstoned, replies int

	err := m.withHistoriesTx(context.Background(), func(tx *ent.Tx) error {
		var err error

		tombstoned, err = tx.ChatHistories.
			Update().
			Where(
				chathistories.ChatID(chatID),
				chathistories.MessageIDIn(messageIDs...),
				sentSince(since),
			).
			SetText("").
			SetRepliedToText("").
			SetUpdatedAt(time.Now().UnixMilli()).
			Save(context.Background())
		if err != nil {
			return err
		}

		// replied_to_text is not part of any recap prompt, so replies are not
		// marked edited.
		replies, err = tx.ChatHistories.
			Update().
			Where(
				chathistories.ChatID(chatID),
				chathistories.RepliedToMessageIDIn(messageIDs...),
				chathistories.RepliedToTextNEQ(""),
				sentSince(since),
			).
			SetRepliedToText("").
			Save(context.Background())

		return err
	})
	if err != nil {
		return err
	}

	m.logger.Debug("tombstoned chat histories",
		zap.Int64("chat_id", chatID),
		zap.Int64s("message_ids", messageIDs),
		zap.Int("tombstoned_rows", tombstoned),
		zap.Int("cleared_replies", replies),
	)

	return nil
}

// storeEditedHistory writes an edit of a message: every row of the message
// is marked edited, rows that are not tombstones get text, and replies get
// replyText as their copy of the message unless the message is a tombstone.
// Only rows sent after since are written; see sentSince. It reports whether
// anything of the message is stored: a row of it, or a recorded reply that
// keeps a copy of it. Callers hold lockHistoryWrites.
func (m *Model) storeEditedHistory(chatID, messageID, since int64, text, replyText string) (bool, error) {
	ctx := context.Background()

	var held bool

	err := m.withHistoriesTx(ctx, func(tx *ent.Tx) error {
		now := time.Now().UnixMilli()

		// Tombstones are marked edited too, which only matters for recaps
		// that a late edit would otherwise leave untouched.
		rows, err := tx.ChatHistories.
			Update().
			Where(
				chathistories.ChatID(chatID),
				chathistories.MessageID(messageID),
				sentSince(since),
			).
			SetUpdatedAt(now).
			Save(ctx)
		if err != nil {
			return err
		}

		_, err = tx.ChatHistories.
			Update().
			Where(
				chathistories.ChatID(chatID),
				chathistories.MessageID(messageID),
				chathistories.TextNEQ(""),
				sentSince(since),
			).
			SetText(text).
			Save(ctx)
		if err != nil {
			return err
		}

		// A message that was never recorded still refreshes the copies its
		// replies keep; a tombstone leaves them cleared.
		_, err = tx.ChatHistories.
			Update().
			Where(
				chathistories.ChatID(chatID),
				chathistories.RepliedToMessageID(messageID),
				chathistories.TextNEQ(""),
				chathistories.RepliedToTextNEQ(replyText),
				repliedMessageNotTombstoned(),
				sentSince(since),
			).
			SetRepliedToText(replyText).
			Save(ctx)
		if err != nil {
			return err
		}

		if rows > 0 {
			held = true

			return nil
		}

		held, err = tx.ChatHistories.
			Query().
			Where(
				chathistories.ChatID(chatID),
				chathistories.RepliedToMessageID(messageID),
				chathistories.TextNEQ(""),
				sentSince(since),
			).
			Exist(ctx)

		return err
	})

	return held, err
}

// repliedMessageNotTombstoned keeps rows whose replied-to message is not a
// tombstone. A replied-to message that was never recorded passes.
func repliedMessageNotTombstoned() predicate.ChatHistories {
	return func(s *sql.Selector) {
		builder := sql.Dialect(s.Dialect())
		replied := builder.Table(chathistories.Table).As("replied")

		s.Where(sql.NotExists(
			builder.Select(replied.C(chathistories.FieldID)).
				From(replied).
				Where(sql.And(
					sql.ColumnsEQ(replied.C(chathistories.FieldChatID), s.C(chathistories.FieldChatID)),
					sql.ColumnsEQ(replied.C(chathistories.FieldMessageID), s.C(chathistories.FieldRepliedToMessageID)),
					sql.EQ(replied.C(chathistories.FieldText), ""),
				)),
		))
	}
}

func (m *Model) withHistoriesTx(ctx context.Context, fn func(tx *ent.Tx) error) error {
	tx, err := m.ent.Tx(ctx)
	if err != nil {
		return err
	}

	err = fn(tx)
	if err != nil {
		if rollbackErr := tx.Rollback(); rollbackErr != nil {
			return errors.Join(err, rollbackErr)
		}

		return err
	}

	return tx.Commit()
}
