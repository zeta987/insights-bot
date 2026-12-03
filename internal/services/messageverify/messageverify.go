// Package messageverify finds recorded group messages that were deleted on
// Telegram, right before a recap is written from them, and tombstones them.
//
// The Bot API sends no update when a message is deleted in a group. MTProto
// can tell: a bot logs in to MTProto with its bot token and asks for the
// messages by ID. Telegram answers with messageEmpty for a deleted message.
// The service keeps one MTProto session for that, next to the Bot API webhook.
//
// The session never receives updates. Telegram does not promise to deliver
// every update to a bot with more than one session, so a second session that
// listened could take updates away from the webhook. telegram.Options with
// NoUpdates wraps every request of the session in invokeWithoutUpdates, the
// connection setup and the login included, so Telegram never subscribes it.
// The session only asks questions.
//
// Supergroups are checked with channels.getMessages. That needs the full
// access hash of the supergroup, which channels.getChannels returns to a bot
// that is a member when asked with a zero hash; the hash is cached in Redis
// and resolved again on CHANNEL_INVALID. Basic groups are checked with
// messages.getMessages on the common message box of the bot account, which
// numbers the messages of all its basic groups and private chats in one
// sequence; this path was not tested live. The bot's own messages also come
// back as messageEmpty, but they never reach chat_histories, as the Bot API
// does not deliver a bot's own messages to it.
//
// A messageEmpty usually names no chat, and Telegram answers the same way for
// an ID the bot account does not own at all. Tombstones therefore stay in the
// chat that was checked, for basic groups too: a stored row of another chat
// with the same message ID is never touched.
//
// A supergroup upgraded from a basic group takes over the recorded messages
// of the basic group, which keep their basic group message IDs; in the
// supergroup those IDs name other messages or none. The chat migration
// handler leaves a marker (chathistories.ChatMigration) for 30 days, longer
// than any recap window. With it, rows sent up to the upgrade are kept as
// they are, neither checked nor tombstoned, so a deletion of a message sent
// before the upgrade goes unnoticed. Without it, an answer that is empty
// throughout is trusted only up to the highest message ID Telegram ever
// showed present in the supergroup; see checker.supergroupDeleted.
//
// Failure policy: checking fails open. A call has a time budget
// (DefaultBudget), and a FLOOD_WAIT is waited out only if it ends within it.
// When checking fails, RemoveDeleted returns the histories it got together
// with the error, and callers log the error and write the recap anyway. A
// deleted message may then reach that recap; blocking or failing recaps
// whenever MTProto is unavailable would be worse. Only messageEmpty counts as
// deleted, so a confusing answer never tombstones a message that still
// exists.
//
// How soon a call fails depends on the state of the session. While the run
// loop holds no connection (before the first one, after a failed login, or
// while it waits to reconnect), a call fails at once with ErrNotConnected,
// except shortly after startup, when it waits for the first connection
// (initialConnectWait). Once logged in, gotd (v0.115.0) reconnects by itself
// inside client.Run after an ordinary network drop, and the session stays
// published meanwhile: a request then waits for the new connection and may
// use the whole budget before it fails with context.DeadlineExceeded. A
// request in flight when the connection dies fails with a dead connection
// error instead, such as "engine forcibly closed", which wraps a
// context.Canceled of gotd's own, or pool.ErrConnDead. A connection that
// silently stops answering is only noticed by gotd's ping, about once a
// minute, and until then every call waits out its budget. Callers should
// therefore expect a failing call to take up to its budget, give it a
// shorter deadline through ctx when they cannot wait that long, and not
// expect ErrNotConnected to be the only error of an unavailable session.
//
// The service is off unless TELEGRAM_API_ID, TELEGRAM_API_HASH and the bot
// token are set; RemoveDeleted then returns its input unchanged. It never
// blocks or fails bot startup: the session runs in its own goroutine and
// reconnects with a backoff. When a request finds the stored session
// unusable (a 401 such as AUTH_KEY_UNREGISTERED or SESSION_REVOKED, or
// AUTH_KEY_DUPLICATED), that call fails open, the connection ends, the
// session is forgotten and the next connection logs in again after the
// backoff. It never logs message text, the bot token, the API hash, access
// hashes or session data.
package messageverify

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redis/rueidis"
	"github.com/samber/lo"
	"go.uber.org/fx"
	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/ent"
	"github.com/nekomeowww/insights-bot/internal/configs"
	"github.com/nekomeowww/insights-bot/internal/datastore"
	"github.com/nekomeowww/insights-bot/internal/models/chathistories"
	"github.com/nekomeowww/insights-bot/pkg/logger"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
)

// DefaultBudget is how long one RemoveDeleted call may take in total:
// waiting for the first connection after startup, for gotd to reconnect
// after a network drop, and for FLOOD_WAITs included. A failing call can use
// all of it; a deadline of the caller's ctx shortens it.
const DefaultBudget = 30 * time.Second

// ErrNotConnected means the run loop held no MTProto connection, so nothing
// could be checked. It is not the only error of an unavailable session: while
// gotd reconnects a connection it holds, a call ends with
// context.DeadlineExceeded or a dead connection error instead.
var ErrNotConnected = errors.New("the mtproto session is not connected")

// Verifier removes recorded messages that were deleted on Telegram.
type Verifier interface {
	// RemoveDeleted returns the histories whose messages still exist on
	// Telegram, in their order, and tombstones the stored rows of the deleted
	// ones, so recaps stored before stop being reused.
	//
	// Only supergroups and basic groups are checked; histories of other
	// chats, and histories of another chat than chatID, are returned as they
	// are. The returned slice is always safe to write a recap from, also when
	// the error is not nil: when checking fails it is the input unchanged,
	// and when only the tombstoning fails the deleted messages are already
	// left out. Callers log the error and go on.
	//
	// A call may block until DefaultBudget or the deadline of ctx, whichever
	// comes first, also when it then fails; see the package documentation.
	RemoveDeleted(ctx context.Context, chatID int64, chatType telegram.ChatType, histories []*ent.ChatHistories) ([]*ent.ChatHistories, error)
}

// Histories is what the verifier needs of the stored messages.
// *chathistories.Model implements it.
type Histories interface {
	// TombstoneTelegramChatHistories clears the stored content of deleted
	// messages of one chat.
	TombstoneTelegramChatHistories(chatID int64, messageIDs []int64) error
	// TombstoneMigratedChatHistories does the same for a supergroup that was
	// upgraded from a basic group, leaving rows carried over from it alone.
	TombstoneMigratedChatHistories(chatID int64, migration chathistories.ChatMigration, messageIDs []int64) error
	// FindChatMigration returns the migration marker of a supergroup, or nil
	// when it has none.
	FindChatMigration(ctx context.Context, chatID int64) (*chathistories.ChatMigration, error)
}

var (
	_ Verifier  = (*Service)(nil)
	_ Verifier  = Nop
	_ Histories = (*chathistories.Model)(nil)
)

// Nop is a Verifier that keeps every message.
var Nop Verifier = nopVerifier{}

type nopVerifier struct{}

func (nopVerifier) RemoveDeleted(_ context.Context, _ int64, _ telegram.ChatType, histories []*ent.ChatHistories) ([]*ent.ChatHistories, error) {
	return histories, nil
}

type NewServiceParams struct {
	fx.In

	Config        *configs.Config
	Logger        *logger.Logger
	Redis         *datastore.Redis
	ChatHistories *chathistories.Model
}

// Service is the Verifier backed by an MTProto session of the bot account.
type Service struct {
	logger    *logger.Logger
	histories Histories
	store     *redisStore

	enabled  bool
	apiID    int
	apiHash  string
	botToken string
	botID    int64

	budget time.Duration
	// sleep waits out a FLOOD_WAIT; tests replace it.
	sleep func(ctx context.Context, d time.Duration) error

	// connect runs one connection until it ends; tests replace it.
	connect            func(ctx context.Context) error
	minReconnectDelay  time.Duration
	initialConnectWait time.Duration

	mu         sync.RWMutex
	rpc        rpcClient
	settled    chan struct{}
	settleOnce sync.Once
	cancel     context.CancelFunc
	done       chan struct{}
}

// NewModules provides the Service and the Verifier it implements.
func NewModules() fx.Option {
	return fx.Options(
		fx.Provide(NewService()),
		fx.Provide(func(service *Service) Verifier { return service }),
	)
}

func NewService() func(NewServiceParams) (*Service, error) {
	return func(params NewServiceParams) (*Service, error) {
		var redisClient rueidis.Client
		if params.Redis != nil {
			redisClient = params.Redis.Client
		}

		return newService(params.Config.Telegram, params.Logger, redisClient, params.ChatHistories), nil
	}
}

func newService(config configs.SectionTelegram, logger *logger.Logger, redisClient rueidis.Client, histories Histories) *Service {
	s := &Service{
		logger:             logger,
		histories:          histories,
		apiID:              config.APIID,
		apiHash:            config.APIHash,
		botToken:           config.BotToken,
		budget:             DefaultBudget,
		sleep:              sleepContext,
		minReconnectDelay:  minReconnectDelay,
		initialConnectWait: initialConnectWait,
	}
	s.connect = s.connectOnce

	switch {
	case config.APIID == 0 || config.APIHash == "":
		logger.Info("checking for deleted messages over MTProto is off: set TELEGRAM_API_ID and TELEGRAM_API_HASH to leave messages deleted in groups out of recaps")
	case config.BotToken == "":
		logger.Info("checking for deleted messages over MTProto is off: TELEGRAM_BOT_TOKEN is empty")
	case redisClient == nil:
		logger.Info("checking for deleted messages over MTProto is off: Redis is not available to keep the session")
	default:
		botID, ok := botIDFromToken(config.BotToken)
		if !ok {
			logger.Warn("checking for deleted messages over MTProto is off: the bot token does not start with a bot ID")

			break
		}

		s.botID = botID
		s.store = newRedisStore(redisClient, botID)
		s.enabled = true
	}

	return s
}

// botIDFromToken reads the bot ID a bot token starts with, as in
// "123456:ABC...".
func botIDFromToken(token string) (int64, bool) {
	rawID, _, found := strings.Cut(token, ":")
	if !found {
		return 0, false
	}

	botID, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || botID <= 0 {
		return 0, false
	}

	return botID, true
}

// RemoveDeleted implements Verifier.
func (s *Service) RemoveDeleted(ctx context.Context, chatID int64, chatType telegram.ChatType, histories []*ent.ChatHistories) ([]*ent.ChatHistories, error) {
	if !s.enabled || len(histories) == 0 {
		return histories, nil
	}
	if chatType != telegram.ChatTypeSuperGroup && chatType != telegram.ChatTypeGroup {
		return histories, nil
	}

	if len(checkableMessageIDs(chatID, histories, nil)) == 0 {
		return histories, nil
	}

	ctx, cancel := context.WithTimeout(ctx, s.budget)
	defer cancel()

	// Rows carried over from a basic group keep basic group message IDs,
	// which name other messages in the supergroup or none at all, so they are
	// never checked. Without the marker that tells them apart nothing is.
	var migration *chathistories.ChatMigration

	if chatType == telegram.ChatTypeSuperGroup {
		var err error

		migration, err = s.histories.FindChatMigration(ctx, chatID)
		if err != nil {
			return histories, fmt.Errorf("find whether chat %d was upgraded from a basic group: %w", chatID, err)
		}
	}

	ids := checkableMessageIDs(chatID, histories, migration)
	if len(ids) == 0 {
		return histories, nil
	}

	rpc, err := s.connection(ctx)
	if err != nil {
		return histories, err
	}

	return s.removeDeleted(ctx, rpc, chatID, chatType, histories, ids, migration)
}

// removeDeleted checks ids with rpc, then tombstones and leaves out what
// Telegram reports deleted. migration is the marker of a supergroup upgraded
// from a basic group, or nil.
func (s *Service) removeDeleted(
	ctx context.Context,
	rpc rpcClient,
	chatID int64,
	chatType telegram.ChatType,
	histories []*ent.ChatHistories,
	ids []int,
	migration *chathistories.ChatMigration,
) ([]*ent.ChatHistories, error) {
	c := &checker{rpc: rpc, channels: s.store, logger: s.logger, sleep: s.sleep}

	var deleted []int

	var err error

	switch chatType {
	case telegram.ChatTypeSuperGroup:
		// With a marker every checked ID was sent in the supergroup, so an
		// answer that is empty throughout needs no extra care.
		deleted, err = c.supergroupDeleted(ctx, chatID, ids, migration == nil)
	case telegram.ChatTypeGroup:
		deleted, err = c.basicGroupDeleted(ctx, chatID, ids)
	case telegram.ChatTypePrivate, telegram.ChatTypeChannel:
		return histories, nil
	default:
		return histories, nil
	}

	if err != nil {
		return histories, fmt.Errorf("check for deleted messages of chat %d: %w", chatID, err)
	}

	if len(deleted) == 0 {
		return histories, nil
	}

	deletedIDs := lo.Map(deleted, func(id int, _ int) int64 { return int64(id) })
	slices.Sort(deletedIDs)

	isDeleted := lo.SliceToMap(deletedIDs, func(id int64) (int64, bool) { return id, true })
	kept := lo.Filter(histories, func(history *ent.ChatHistories, _ int) bool {
		return !checked(history, chatID, migration) || !isDeleted[history.MessageID]
	})

	s.logger.Info("leaving messages deleted on telegram out of a recap",
		zap.Int64("chat_id", chatID),
		zap.String("chat_type", string(chatType)),
		zap.Bool("upgraded_from_basic_group", migration != nil),
		zap.Int("checked_messages", len(ids)),
		zap.Int64s("deleted_message_ids", deletedIDs),
	)

	if migration != nil {
		err = s.histories.TombstoneMigratedChatHistories(chatID, *migration, deletedIDs)
	} else {
		err = s.histories.TombstoneTelegramChatHistories(chatID, deletedIDs)
	}

	if err != nil {
		return kept, fmt.Errorf("tombstone deleted messages of chat %d: %w", chatID, err)
	}

	return kept, nil
}

// checked reports whether RemoveDeleted asks Telegram about history: a
// message of chatID that was not carried over from a basic group.
func checked(history *ent.ChatHistories, chatID int64, migration *chathistories.ChatMigration) bool {
	if history == nil || history.ChatID != chatID {
		return false
	}

	return migration == nil || !migration.CarriedOver(history)
}

// checkableMessageIDs lists the distinct message IDs of the histories that
// are checked, in ascending order, leaving out IDs no Telegram message can
// have.
func checkableMessageIDs(chatID int64, histories []*ent.ChatHistories, migration *chathistories.ChatMigration) []int {
	ids := make([]int, 0, len(histories))

	for _, history := range histories {
		if !checked(history, chatID, migration) {
			continue
		}

		id, ok := checkableMessageID(history.MessageID)
		if ok {
			ids = append(ids, id)
		}
	}

	slices.Sort(ids)

	return slices.Compact(ids)
}
