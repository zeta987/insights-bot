package chathistories

import (
	"context"
	"time"

	"github.com/samber/lo"
	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/ent"
	"github.com/nekomeowww/insights-bot/ent/chathistories"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
)

// TombstoneBasicGroupChatHistories clears the stored content of messages
// removed from basic groups, the way TombstoneTelegramChatHistories does for
// one chat. MTProto names these messages by ID alone: a bot account numbers
// the messages of all its basic groups and private chats in one sequence, so
// an ID names one message among the rows of basic groups. Rows of supergroups,
// channels and private chats are never touched. Messages that were never
// recorded are skipped.
func (m *Model) TombstoneBasicGroupChatHistories(messageIDs []int64) error {
	messageIDs = lo.Uniq(messageIDs)
	if len(messageIDs) == 0 {
		return nil
	}

	unlock := m.lockHistoryWrites()
	defer unlock()

	basicGroups := chathistories.ChatType(string(telegram.ChatTypeGroup))

	var tombstoned, replies int

	err := m.withHistoriesTx(context.Background(), func(tx *ent.Tx) error {
		var err error

		tombstoned, err = tx.ChatHistories.
			Update().
			Where(
				basicGroups,
				chathistories.MessageIDIn(messageIDs...),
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
				basicGroups,
				chathistories.RepliedToMessageIDIn(messageIDs...),
				chathistories.RepliedToTextNEQ(""),
			).
			SetRepliedToText("").
			Save(context.Background())

		return err
	})
	if err != nil {
		return err
	}

	m.logger.Debug("tombstoned basic group chat histories",
		zap.Int64s("message_ids", messageIDs),
		zap.Int("tombstoned_rows", tombstoned),
		zap.Int("cleared_replies", replies),
	)

	return nil
}
