package messageverify

import (
	"context"
	"errors"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/redis/rueidis"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/nekomeowww/insights-bot/ent"
	"github.com/nekomeowww/insights-bot/internal/configs"
	"github.com/nekomeowww/insights-bot/internal/datastore"
	"github.com/nekomeowww/insights-bot/internal/models/chathistories"
	"github.com/nekomeowww/insights-bot/pkg/logger"
)

var testRedis rueidis.Client

func TestMain(m *testing.M) {
	config := configs.NewTestConfig()()
	config.Redis.Password = os.Getenv(configs.EnvRedisPassword)

	redis, err := datastore.NewRedis()(datastore.NewRedisParams{Configs: config})
	if err != nil {
		panic(err)
	}

	testRedis = redis.Client

	os.Exit(m.Run())
}

// newTestLogger returns a logger whose zap entries can be inspected.
func newTestLogger() (*logger.Logger, *observer.ObservedLogs) {
	core, logs := observer.New(zapcore.DebugLevel)
	logrusLogger := logrus.New()
	logrusLogger.SetOutput(io.Discard)

	return &logger.Logger{ZapLogger: zap.New(core), LogrusLogger: logrusLogger}, logs
}

// testBotIDs keeps the Redis keys of tests apart.
var testBotIDs atomic.Int64

func newTestBotID(t *testing.T) int64 {
	t.Helper()

	botID := time.Now().UnixNano() + testBotIDs.Add(1)

	t.Cleanup(func() {
		require.NoError(t, newRedisStore(testRedis, botID).wipe(context.Background()))
	})

	return botID
}

type tombstoneCall struct {
	chatID int64
	// migratedAt is the migration time of a tombstone that leaves rows
	// carried over from a basic group alone, or 0.
	migratedAt int64
	messageIDs []int64
}

// fakeTombstoner is the Histories of the tests.
type fakeTombstoner struct {
	mu    sync.Mutex
	calls []tombstoneCall
	err   error

	migrations   map[int64]chathistories.ChatMigration
	migrationErr error
}

func (f *fakeTombstoner) TombstoneTelegramChatHistories(chatID int64, messageIDs []int64) error {
	return f.record(tombstoneCall{chatID: chatID, messageIDs: messageIDs})
}

func (f *fakeTombstoner) TombstoneMigratedChatHistories(chatID int64, migration chathistories.ChatMigration, messageIDs []int64) error {
	return f.record(tombstoneCall{chatID: chatID, migratedAt: migration.MigratedAt, messageIDs: messageIDs})
}

func (f *fakeTombstoner) FindChatMigration(_ context.Context, chatID int64) (*chathistories.ChatMigration, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.migrationErr != nil {
		return nil, f.migrationErr
	}

	migration, ok := f.migrations[chatID]
	if !ok {
		return nil, nil
	}

	return &migration, nil
}

func (f *fakeTombstoner) record(call tombstoneCall) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, call)

	return f.err
}

func (f *fakeTombstoner) recorded() []tombstoneCall {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]tombstoneCall(nil), f.calls...)
}

// secretText is the text of every message the fake returns and every stored
// history, so tests can check it never reaches the logs.
const secretText = "secret message text"

// fakeRPC answers like Telegram for one supergroup or basic group.
type fakeRPC struct {
	mu sync.Mutex

	channelID  int64
	accessHash int64
	// forbidden makes channels.getChannels answer with channelForbidden.
	forbidden bool
	// chatID is the MTProto ID of the basic group.
	chatID int64

	deleted map[int]bool
	missing map[int]bool
	// foreign makes present messages belong to another chat.
	foreign bool

	// getChannelsErrs and getMessagesErrs are returned, in order, before the
	// calls answer; a nil entry answers normally.
	getChannelsErrs []error
	getMessagesErrs []error
	// block makes getMessages wait until ctx is done.
	block bool

	getChannelsCalls int
	batches          [][]int
	usedHashes       []int64
}

func (f *fakeRPC) ChannelsGetChannels(_ context.Context, ids []tg.InputChannelClass) (tg.MessagesChatsClass, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.getChannelsCalls++

	if err := popErr(&f.getChannelsErrs); err != nil {
		return nil, err
	}

	if len(ids) != 1 {
		return nil, tgerr.New(400, "INPUT_REQUEST_INVALID")
	}

	input, ok := ids[0].(*tg.InputChannel)
	if !ok || input.ChannelID != f.channelID || input.AccessHash != 0 {
		return nil, tgerr.New(400, "CHANNEL_INVALID")
	}

	if f.forbidden {
		return &tg.MessagesChats{Chats: []tg.ChatClass{&tg.ChannelForbidden{ID: f.channelID}}}, nil
	}

	channel := &tg.Channel{ID: f.channelID, Title: "test"}
	channel.SetAccessHash(f.accessHash)

	return &tg.MessagesChats{Chats: []tg.ChatClass{&tg.Chat{ID: 1}, channel}}, nil
}

func (f *fakeRPC) ChannelsGetMessages(ctx context.Context, request *tg.ChannelsGetMessagesRequest) (tg.MessagesMessagesClass, error) {
	ids, err := f.getMessages(ctx, request.ID)
	if err != nil {
		return nil, err
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	input, ok := request.Channel.(*tg.InputChannel)
	if !ok || input.ChannelID != f.channelID {
		return nil, tgerr.New(400, "CHANNEL_INVALID")
	}

	f.usedHashes = append(f.usedHashes, input.AccessHash)

	if input.AccessHash != f.accessHash {
		return nil, tgerr.New(400, "CHANNEL_INVALID")
	}

	peer := tg.PeerClass(&tg.PeerChannel{ChannelID: f.channelID})
	if f.foreign {
		peer = &tg.PeerChannel{ChannelID: f.channelID + 1}
	}

	return &tg.MessagesChannelMessages{Messages: f.messages(ids, peer)}, nil
}

func (f *fakeRPC) MessagesGetMessages(ctx context.Context, inputIDs []tg.InputMessageClass) (tg.MessagesMessagesClass, error) {
	ids, err := f.getMessages(ctx, inputIDs)
	if err != nil {
		return nil, err
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	peer := tg.PeerClass(&tg.PeerChat{ChatID: f.chatID})
	if f.foreign {
		peer = &tg.PeerChat{ChatID: f.chatID + 1}
	}

	return &tg.MessagesMessages{Messages: f.messages(ids, peer)}, nil
}

// getMessages records a batch and returns its IDs, or the injected error.
func (f *fakeRPC) getMessages(ctx context.Context, inputIDs []tg.InputMessageClass) ([]int, error) {
	ids := make([]int, 0, len(inputIDs))

	for _, inputID := range inputIDs {
		messageID, ok := inputID.(*tg.InputMessageID)
		if !ok {
			return nil, tgerr.New(400, "MESSAGE_IDS_EMPTY")
		}

		ids = append(ids, messageID.ID)
	}

	f.mu.Lock()

	f.batches = append(f.batches, ids)
	err := popErr(&f.getMessagesErrs)
	block := f.block

	f.mu.Unlock()

	if block {
		<-ctx.Done()

		return nil, ctx.Err()
	}

	if len(ids) > batchSize {
		return nil, tgerr.New(400, "LIMIT_INVALID")
	}

	return ids, err
}

func (f *fakeRPC) messages(ids []int, peer tg.PeerClass) []tg.MessageClass {
	messages := make([]tg.MessageClass, 0, len(ids))

	for _, id := range ids {
		switch {
		case f.missing[id]:
		case f.deleted[id]:
			messages = append(messages, &tg.MessageEmpty{ID: id})
		default:
			messages = append(messages, &tg.Message{ID: id, PeerID: peer, Message: secretText})
		}
	}

	return messages
}

func (f *fakeRPC) recordedBatches() [][]int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([][]int(nil), f.batches...)
}

func popErr(errs *[]error) error {
	if len(*errs) == 0 {
		return nil
	}

	err := (*errs)[0]
	*errs = (*errs)[1:]

	return err
}

var errTestRPC = errors.New("rpc failed")

// testSupergroupChatID is the Bot API chat ID of the fake supergroup.
const (
	testChannelID         = 1234567890
	testSupergroupChatID  = -1_000_000_000_000 - testChannelID
	testBasicGroupID      = 4242
	testBasicGroupChatID  = -testBasicGroupID
	testAccessHash        = int64(-7_123_456_789_012_345_678)
	testAPIHash           = "0123456789abcdef-api-hash"
	testBotTokenSecret    = "AAE-secret-token-part"
	testFloodWaitDuration = 3 * time.Second
)

func newHistories(chatID int64, messageIDs ...int64) []*ent.ChatHistories {
	return newHistoriesSentAt(chatID, 0, messageIDs...)
}

// newHistoriesSentAt returns histories of messages sent at chattedAt, in Unix
// milliseconds.
func newHistoriesSentAt(chatID, chattedAt int64, messageIDs ...int64) []*ent.ChatHistories {
	histories := make([]*ent.ChatHistories, 0, len(messageIDs))
	for _, messageID := range messageIDs {
		histories = append(histories, &ent.ChatHistories{ChatID: chatID, MessageID: messageID, ChattedAt: chattedAt, Text: secretText})
	}

	return histories
}

func messageIDsOf(histories []*ent.ChatHistories) []int64 {
	ids := make([]int64, 0, len(histories))
	for _, history := range histories {
		ids = append(ids, history.MessageID)
	}

	return ids
}
