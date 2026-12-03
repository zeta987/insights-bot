package messageverify

import (
	"errors"
	"testing"

	"github.com/gotd/td/tg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func TestGotdLoggerKeepsWarningsWithoutWholeValues(t *testing.T) {
	core, logs := observer.New(zapcore.DebugLevel)
	result := &tg.MessagesChannelMessages{Messages: []tg.MessageClass{&tg.Message{ID: 1, Message: secretText}}}
	gotdLogger := newGotdLogger(zap.New(core)).With(zap.Int64("dc", 2), zap.Any("result", result))

	gotdLogger.Debug("Invoke", zap.Any("result", result))
	gotdLogger.Info("Starting", zap.String("v", "test"))
	gotdLogger.Error("Invoke failed", zap.Error(errors.New("rpc error code 400: CHANNEL_INVALID")), zap.Any("result", result))
	gotdLogger.Warn("Retrying", zap.Binary("session", []byte("auth key")), zap.Int("attempt", 3), zap.Stringer("request", &tg.InputChannel{ChannelID: 1, AccessHash: testAccessHash}))

	entries := logs.All()
	require.Len(t, entries, 2, "debug and info entries are dropped")

	assert.Equal(t, "Invoke failed", entries[0].Message)
	assert.Equal(t, "mtproto", entries[0].LoggerName)
	assert.Equal(t, map[string]any{"dc": int64(2), "error": "rpc error code 400: CHANNEL_INVALID"}, entries[0].ContextMap())

	assert.Equal(t, "Retrying", entries[1].Message)
	assert.Equal(t, map[string]any{"dc": int64(2), "attempt": int64(3)}, entries[1].ContextMap())
}
