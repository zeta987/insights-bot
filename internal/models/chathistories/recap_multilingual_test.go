package chathistories

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nekomeowww/insights-bot/ent"
	"github.com/nekomeowww/insights-bot/ent/recaplanguagevariants"
	"github.com/nekomeowww/insights-bot/internal/configs"
	"github.com/nekomeowww/insights-bot/internal/datastore"
	"github.com/nekomeowww/insights-bot/internal/thirdparty/openai"
	"github.com/nekomeowww/insights-bot/internal/thirdparty/openai/openaimock"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/tutils"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
)

func TestSummarizeRecapWindowPreservesUnresolvedMarkersAndReferenceMap(t *testing.T) {
	t.Run("fresh window summary preserves unresolved markers and virtual-to-real map", func(t *testing.T) {
		f := newReuseTestFixture(t)
		f.openAI.SummarizeChatHistoriesReturns(completion("## Release\n\n- Compare a | b {{tg-ref:1}}"), nil)

		res, err := f.model.SummarizeRecapWindowWithReferences(f.chatID, telegram.ChatTypeSuperGroup, f.window(), i18n.LanguageEnglish)
		require.NoError(t, err)
		require.Len(t, res.Summaries, 1)
		require.Len(t, res.UnresolvedSummaries, 1)

		assert.Contains(t, res.Summaries[0], "[1]("+f.link(101)+")")
		assert.Contains(t, res.Summaries[0], `a \| b`)
		assert.Contains(t, res.UnresolvedSummaries[0], "{{tg-ref:1}}")
		assert.NotContains(t, res.UnresolvedSummaries[0], "https://t.me/")
		assert.Equal(t, int64(101), res.VirtualToReal[1])

		roundTrip := ResolveRichRecapReferences(
			SanitizeDetailedRecapMarkdown(res.UnresolvedSummaries[0]),
			f.chatID,
			telegram.ChatTypeSuperGroup,
			res.VirtualToReal,
		)
		assert.Equal(t, res.Summaries[0], roundTrip)
	})

	t.Run("reused and merged recap preserves unresolved markers and virtual-to-real map", func(t *testing.T) {
		f := newReuseTestFixture(t)
		f.saveRecap(101, 110, "## Earlier\n\n- Agreed on spec [1]("+f.link(103)+")", func(c *ent.LogChatHistoriesRecapCreate) {
			c.SetLanguage(i18n.LanguageEnglish)
		})

		f.openAI.SummarizeChatHistoriesReturns(completion("## New\n\n- Shipped patch {{tg-ref:2}}"), nil)
		f.openAI.MergeChatHistoriesRecapsReturns(completion("## Merged\n\n- Agreed on spec {{tg-ref:1}}\n- Shipped patch {{tg-ref:2}}"), nil)

		res, err := f.model.SummarizeRecapWindowReusingRecaps(f.chatID, telegram.ChatTypeSuperGroup, f.window(), i18n.LanguageEnglish)
		require.NoError(t, err)
		require.NotNil(t, res.Reuse)
		require.Len(t, res.Summaries, 1)
		require.Len(t, res.UnresolvedSummaries, 1)

		assert.Contains(t, res.Summaries[0], "[1]("+f.link(103)+")")
		assert.Contains(t, res.UnresolvedSummaries[0], "{{tg-ref:1}}")
		assert.Contains(t, res.UnresolvedSummaries[0], "{{tg-ref:2}}")
		assert.NotContains(t, res.UnresolvedSummaries[0], "https://t.me/")
		assert.Equal(t, int64(103), res.VirtualToReal[1])

		roundTrip := ResolveRichRecapReferences(
			SanitizeDetailedRecapMarkdown(res.UnresolvedSummaries[0]),
			f.chatID,
			telegram.ChatTypeSuperGroup,
			res.VirtualToReal,
		)
		assert.Equal(t, res.Summaries[0], roundTrip)
	})
}

func countSavedVariantRows(t *testing.T, chatID int64) int {
	t.Helper()

	count, err := model.ent.RecapLanguageVariants.
		Query().
		Where(recaplanguagevariants.ChatIDEQ(chatID)).
		Count(context.Background())
	require.NoError(t, err)

	return count
}

func TestPrepareGroupMultilingualRecapTranslatesConcurrentlyAndPersistsVariants(t *testing.T) {
	chatID := newVariantTestChatID(t)
	chatPath := formatChatID(chatID)
	localizer := testRecapLocale(t, i18n.LanguageEnglish).I18n

	openAI := &openaimock.MockClient{}
	openAI.GetRecapTranslationModelNameReturns("gemini-3.5-flash-lite")

	var (
		mu             sync.Mutex
		startedCount   int
		bothStarted    = make(chan struct{})
		receivedInputs = make(map[string]openai.RecapTranslationRequest)
	)

	openAI.TranslateRecapStub = func(_ context.Context, req openai.RecapTranslationRequest) (*openai.RecapTranslationResult, error) {
		mu.Lock()
		receivedInputs[req.TargetLanguage] = req
		startedCount++

		if startedCount == 2 {
			close(bothStarted)
		}
		mu.Unlock()

		select {
		case <-bothStarted:
		case <-time.After(3 * time.Second):
			return nil, errors.New("translations did not run concurrently")
		}

		switch req.TargetLanguage {
		case i18n.LanguageTraditionalChinese:
			return &openai.RecapTranslationResult{
				TargetLanguage: req.TargetLanguage,
				Condensed:      "**總覽**：團隊敲定發布計畫。",
				DetailedParts:  []string{"## 發布\n\n- 確認部署流程 {{tg-ref:1}}"},
			}, nil
		case i18n.LanguageSimplifiedChinese:
			return &openai.RecapTranslationResult{
				TargetLanguage: req.TargetLanguage,
				Condensed:      "**总览**：团队敲定发布计划。",
				DetailedParts:  []string{"## 发布\n\n- 确认部署流程 {{tg-ref:1}}"},
			}, nil
		default:
			return nil, fmt.Errorf("unexpected target language %q", req.TargetLanguage)
		}
	}

	testModel := &Model{
		logger: model.logger,
		ent:    model.ent,
		openAI: openAI,
	}

	prepared := testModel.PrepareGroupMultilingualRecap(context.Background(), PrepareGroupMultilingualRecapParams{
		ChatID:          chatID,
		ChatType:        telegram.ChatTypeSuperGroup,
		DefaultLanguage: i18n.LanguageEnglish,
		I18n:            localizer,
		SummaryTemplate: RichRecapSummaryConfig{
			Title:     "Release Squad",
			Hours:     6,
			Automatic: true,
			CondensedTrace: &openai.CondensedExecutionTrace{
				Generation: openai.GenerationModelExecutionTrace{PrimaryUsedModel: "condensed-model"},
			},
			RecapTrace: &openai.RecapExecutionTrace{
				Generation: openai.GenerationModelExecutionTrace{PrimaryUsedModel: "detail-model"},
			},
		},
		CondensedSummary:  "**Overview**: The team finalized the release plan.",
		DetailedSummaries: []string{"## Release\n\n- Confirmed deployment steps {{tg-ref:1}}"},
		VirtualToReal:     map[int64]int64{1: 505},
	})

	require.Equal(t, 2, openAI.TranslateRecapCallCount())
	require.Len(t, prepared.Parts, 1)
	require.Len(t, prepared.PartVariants, 1)
	assert.Equal(t, i18n.LanguageEnglish, prepared.DefaultLanguage)
	assert.Equal(t, []string{i18n.LanguageEnglish, i18n.LanguageTraditionalChinese, i18n.LanguageSimplifiedChinese}, prepared.AvailableLanguages)

	// Confirm pre-translation ran BEFORE {{tg-ref:...}} placeholder expansion.
	for _, targetLang := range []string{i18n.LanguageTraditionalChinese, i18n.LanguageSimplifiedChinese} {
		req, ok := receivedInputs[targetLang]
		require.True(t, ok, "missing translation call for %s", targetLang)
		assert.Equal(t, i18n.LanguageEnglish, req.SourceLanguage)
		require.Len(t, req.DetailedParts, 1)
		assert.Contains(t, req.DetailedParts[0], "{{tg-ref:1}}")
		assert.NotContains(t, req.DetailedParts[0], "https://t.me/")
	}

	token := prepared.PartVariants[0].Token
	require.NotEmpty(t, token)

	expectedLink := fmt.Sprintf("[1](https://t.me/c/%s/505)", chatPath)

	// Verify persisted variants in Postgres match every localized variant.
	loaded, found, err := testModel.FindRecapLanguageVariantsByToken(context.Background(), token)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, chatID, loaded.ChatID)
	assert.Equal(t, i18n.LanguageEnglish, loaded.DefaultLanguage)
	assert.Equal(t, prepared.Parts[0], loaded.Variants[i18n.LanguageEnglish])

	assert.Contains(t, loaded.Variants[i18n.LanguageEnglish], expectedLink)
	assert.Contains(t, loaded.Variants[i18n.LanguageEnglish], "Translation model: "+EscapeRichMarkdownText("gemini-3.5-flash-lite"))
	assert.Contains(t, loaded.Variants[i18n.LanguageEnglish], fmt.Sprintf(`data="rl:%s:zh-TW">🔄 繁體中文</tg-button>`, token))

	assert.Contains(t, loaded.Variants[i18n.LanguageTraditionalChinese], expectedLink)
	assert.Contains(t, loaded.Variants[i18n.LanguageTraditionalChinese], "濃縮總結")
	assert.Contains(t, loaded.Variants[i18n.LanguageTraditionalChinese], "翻譯模型："+EscapeRichMarkdownText("gemini-3.5-flash-lite"))
	assert.Contains(t, loaded.Variants[i18n.LanguageTraditionalChinese], fmt.Sprintf(`data="rl:%s:zh-CN">🔄 简体中文</tg-button>`, token))

	assert.Contains(t, loaded.Variants[i18n.LanguageSimplifiedChinese], expectedLink)
	assert.Contains(t, loaded.Variants[i18n.LanguageSimplifiedChinese], "浓缩总结")
	assert.Contains(t, loaded.Variants[i18n.LanguageSimplifiedChinese], "翻译模型："+EscapeRichMarkdownText("gemini-3.5-flash-lite"))
	assert.Contains(t, loaded.Variants[i18n.LanguageSimplifiedChinese], fmt.Sprintf(`data="rl:%s:en">🔄 English</tg-button>`, token))
}

func TestPrepareGroupMultilingualRecapDegradesGracefully(t *testing.T) {
	localizer := testRecapLocale(t, i18n.LanguageEnglish).I18n

	t.Run("one target language fails keeps remaining two languages", func(t *testing.T) {
		chatID := newVariantTestChatID(t)
		openAI := &openaimock.MockClient{}
		openAI.GetRecapTranslationModelNameReturns("gemini-3.5-flash-lite")
		openAI.TranslateRecapStub = func(_ context.Context, req openai.RecapTranslationRequest) (*openai.RecapTranslationResult, error) {
			if req.TargetLanguage == i18n.LanguageTraditionalChinese {
				return nil, errors.New("check model rejected zh-TW")
			}

			return &openai.RecapTranslationResult{
				TargetLanguage: req.TargetLanguage,
				Condensed:      "**总览**：顺利交付。",
				DetailedParts:  []string{"## 进度\n\n- 完成测试 {{tg-ref:1}}"},
			}, nil
		}

		testModel := &Model{logger: model.logger, ent: model.ent, openAI: openAI}
		prepared := testModel.PrepareGroupMultilingualRecap(context.Background(), PrepareGroupMultilingualRecapParams{
			ChatID:            chatID,
			ChatType:          telegram.ChatTypeSuperGroup,
			DefaultLanguage:   i18n.LanguageEnglish,
			I18n:              localizer,
			SummaryTemplate:   RichRecapSummaryConfig{Title: "Degrade Group", Hours: 6, Automatic: true},
			CondensedSummary:  "**Overview**: Delivered cleanly.",
			DetailedSummaries: []string{"## Progress\n\n- Finished tests {{tg-ref:1}}"},
			VirtualToReal:     map[int64]int64{1: 77},
		})

		require.Len(t, prepared.Parts, 1)
		require.Len(t, prepared.PartVariants, 1)
		assert.Equal(t, []string{i18n.LanguageEnglish, i18n.LanguageSimplifiedChinese}, prepared.AvailableLanguages)

		token := prepared.PartVariants[0].Token
		assert.Contains(t, prepared.Parts[0], fmt.Sprintf(`data="rl:%s:zh-CN">🔄 简体中文</tg-button>`, token))

		loaded, found, err := testModel.FindRecapLanguageVariantsByToken(context.Background(), token)
		require.NoError(t, err)
		require.True(t, found)
		assert.Len(t, loaded.Variants, 2)
		assert.Contains(t, loaded.Variants, i18n.LanguageEnglish)
		assert.Contains(t, loaded.Variants, i18n.LanguageSimplifiedChinese)
		assert.NotContains(t, loaded.Variants, i18n.LanguageTraditionalChinese)
	})

	t.Run("both target languages fail delivers default without button or DB row", func(t *testing.T) {
		chatID := newVariantTestChatID(t)
		openAI := &openaimock.MockClient{}
		openAI.TranslateRecapReturns(nil, errors.New("upstream unavailable"))

		testModel := &Model{logger: model.logger, ent: model.ent, openAI: openAI}
		prepared := testModel.PrepareGroupMultilingualRecap(context.Background(), PrepareGroupMultilingualRecapParams{
			ChatID:            chatID,
			ChatType:          telegram.ChatTypeSuperGroup,
			DefaultLanguage:   i18n.LanguageEnglish,
			I18n:              localizer,
			SummaryTemplate:   RichRecapSummaryConfig{Title: "Fallback Group", Hours: 6, Automatic: true},
			CondensedSummary:  "**Overview**: Still delivered.",
			DetailedSummaries: []string{"## Topic\n\n- Point {{tg-ref:1}}"},
			VirtualToReal:     map[int64]int64{1: 88},
		})

		require.Len(t, prepared.Parts, 1)
		assert.Empty(t, prepared.PartVariants)
		assert.Equal(t, []string{i18n.LanguageEnglish}, prepared.AvailableLanguages)
		assert.NotContains(t, prepared.Parts[0], "<tg-button-row")
		assert.Contains(t, prepared.Parts[0], "Still delivered.")
		assert.Zero(t, countSavedVariantRows(t, chatID))
	})

	t.Run("DB save failure falls back to buttonless default language so no dead button is sent", func(t *testing.T) {
		openAI := &openaimock.MockClient{}
		openAI.GetRecapTranslationModelNameReturns("gemini-3.5-flash-lite")
		openAI.TranslateRecapStub = func(_ context.Context, req openai.RecapTranslationRequest) (*openai.RecapTranslationResult, error) {
			return &openai.RecapTranslationResult{
				TargetLanguage: req.TargetLanguage,
				Condensed:      "Translated condensed",
				DetailedParts:  []string{"## Translated\n\n- Item {{tg-ref:1}}"},
			}, nil
		}

		// ent is nil so SaveRecapLanguageVariants fails cleanly.
		testModel := &Model{logger: model.logger, ent: nil, openAI: openAI}
		prepared := testModel.PrepareGroupMultilingualRecap(context.Background(), PrepareGroupMultilingualRecapParams{
			ChatID:            -100999888,
			ChatType:          telegram.ChatTypeSuperGroup,
			DefaultLanguage:   i18n.LanguageEnglish,
			I18n:              localizer,
			SummaryTemplate:   RichRecapSummaryConfig{Title: "DB Error Group", Hours: 6, Automatic: true},
			CondensedSummary:  "**Overview**: Must not have dead button.",
			DetailedSummaries: []string{"## Topic\n\n- Item {{tg-ref:1}}"},
			VirtualToReal:     map[int64]int64{1: 99},
		})

		require.Len(t, prepared.Parts, 1)
		assert.Empty(t, prepared.PartVariants)
		assert.Equal(t, []string{i18n.LanguageEnglish}, prepared.AvailableLanguages)
		assert.NotContains(t, prepared.Parts[0], "<tg-button-row")
		assert.Contains(t, prepared.Parts[0], "Must not have dead button.")
	})

	t.Run("private chat skips translation and persistence completely", func(t *testing.T) {
		chatID := newVariantTestChatID(t)
		openAI := &openaimock.MockClient{}

		testModel := &Model{logger: model.logger, ent: model.ent, openAI: openAI}
		prepared := testModel.PrepareGroupMultilingualRecap(context.Background(), PrepareGroupMultilingualRecapParams{
			ChatID:            chatID,
			ChatType:          telegram.ChatTypePrivate,
			DefaultLanguage:   i18n.LanguageEnglish,
			I18n:              localizer,
			SummaryTemplate:   RichRecapSummaryConfig{Title: "DM", Hours: 6},
			CondensedSummary:  "**Overview**: Private recap.",
			DetailedSummaries: []string{"## Private\n\n- Item"},
		})

		assert.Zero(t, openAI.TranslateRecapCallCount())
		require.Len(t, prepared.Parts, 1)
		assert.NotContains(t, prepared.Parts[0], "<tg-button-row")
		assert.Zero(t, countSavedVariantRows(t, chatID))
	})
}

func TestPrepareGroupMultilingualRecapHandlesMultiPartRecapsIndependently(t *testing.T) {
	chatID := newVariantTestChatID(t)
	localizer := testRecapLocale(t, i18n.LanguageEnglish).I18n

	// Build a detailed recap exceeding 30,000 UTF-8 bytes so it splits across 2 parts.
	largeEnglish := "## Huge Discussion\n\n" + strings.Repeat("- Long detailed note about architecture and deployment trade-offs for part splitting {{tg-ref:1}}\n", 360)
	largeTW := "## 深度討論\n\n" + strings.Repeat("- 關於架構設計與部署取捨的詳細說明，用來驗證長篇多段總結獨立切語 {{tg-ref:1}}\n", 360)
	largeCN := "## 深度讨论\n\n" + strings.Repeat("- 关于架构设计与部署取舍的详细说明，用来验证长篇多段总结独立切语 {{tg-ref:1}}\n", 360)

	openAI := &openaimock.MockClient{}
	openAI.GetRecapTranslationModelNameReturns("gemini-3.5-flash-lite")
	openAI.TranslateRecapStub = func(_ context.Context, req openai.RecapTranslationRequest) (*openai.RecapTranslationResult, error) {
		switch req.TargetLanguage {
		case i18n.LanguageTraditionalChinese:
			return &openai.RecapTranslationResult{TargetLanguage: req.TargetLanguage, Condensed: "長篇總結", DetailedParts: []string{largeTW}}, nil
		case i18n.LanguageSimplifiedChinese:
			return &openai.RecapTranslationResult{TargetLanguage: req.TargetLanguage, Condensed: "长篇总结", DetailedParts: []string{largeCN}}, nil
		default:
			return nil, fmt.Errorf("unexpected lang %q", req.TargetLanguage)
		}
	}

	testModel := &Model{logger: model.logger, ent: model.ent, openAI: openAI}
	prepared := testModel.PrepareGroupMultilingualRecap(context.Background(), PrepareGroupMultilingualRecapParams{
		ChatID:            chatID,
		ChatType:          telegram.ChatTypeSuperGroup,
		DefaultLanguage:   i18n.LanguageEnglish,
		I18n:              localizer,
		SummaryTemplate:   RichRecapSummaryConfig{Title: "Big Group", Hours: 24, Automatic: true},
		CondensedSummary:  "Long recap overview.",
		DetailedSummaries: []string{largeEnglish},
		VirtualToReal:     map[int64]int64{1: 303},
	})

	require.GreaterOrEqual(t, len(prepared.Parts), 2, "recap must split into multiple parts")
	require.Len(t, prepared.PartVariants, len(prepared.Parts))

	seenTokens := make(map[string]struct{}, len(prepared.PartVariants))

	for idx, pv := range prepared.PartVariants {
		require.NotEmpty(t, pv.Token)
		_, dup := seenTokens[pv.Token]
		assert.False(t, dup, "part %d must have a unique token", idx)
		seenTokens[pv.Token] = struct{}{}

		assert.LessOrEqual(t, len(prepared.Parts[idx]), RichMessageByteLimit)
		assert.Contains(t, prepared.Parts[idx], fmt.Sprintf(`data="rl:%s:zh-TW"`, pv.Token))

		loaded, found, err := testModel.FindRecapLanguageVariantsByToken(context.Background(), pv.Token)
		require.NoError(t, err)
		require.True(t, found)
		require.Len(t, loaded.Variants, 3)

		for lang, md := range loaded.Variants {
			assert.LessOrEqual(t, len(md), RichMessageByteLimit, "part %d variant %s exceeds byte limit", idx, lang)
			assert.Contains(t, md, fmt.Sprintf("rl:%s:", pv.Token))
		}
	}
}

func TestPrepareGroupMultilingualRecapSupportsNonEnglishDefaultAndBasicGroups(t *testing.T) {
	chatID := newVariantTestChatID(t)
	localizer := testRecapLocale(t, i18n.LanguageTraditionalChinese).I18n

	openAI := &openaimock.MockClient{}
	openAI.GetRecapTranslationModelNameReturns("gemini-3.5-flash-lite")
	openAI.TranslateRecapStub = func(_ context.Context, req openai.RecapTranslationRequest) (*openai.RecapTranslationResult, error) {
		switch req.TargetLanguage {
		case i18n.LanguageEnglish:
			return &openai.RecapTranslationResult{
				TargetLanguage: req.TargetLanguage,
				Condensed:      "**Overview**: Basic group recap.",
				DetailedParts:  []string{"## Topic\n\n- Agreed {{tg-ref:1}}"},
			}, nil
		case i18n.LanguageSimplifiedChinese:
			return &openai.RecapTranslationResult{
				TargetLanguage: req.TargetLanguage,
				Condensed:      "**总览**：普通群组回顾。",
				DetailedParts:  []string{"## 话题\n\n- 达成共识 {{tg-ref:1}}"},
			}, nil
		default:
			return nil, fmt.Errorf("unexpected target language %q", req.TargetLanguage)
		}
	}

	testModel := &Model{logger: model.logger, ent: model.ent, openAI: openAI}
	prepared := testModel.PrepareGroupMultilingualRecap(context.Background(), PrepareGroupMultilingualRecapParams{
		ChatID:          chatID,
		ChatType:        telegram.ChatTypeGroup,
		DefaultLanguage: i18n.LanguageTraditionalChinese,
		I18n:            localizer,
		SummaryTemplate: RichRecapSummaryConfig{
			Title:              "基本群組",
			Hours:              6,
			Automatic:          true,
			GeneralGroupNotice: true,
		},
		CondensedSummary:  "**總覽**：一般群組回顧。",
		DetailedSummaries: []string{"## 話題\n\n- 達成共識 {{tg-ref:1}}"},
		VirtualToReal:     map[int64]int64{1: 42},
	})

	require.Equal(t, 2, openAI.TranslateRecapCallCount())
	require.Len(t, prepared.PartVariants, 1)

	token := prepared.PartVariants[0].Token
	loaded, found, err := testModel.FindRecapLanguageVariantsByToken(context.Background(), token)
	require.NoError(t, err)
	require.True(t, found)

	// Default zh-TW points to zh-CN, zh-CN points to en, en points to zh-TW.
	assert.Contains(t, loaded.Variants[i18n.LanguageTraditionalChinese], fmt.Sprintf(`data="rl:%s:zh-CN">🔄 简体中文</tg-button>`, token))
	assert.Contains(t, loaded.Variants[i18n.LanguageSimplifiedChinese], fmt.Sprintf(`data="rl:%s:en">🔄 English</tg-button>`, token))
	assert.Contains(t, loaded.Variants[i18n.LanguageEnglish], fmt.Sprintf(`data="rl:%s:zh-TW">🔄 繁體中文</tg-button>`, token))

	// Basic groups strip {{tg-ref:...}} and localize the general-group notice in all 3 languages.
	for _, lang := range i18n.SupportedUILanguages() {
		assert.NotContains(t, loaded.Variants[lang], "{{tg-ref:")
		assert.NotContains(t, loaded.Variants[lang], "https://t.me/")
	}

	assert.Contains(t, loaded.Variants[i18n.LanguageEnglish], "Message links are not available for basic groups yet")
	assert.Contains(t, loaded.Variants[i18n.LanguageTraditionalChinese], "一般群組暫時無法提供原訊息連結")
	assert.Contains(t, loaded.Variants[i18n.LanguageSimplifiedChinese], "普通群组来源暂时不显示原消息引用")
}

func TestPrepareGroupMultilingualRecapRollsBackAllPartsAtomicallyOnPersistenceFailure(t *testing.T) {
	localizer := testRecapLocale(t, i18n.LanguageEnglish).I18n

	largeEnglish := "## Huge Discussion\n\n" + strings.Repeat("- Long detailed note about architecture and deployment trade-offs for transactional persistence {{tg-ref:1}}\n", 360)
	largeTW := "## 深度討論\n\n" + strings.Repeat("- 關於架構設計與部署取捨的詳細說明，用來驗證交易原子性與回滾機制 {{tg-ref:1}}\n", 360)
	largeCN := "## 深度讨论\n\n" + strings.Repeat("- 关于架构设计与部署取舍的详细说明，用来验证事务原子性与回滚机制 {{tg-ref:1}}\n", 360)

	newMultiPartOpenAIMock := func() *openaimock.MockClient {
		openAI := &openaimock.MockClient{}
		openAI.GetRecapTranslationModelNameReturns("gemini-3.5-flash-lite")
		openAI.TranslateRecapStub = func(_ context.Context, req openai.RecapTranslationRequest) (*openai.RecapTranslationResult, error) {
			switch req.TargetLanguage {
			case i18n.LanguageTraditionalChinese:
				return &openai.RecapTranslationResult{TargetLanguage: req.TargetLanguage, Condensed: "長篇總結", DetailedParts: []string{largeTW}}, nil
			case i18n.LanguageSimplifiedChinese:
				return &openai.RecapTranslationResult{TargetLanguage: req.TargetLanguage, Condensed: "长篇总结", DetailedParts: []string{largeCN}}, nil
			default:
				return nil, fmt.Errorf("unexpected lang %q", req.TargetLanguage)
			}
		}

		return openAI
	}

	newIsolatedEnt := func(t *testing.T) *datastore.Ent {
		t.Helper()

		testEnt, err := datastore.NewEnt()(datastore.NewEntParams{
			Lifecycle: tutils.NewEmtpyLifecycle(),
			Configs:   configs.NewTestConfig()(),
		})
		require.NoError(t, err)
		t.Cleanup(func() {
			_ = testEnt.Close()
		})

		return testEnt
	}

	t.Run("rolls back first part when context is canceled before second part insert", func(t *testing.T) {
		chatID := newVariantTestChatID(t)
		testEnt := newIsolatedEnt(t)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var (
			mu       sync.Mutex
			attempts int
		)

		testEnt.RecapLanguageVariants.Use(func(next ent.Mutator) ent.Mutator {
			return ent.MutateFunc(func(mCtx context.Context, m ent.Mutation) (ent.Value, error) {
				if !m.Op().Is(ent.OpCreate) {
					return next.Mutate(mCtx, m)
				}

				mu.Lock()
				attempts++
				attempt := attempts
				mu.Unlock()

				val, err := next.Mutate(mCtx, m)
				if attempt == 1 && err == nil {
					cancel()
				}

				return val, err
			})
		})

		testModel := &Model{logger: model.logger, ent: testEnt, openAI: newMultiPartOpenAIMock()}
		prepared := testModel.PrepareGroupMultilingualRecap(ctx, PrepareGroupMultilingualRecapParams{
			ChatID:            chatID,
			ChatType:          telegram.ChatTypeSuperGroup,
			DefaultLanguage:   i18n.LanguageEnglish,
			I18n:              localizer,
			SummaryTemplate:   RichRecapSummaryConfig{Title: "Tx Cancel Group", Hours: 24, Automatic: true},
			CondensedSummary:  "Long recap overview.",
			DetailedSummaries: []string{largeEnglish},
			VirtualToReal:     map[int64]int64{1: 303},
		})

		mu.Lock()
		gotAttempts := attempts
		mu.Unlock()

		require.GreaterOrEqual(t, gotAttempts, 1, "first part insert should have executed")
		require.GreaterOrEqual(t, len(prepared.Parts), 2)
		assert.Empty(t, prepared.PartVariants)
		assert.Equal(t, []string{i18n.LanguageEnglish}, prepared.AvailableLanguages)

		for idx, part := range prepared.Parts {
			assert.NotContains(t, part, "<tg-button-row", "part %d must not carry dead button", idx)
		}

		assert.Zero(t, countSavedVariantRows(t, chatID), "canceled context must roll back earlier parts with zero orphaned rows")
	})

	t.Run("keeps multi-part inserts isolated inside a transaction and rolls back on later error", func(t *testing.T) {
		chatID := newVariantTestChatID(t)
		testEnt := newIsolatedEnt(t)

		var (
			mu                  sync.Mutex
			attempts            int
			visibleDuringSecond = -1
		)

		testEnt.RecapLanguageVariants.Use(func(next ent.Mutator) ent.Mutator {
			return ent.MutateFunc(func(mCtx context.Context, m ent.Mutation) (ent.Value, error) {
				if !m.Op().Is(ent.OpCreate) {
					return next.Mutate(mCtx, m)
				}

				mu.Lock()
				attempts++
				attempt := attempts
				mu.Unlock()

				if attempt == 2 {
					visible := countSavedVariantRows(t, chatID)

					mu.Lock()
					visibleDuringSecond = visible
					mu.Unlock()

					return nil, errors.New("simulated DB failure on part 2")
				}

				return next.Mutate(mCtx, m)
			})
		})

		testModel := &Model{logger: model.logger, ent: testEnt, openAI: newMultiPartOpenAIMock()}
		prepared := testModel.PrepareGroupMultilingualRecap(context.Background(), PrepareGroupMultilingualRecapParams{
			ChatID:            chatID,
			ChatType:          telegram.ChatTypeSuperGroup,
			DefaultLanguage:   i18n.LanguageEnglish,
			I18n:              localizer,
			SummaryTemplate:   RichRecapSummaryConfig{Title: "Tx Error Group", Hours: 24, Automatic: true},
			CondensedSummary:  "Long recap overview.",
			DetailedSummaries: []string{largeEnglish},
			VirtualToReal:     map[int64]int64{1: 303},
		})

		mu.Lock()
		gotAttempts := attempts
		gotVisible := visibleDuringSecond
		mu.Unlock()

		require.Equal(t, 2, gotAttempts)
		assert.Zero(t, gotVisible, "part 1 must not be visible outside the transaction before commit")
		require.GreaterOrEqual(t, len(prepared.Parts), 2)
		assert.Empty(t, prepared.PartVariants)
		assert.Equal(t, []string{i18n.LanguageEnglish}, prepared.AvailableLanguages)

		for idx, part := range prepared.Parts {
			assert.NotContains(t, part, "<tg-button-row", "part %d must not carry dead button", idx)
		}

		assert.Zero(t, countSavedVariantRows(t, chatID), "rollback must leave zero persisted rows")
	})
}
