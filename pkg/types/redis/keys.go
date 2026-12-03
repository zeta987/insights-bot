package redis

import "fmt"

// Key key.
type Key string

// Format format.
func (k Key) Format(params ...interface{}) string {
	return fmt.Sprintf(string(k), params...)
}

// Timecapsule keys.

const (
	// TimeCapsuleAutoRecapSortedSetKey is the key for auto recap used timecapsule queue.
	TimeCapsuleAutoRecapSortedSetKey Key = "time_capsule/auto_recap_capsules" //  SortedSet
)

// Recap keys.

const (
	// RecapReplayFromPrivateMessageControl1 is the key for recapturing the replayed message from private messages.
	// params: enabled for user id
	RecapReplayFromPrivateMessageControl1 Key = "recap/replay_from_private_message/%d"

	// MediaDescription1 caches what the media model said about one file or custom emoji in one chat.
	// params: chat id, media kind and Telegram unique id, such as -100123/photo/AgAD...
	MediaDescription1 Key = "media/description/%s"

	// RecapReplayFromPrivateMessageBatch1 is the key for recapturing the replayed message from private messages.
	// params: enabled for user id
	RecapReplayFromPrivateMessageBatch1 Key = "recap/replay_from_private_message/%d/batch"

	// RecapPrivateSubscriptionStartCommandContext1 is the key for storing the recap private subscription start command context.
	// params: hash key
	RecapPrivateSubscriptionStartCommandContext1 Key = "recap/private_subscription/start_command_context/%s"

	// RecapSubscribeRecapStartCommandContext1 is the key for storing the recap subscribe recap start command context.
	// params: hash key
	RecapSubscribeRecapStartCommandContext1 Key = "recap/subscribe_recap/start_command_context/%s"
)

// Chat migration keys.

const (
	// ChatMigration1 is the key for the marker of a supergroup that was upgraded from a basic group, a JSON object of from_chat_id and migrated_at_ms.
	// params: supergroup chat id
	ChatMigration1 Key = "chat_migration/%d"
)

// Common keys.

const (
	// SessionRecapReplayFromPrivateMessage0 is the key for cancelling the recap replayed message from private messages.
	SessionRecapReplayFromPrivateMessage0 Key = "session/cancellable/recap_replay_from_private_message"

	// SessionDeleteLaterMessagesForActor1 is the key for deleting later messages for actor.
	// params: actor id
	SessionDeleteLaterMessagesForActor1 Key = "session/delete_later_messages_for_actor/%d" // List
)

// CallbackQueryData keys.
const (
	// CallbackQueryData2 is the key for storing callback query data.
	// params: handler route, action hash
	CallbackQueryData2 Key = "callback_query/button_data/%s/%s"
)

// MTProto keys. The session holds the auth key of the bot account; treat it
// like the bot token. Access hashes are secrets of the bot account too.

const (
	// MTProtoBotSession1 is the key for the MTProto session of the bot account.
	// params: bot id
	MTProtoBotSession1 Key = "mtproto/bot/%d/session"

	// MTProtoBotChannelAccessHashes1 is the key for the access hash of every supergroup the bot account checked messages in.
	// params: bot id
	MTProtoBotChannelAccessHashes1 Key = "mtproto/bot/%d/channel_access_hashes" // Hash

	// MTProtoBotChannelTopMessageIDs1 is the key for the highest message ID the bot account saw present in every supergroup it checked messages in, scored by that ID.
	// params: bot id
	MTProtoBotChannelTopMessageIDs1 Key = "mtproto/bot/%d/channel_top_message_ids" // SortedSet
)

// Rate limits.

const (
	// CommandRateLimitLock2 is the key for command rate limit lock.
	// params: command, platform, chat id
	CommandRateLimitLock2 Key = "rate_limit/manual_recap/command:%s/group/%s/%s"
)
