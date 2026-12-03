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
// Failure policy: checking fails open. A call has a time budget
// (DefaultBudget). A FLOOD_WAIT is waited out only if it ends within the
// budget. When the session is not connected, a request fails or the budget
// runs out, RemoveDeleted returns the histories it got together with the
// error, and callers log the error and write the recap anyway. A deleted
// message may then reach that recap; blocking or failing recaps whenever
// MTProto is unavailable would be worse. Only messageEmpty counts as deleted,
// so a confusing answer never tombstones a message that still exists.
//
// The service is off unless TELEGRAM_API_ID, TELEGRAM_API_HASH and the bot
// token are set; RemoveDeleted then returns its input unchanged. It never
// blocks or fails bot startup: the session runs in its own goroutine and
// reconnects with a backoff. It never logs message text, the bot token, the
// API hash, access hashes or session data.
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

// DefaultBudget is how long one RemoveDeleted call may take in total,
// waiting for the session and FLOOD_WAITs included.
const DefaultBudget = 30 * time.Second

// ErrNotConnected means the MTProto session is not connected, so nothing
// could be checked.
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
	RemoveDeleted(ctx context.Context, chatID int64, chatType telegram.ChatType, histories []*ent.ChatHistories) ([]*ent.ChatHistories, error)
}

// Tombstoner clears the stored content of deleted messages of one chat.
// *chathistories.Model implements it.
type Tombstoner interface {
	TombstoneTelegramChatHistories(chatID int64, messageIDs []int64) error
}

var (
	_ Verifier   = (*Service)(nil)
	_ Verifier   = Nop
	_ Tombstoner = (*chathistories.Model)(nil)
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
	logger     *logger.Logger
	tombstoner Tombstoner
	store      *redisStore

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

func newService(config configs.SectionTelegram, logger *logger.Logger, redisClient rueidis.Client, tombstoner Tombstoner) *Service {
	s := &Service{
		logger:             logger,
		tombstoner:         tombstoner,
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

	ids := checkableMessageIDs(chatID, histories)
	if len(ids) == 0 {
		return histories, nil
	}

	ctx, cancel := context.WithTimeout(ctx, s.budget)
	defer cancel()

	rpc, err := s.connection(ctx)
	if err != nil {
		return histories, err
	}

	return s.removeDeleted(ctx, rpc, chatID, chatType, histories, ids)
}

// removeDeleted checks ids with rpc, then tombstones and leaves out what
// Telegram reports deleted.
func (s *Service) removeDeleted(
	ctx context.Context,
	rpc rpcClient,
	chatID int64,
	chatType telegram.ChatType,
	histories []*ent.ChatHistories,
	ids []int,
) ([]*ent.ChatHistories, error) {
	c := &checker{rpc: rpc, hashes: s.store, logger: s.logger, sleep: s.sleep}

	var deleted []int

	var err error

	switch chatType {
	case telegram.ChatTypeSuperGroup:
		deleted, err = c.supergroupDeleted(ctx, chatID, ids)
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
		return history == nil || history.ChatID != chatID || !isDeleted[history.MessageID]
	})

	s.logger.Info("leaving messages deleted on telegram out of a recap",
		zap.Int64("chat_id", chatID),
		zap.String("chat_type", string(chatType)),
		zap.Int("checked_messages", len(ids)),
		zap.Int64s("deleted_message_ids", deletedIDs),
	)

	err = s.tombstoner.TombstoneTelegramChatHistories(chatID, deletedIDs)
	if err != nil {
		return kept, fmt.Errorf("tombstone deleted messages of chat %d: %w", chatID, err)
	}

	return kept, nil
}

// checkableMessageIDs lists the distinct message IDs of chatID among
// histories, in ascending order, leaving out IDs no Telegram message can have.
func checkableMessageIDs(chatID int64, histories []*ent.ChatHistories) []int {
	ids := make([]int, 0, len(histories))

	for _, history := range histories {
		if history == nil || history.ChatID != chatID {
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
