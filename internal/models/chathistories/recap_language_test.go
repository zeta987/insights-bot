package chathistories

import (
	"context"
	"strings"
	"testing"

	goopenai "github.com/sashabaranov/go-openai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nekomeowww/insights-bot/ent"
	"github.com/nekomeowww/insights-bot/ent/logchathistoriesrecap"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
	"github.com/nekomeowww/xo"
)

func TestSummarizeRecapWindowUsesTargetLanguageOverGlobalConfig(t *testing.T) {
	f := newReuseTestFixture(t)
	f.model.config.OpenAI.ChatHistoriesSummarizationLanguage = "Simplified Chinese"
	f.openAI.SummarizeChatHistoriesReturns(completion("## Topic\n\n- Decision {{tg-ref:1}}"), nil)

	logID, _, _, err := f.model.SummarizeRecapWindow(f.chatID, telegram.ChatTypeSuperGroup, f.window(), i18n.LanguageTraditionalChinese)
	require.NoError(t, err)

	_, _, gotLang := f.openAI.SummarizeChatHistoriesArgsForCall(0)
	assert.Equal(t, i18n.LanguageTraditionalChinese, gotLang)
	assert.Equal(t, i18n.LanguageTraditionalChinese, f.savedRecap(logID).Language)

	// Empty or unsupported language defaults to canonical "en", ignoring global config.
	defaultLogID, _, _, err := f.model.SummarizeRecapWindow(f.chatID, telegram.ChatTypeSuperGroup, f.window(), "")
	require.NoError(t, err)

	_, _, gotDefaultLang := f.openAI.SummarizeChatHistoriesArgsForCall(1)
	assert.Equal(t, i18n.LanguageEnglish, gotDefaultLang)
	assert.Equal(t, i18n.LanguageEnglish, f.savedRecap(defaultLogID).Language)
}

func TestSummarizeRecapWindowReusingRecapsFiltersByLanguage(t *testing.T) {
	t.Run("reuses only matching language and propagates language to summarize and merge", func(t *testing.T) {
		f := newReuseTestFixture(t)
		f.model.config.OpenAI.ChatHistoriesSummarizationLanguage = "Simplified Chinese"

		// Legacy row (empty language) and different-language row must not be mixed in.
		f.saveRecap(101, 110, "## Legacy\n\n- Old legacy [1]("+f.link(101)+")", func(c *ent.LogChatHistoriesRecapCreate) {
			c.SetLanguage("")
		})
		f.saveRecap(101, 110, "## 简体\n\n- 简体结论 [1]("+f.link(102)+")", func(c *ent.LogChatHistoriesRecapCreate) {
			c.SetLanguage(i18n.LanguageSimplifiedChinese)
		})
		f.saveRecap(101, 110, "## 繁體\n\n- 繁體結論 [1]("+f.link(103)+")", func(c *ent.LogChatHistoriesRecapCreate) {
			c.SetLanguage(i18n.LanguageTraditionalChinese)
		})

		f.openAI.SummarizeChatHistoriesStub = func(_ context.Context, _ string, lang string) (*goopenai.ChatCompletionResponse, error) {
			assert.Equal(t, i18n.LanguageTraditionalChinese, lang)
			return completion("## 新話題\n\n- 新結論 {{tg-ref:2}}"), nil
		}
		f.openAI.MergeChatHistoriesRecapsStub = func(_ context.Context, parts []string, lang string) (*goopenai.ChatCompletionResponse, error) {
			assert.Equal(t, i18n.LanguageTraditionalChinese, lang)

			joined := strings.Join(parts, "\n")
			assert.Contains(t, joined, "繁體結論")
			assert.NotContains(t, joined, "简体结论")
			assert.NotContains(t, joined, "Old legacy")

			return completion("## 合併\n\n- 繁體結論 {{tg-ref:1}}\n- 新結論 {{tg-ref:2}}"), nil
		}

		result, err := f.model.SummarizeRecapWindowReusingRecaps(f.chatID, telegram.ChatTypeSuperGroup, f.window(), i18n.LanguageTraditionalChinese)
		require.NoError(t, err)
		require.NotNil(t, result.Reuse)
		assert.Equal(t, 1, result.Reuse.ReusedRecaps)
		assert.Equal(t, 1, f.openAI.SummarizeChatHistoriesCallCount())
		assert.Equal(t, 1, f.openAI.MergeChatHistoriesRecapsCallCount())
		assert.Equal(t, i18n.LanguageTraditionalChinese, f.savedRecap(result.LogID).Language)
	})

	t.Run("does not reuse prior summaries after group switches language or for legacy rows", func(t *testing.T) {
		f := newReuseTestFixture(t)
		f.model.config.OpenAI.ChatHistoriesSummarizationLanguage = "Simplified Chinese"

		f.saveRecap(101, 110, "## Legacy\n\n- Legacy item [1]("+f.link(101)+")", func(c *ent.LogChatHistoriesRecapCreate) {
			c.SetLanguage("")
		})
		f.saveRecap(101, 110, "## 繁體\n\n- 繁體結論 [1]("+f.link(103)+")", func(c *ent.LogChatHistoriesRecapCreate) {
			c.SetLanguage(i18n.LanguageTraditionalChinese)
		})

		f.openAI.SummarizeChatHistoriesReturns(completion("## Fresh English\n\n- All messages {{tg-ref:1}}"), nil)

		result, err := f.model.SummarizeRecapWindowReusingRecaps(f.chatID, telegram.ChatTypeSuperGroup, f.window(), i18n.LanguageEnglish)
		require.NoError(t, err)
		assert.Nil(t, result.Reuse)
		assert.Zero(t, f.openAI.MergeChatHistoriesRecapsCallCount())
		require.Equal(t, 1, f.openAI.SummarizeChatHistoriesCallCount())

		_, prompt, gotLang := f.openAI.SummarizeChatHistoriesArgsForCall(0)
		assert.Equal(t, i18n.LanguageEnglish, gotLang)
		assert.Contains(t, prompt, "message 101")
		assert.Contains(t, prompt, "message 115")
		assert.Equal(t, i18n.LanguageEnglish, f.savedRecap(result.LogID).Language)
	})
}

func TestGenSarcasticCondensedAndGenRecapCondensedPropagateLanguage(t *testing.T) {
	f := newReuseTestFixture(t)
	f.openAI.SarcasticCondenseReturns("overview", nil)

	_, _, err := f.model.GenSarcasticCondensed(f.chatID, f.histories, i18n.LanguageTraditionalChinese)
	require.NoError(t, err)
	_, _, lang0 := f.openAI.SarcasticCondenseArgsForCall(0)
	assert.Equal(t, i18n.LanguageTraditionalChinese, lang0)

	_, _, err = f.model.GenRecapCondensed(f.chatID, f.histories, &ManualRecapResult{
		Reuse:           &RecapReuse{ReusedRecaps: 1},
		CondensedSource: "## Merged\n\n- Point",
	}, i18n.LanguageSimplifiedChinese)
	require.NoError(t, err)
	_, _, lang1 := f.openAI.SarcasticCondenseArgsForCall(1)
	assert.Equal(t, i18n.LanguageSimplifiedChinese, lang1)

	_, _, err = f.model.GenSarcasticCondensedFromText(f.chatID, "Alice: hello", "")
	require.NoError(t, err)
	_, _, lang2 := f.openAI.SarcasticCondenseArgsForCall(2)
	assert.Equal(t, i18n.LanguageEnglish, lang2)
}

func TestSummarizePrivateForwardedChatHistoriesPropagatesLanguage(t *testing.T) {
	f := newReuseTestFixture(t)
	f.model.config.OpenAI.ChatHistoriesSummarizationLanguage = "Simplified Chinese"
	f.openAI.SummarizeChatHistoriesReturns(completion("## 轉傳話題\n\n- 重點"), nil)

	userID := 1 + xo.RandomInt64()%1000000000
	histories := []telegramPrivateForwardedReplayChatHistory{
		{MessageID: 1, ActorDisplayName: "Alice", Text: "hello"},
	}

	summaries, _, err := f.model.SummarizePrivateForwardedChatHistories(userID, histories, i18n.LanguageTraditionalChinese)
	require.NoError(t, err)
	require.Len(t, summaries, 1)

	_, _, gotLang := f.openAI.SummarizeChatHistoriesArgsForCall(0)
	assert.Equal(t, i18n.LanguageTraditionalChinese, gotLang)

	saved, err := f.model.ent.LogChatHistoriesRecap.Query().
		Where(
			logchathistoriesrecap.ChatID(userID),
			logchathistoriesrecap.RecapType(int(RecapTypeForPrivateForwarded)),
		).
		Only(context.Background())
	require.NoError(t, err)
	assert.Equal(t, i18n.LanguageTraditionalChinese, saved.Language)
}
