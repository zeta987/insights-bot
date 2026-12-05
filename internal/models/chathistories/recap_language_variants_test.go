package chathistories

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nekomeowww/insights-bot/ent/recaplanguagevariants"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/xo"
)

func newVariantTestChatID(t *testing.T) int64 {
	t.Helper()

	chatID := -1000000000000 - (xo.RandomInt64() & 0x7fffffff)

	t.Cleanup(func() {
		_, _ = model.ent.RecapLanguageVariants.
			Delete().
			Where(recaplanguagevariants.ChatIDEQ(chatID)).
			Exec(context.Background())
	})

	return chatID
}

func TestNewRecapLanguageVariantToken(t *testing.T) {
	urlSafePattern := regexp.MustCompile(`^[A-Za-z0-9_-]{12}$`)
	seen := make(map[string]struct{}, 32)

	for i := 0; i < 32; i++ {
		token, err := NewRecapLanguageVariantToken()
		require.NoError(t, err)
		assert.Regexp(t, urlSafePattern, token)
		assert.LessOrEqual(t, len("rl:"+token+":zh-TW"), 64)

		_, duplicate := seen[token]
		assert.False(t, duplicate, "generated tokens must be unique")

		seen[token] = struct{}{}
	}
}

func TestSaveAndFindRecapLanguageVariants(t *testing.T) {
	ctx := context.Background()
	chatID := newVariantTestChatID(t)

	explicitToken, err := NewRecapLanguageVariantToken()
	require.NoError(t, err)

	repeatedDetail := strings.Repeat("- Discussed release plan and deployment checklist [1](https://t.me/c/123456/789)\n", 15)
	variants := map[string]string{
		i18n.LanguageEnglish:            "<details><summary>Condensed summary</summary>\n\n**Overview**: Ship it.\n</details>\n\n<details><summary>Detailed summary</summary>\n\n" + repeatedDetail + "</details>",
		i18n.LanguageTraditionalChinese: "<details><summary>濃縮總結</summary>\n\n**總覽**：準備上線。\n</details>\n\n<details><summary>詳細總結</summary>\n\n" + strings.Repeat("- 討論發布計畫與部署清單 [1](https://t.me/c/123456/789)\n", 15) + "</details>",
		i18n.LanguageSimplifiedChinese:  "<details><summary>浓缩总结</summary>\n\n**总览**：准备上线。\n</details>\n\n<details><summary>详细总结</summary>\n\n" + strings.Repeat("- 讨论发布计划与部署清单 [1](https://t.me/c/123456/789)\n", 15) + "</details>",
	}

	before := time.Now().UnixMilli()

	saved, err := model.SaveRecapLanguageVariants(ctx, SaveRecapLanguageVariantsParams{
		Token:           explicitToken,
		ChatID:          chatID,
		DefaultLanguage: i18n.LanguageTraditionalChinese,
		Variants:        variants,
	})
	require.NoError(t, err)
	require.NotNil(t, saved)

	after := time.Now().UnixMilli()

	assert.Equal(t, explicitToken, saved.Token)
	assert.Equal(t, chatID, saved.ChatID)
	assert.Equal(t, i18n.LanguageTraditionalChinese, saved.DefaultLanguage)
	assert.Equal(t, variants, saved.Variants)
	assert.GreaterOrEqual(t, saved.CreatedAt, before)
	assert.LessOrEqual(t, saved.CreatedAt, after)

	// Mutating the caller map must not alter the returned set.
	variants[i18n.LanguageEnglish] = "mutated"

	assert.NotEqual(t, "mutated", saved.Variants[i18n.LanguageEnglish])

	loaded, found, err := model.FindRecapLanguageVariantsByToken(ctx, explicitToken)
	require.NoError(t, err)
	require.True(t, found)
	require.NotNil(t, loaded)
	assert.Equal(t, saved, loaded)

	// Verify the Postgres row actually stores gzip-compressed JSON smaller than the raw JSON.
	row, err := model.ent.RecapLanguageVariants.
		Query().
		Where(recaplanguagevariants.TokenEQ(explicitToken)).
		Only(ctx)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(row.VariantsGzip), 2)
	assert.Equal(t, byte(0x1f), row.VariantsGzip[0], "must begin with gzip magic byte 0x1f")
	assert.Equal(t, byte(0x8b), row.VariantsGzip[1], "must begin with gzip magic byte 0x8b")

	rawJSON, err := json.Marshal(saved.Variants)
	require.NoError(t, err)
	assert.Less(t, len(row.VariantsGzip), len(rawJSON), "gzip payload should compress repetitive rich markdown")

	gzReader, err := gzip.NewReader(bytes.NewReader(row.VariantsGzip))
	require.NoError(t, err)

	decompressed, err := io.ReadAll(gzReader)
	require.NoError(t, err)
	require.NoError(t, gzReader.Close())

	var decoded map[string]string

	require.NoError(t, json.Unmarshal(decompressed, &decoded))
	assert.Equal(t, saved.Variants, decoded)

	// Auto-generating a token when Token is omitted.
	autoSaved, err := model.SaveRecapLanguageVariants(ctx, SaveRecapLanguageVariantsParams{
		ChatID:          chatID,
		DefaultLanguage: i18n.LanguageEnglish,
		Variants: map[string]string{
			i18n.LanguageEnglish: "English recap",
		},
	})
	require.NoError(t, err)
	require.NotNil(t, autoSaved)
	assert.Len(t, autoSaved.Token, 12)
	assert.NotEqual(t, explicitToken, autoSaved.Token)

	autoLoaded, found, err := model.FindRecapLanguageVariantsByToken(ctx, autoSaved.Token)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, autoSaved, autoLoaded)
}

func TestFindRecapLanguageVariantsByTokenNotFound(t *testing.T) {
	ctx := context.Background()

	for _, token := range []string{"", "   ", "missing_tok1"} {
		got, found, err := model.FindRecapLanguageVariantsByToken(ctx, token)
		require.NoError(t, err, "token=%q", token)
		assert.False(t, found, "token=%q", token)
		assert.Nil(t, got, "token=%q", token)
	}
}

func TestSaveRecapLanguageVariantsValidation(t *testing.T) {
	ctx := context.Background()
	chatID := newVariantTestChatID(t)

	validVariants := map[string]string{
		i18n.LanguageEnglish: "English recap",
	}

	tests := []struct {
		name   string
		params SaveRecapLanguageVariantsParams
	}{
		{
			name: "empty variants map",
			params: SaveRecapLanguageVariantsParams{
				ChatID:          chatID,
				DefaultLanguage: i18n.LanguageEnglish,
				Variants:        map[string]string{},
			},
		},
		{
			name: "empty default language",
			params: SaveRecapLanguageVariantsParams{
				ChatID:          chatID,
				DefaultLanguage: "",
				Variants:        validVariants,
			},
		},
		{
			name: "unsupported default language",
			params: SaveRecapLanguageVariantsParams{
				ChatID:          chatID,
				DefaultLanguage: "fr",
				Variants:        validVariants,
			},
		},
		{
			name: "unsupported variant language key",
			params: SaveRecapLanguageVariantsParams{
				ChatID:          chatID,
				DefaultLanguage: i18n.LanguageEnglish,
				Variants: map[string]string{
					i18n.LanguageEnglish: "English recap",
					"ja":                 "日本語",
				},
			},
		},
		{
			name: "blank variant markdown",
			params: SaveRecapLanguageVariantsParams{
				ChatID:          chatID,
				DefaultLanguage: i18n.LanguageEnglish,
				Variants: map[string]string{
					i18n.LanguageEnglish: "   \n\t ",
				},
			},
		},
		{
			name: "default language missing from variants",
			params: SaveRecapLanguageVariantsParams{
				ChatID:          chatID,
				DefaultLanguage: i18n.LanguageTraditionalChinese,
				Variants:        validVariants,
			},
		},
		{
			name: "token contains callback delimiter",
			params: SaveRecapLanguageVariantsParams{
				Token:           "bad:token",
				ChatID:          chatID,
				DefaultLanguage: i18n.LanguageEnglish,
				Variants:        validVariants,
			},
		},
		{
			name: "token contains whitespace",
			params: SaveRecapLanguageVariantsParams{
				Token:           "bad token",
				ChatID:          chatID,
				DefaultLanguage: i18n.LanguageEnglish,
				Variants:        validVariants,
			},
		},
		{
			name: "token exceeds max length",
			params: SaveRecapLanguageVariantsParams{
				Token:           strings.Repeat("a", maxRecapLanguageVariantTokenLen+1),
				ChatID:          chatID,
				DefaultLanguage: i18n.LanguageEnglish,
				Variants:        validVariants,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			saved, err := model.SaveRecapLanguageVariants(ctx, tt.params)
			require.Error(t, err)
			assert.Nil(t, saved)
		})
	}

	t.Run("duplicate token fails cleanly", func(t *testing.T) {
		token, err := NewRecapLanguageVariantToken()
		require.NoError(t, err)

		_, err = model.SaveRecapLanguageVariants(ctx, SaveRecapLanguageVariantsParams{
			Token:           token,
			ChatID:          chatID,
			DefaultLanguage: i18n.LanguageEnglish,
			Variants:        validVariants,
		})
		require.NoError(t, err)

		dup, err := model.SaveRecapLanguageVariants(ctx, SaveRecapLanguageVariantsParams{
			Token:           token,
			ChatID:          chatID,
			DefaultLanguage: i18n.LanguageEnglish,
			Variants:        validVariants,
		})
		require.Error(t, err)
		assert.Nil(t, dup)
	})
}

func TestFindRecapLanguageVariantsByTokenCorruptAndOversizedPayload(t *testing.T) {
	ctx := context.Background()
	chatID := newVariantTestChatID(t)

	gzipBytes := func(t *testing.T, raw []byte) []byte {
		t.Helper()

		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		_, err := gz.Write(raw)
		require.NoError(t, err)
		require.NoError(t, gz.Close())

		return buf.Bytes()
	}

	tests := []struct {
		name    string
		payload []byte
	}{
		{
			name:    "empty bytes",
			payload: []byte{},
		},
		{
			name:    "not gzip data",
			payload: []byte("plain non-gzip text"),
		},
		{
			name:    "gzip of invalid json",
			payload: gzipBytes(t, []byte("{not valid json")),
		},
		{
			name:    "gzip of empty json object",
			payload: gzipBytes(t, []byte("{}")),
		},
		{
			name:    "gzip bomb exceeding decompression limit",
			payload: gzipBytes(t, bytes.Repeat([]byte("a"), maxRecapLanguageVariantsJSONBytes+64)),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			token, err := NewRecapLanguageVariantToken()
			require.NoError(t, err)

			_, err = model.ent.RecapLanguageVariants.
				Create().
				SetToken(token).
				SetChatID(chatID).
				SetDefaultLanguage(i18n.LanguageEnglish).
				SetVariantsGzip(tt.payload).
				Save(ctx)
			require.NoError(t, err)

			loaded, found, err := model.FindRecapLanguageVariantsByToken(ctx, token)
			require.Error(t, err)
			assert.False(t, found)
			assert.Nil(t, loaded)
		})
	}
}

func TestDeleteAllRecapLanguageVariantsByChatID(t *testing.T) {
	ctx := context.Background()
	targetChatID := newVariantTestChatID(t)
	otherChatID := newVariantTestChatID(t)

	first, err := model.SaveRecapLanguageVariants(ctx, SaveRecapLanguageVariantsParams{
		ChatID:          targetChatID,
		DefaultLanguage: i18n.LanguageEnglish,
		Variants: map[string]string{
			i18n.LanguageEnglish: "part 1",
		},
	})
	require.NoError(t, err)

	second, err := model.SaveRecapLanguageVariants(ctx, SaveRecapLanguageVariantsParams{
		ChatID:          targetChatID,
		DefaultLanguage: i18n.LanguageEnglish,
		Variants: map[string]string{
			i18n.LanguageEnglish: "part 2",
		},
	})
	require.NoError(t, err)

	other, err := model.SaveRecapLanguageVariants(ctx, SaveRecapLanguageVariantsParams{
		ChatID:          otherChatID,
		DefaultLanguage: i18n.LanguageTraditionalChinese,
		Variants: map[string]string{
			i18n.LanguageTraditionalChinese: "other group recap",
		},
	})
	require.NoError(t, err)

	require.NoError(t, model.DeleteAllRecapLanguageVariantsByChatID(targetChatID))

	for _, token := range []string{first.Token, second.Token} {
		loaded, found, err := model.FindRecapLanguageVariantsByToken(ctx, token)
		require.NoError(t, err)
		assert.False(t, found)
		assert.Nil(t, loaded)
	}

	remaining, found, err := model.FindRecapLanguageVariantsByToken(ctx, other.Token)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, other, remaining)

	// Deleting again when no rows exist is a clean no-op.
	require.NoError(t, model.DeleteAllRecapLanguageVariantsByChatID(targetChatID))
}

func TestMigrateRecapLanguageVariantsOfChatFromChatIDToChatID(t *testing.T) {
	ctx := context.Background()
	fromChatID := newVariantTestChatID(t)
	toChatID := newVariantTestChatID(t)
	unrelatedChatID := newVariantTestChatID(t)

	first, err := model.SaveRecapLanguageVariants(ctx, SaveRecapLanguageVariantsParams{
		ChatID:          fromChatID,
		DefaultLanguage: i18n.LanguageEnglish,
		Variants: map[string]string{
			i18n.LanguageEnglish:            "en 1",
			i18n.LanguageTraditionalChinese: "zh-TW 1",
		},
	})
	require.NoError(t, err)

	second, err := model.SaveRecapLanguageVariants(ctx, SaveRecapLanguageVariantsParams{
		ChatID:          fromChatID,
		DefaultLanguage: i18n.LanguageSimplifiedChinese,
		Variants: map[string]string{
			i18n.LanguageSimplifiedChinese: "zh-CN 2",
		},
	})
	require.NoError(t, err)

	unrelated, err := model.SaveRecapLanguageVariants(ctx, SaveRecapLanguageVariantsParams{
		ChatID:          unrelatedChatID,
		DefaultLanguage: i18n.LanguageEnglish,
		Variants: map[string]string{
			i18n.LanguageEnglish: "untouched",
		},
	})
	require.NoError(t, err)

	require.NoError(t, model.MigrateRecapLanguageVariantsOfChatFromChatIDToChatID(fromChatID, toChatID))

	loadedFirst, found, err := model.FindRecapLanguageVariantsByToken(ctx, first.Token)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, toChatID, loadedFirst.ChatID)
	assert.Equal(t, first.Variants, loadedFirst.Variants)
	assert.Equal(t, first.DefaultLanguage, loadedFirst.DefaultLanguage)

	loadedSecond, found, err := model.FindRecapLanguageVariantsByToken(ctx, second.Token)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, toChatID, loadedSecond.ChatID)
	assert.Equal(t, second.Variants, loadedSecond.Variants)

	loadedUnrelated, found, err := model.FindRecapLanguageVariantsByToken(ctx, unrelated.Token)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, unrelatedChatID, loadedUnrelated.ChatID)

	// Deleting the old chat ID no longer affects the migrated rows.
	require.NoError(t, model.DeleteAllRecapLanguageVariantsByChatID(fromChatID))

	_, found, err = model.FindRecapLanguageVariantsByToken(ctx, first.Token)
	require.NoError(t, err)
	assert.True(t, found)
}

func TestRecapLanguageTokenValidationAgreesAcrossBuildParseSaveAndFind(t *testing.T) {
	ctx := context.Background()
	chatID := newVariantTestChatID(t)
	validVariants := map[string]string{
		i18n.LanguageEnglish: "English recap",
	}

	// nil-ent model proves malformed tokens are rejected before ever querying Postgres.
	nilEntModel := &Model{}

	cases := []struct {
		name  string
		value string
		valid bool
	}{
		{name: "standard url-safe token", value: "Ab09_-zZ1234", valid: true},
		{name: "max 48-byte url-safe token", value: strings.Repeat("a", maxRecapLanguageVariantTokenLen), valid: true},
		{name: "49-byte overlong token", value: strings.Repeat("a", maxRecapLanguageVariantTokenLen+1), valid: false},
		{name: "contains slash", value: "bad/token", valid: false},
		{name: "contains ampersand", value: "bad&token", valid: false},
		{name: "contains angle bracket", value: "bad<token>", valid: false},
		{name: "contains quote", value: `bad"token`, valid: false},
		{name: "contains non-ASCII", value: "中文token", valid: false},
		{name: "contains colon", value: "bad:token", valid: false},
		{name: "contains space", value: "bad token", valid: false},
		{name: "empty token", value: "", valid: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			built, buildErr := BuildRecapLanguageCallbackData(tc.value, i18n.LanguageEnglish)
			parsedTok, parsedLang, parseOK := ParseRecapLanguageCallbackData(RecapLanguageCallbackPrefix + tc.value + ":" + i18n.LanguageEnglish)

			if tc.valid {
				require.NoError(t, buildErr)
				assert.Equal(t, RecapLanguageCallbackPrefix+tc.value+":"+i18n.LanguageEnglish, built)
				assert.True(t, parseOK)
				assert.Equal(t, tc.value, parsedTok)
				assert.Equal(t, i18n.LanguageEnglish, parsedLang)

				saved, saveErr := model.SaveRecapLanguageVariants(ctx, SaveRecapLanguageVariantsParams{
					Token:           tc.value,
					ChatID:          chatID,
					DefaultLanguage: i18n.LanguageEnglish,
					Variants:        validVariants,
				})
				require.NoError(t, saveErr)
				assert.Equal(t, tc.value, saved.Token)

				return
			}

			require.Error(t, buildErr)
			assert.False(t, parseOK)

			if tc.value != "" {
				saved, saveErr := model.SaveRecapLanguageVariants(ctx, SaveRecapLanguageVariantsParams{
					Token:           tc.value,
					ChatID:          chatID,
					DefaultLanguage: i18n.LanguageEnglish,
					Variants:        validVariants,
				})
				require.Error(t, saveErr)
				assert.Nil(t, saved)
			}

			got, found, findErr := nilEntModel.FindRecapLanguageVariantsByToken(ctx, tc.value)
			require.NoError(t, findErr, "malformed token must return (nil, false, nil) before hitting datastore")
			assert.False(t, found)
			assert.Nil(t, got)
		})
	}
}
