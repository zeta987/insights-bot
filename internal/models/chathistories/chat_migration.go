package chathistories

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/redis/rueidis"

	"github.com/nekomeowww/insights-bot/ent"
	"github.com/nekomeowww/insights-bot/pkg/types/redis"
)

// When a basic group is upgraded to a supergroup, its recorded messages move
// with it: MigrateChatHistoriesOfChatFromChatIDToChatID gives them the chat
// ID and type of the supergroup but keeps their message IDs. Those IDs number
// messages in the common message box of the bot account, while the
// supergroup numbers its messages from 1 again, so there the same ID names
// another message or none at all. A migration marker lets readers tell these
// carried-over rows apart: they were sent at or before the migration.

// chatMigrationTTL is how long a migration marker is kept. Recaps look back a
// day at most, so carried-over rows have left every recap window long before
// the marker expires.
const chatMigrationTTL = 30 * 24 * time.Hour

// ChatMigration records that a supergroup was upgraded from a basic group.
type ChatMigration struct {
	// FromChatID is the chat ID of the basic group.
	FromChatID int64 `json:"from_chat_id"`
	// MigratedAt is when the supergroup took over, in Unix milliseconds of
	// the Telegram clock that chatted_at uses too.
	MigratedAt int64 `json:"migrated_at_ms"`
}

// CarriedOver reports whether history is a row carried over from the basic
// group rather than a message sent in the supergroup. A message sent in the
// supergroup within the second of the migration counts as carried over too,
// as Telegram dates messages to the second.
func (m ChatMigration) CarriedOver(history *ent.ChatHistories) bool {
	return history != nil && history.ChattedAt <= m.MigratedAt
}

// RecordChatMigration keeps a marker that toChatID was upgraded from
// fromChatID at migratedAt, for chatMigrationTTL. Record it before moving the
// messages, so no reader meets carried-over rows without it. Recording the
// same migration again only refreshes the marker. Without Redis it does
// nothing, as nothing could read the marker either.
func (m *Model) RecordChatMigration(ctx context.Context, fromChatID, toChatID int64, migratedAt time.Time) error {
	if m.redis == nil {
		return nil
	}

	data, err := json.Marshal(ChatMigration{FromChatID: fromChatID, MigratedAt: migratedAt.UnixMilli()})
	if err != nil {
		return err
	}

	err = m.redis.Do(ctx, m.redis.B().Set().
		Key(redis.ChatMigration1.Format(toChatID)).
		Value(string(data)).
		Ex(chatMigrationTTL).
		Build()).Error()
	if err != nil {
		return fmt.Errorf("record the migration of chat %d to chat %d: %w", fromChatID, toChatID, err)
	}

	return nil
}

// FindChatMigration returns the migration marker of a supergroup, or nil
// when it has none or Redis is not available. A marker that cannot be read
// is an error, never a missing marker.
func (m *Model) FindChatMigration(ctx context.Context, chatID int64) (*ChatMigration, error) {
	if m.redis == nil {
		return nil, nil
	}

	value, err := m.redis.Do(ctx, m.redis.B().Get().Key(redis.ChatMigration1.Format(chatID)).Build()).ToString()
	if rueidis.IsRedisNil(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the migration marker of chat %d: %w", chatID, err)
	}

	var migration ChatMigration

	err = json.Unmarshal([]byte(value), &migration)
	if err != nil {
		return nil, fmt.Errorf("decode the migration marker of chat %d: %w", chatID, err)
	}

	return &migration, nil
}
