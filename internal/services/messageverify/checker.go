package messageverify

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/pkg/logger"
)

const (
	// batchSize is the most message IDs one getMessages request takes.
	batchSize = 100
	// maxFloodWaits bounds how often one request is retried after a
	// FLOOD_WAIT, on top of the time budget of the call.
	maxFloodWaits = 3
	// botAPISupergroupOffset turns a Bot API supergroup chat ID into the
	// MTProto channel ID: chat ID = -(offset + channel ID).
	botAPISupergroupOffset = 1_000_000_000_000
)

var (
	errNoAccessHash       = errors.New("telegram returned the supergroup without a full access hash")
	errChannelForbidden   = errors.New("the bot account cannot access the supergroup")
	errChannelNotReturned = errors.New("telegram did not return the supergroup")
	errPeerMismatch       = errors.New("telegram returned a message of another chat")
	errNotSupergroupID    = errors.New("the chat ID is not a supergroup chat ID")
	errNotBasicGroupID    = errors.New("the chat ID is not a basic group chat ID")
)

// rpcClient is the part of the MTProto API the verifier calls. *tg.Client
// implements it; tests use a fake.
type rpcClient interface {
	ChannelsGetChannels(ctx context.Context, id []tg.InputChannelClass) (tg.MessagesChatsClass, error)
	ChannelsGetMessages(ctx context.Context, request *tg.ChannelsGetMessagesRequest) (tg.MessagesMessagesClass, error)
	MessagesGetMessages(ctx context.Context, id []tg.InputMessageClass) (tg.MessagesMessagesClass, error)
}

var _ rpcClient = (*tg.Client)(nil)

// checker asks Telegram which of a chat's messages still exist.
type checker struct {
	rpc      rpcClient
	channels channelCache
	logger   *logger.Logger
	// sleep waits out a FLOOD_WAIT; tests replace it.
	sleep func(ctx context.Context, d time.Duration) error
}

// supergroupChannelID returns the MTProto channel ID of a Bot API supergroup
// chat ID.
func supergroupChannelID(chatID int64) (int64, error) {
	if chatID >= -botAPISupergroupOffset {
		return 0, errNotSupergroupID
	}

	return -chatID - botAPISupergroupOffset, nil
}

// basicGroupMTProtoID returns the MTProto chat ID of a Bot API basic group
// chat ID.
func basicGroupMTProtoID(chatID int64) (int64, error) {
	if chatID >= 0 || chatID <= -botAPISupergroupOffset {
		return 0, errNotBasicGroupID
	}

	return -chatID, nil
}

// supergroupDeleted returns which of ids Telegram answers with messageEmpty
// in a supergroup.
//
// Telegram answers messageEmpty for an ID the supergroup never had, too, such
// as the basic group IDs of rows carried over by an upgrade that left no
// migration marker, and it has done so for a message that still existed.
// Every such ID is left out of the recap, which only costs that recap the
// message; see the package documentation.
func (c *checker) supergroupDeleted(ctx context.Context, chatID int64, ids []int) ([]int, error) {
	channelID, err := supergroupChannelID(chatID)
	if err != nil {
		return nil, err
	}

	return c.checkSupergroup(ctx, channelID, ids)
}

// checkSupergroup asks Telegram about ids in a supergroup.
//
// The access hash comes from the cache when it can. A cached hash is resolved
// again once when Telegram rejects it with CHANNEL_INVALID, and when every
// message comes back deleted, in case lost access ever shows up that way
// instead of as an error: a bot that lost access then fails open instead of
// leaving the whole window out.
func (c *checker) checkSupergroup(ctx context.Context, channelID int64, ids []int) ([]int, error) {
	accessHash, cached, err := c.accessHash(ctx, channelID)
	if err != nil {
		return nil, err
	}

	deleted, err := c.channelDeleted(ctx, channelID, accessHash, ids)
	if !cached {
		return deleted, err
	}

	stale := tgerr.Is(err, "CHANNEL_INVALID")
	allDeleted := err == nil && len(deleted) == len(ids)

	if !stale && !allDeleted {
		return deleted, err
	}

	fresh, err := c.resolveAccessHash(ctx, channelID)
	if err != nil {
		return nil, err
	}

	if stale || fresh != accessHash {
		return c.channelDeleted(ctx, channelID, fresh, ids)
	}

	return deleted, nil
}

// basicGroupDeleted returns which of ids Telegram answers with messageEmpty
// in a basic group. Messages of basic groups live in the common message box
// of the bot account, where every ID names one message. A messageEmpty there
// names no chat, and an ID the account does not own comes back the same way,
// so the caller leaves out what this returns in chatID only.
func (c *checker) basicGroupDeleted(ctx context.Context, chatID int64, ids []int) ([]int, error) {
	mtprotoChatID, err := basicGroupMTProtoID(chatID)
	if err != nil {
		return nil, err
	}

	peer := &tg.PeerChat{ChatID: mtprotoChatID}

	return c.inBatches(ids, func(batch []int) ([]int, error) {
		var result tg.MessagesMessagesClass

		err := c.withFloodWait(ctx, func(ctx context.Context) error {
			var err error
			result, err = c.rpc.MessagesGetMessages(ctx, inputMessageIDs(batch))

			return err
		})
		if err != nil {
			return nil, fmt.Errorf("messages.getMessages: %w", err)
		}

		return classify(result, batch, peer)
	})
}

// channelDeleted asks Telegram about ids in a channel.
func (c *checker) channelDeleted(ctx context.Context, channelID, accessHash int64, ids []int) ([]int, error) {
	channel := &tg.InputChannel{ChannelID: channelID, AccessHash: accessHash}
	peer := &tg.PeerChannel{ChannelID: channelID}

	return c.inBatches(ids, func(batch []int) ([]int, error) {
		var result tg.MessagesMessagesClass

		err := c.withFloodWait(ctx, func(ctx context.Context) error {
			var err error
			result, err = c.rpc.ChannelsGetMessages(ctx, &tg.ChannelsGetMessagesRequest{
				Channel: channel,
				ID:      inputMessageIDs(batch),
			})

			return err
		})
		if err != nil {
			return nil, fmt.Errorf("channels.getMessages: %w", err)
		}

		return classify(result, batch, peer)
	})
}

// inBatches runs check over ids in batches of batchSize and joins the IDs
// they report deleted. The first failing batch fails the whole run.
func (c *checker) inBatches(ids []int, check func(batch []int) ([]int, error)) ([]int, error) {
	var deleted []int

	for start := 0; start < len(ids); start += batchSize {
		batch := ids[start:min(start+batchSize, len(ids))]

		batchDeleted, err := check(batch)
		if err != nil {
			return nil, err
		}

		deleted = append(deleted, batchDeleted...)
	}

	return deleted, nil
}

// accessHash returns the access hash of a supergroup and whether it came from
// the cache. A cache that cannot be read is skipped.
func (c *checker) accessHash(ctx context.Context, channelID int64) (int64, bool, error) {
	accessHash, found, err := c.channels.channelAccessHash(ctx, channelID)
	if err != nil {
		c.logger.Warn("failed to read a cached supergroup access hash, resolving it again", zap.Error(err))
	}
	if err == nil && found {
		return accessHash, true, nil
	}

	accessHash, err = c.resolveAccessHash(ctx, channelID)

	return accessHash, false, err
}

// resolveAccessHash asks Telegram for the access hash of a supergroup the bot
// account is a member of, and caches it. channels.getChannels accepts a zero
// access hash for bots and answers with the full one.
func (c *checker) resolveAccessHash(ctx context.Context, channelID int64) (int64, error) {
	var result tg.MessagesChatsClass

	err := c.withFloodWait(ctx, func(ctx context.Context) error {
		var err error
		result, err = c.rpc.ChannelsGetChannels(ctx, []tg.InputChannelClass{&tg.InputChannel{ChannelID: channelID}})

		return err
	})
	if err != nil {
		return 0, fmt.Errorf("channels.getChannels: %w", err)
	}

	accessHash, err := accessHashOf(result.GetChats(), channelID)
	if err != nil {
		return 0, err
	}

	err = c.channels.setChannelAccessHash(ctx, channelID, accessHash)
	if err != nil {
		c.logger.Warn("failed to cache a supergroup access hash", zap.Error(err))
	}

	return accessHash, nil
}

// accessHashOf finds the full access hash of a channel among chats. A min
// constructor carries no usable hash.
func accessHashOf(chats []tg.ChatClass, channelID int64) (int64, error) {
	for _, chat := range chats {
		switch chat := chat.(type) {
		case *tg.Channel:
			if chat.ID != channelID {
				continue
			}

			accessHash, ok := chat.GetAccessHash()
			if !ok || chat.Min {
				return 0, errNoAccessHash
			}

			return accessHash, nil
		case *tg.ChannelForbidden:
			if chat.ID == channelID {
				return 0, errChannelForbidden
			}
		}
	}

	return 0, errChannelNotReturned
}

// withFloodWait runs call, and runs it again after a FLOOD_WAIT if the wait
// ends before the deadline of ctx. A wait past the deadline fails at once.
func (c *checker) withFloodWait(ctx context.Context, call func(ctx context.Context) error) error {
	for floodWaits := 0; ; floodWaits++ {
		err := call(ctx)

		wait, ok := tgerr.AsFloodWait(err)
		if !ok || floodWaits >= maxFloodWaits {
			return err
		}

		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= wait {
			return fmt.Errorf("flood wait of %s does not fit the time budget: %w", wait, err)
		}

		sleepErr := c.sleep(ctx, wait)
		if sleepErr != nil {
			return errors.Join(err, sleepErr)
		}
	}
}

// sleepContext waits for d or until ctx is done.
func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func inputMessageIDs(ids []int) []tg.InputMessageClass {
	inputIDs := make([]tg.InputMessageClass, 0, len(ids))
	for _, id := range ids {
		inputIDs = append(inputIDs, &tg.InputMessageID{ID: id})
	}

	return inputIDs
}

// classify returns which of the requested IDs result reports deleted.
//
// Only a messageEmpty counts as deleted, and only for an ID that was asked
// for and a chat that matches peer when Telegram names one. Any other
// constructor counts as present, and so does an ID missing from result: a
// confusing answer never leaves a message out. A present message of another
// chat means the IDs do not belong to this chat for this bot account, so the
// whole result fails.
func classify(result tg.MessagesMessagesClass, requested []int, peer tg.PeerClass) ([]int, error) {
	modified, ok := result.AsModified()
	if !ok {
		return nil, nil
	}

	wanted := make(map[int]bool, len(requested))
	for _, id := range requested {
		wanted[id] = true
	}

	var deleted []int

	for _, message := range modified.GetMessages() {
		switch message := message.(type) {
		case *tg.MessageEmpty:
			messagePeer, hasPeer := message.GetPeerID()
			if !wanted[message.ID] || (hasPeer && !samePeer(messagePeer, peer)) {
				continue
			}

			wanted[message.ID] = false

			deleted = append(deleted, message.ID)
		case *tg.Message:
			if !samePeer(message.PeerID, peer) {
				return nil, errPeerMismatch
			}
		case *tg.MessageService:
			if !samePeer(message.PeerID, peer) {
				return nil, errPeerMismatch
			}
		}
	}

	return deleted, nil
}

// samePeer reports whether two peers name the same chat.
func samePeer(a, b tg.PeerClass) bool {
	switch a := a.(type) {
	case *tg.PeerChannel:
		b, ok := b.(*tg.PeerChannel)

		return ok && a.ChannelID == b.ChannelID
	case *tg.PeerChat:
		b, ok := b.(*tg.PeerChat)

		return ok && a.ChatID == b.ChatID
	case *tg.PeerUser:
		b, ok := b.(*tg.PeerUser)

		return ok && a.UserID == b.UserID
	default:
		return false
	}
}

// checkableMessageID converts a stored message ID to an MTProto one, if it can
// be a Telegram message ID at all.
func checkableMessageID(messageID int64) (int, bool) {
	if messageID <= 0 || messageID > math.MaxInt32 {
		return 0, false
	}

	return int(messageID), true
}
