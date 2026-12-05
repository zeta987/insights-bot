package chathistories

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"strings"

	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/ent"
	"github.com/nekomeowww/insights-bot/ent/recaplanguagevariants"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
)

const (
	// recapLanguageVariantTokenBytes is 9 random bytes, encoded to 12 URL-safe
	// base64 ASCII characters so "rl:<token>:<lang>" stays well under
	// Telegram's 64-byte callback_data limit.
	recapLanguageVariantTokenBytes = 9

	// maxRecapLanguageVariantTokenLen bounds custom tokens so callback_data
	// ("rl:<token>:<lang>") always fits comfortably inside Telegram's 64-byte
	// limit.
	maxRecapLanguageVariantTokenLen = 48

	// maxRecapLanguageVariantsJSONBytes bounds gunzipped JSON payloads to guard
	// against corrupt or adversarial decompression bombs while comfortably
	// accommodating 3 localized Rich Message parts (~30 KB each).
	maxRecapLanguageVariantsJSONBytes = 1 << 20
)

// RecapLanguageVariantSet holds a persisted set of pre-rendered Rich Markdown
// recap variants keyed by canonical UI language code ("en", "zh-TW", "zh-CN").
type RecapLanguageVariantSet struct {
	Token           string
	ChatID          int64
	DefaultLanguage string
	Variants        map[string]string
	CreatedAt       int64
}

// SaveRecapLanguageVariantsParams describes a set of pre-rendered recap
// variants to persist in Postgres.
type SaveRecapLanguageVariantsParams struct {
	Token           string
	ChatID          int64
	DefaultLanguage string
	Variants        map[string]string
}

// NewRecapLanguageVariantToken returns a cryptographically random 12-character
// URL-safe ASCII token suitable for embedding in callback_data before saving
// the corresponding rendered variants.
func NewRecapLanguageVariantToken() (string, error) {
	buf := make([]byte, recapLanguageVariantTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate recap language variant token: %w", err)
	}

	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// SaveRecapLanguageVariants validates and persists gzip-compressed pre-rendered
// recap variants keyed by a unique short token. When params.Token is empty, a
// new token is generated automatically.
func (m *Model) SaveRecapLanguageVariants(ctx context.Context, params SaveRecapLanguageVariantsParams) (*RecapLanguageVariantSet, error) {
	if m == nil || m.ent == nil {
		return nil, errors.New("datastore client is not initialized")
	}

	return saveRecapLanguageVariantsWithClient(ctx, m.ent.RecapLanguageVariants, params)
}

func saveRecapLanguageVariantsWithClient(
	ctx context.Context,
	client *ent.RecapLanguageVariantsClient,
	params SaveRecapLanguageVariantsParams,
) (*RecapLanguageVariantSet, error) {
	if client == nil {
		return nil, errors.New("datastore client is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	token := params.Token
	if token == "" {
		generated, err := NewRecapLanguageVariantToken()
		if err != nil {
			return nil, err
		}

		token = generated
	} else if !isValidRecapLanguageVariantToken(token) {
		return nil, fmt.Errorf("invalid recap language variant token %q", token)
	}

	if !i18n.IsSupportedUILanguage(params.DefaultLanguage) {
		return nil, fmt.Errorf("unsupported default language %q", params.DefaultLanguage)
	}
	if len(params.Variants) == 0 {
		return nil, errors.New("recap language variants must not be empty")
	}

	variantsCopy := make(map[string]string, len(params.Variants))

	for lang, markdown := range params.Variants {
		if !i18n.IsSupportedUILanguage(lang) {
			return nil, fmt.Errorf("unsupported variant language %q", lang)
		}
		if strings.TrimSpace(markdown) == "" {
			return nil, fmt.Errorf("recap language variant for %q must not be empty", lang)
		}

		variantsCopy[lang] = markdown
	}

	if _, ok := variantsCopy[params.DefaultLanguage]; !ok {
		return nil, fmt.Errorf("recap language variants missing default language %q", params.DefaultLanguage)
	}

	compressed, err := compressRecapLanguageVariants(variantsCopy)
	if err != nil {
		return nil, err
	}

	saved, err := client.
		Create().
		SetToken(token).
		SetChatID(params.ChatID).
		SetDefaultLanguage(params.DefaultLanguage).
		SetVariantsGzip(compressed).
		Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("save recap language variants for token %q: %w", token, err)
	}

	return &RecapLanguageVariantSet{
		Token:           saved.Token,
		ChatID:          saved.ChatID,
		DefaultLanguage: saved.DefaultLanguage,
		Variants:        maps.Clone(variantsCopy),
		CreatedAt:       saved.CreatedAt,
	}, nil
}

// FindRecapLanguageVariantsByToken looks up and decompresses the recap variant
// set for token. An empty, malformed, or unknown token returns (nil, false, nil).
func (m *Model) FindRecapLanguageVariantsByToken(ctx context.Context, token string) (*RecapLanguageVariantSet, bool, error) {
	if !isValidRecapLanguageVariantToken(token) {
		return nil, false, nil
	}
	if m == nil || m.ent == nil {
		return nil, false, errors.New("datastore client is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	row, err := m.ent.RecapLanguageVariants.
		Query().
		Where(recaplanguagevariants.TokenEQ(token)).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, false, nil
		}

		return nil, false, fmt.Errorf("find recap language variants by token %q: %w", token, err)
	}

	variants, err := decompressRecapLanguageVariants(row.VariantsGzip)
	if err != nil {
		return nil, false, fmt.Errorf("decode recap language variants for token %q: %w", token, err)
	}

	return &RecapLanguageVariantSet{
		Token:           row.Token,
		ChatID:          row.ChatID,
		DefaultLanguage: row.DefaultLanguage,
		Variants:        variants,
		CreatedAt:       row.CreatedAt,
	}, true, nil
}

// DeleteAllRecapLanguageVariantsByChatID deletes every persisted recap variant
// row belonging to chatID.
func (m *Model) DeleteAllRecapLanguageVariantsByChatID(chatID int64) error {
	if m == nil || m.ent == nil {
		return errors.New("datastore client is not initialized")
	}

	_, err := m.ent.RecapLanguageVariants.
		Delete().
		Where(recaplanguagevariants.ChatIDEQ(chatID)).
		Exec(context.Background())
	if err != nil {
		return err
	}

	return nil
}

// MigrateRecapLanguageVariantsOfChatFromChatIDToChatID rewrites chat_id on all
// persisted recap variant rows belonging to fromChatID so they follow a group
// upgraded to a supergroup.
func (m *Model) MigrateRecapLanguageVariantsOfChatFromChatIDToChatID(fromChatID int64, toChatID int64) error {
	if m == nil || m.ent == nil {
		return errors.New("datastore client is not initialized")
	}

	affectedRows, err := m.ent.RecapLanguageVariants.
		Update().
		Where(recaplanguagevariants.ChatIDEQ(fromChatID)).
		SetChatID(toChatID).
		Save(context.Background())
	if err != nil {
		return err
	}

	if m.logger != nil {
		m.logger.Info("successfully migrated recap language variants of chat",
			zap.Int64("from_chat_id", fromChatID),
			zap.Int64("to_chat_id", toChatID),
			zap.Int("affected_rows", affectedRows),
		)
	}

	return nil
}

func isValidRecapLanguageVariantToken(token string) bool {
	if len(token) == 0 || len(token) > maxRecapLanguageVariantTokenLen {
		return false
	}

	for i := 0; i < len(token); i++ {
		c := token[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')

		if !isAlphaNum && c != '-' && c != '_' {
			return false
		}
	}

	return true
}

func compressRecapLanguageVariants(variants map[string]string) ([]byte, error) {
	rawJSON, err := json.Marshal(variants)
	if err != nil {
		return nil, fmt.Errorf("marshal recap language variants: %w", err)
	}

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)

	if _, err := gz.Write(rawJSON); err != nil {
		_ = gz.Close()
		return nil, fmt.Errorf("gzip recap language variants: %w", err)
	}
	if err := gz.Close(); err != nil {
		return nil, fmt.Errorf("finalize gzip recap language variants: %w", err)
	}

	return buf.Bytes(), nil
}

func decompressRecapLanguageVariants(payload []byte) (map[string]string, error) {
	if len(payload) == 0 {
		return nil, errors.New("empty gzip payload")
	}

	gz, err := gzip.NewReader(bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("open gzip stream: %w", err)
	}

	defer func() {
		_ = gz.Close()
	}()

	rawJSON, err := io.ReadAll(io.LimitReader(gz, maxRecapLanguageVariantsJSONBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read gzip stream: %w", err)
	}
	if len(rawJSON) > maxRecapLanguageVariantsJSONBytes {
		return nil, fmt.Errorf("decompressed payload exceeds %d bytes", maxRecapLanguageVariantsJSONBytes)
	}
	if err := gz.Close(); err != nil {
		return nil, fmt.Errorf("verify gzip stream: %w", err)
	}

	var variants map[string]string
	if err := json.Unmarshal(rawJSON, &variants); err != nil {
		return nil, fmt.Errorf("unmarshal variants json: %w", err)
	}
	if len(variants) == 0 {
		return nil, errors.New("decoded variants map is empty")
	}

	return variants, nil
}
