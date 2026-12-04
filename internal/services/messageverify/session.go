package messageverify

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/gotd/td/exchange"
	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"go.uber.org/fx"
	"go.uber.org/zap"
)

const (
	minReconnectDelay = 5 * time.Second
	maxReconnectDelay = 5 * time.Minute
	// A connection that lasted this long was healthy, so the next reconnect
	// starts from the shortest delay again.
	healthyRunDuration = 5 * time.Minute
	// initialConnectWait is how long after the service starts RemoveDeleted
	// keeps waiting for the first connection, within its budget; calls made
	// before the start wait too. Once the first connection is up, has failed
	// or this much time has passed, calls no longer wait for the run loop:
	// while it holds no connection they fail open at once.
	// That does not cover gotd's own reconnects of a connection the run loop
	// holds, during which requests wait up to the budget; see the package
	// documentation.
	initialConnectWait = 20 * time.Second
	stopTimeout        = 5 * time.Second
	wipeTimeout        = 10 * time.Second
)

// errWrongAccount means the stored session logged in as another account than
// the bot of the bot token.
var errWrongAccount = errors.New("mtproto session belongs to another account than the bot token")

// Run starts the MTProto session with the app and stops it with the app. It
// also makes FX build the Service, which nothing else depends on until the
// recap flows use the Verifier.
func Run() func(fx.Lifecycle, *Service) {
	return func(lifecycle fx.Lifecycle, service *Service) {
		lifecycle.Append(fx.Hook{
			OnStart: service.start,
			OnStop:  service.stop,
		})
	}
}

// clientOptions returns the options of every MTProto client of the service.
// NoUpdates must stay true: it makes gotd wrap every request, initConnection
// and the login included, in invokeWithoutUpdates, so Telegram never sends
// this session updates that the Bot API webhook should get. No update
// handler is set for the same reason.
func clientOptions(storage session.Storage, gotdLogger *zap.Logger) telegram.Options {
	return telegram.Options{
		SessionStorage: storage,
		NoUpdates:      true,
		Logger:         gotdLogger,
	}
}

func (s *Service) start(context.Context) error {
	if !s.enabled {
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	s.mu.Lock()
	s.cancel = cancel
	s.done = done
	settled := s.settled
	s.mu.Unlock()

	go func() {
		defer close(done)

		s.run(ctx)
	}()

	go func() {
		timer := time.NewTimer(s.initialConnectWait)
		defer timer.Stop()

		select {
		case <-timer.C:
			s.settle()
		case <-settled:
		case <-ctx.Done():
		}
	}()

	return nil
}

func (s *Service) stop(ctx context.Context) error {
	// Calls still waiting for a first connection that will never come stop
	// waiting now rather than at the end of their budgets.
	s.settle()

	s.mu.RLock()
	cancel, done := s.cancel, s.done
	s.mu.RUnlock()

	if cancel == nil {
		return nil
	}

	cancel()

	timer := time.NewTimer(stopTimeout)
	defer timer.Stop()

	select {
	case <-done:
	case <-ctx.Done():
		s.logger.Warn("the mtproto message verifier did not stop before the app did")
	case <-timer.C:
		s.logger.Warn("the mtproto message verifier did not stop in time")
	}

	return nil
}

// settle ends the wait for the first connection.
func (s *Service) settle() {
	s.mu.RLock()
	settled := s.settled
	s.mu.RUnlock()

	if settled == nil {
		return
	}

	s.settleOnce.Do(func() { close(settled) })
}

// publish makes rpc the connection RemoveDeleted uses; nil means not
// connected.
func (s *Service) publish(rpc rpcClient) {
	s.mu.Lock()
	s.rpc = rpc
	s.mu.Unlock()

	if rpc != nil {
		s.settle()
	}
}

// connection returns the published session. Before the service starts and
// shortly after, it waits for the first connection until ctx is done; later
// it never waits. The session it returns may be in the middle of a gotd
// reconnect, so requests through it can still wait until ctx is done.
func (s *Service) connection(ctx context.Context) (rpcClient, error) {
	s.mu.RLock()
	settled := s.settled
	s.mu.RUnlock()

	if settled == nil {
		return nil, ErrNotConnected
	}

	select {
	case <-settled:
	case <-ctx.Done():
		return nil, fmt.Errorf("%w: %w", ErrNotConnected, ctx.Err())
	}

	s.mu.RLock()
	rpc := s.rpc
	s.mu.RUnlock()

	if rpc == nil {
		return nil, ErrNotConnected
	}

	return rpc, nil
}

// run keeps a connection up until ctx is cancelled, waiting longer after
// every failure up to maxReconnectDelay, or as long as a FLOOD_WAIT asks.
func (s *Service) run(ctx context.Context) {
	delay := s.minReconnectDelay

	for {
		startedAt := time.Now()

		err := callSafely(func() error { return s.connect(ctx) })

		s.publish(nil)
		s.settle()

		if ctx.Err() != nil {
			return
		}

		if time.Since(startedAt) >= healthyRunDuration {
			delay = s.minReconnectDelay
		}

		wait := reconnectWait(delay, err)
		s.logger.Warn("the mtproto message verifier disconnected, reconnecting later", zap.Error(err), zap.Duration("retry_in", wait))

		timer := time.NewTimer(wait)

		select {
		case <-ctx.Done():
			timer.Stop()

			return
		case <-timer.C:
		}

		delay = min(delay*2, maxReconnectDelay)
	}
}

// reconnectWait returns how long to wait before reconnecting: the backoff
// delay, or longer if err is a FLOOD_WAIT asking for more.
func reconnectWait(delay time.Duration, err error) time.Duration {
	floodWait, ok := tgerr.AsFloodWait(err)
	if ok && floodWait >= delay {
		return floodWait + time.Second
	}

	return delay
}

// connectOnce connects, logs in as the bot and keeps the connection published
// until it ends. Each connection gets a new client, since a gotd client
// cannot run twice.
func (s *Service) connectOnce(ctx context.Context) error {
	client := telegram.NewClient(s.apiID, s.apiHash, clientOptions(s.store, newGotdLogger(s.logger.ZapLogger)))

	err := client.Run(ctx, func(ctx context.Context) error {
		err := s.logIn(ctx, client)
		if err != nil {
			return err
		}

		return s.serve(ctx, client.API())
	})

	// The client has stopped, so it cannot store the session again.
	s.forgetUnusableSession(err)

	return err
}

// serve publishes rpc as the connection RemoveDeleted uses until ctx is done
// or a request through it finds the session unusable. Then serve returns
// that request's error, so client.Run ends the connection with it and
// connectOnce forgets the session; the run loop logs in again after its
// backoff, which matters as bot logins are rate limited. The signal belongs
// to this connection alone: a late error from an earlier connection never
// ends a later one.
func (s *Service) serve(ctx context.Context, rpc rpcClient) error {
	revoked := make(chan error, 1)

	s.publish(&sessionReporter{rpc: rpc, revoked: revoked})
	defer s.publish(nil)

	s.logger.Info("the mtproto message verifier is connected and receives no updates", zap.Int64("bot_id", s.botID))

	select {
	case <-ctx.Done():
		return nil
	case err := <-revoked:
		return fmt.Errorf("a request found the mtproto session unusable: %w", err)
	}
}

// forgetUnusableSession forgets the stored session when err, which ended a
// connection, shows that it cannot be used again.
func (s *Service) forgetUnusableSession(err error) {
	switch {
	case errors.Is(err, errWrongAccount):
		s.logger.Error("the stored mtproto session belongs to another account, forgetting it", zap.Int64("bot_id", s.botID))
		s.forget(s.store.wipe)
	case isSessionRevoked(err):
		s.logger.Warn("the stored mtproto session is no longer valid, logging in again", zap.Error(err))
		s.forget(s.store.wipeSession)
	}
}

// sessionReporter passes requests to the rpc of one connection and reports
// the first error that shows the session is unusable on revoked, without
// ever blocking. Telegram answers such a request with an RPC error while the
// connection itself stays up, so nothing else would end it.
type sessionReporter struct {
	rpc     rpcClient
	revoked chan<- error
}

var _ rpcClient = (*sessionReporter)(nil)

func (r *sessionReporter) report(err error) {
	if !isSessionRevoked(err) {
		return
	}

	select {
	case r.revoked <- err:
	default:
	}
}

func (r *sessionReporter) ChannelsGetChannels(ctx context.Context, id []tg.InputChannelClass) (tg.MessagesChatsClass, error) {
	result, err := r.rpc.ChannelsGetChannels(ctx, id)
	r.report(err)

	return result, err
}

func (r *sessionReporter) ChannelsGetMessages(ctx context.Context, request *tg.ChannelsGetMessagesRequest) (tg.MessagesMessagesClass, error) {
	result, err := r.rpc.ChannelsGetMessages(ctx, request)
	r.report(err)

	return result, err
}

func (r *sessionReporter) MessagesGetMessages(ctx context.Context, id []tg.InputMessageClass) (tg.MessagesMessagesClass, error) {
	result, err := r.rpc.MessagesGetMessages(ctx, id)
	r.report(err)

	return result, err
}

// logIn logs in with the bot token unless the stored session is logged in
// already, then checks that the session belongs to the bot of the token.
func (s *Service) logIn(ctx context.Context, client *telegram.Client) error {
	status, err := client.Auth().Status(ctx)
	if err != nil {
		return fmt.Errorf("check mtproto authorization: %w", err)
	}

	if !status.Authorized {
		_, err = client.Auth().Bot(ctx, s.botToken)
		if err != nil {
			return fmt.Errorf("log in to mtproto with the bot token: %w", err)
		}
	}

	self, err := client.Self(ctx)
	if err != nil {
		return fmt.Errorf("get the mtproto account: %w", err)
	}

	if !self.Bot || self.ID != s.botID {
		return errWrongAccount
	}

	return nil
}

func (s *Service) forget(wipe func(context.Context) error) {
	ctx, cancel := context.WithTimeout(context.Background(), wipeTimeout)
	defer cancel()

	err := wipe(ctx)
	if err != nil {
		s.logger.Error("failed to forget the stored mtproto session", zap.Error(err))
	}
}

// isSessionRevoked reports whether err means the auth key of the stored
// session is no longer usable, so only a new login helps. It matches
// AUTH_KEY_DUPLICATED by name, never by its code 406, which other errors
// such as CHANNEL_PRIVATE share.
func isSessionRevoked(err error) bool {
	return errors.Is(err, exchange.ErrKeyFingerprintNotFound) ||
		auth.IsUnauthorized(err) ||
		tgerr.Is(err, "AUTH_KEY_UNREGISTERED", "AUTH_KEY_DUPLICATED", "SESSION_EXPIRED", "SESSION_REVOKED")
}

// callSafely runs f and turns a panic into an error, so a bug never takes the
// bot down.
func callSafely(f func() error) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("panic: %v", recovered)
		}
	}()

	return f()
}
