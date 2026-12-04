package messageverify

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gotd/td/exchange"
	"github.com/gotd/td/session"
	"github.com/gotd/td/tgerr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/internal/configs"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
)

func TestClientOptionsNeverReceiveUpdates(t *testing.T) {
	store := newRedisStore(testRedis, 42)
	options := clientOptions(store, zap.NewNop())

	assert.True(t, options.NoUpdates, "the session must never subscribe to updates")
	assert.Nil(t, options.UpdateHandler)
	assert.Same(t, store, options.SessionStorage)
}

// newEnabledTestService returns an enabled service whose connections run
// connect instead of talking to Telegram.
func newEnabledTestService(t *testing.T, connect func(service *Service, ctx context.Context) error) *Service {
	t.Helper()

	testLogger, _ := newTestLogger()
	botID := newTestBotID(t)

	service := newService(configs.SectionTelegram{
		APIID:    1,
		APIHash:  testAPIHash,
		BotToken: strconv.FormatInt(botID, 10) + ":" + testBotTokenSecret,
	}, testLogger, testRedis, &fakeMigrations{})
	require.True(t, service.enabled)

	service.connect = func(ctx context.Context) error { return connect(service, ctx) }
	service.minReconnectDelay = time.Millisecond

	t.Cleanup(func() { _ = service.stop(context.Background()) })

	return service
}

// stayConnected publishes rpc and keeps it published until ctx is done, as a
// healthy connection does.
func stayConnected(rpc rpcClient) func(service *Service, ctx context.Context) error {
	return func(service *Service, ctx context.Context) error {
		service.publish(rpc)
		defer service.publish(nil)

		<-ctx.Done()

		return nil
	}
}

func TestServiceStartsInTheBackgroundAndStops(t *testing.T) {
	connected := make(chan struct{})
	service := newEnabledTestService(t, func(service *Service, ctx context.Context) error {
		close(connected)

		return stayConnected(newSupergroupRPC())(service, ctx)
	})

	require.NoError(t, service.start(context.Background()))

	select {
	case <-connected:
	case <-time.After(5 * time.Second):
		t.Fatal("the session never connected")
	}

	stopped := time.Now()

	require.NoError(t, service.stop(context.Background()))
	assert.Less(t, time.Since(stopped), stopTimeout)

	select {
	case <-service.done:
	default:
		t.Fatal("the session goroutine is still running")
	}

	_, err := service.connection(context.Background())
	require.ErrorIs(t, err, ErrNotConnected, "a stopped session is not published")
}

func TestServiceReconnectsAfterFailuresAndPanics(t *testing.T) {
	var attempts atomic.Int32

	service := newEnabledTestService(t, func(*Service, context.Context) error {
		if attempts.Add(1) == 2 {
			panic("unexpected")
		}

		return errors.New("dial tcp: connection refused")
	})

	require.NoError(t, service.start(context.Background()))
	require.Eventually(t, func() bool { return attempts.Load() >= 4 }, 5*time.Second, time.Millisecond)
	require.NoError(t, service.stop(context.Background()))
}

func TestRemoveDeletedWaitsForTheFirstConnection(t *testing.T) {
	rpc := newSupergroupRPC(2)
	service := newEnabledTestService(t, func(service *Service, ctx context.Context) error {
		select {
		case <-time.After(50 * time.Millisecond):
		case <-ctx.Done():
			return nil
		}

		return stayConnected(rpc)(service, ctx)
	})

	require.NoError(t, service.start(context.Background()))

	kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, newHistories(testSupergroupChatID, 1, 2))
	require.NoError(t, err)
	assert.Equal(t, []int64{1}, messageIDsOf(kept))
}

// A recap can start before the app starts the service, as the auto recap
// test run does right after startup. It must wait for the first connection
// rather than go unchecked.
func TestRemoveDeletedBeforeStartWaitsForTheFirstConnection(t *testing.T) {
	service := newEnabledTestService(t, stayConnected(newSupergroupRPC(2)))

	type result struct {
		kept []int64
		err  error
	}

	results := make(chan result, 1)

	go func() {
		kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, newHistories(testSupergroupChatID, 1, 2))
		results <- result{kept: messageIDsOf(kept), err: err}
	}()

	select {
	case got := <-results:
		t.Fatalf("the call returned before the service started: %v, %v", got.kept, got.err)
	case <-time.After(100 * time.Millisecond):
	}

	require.NoError(t, service.start(context.Background()))

	select {
	case got := <-results:
		require.NoError(t, got.err)
		assert.Equal(t, []int64{1}, got.kept)
	case <-time.After(5 * time.Second):
		t.Fatal("the call never returned after the service started")
	}
}

func TestRemoveDeletedFailsOpenWhileDisconnected(t *testing.T) {
	histories := newHistories(testSupergroupChatID, 1, 2)

	t.Run("NeverStarted", func(t *testing.T) {
		service := newEnabledTestService(t, stayConnected(newSupergroupRPC(1)))
		service.budget = 50 * time.Millisecond

		kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, histories)
		require.ErrorIs(t, err, ErrNotConnected)
		require.ErrorIs(t, err, context.DeadlineExceeded, "a call before the start waits out its budget")
		assert.Equal(t, histories, kept)
	})

	t.Run("StoppedBeforeStarting", func(t *testing.T) {
		service := newEnabledTestService(t, stayConnected(newSupergroupRPC(1)))
		require.NoError(t, service.stop(context.Background()))

		startedAt := time.Now()

		kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, histories)
		require.ErrorIs(t, err, ErrNotConnected)
		assert.Equal(t, histories, kept)
		assert.Less(t, time.Since(startedAt), DefaultBudget/2, "a stopped service does not make calls wait")
	})

	t.Run("FirstConnectionFailed", func(t *testing.T) {
		failed := make(chan struct{})
		service := newEnabledTestService(t, func(*Service, context.Context) error {
			select {
			case <-failed:
			default:
				close(failed)
			}

			return errors.New("dial tcp: connection refused")
		})
		service.minReconnectDelay = time.Hour

		require.NoError(t, service.start(context.Background()))
		<-failed

		startedAt := time.Now()

		kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, histories)
		require.ErrorIs(t, err, ErrNotConnected)
		assert.Equal(t, histories, kept)
		assert.Less(t, time.Since(startedAt), 5*time.Second, "no wait once the first connection failed")
	})

	t.Run("FirstConnectionTakesTooLong", func(t *testing.T) {
		service := newEnabledTestService(t, func(_ *Service, ctx context.Context) error {
			<-ctx.Done()

			return nil
		})
		service.initialConnectWait = 50 * time.Millisecond

		require.NoError(t, service.start(context.Background()))

		startedAt := time.Now()

		kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, histories)
		require.ErrorIs(t, err, ErrNotConnected)
		assert.Equal(t, histories, kept)
		assert.Less(t, time.Since(startedAt), DefaultBudget/2, "the wait ends with initialConnectWait, not the budget")
	})

	t.Run("BudgetEndsTheWait", func(t *testing.T) {
		service := newEnabledTestService(t, func(_ *Service, ctx context.Context) error {
			<-ctx.Done()

			return nil
		})
		service.budget = 50 * time.Millisecond

		require.NoError(t, service.start(context.Background()))

		kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, histories)
		require.ErrorIs(t, err, ErrNotConnected)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Equal(t, histories, kept)
	})
}

func TestReconnectWait(t *testing.T) {
	assert.Equal(t, 10*time.Second, reconnectWait(10*time.Second, errors.New("dial tcp: i/o timeout")))
	assert.Equal(t, 10*time.Second, reconnectWait(10*time.Second, nil))
	assert.Equal(t, 10*time.Second, reconnectWait(10*time.Second, tgerr.New(420, "FLOOD_WAIT_3")))
	assert.Equal(t, 31*time.Second, reconnectWait(10*time.Second, fmt.Errorf("log in: %w", tgerr.New(420, "FLOOD_WAIT_30"))))
}

func TestIsSessionRevoked(t *testing.T) {
	for _, err := range []error{
		tgerr.New(401, "AUTH_KEY_UNREGISTERED"),
		tgerr.New(401, "SESSION_REVOKED"),
		tgerr.New(406, "AUTH_KEY_DUPLICATED"),
		fmt.Errorf("callback: %w", tgerr.New(401, "SESSION_EXPIRED")),
		exchange.ErrKeyFingerprintNotFound,
	} {
		assert.True(t, isSessionRevoked(err), err.Error())
	}

	for _, err := range []error{
		nil,
		errors.New("dial tcp: i/o timeout"),
		tgerr.New(420, "FLOOD_WAIT_30"),
		tgerr.New(406, "CHANNEL_PRIVATE"),
		tgerr.New(400, "CHANNEL_INVALID"),
		errWrongAccount,
	} {
		assert.False(t, isSessionRevoked(err), fmt.Sprint(err))
	}
}

// connectionLog records the connections of a test service.
type connectionLog struct {
	mu      sync.Mutex
	started []time.Time
	ended   []time.Time
}

func (l *connectionLog) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()

	return len(l.started)
}

// serveAfterLogIn runs every connection the way connectOnce does once it is
// logged in: rpc stays published until the connection ends, and a session
// found unusable is forgotten.
func serveAfterLogIn(rpc rpcClient, log *connectionLog) func(service *Service, ctx context.Context) error {
	return func(service *Service, ctx context.Context) error {
		log.mu.Lock()
		log.started = append(log.started, time.Now())
		log.mu.Unlock()

		err := service.serve(ctx, rpc)
		service.forgetUnusableSession(err)

		log.mu.Lock()
		log.ended = append(log.ended, time.Now())
		log.mu.Unlock()

		return err
	}
}

func TestRemoveDeletedLogsInAgainWhenTheSessionIsUnusable(t *testing.T) {
	for _, rpcErr := range []error{
		tgerr.New(401, "AUTH_KEY_UNREGISTERED"),
		tgerr.New(401, "SESSION_REVOKED"),
		tgerr.New(406, "AUTH_KEY_DUPLICATED"),
	} {
		t.Run(rpcErr.Error(), func(t *testing.T) {
			ctx := context.Background()
			rpc := newSupergroupRPC(2)
			rpc.getChannelsErrs = []error{rpcErr}

			var log connectionLog

			service := newEnabledTestService(t, serveAfterLogIn(rpc, &log))
			service.minReconnectDelay = 50 * time.Millisecond
			require.NoError(t, service.store.StoreSession(ctx, []byte("session")))
			require.NoError(t, service.start(ctx))

			histories := newHistories(testSupergroupChatID, 1, 2)

			kept, err := service.RemoveDeleted(ctx, testSupergroupChatID, telegram.ChatTypeSuperGroup, histories)
			require.Error(t, err)
			assert.True(t, isSessionRevoked(err))
			assert.Equal(t, histories, kept, "the call fails open")

			require.Eventually(t, func() bool { return log.count() >= 2 }, 5*time.Second, time.Millisecond, "the run loop connects again")

			_, err = service.store.LoadSession(ctx)
			require.ErrorIs(t, err, session.ErrNotFound, "the unusable session is forgotten, so the next connection logs in")

			log.mu.Lock()
			waited := log.started[1].Sub(log.ended[0])
			log.mu.Unlock()
			assert.GreaterOrEqual(t, waited, service.minReconnectDelay, "the new login waits for the backoff")

			require.Eventually(t, func() bool {
				kept, err = service.RemoveDeleted(ctx, testSupergroupChatID, telegram.ChatTypeSuperGroup, histories)

				return err == nil
			}, 5*time.Second, time.Millisecond)
			assert.Equal(t, []int64{1}, messageIDsOf(kept))
			assert.Equal(t, 2, log.count())
		})
	}
}

func TestRemoveDeletedKeepsTheConnectionOnOtherErrors(t *testing.T) {
	ctx := context.Background()
	rpc := newSupergroupRPC(2)
	rpc.getChannelsErrs = []error{tgerr.New(406, "CHANNEL_PRIVATE"), tgerr.New(400, "CHANNEL_INVALID")}
	rpc.getMessagesErrs = []error{errTestRPC}

	var log connectionLog

	service := newEnabledTestService(t, serveAfterLogIn(rpc, &log))
	require.NoError(t, service.store.StoreSession(ctx, []byte("session")))
	require.NoError(t, service.start(ctx))

	for range 3 {
		_, err := service.RemoveDeleted(ctx, testSupergroupChatID, telegram.ChatTypeSuperGroup, newHistories(testSupergroupChatID, 1, 2))
		require.Error(t, err)
	}

	assert.Never(t, func() bool { return log.count() > 1 }, 100*time.Millisecond, 5*time.Millisecond)

	data, err := service.store.LoadSession(ctx)
	require.NoError(t, err)
	assert.Equal(t, []byte("session"), data)
}

func TestALateErrorOfAnEarlierConnectionKeepsTheCurrentOne(t *testing.T) {
	ctx := context.Background()
	rpc := newSupergroupRPC()
	rpc.getChannelsErrs = []error{tgerr.New(401, "AUTH_KEY_UNREGISTERED"), tgerr.New(401, "AUTH_KEY_UNREGISTERED")}

	var log connectionLog

	service := newEnabledTestService(t, serveAfterLogIn(rpc, &log))
	require.NoError(t, service.start(ctx))

	first, err := service.connection(ctx)
	require.NoError(t, err)

	_, err = first.ChannelsGetChannels(ctx, nil)
	require.Error(t, err)
	require.Eventually(t, func() bool {
		current, err := service.connection(ctx)

		return err == nil && current != first
	}, 5*time.Second, time.Millisecond)

	// The earlier connection is gone; its request fails again, late.
	_, err = first.ChannelsGetChannels(ctx, nil)
	require.Error(t, err)

	assert.Never(t, func() bool { return log.count() > 2 }, 100*time.Millisecond, 5*time.Millisecond)
}
