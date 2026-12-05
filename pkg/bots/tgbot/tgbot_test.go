package tgbot

import (
	"encoding/json"
	"net"
	"os"
	"testing"

	"github.com/nekomeowww/insights-bot/pkg/logger"
	"github.com/redis/rueidis"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func newTestRedisClient(t *testing.T) rueidis.Client {
	t.Helper()

	host := lo.Ternary(os.Getenv("REDIS_HOST") == "", "localhost", os.Getenv("REDIS_HOST"))
	port := lo.Ternary(os.Getenv("REDIS_PORT") == "", "6379", os.Getenv("REDIS_PORT"))

	c, err := rueidis.NewClient(rueidis.ClientOption{
		InitAddress:  []string{net.JoinHostPort(host, port)},
		Username:     os.Getenv("REDIS_USERNAME"),
		Password:     os.Getenv("REDIS_PASSWORD"),
		DisableCache: true,
	})
	require.NoError(t, err)
	t.Cleanup(c.Close)

	return c
}

func TestAssignOneCallbackQueryData(t *testing.T) {
	c := newTestRedisClient(t)

	data := struct {
		Hello string `json:"hello"`
	}{
		Hello: "world",
	}

	logger, err := logger.NewLogger(zap.DebugLevel, "insights-bot", "", nil)
	require.NoError(t, err)

	bot := Bot{logger: logger, rueidisClient: c}

	callbackQueryData, err := bot.AssignOneCallbackQueryData("test", data)
	require.NoError(t, err)

	routeHash, dataHash := bot.routeHashAndActionHashFromData(callbackQueryData)
	require.NotEmpty(t, routeHash)
	require.NotEmpty(t, dataHash)

	dataStr, err := bot.fetchCallbackQueryActionData("test", dataHash)
	require.NoError(t, err)

	assert.Equal(t, string(lo.Must(json.Marshal(data))), dataStr)
}
