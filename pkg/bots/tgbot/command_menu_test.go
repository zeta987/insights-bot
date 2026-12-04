package tgbot

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/logger"
)

const commandMenuEnglishLocale = `system:
  commands:
    groups:
      basic:
        name: Basic
        commands:
          help:
            help: Show help
          cancel:
            help: Cancel the current operation
          start:
            help: Start the bot
recap:
  help: Recap the chat
`

const commandMenuChineseLocale = `system:
  commands:
    groups:
      basic:
        name: 基本
        commands:
          help:
            help: 顯示說明
          cancel:
            help: 取消目前的操作
          start:
            help: 開始使用
recap:
  help: 回顧聊天
`

// newCommandMenuDispatcher returns a dispatcher with the built-in commands
// and one feature command, /recap, plus /secret, which has no help text, and
// /old, which is hidden.
func newCommandMenuDispatcher(t *testing.T) *Dispatcher {
	t.Helper()

	l, err := logger.NewLogger(zap.DebugLevel, "tgbot-test", "", nil)
	require.NoError(t, err)

	dir := t.TempDir()
	for name, content := range map[string]string{
		"en.yaml":    commandMenuEnglishLocale,
		"zh-TW.yaml": commandMenuChineseLocale,
		"zh-CN.yaml": commandMenuEnglishLocale,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	}

	translations, err := i18n.NewI18n(i18n.WithLocalesDir(dir), i18n.WithLogger(l))
	require.NoError(t, err)

	dispatcher := NewDispatcher()(l, translations)
	dispatcher.OnCommandGroup(func(*Context) string { return "Recap" }, []Command{
		{Command: "recap", HelpMessage: func(c *Context) string { return c.T("recap.help") }, Handler: NewHandler(func(*Context) (Response, error) { return nil, nil })},
		{Command: "secret", Handler: NewHandler(func(*Context) (Response, error) { return nil, nil })},
		{Command: "old", HelpMessage: func(c *Context) string { return c.T("recap.help") }, Handler: NewHandler(func(*Context) (Response, error) { return nil, nil }), Hidden: true},
	})

	return dispatcher
}

func TestCommandMenuListsFeaturesBeforeBuiltInCommands(t *testing.T) {
	dispatcher := newCommandMenuDispatcher(t)

	assert.Equal(t, []tgbotapi.BotCommand{
		{Command: "recap", Description: "Recap the chat"},
		{Command: "start", Description: "Start the bot"},
		{Command: "help", Description: "Show help"},
		{Command: "cancel", Description: "Cancel the current operation"},
	}, dispatcher.CommandMenu(i18n.LanguageEnglish), "hidden commands and commands without help text are left out")

	assert.Equal(t, "回顧聊天", dispatcher.CommandMenu(i18n.LanguageTraditionalChinese)[0].Description)
}

func TestPlainCommandDescriptionDropsHTML(t *testing.T) {
	assert.Equal(t,
		"Configure recaps (admins only. Avoid anonymous admins.)",
		PlainCommandDescription("Configure recaps (admins only. <b>Avoid  anonymous admins.</b>)"))
	assert.Equal(t, "Start it with /smr <link>.", PlainCommandDescription("Start it with /smr <code>&lt;link&gt;</code>."))
}

func TestSyncCommandMenuSetsEveryMenuLanguage(t *testing.T) {
	type request struct {
		languageCode string
		commands     []tgbotapi.BotCommand
	}

	var mutex sync.Mutex

	requests := make([]request, 0)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseForm())
		require.True(t, strings.HasSuffix(r.URL.Path, "/setMyCommands"))

		commands := make([]tgbotapi.BotCommand, 0)
		assert.NoError(t, json.Unmarshal([]byte(r.PostForm.Get("commands")), &commands))

		mutex.Lock()
		requests = append(requests, request{languageCode: r.PostForm.Get("language_code"), commands: commands})
		mutex.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
	}))
	t.Cleanup(server.Close)

	botAPI := &tgbotapi.BotAPI{Token: "test-token", Client: server.Client()}
	botAPI.SetAPIEndpoint(server.URL + "/bot%s/%s")

	dispatcher := newCommandMenuDispatcher(t)
	service := &BotService{BotAPI: botAPI, dispatcher: dispatcher, logger: dispatcher.Logger}

	service.SyncCommandMenu()

	mutex.Lock()
	defer mutex.Unlock()

	require.Len(t, requests, len(CommandMenuLanguages))
	assert.Equal(t, "", requests[0].languageCode)
	assert.Equal(t, "Recap the chat", requests[0].commands[0].Description)
	assert.Equal(t, "zh", requests[1].languageCode)
	assert.Equal(t, "回顧聊天", requests[1].commands[0].Description)
}
