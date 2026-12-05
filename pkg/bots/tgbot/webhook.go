package tgbot

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/nekomeowww/insights-bot/pkg/logger"
	"github.com/samber/lo"
	"go.uber.org/zap"
)

const defaultPollingRetryDelay = 3 * time.Second

func newWebhookServer(patternPath, port string, bot *tgbotapi.BotAPI, updateChan chan<- DecodedUpdate) *http.Server {
	srv := http.NewServeMux()
	srv.HandleFunc(patternPath+"/"+bot.Token, func(w http.ResponseWriter, r *http.Request) {
		update, err := decodeWebhookUpdate(r)
		if err != nil {
			errMsg, _ := json.Marshal(map[string]string{"error": err.Error()})

			w.WriteHeader(http.StatusBadRequest)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(errMsg)

			return
		}

		updateChan <- update
	})

	return &http.Server{
		Addr:              net.JoinHostPort("", lo.Ternary(port == "", "7071", port)),
		ReadTimeout:       time.Second * 15,
		ReadHeaderTimeout: time.Second * 15,
		Handler:           srv,
	}
}

// maxWebhookBodyBytes bounds one update body; Telegram updates are a few
// kilobytes even with long messages.
const maxWebhookBodyBytes = 4 << 20

// decodeWebhookUpdate does what BotAPI.HandleUpdate does, but keeps the raw
// body so DecodeUpdate can recover fields the library does not decode.
func decodeWebhookUpdate(r *http.Request) (DecodedUpdate, error) {
	if r.Method != http.MethodPost {
		return DecodedUpdate{}, errors.New("wrong HTTP method required POST")
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, maxWebhookBodyBytes))
	if err != nil {
		return DecodedUpdate{}, err
	}

	return DecodeUpdate(body)
}

// getDecodedUpdates performs one getUpdates request and decodes each update
// from its raw JSON entry via DecodeUpdate, preserving fields stripped by the
// bundled v5 SDK.
func getDecodedUpdates(bot *tgbotapi.BotAPI, config tgbotapi.UpdateConfig) ([]DecodedUpdate, error) {
	resp, err := bot.Request(config)
	if err != nil {
		return nil, err
	}

	var rawUpdates []json.RawMessage
	if err := json.Unmarshal(resp.Result, &rawUpdates); err != nil {
		return nil, err
	}

	updates := make([]DecodedUpdate, 0, len(rawUpdates))

	for _, raw := range rawUpdates {
		decoded, err := DecodeUpdate(raw)
		if err != nil {
			return nil, err
		}

		updates = append(updates, decoded)
	}

	return updates, nil
}

func runPollingLoop(bot *tgbotapi.BotAPI, config tgbotapi.UpdateConfig, out chan<- DecodedUpdate, stopCh <-chan struct{}, retryDelay time.Duration, log *logger.Logger) {
	defer close(out)

	if retryDelay <= 0 {
		retryDelay = defaultPollingRetryDelay
	}

	for {
		select {
		case <-stopCh:
			return
		default:
		}

		updates, err := getDecodedUpdates(bot, config)
		if err != nil {
			if log != nil {
				log.Error("failed to get updates from telegram, retrying", zap.Error(err))
			}

			select {
			case <-stopCh:
				return
			case <-time.After(retryDelay):
			}

			continue
		}

		for _, decoded := range updates {
			if decoded.Update.UpdateID < config.Offset {
				continue
			}

			config.Offset = decoded.Update.UpdateID + 1

			select {
			case out <- decoded:
			case <-stopCh:
				return
			}
		}
	}
}

// allowedUpdates lists every update type the dispatcher or its middlewares
// act on. Telegram keeps the list from the last setWebhook or getUpdates call
// that sent one, so it is sent every time: an older list left in place could
// drop edited messages, and recaps need those to forget text that a member
// edited away.
var allowedUpdates = []string{
	tgbotapi.UpdateTypeMessage,
	tgbotapi.UpdateTypeEditedMessage,
	tgbotapi.UpdateTypeChannelPost,
	tgbotapi.UpdateTypeCallbackQuery,
	tgbotapi.UpdateTypeMyChatMember,
}

// newPollingUpdateConfig asks getUpdates for the same update types as the
// webhook.
func newPollingUpdateConfig() tgbotapi.UpdateConfig {
	u := tgbotapi.NewUpdate(0)
	u.Timeout = 60
	u.AllowedUpdates = allowedUpdates

	return u
}

func setWebhook(webhookURL string, bot *tgbotapi.BotAPI) error {
	webhookConfig, err := tgbotapi.NewWebhook(webhookURL + "/" + bot.Token)
	if err != nil {
		return fmt.Errorf("failed to create webhook config: %w", err)
	}

	webhookConfig.AllowedUpdates = allowedUpdates

	_, err = bot.Request(webhookConfig)
	if err != nil {
		return fmt.Errorf("failed to set webhook: %w", err)
	}

	return nil
}
