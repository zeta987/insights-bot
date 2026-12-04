package messageverify

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
)

// Recaps of different chats, and a manual recap next to an automatic one,
// may check the same supergroup at the same time through one session.
func TestRemoveDeletedConcurrently(t *testing.T) {
	const callers = 16

	deleted := []int{5, 77, 150}
	want := append(rangeIDs(1, 4), rangeIDs(6, 76)...)
	want = append(want, rangeIDs(78, 149)...)

	for _, tc := range []struct {
		name       string
		cachedHash int64
	}{
		{name: "ColdCache"},
		{name: "WarmCache", cachedHash: testAccessHash},
		// The fake rejects the stale hash with CHANNEL_INVALID for every
		// caller that reads it, whatever the order the callers run in.
		{name: "StaleCacheGetsChannelInvalid", cachedHash: 99},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()

			// One fake answers for the supergroup and for a basic group.
			rpc := newSupergroupRPC(deleted...)
			rpc.chatID = testBasicGroupID
			service := newConnectedTestService(t, rpc)

			if tc.cachedHash != 0 {
				require.NoError(t, service.store.setChannelAccessHash(ctx, testChannelID, tc.cachedHash))
			}

			type outcome struct {
				chatID int64
				kept   []int64
				err    error
			}

			outcomes := make(chan outcome, 2*callers)
			start := make(chan struct{})

			var wg sync.WaitGroup

			for caller := range 2 * callers {
				chatID, chatType := int64(testSupergroupChatID), telegram.ChatTypeSuperGroup
				if caller%2 == 1 {
					chatID, chatType = testBasicGroupChatID, telegram.ChatTypeGroup
				}

				wg.Add(1)

				go func() {
					defer wg.Done()

					<-start

					kept, err := service.RemoveDeleted(ctx, chatID, chatType, newHistories(chatID, rangeIDs(1, 150)...))
					outcomes <- outcome{chatID: chatID, kept: messageIDsOf(kept), err: err}
				}()
			}

			close(start)
			wg.Wait()
			close(outcomes)

			for outcome := range outcomes {
				require.NoError(t, outcome.err, outcome.chatID)
				assert.Equal(t, want, outcome.kept, outcome.chatID)
			}

			// Every caller tombstones the same rows of its own chat, which
			// stays the same however often it runs.
			calls := service.tombstoner.recorded()
			require.Len(t, calls, 2*callers)

			perChat := map[int64]int{}

			for _, call := range calls {
				perChat[call.chatID]++

				assert.Equal(t, []int64{5, 77, 150}, call.messageIDs)
				assert.Zero(t, call.migratedAt)
			}

			assert.Equal(t, map[int64]int{testSupergroupChatID: callers, testBasicGroupChatID: callers}, perChat)

			accessHash, found, err := service.store.channelAccessHash(ctx, testChannelID)
			require.NoError(t, err)
			assert.True(t, found)
			assert.Equal(t, testAccessHash, accessHash, "the cache ends up with the valid hash")

			top, found, err := service.store.channelTopMessageID(ctx, testChannelID)
			require.NoError(t, err)
			assert.True(t, found)
			assert.Equal(t, 149, top)

			switch tc.cachedHash {
			case testAccessHash:
				assert.Zero(t, rpc.getChannelsCalls, "a valid cached hash is never resolved again")
			case 0:
				assert.Positive(t, rpc.getChannelsCalls)
			default:
				assert.Contains(t, rpc.usedHashes, tc.cachedHash, "some callers met CHANNEL_INVALID")
				assert.Positive(t, rpc.getChannelsCalls)
			}
		})
	}
}
