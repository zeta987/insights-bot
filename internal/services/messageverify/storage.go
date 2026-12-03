package messageverify

import (
	"context"
	"errors"
	"strconv"

	"github.com/gotd/td/session"
	"github.com/redis/rueidis"

	"github.com/nekomeowww/insights-bot/pkg/types/redis"
)

var _ session.Storage = (*redisStore)(nil)

// channelCache keeps what the bot account learned about every supergroup it
// checked messages in: the access hash, so most checks need a single request,
// and the highest message ID Telegram showed present there.
type channelCache interface {
	channelAccessHash(ctx context.Context, channelID int64) (int64, bool, error)
	setChannelAccessHash(ctx context.Context, channelID, accessHash int64) error
	channelTopMessageID(ctx context.Context, channelID int64) (int, bool, error)
	raiseChannelTopMessageID(ctx context.Context, channelID int64, messageID int) error
}

// redisStore keeps the MTProto session and what the bot account learned
// about supergroups in Redis, under the bot ID taken from the bot token. The
// session and the access hashes are secrets of the bot account: never log
// them.
type redisStore struct {
	client rueidis.Client
	botID  int64
}

var _ channelCache = (*redisStore)(nil)

func newRedisStore(client rueidis.Client, botID int64) *redisStore {
	return &redisStore{client: client, botID: botID}
}

func (s *redisStore) sessionKey() string {
	return redis.MTProtoBotSession1.Format(s.botID)
}

func (s *redisStore) accessHashesKey() string {
	return redis.MTProtoBotChannelAccessHashes1.Format(s.botID)
}

func (s *redisStore) topMessageIDsKey() string {
	return redis.MTProtoBotChannelTopMessageIDs1.Format(s.botID)
}

// LoadSession implements session.Storage.
func (s *redisStore) LoadSession(ctx context.Context) ([]byte, error) {
	data, err := s.client.Do(ctx, s.client.B().Get().Key(s.sessionKey()).Build()).AsBytes()
	if rueidis.IsRedisNil(err) || (err == nil && len(data) == 0) {
		return nil, session.ErrNotFound
	}
	if err != nil {
		return nil, err
	}

	return data, nil
}

// StoreSession implements session.Storage.
func (s *redisStore) StoreSession(ctx context.Context, data []byte) error {
	return s.client.Do(ctx, s.client.B().Set().Key(s.sessionKey()).Value(rueidis.BinaryString(data)).Build()).Error()
}

// channelAccessHash returns the cached access hash of a supergroup. A value
// that is not numeric counts as missing.
func (s *redisStore) channelAccessHash(ctx context.Context, channelID int64) (int64, bool, error) {
	value, err := s.client.Do(ctx, s.client.B().Hget().Key(s.accessHashesKey()).Field(strconv.FormatInt(channelID, 10)).Build()).ToString()
	if rueidis.IsRedisNil(err) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}

	accessHash, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, false, nil
	}

	return accessHash, true, nil
}

func (s *redisStore) setChannelAccessHash(ctx context.Context, channelID, accessHash int64) error {
	return s.client.Do(ctx, s.client.B().Hset().Key(s.accessHashesKey()).FieldValue().
		FieldValue(strconv.FormatInt(channelID, 10), strconv.FormatInt(accessHash, 10)).
		Build()).Error()
}

// channelTopMessageID returns the highest message ID Telegram showed present
// in a supergroup, if one was recorded.
func (s *redisStore) channelTopMessageID(ctx context.Context, channelID int64) (int, bool, error) {
	score, err := s.client.Do(ctx, s.client.B().Zscore().Key(s.topMessageIDsKey()).Member(strconv.FormatInt(channelID, 10)).Build()).AsFloat64()
	if rueidis.IsRedisNil(err) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}

	return int(score), true, nil
}

// raiseChannelTopMessageID records messageID as the highest message ID seen
// present in a supergroup, unless a higher one is recorded. ZADD GT keeps
// concurrent checks from lowering it; message IDs fit a score exactly.
func (s *redisStore) raiseChannelTopMessageID(ctx context.Context, channelID int64, messageID int) error {
	return s.client.Do(ctx, s.client.B().Zadd().Key(s.topMessageIDsKey()).Gt().ScoreMember().
		ScoreMember(float64(messageID), strconv.FormatInt(channelID, 10)).
		Build()).Error()
}

// wipeSession forgets the session, so the next connection logs in again.
func (s *redisStore) wipeSession(ctx context.Context) error {
	return s.client.Do(ctx, s.client.B().Del().Key(s.sessionKey()).Build()).Error()
}

// wipe forgets the session and everything learned about supergroups. Each
// key is deleted on its own, as a Redis cluster may keep them on different
// nodes.
func (s *redisStore) wipe(ctx context.Context) error {
	results := s.client.DoMulti(ctx,
		s.client.B().Del().Key(s.sessionKey()).Build(),
		s.client.B().Del().Key(s.accessHashesKey()).Build(),
		s.client.B().Del().Key(s.topMessageIDsKey()).Build(),
	)

	errs := make([]error, 0, len(results))
	for _, result := range results {
		errs = append(errs, result.Error())
	}

	return errors.Join(errs...)
}
