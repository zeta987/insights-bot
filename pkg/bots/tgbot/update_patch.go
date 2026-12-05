package tgbot

import (
	"encoding/json"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// customEmojiURLPrefix is Telegram's own link form for a custom emoji. The
// library predates custom emoji and drops custom_emoji_id, so PatchUpdate
// stores the id in the otherwise unused URL field of the entity.
const customEmojiURLPrefix = "tg://emoji?id="

// CustomEmojiID returns the custom emoji id that PatchUpdate stored on a
// "custom_emoji" entity, or an empty string.
func CustomEmojiID(entity tgbotapi.MessageEntity) string {
	if entity.Type != "custom_emoji" || !strings.HasPrefix(entity.URL, customEmojiURLPrefix) {
		return ""
	}

	return strings.TrimPrefix(entity.URL, customEmojiURLPrefix)
}

// UpdateExtras holds Telegram Bot API fields preserved from raw update JSON
// that github.com/go-telegram-bot-api/telegram-bot-api/v5 does not decode.
type UpdateExtras struct {
	CallbackEphemeralMessageID int64
	CallbackReceiverUser       *tgbotapi.User
}

// DecodedUpdate pairs a decoded Telegram update with its extracted UpdateExtras.
type DecodedUpdate struct {
	Update tgbotapi.Update
	Extras UpdateExtras
}

type rawPhotoSize struct {
	FileID       string `json:"file_id"`
	FileUniqueID string `json:"file_unique_id"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	FileSize     int    `json:"file_size"`
}

type rawEntity struct {
	Type          string `json:"type"`
	CustomEmojiID string `json:"custom_emoji_id"`
}

type rawSticker struct {
	Thumbnail *rawPhotoSize `json:"thumbnail"`
}

type rawMessage struct {
	Entities           []rawEntity    `json:"entities"`
	CaptionEntities    []rawEntity    `json:"caption_entities"`
	Sticker            *rawSticker    `json:"sticker"`
	ReplyToMessage     *rawMessage    `json:"reply_to_message"`
	EphemeralMessageID int64          `json:"ephemeral_message_id"`
	ReceiverUser       *tgbotapi.User `json:"receiver_user"`
}

type rawCallbackQuery struct {
	Message *rawMessage `json:"message"`
}

type rawUpdate struct {
	Message           *rawMessage       `json:"message"`
	EditedMessage     *rawMessage       `json:"edited_message"`
	ChannelPost       *rawMessage       `json:"channel_post"`
	EditedChannelPost *rawMessage       `json:"edited_channel_post"`
	CallbackQuery     *rawCallbackQuery `json:"callback_query"`
}

// DecodeUpdate unmarshals a raw Telegram update JSON payload, applies
// PatchUpdate for SDK-dropped fields, and extracts Bot API 10.2+ metadata into
// UpdateExtras.
func DecodeUpdate(body []byte) (DecodedUpdate, error) {
	var update tgbotapi.Update
	if err := json.Unmarshal(body, &update); err != nil {
		return DecodedUpdate{}, err
	}

	extras := patchUpdateAndExtractExtras(&update, body)

	return DecodedUpdate{
		Update: update,
		Extras: extras,
	}, nil
}

// PatchUpdate copies fields that the bundled Bot API library does not know
// from the raw update body into the decoded update: custom emoji ids on
// message and caption entities, and the sticker thumbnail that Bot API 6.6
// renamed from "thumb" to "thumbnail".
func PatchUpdate(update *tgbotapi.Update, body []byte) {
	_ = patchUpdateAndExtractExtras(update, body)
}

func patchUpdateAndExtractExtras(update *tgbotapi.Update, body []byte) UpdateExtras {
	if update == nil {
		return UpdateExtras{}
	}

	var raw rawUpdate
	if err := json.Unmarshal(body, &raw); err != nil {
		return UpdateExtras{}
	}

	patchMessage(update.Message, raw.Message)
	patchMessage(update.EditedMessage, raw.EditedMessage)
	patchMessage(update.ChannelPost, raw.ChannelPost)
	patchMessage(update.EditedChannelPost, raw.EditedChannelPost)

	var extras UpdateExtras
	if raw.CallbackQuery != nil && raw.CallbackQuery.Message != nil {
		if update.CallbackQuery != nil {
			patchMessage(update.CallbackQuery.Message, raw.CallbackQuery.Message)
		}

		extras.CallbackEphemeralMessageID = raw.CallbackQuery.Message.EphemeralMessageID
		extras.CallbackReceiverUser = raw.CallbackQuery.Message.ReceiverUser
	}

	return extras
}

func patchMessage(message *tgbotapi.Message, raw *rawMessage) {
	if message == nil || raw == nil {
		return
	}

	patchEntities(message.Entities, raw.Entities)
	patchEntities(message.CaptionEntities, raw.CaptionEntities)

	if message.Sticker != nil && message.Sticker.Thumbnail == nil && raw.Sticker != nil && raw.Sticker.Thumbnail != nil {
		thumbnail := raw.Sticker.Thumbnail
		message.Sticker.Thumbnail = &tgbotapi.PhotoSize{
			FileID:       thumbnail.FileID,
			FileUniqueID: thumbnail.FileUniqueID,
			Width:        thumbnail.Width,
			Height:       thumbnail.Height,
			FileSize:     thumbnail.FileSize,
		}
	}

	patchMessage(message.ReplyToMessage, raw.ReplyToMessage)
}

func patchEntities(entities []tgbotapi.MessageEntity, raw []rawEntity) {
	if len(entities) != len(raw) {
		return
	}

	for i := range entities {
		if entities[i].Type != "custom_emoji" || raw[i].Type != "custom_emoji" || raw[i].CustomEmojiID == "" {
			continue
		}

		entities[i].URL = customEmojiURLPrefix + raw[i].CustomEmojiID
	}
}
