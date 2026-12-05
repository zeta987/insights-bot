package chathistories

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nekomeowww/insights-bot/internal/thirdparty/openai"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/stretchr/testify/require"
)

func TestBuildRichRecapSummaryUsesClickableInitiatorAndClearHierarchy(t *testing.T) {
	expected := map[string]string{
		i18n.LanguageEnglish: "# Chat recap: TG BOT \\[測試\\]\n\n" +
			"_[TestUser\\(測試\\)](tg://user?id=42) requested a **1-hour** recap_\n\n" +
			"<details><summary>Condensed summary</summary>\n\n" +
			"### 測試主題\n\n" +
			"- **觸發方式**：/recap\n\n" +
			"</details>\n\n" +
			"<details><summary>Model info</summary>\n\n" +
			"- Condensed summary: condensedModel\n" +
			"- Detailed summary: detailModel\n" +
			"- Check model: checkModel\n\n" +
			"</details>",
		i18n.LanguageTraditionalChinese: "# 【TG BOT \\[測試\\]】聊天回顧\n\n" +
			"_使用者 [TestUser\\(測試\\)](tg://user?id=42) 發起 **1 小時**總結_\n\n" +
			"<details><summary>濃縮總結</summary>\n\n" +
			"### 測試主題\n\n" +
			"- **觸發方式**：/recap\n\n" +
			"</details>\n\n" +
			"<details><summary>模型資訊</summary>\n\n" +
			"- 濃縮總結：condensedModel\n" +
			"- 詳細總結：detailModel\n" +
			"- 校對模型：checkModel\n\n" +
			"</details>",
	}

	for _, language := range testedRecapLanguages {
		t.Run(language, func(t *testing.T) {
			summary := BuildRichRecapSummary(RichRecapSummaryConfig{
				Locale:           testRecapLocale(t, language),
				Title:            "TG BOT [測試]",
				Hours:            1,
				InitiatorName:    "TestUser(測試)",
				InitiatorUserID:  42,
				CondensedSummary: "濃縮總結 🤖 ### 測試主題\n\n- **觸發方式**：/recap",
				CondensedTrace: &openai.CondensedExecutionTrace{
					Generation: openai.GenerationModelExecutionTrace{PrimaryModel: "condensedModel"},
					Check: openai.ConditionalModelExecutionTrace{
						Generation: openai.GenerationModelExecutionTrace{PrimaryModel: "checkModel"},
					},
				},
				RecapTrace: &openai.RecapExecutionTrace{
					Generation: openai.GenerationModelExecutionTrace{PrimaryModel: "detailModel"},
				},
			})

			// Without a detailed summary the recap is the header followed by
			// the model information fold.
			require.Equal(t, []string{expected[language]}, ComposeRichRecapMessages(summary, nil))
		})
	}
}

func TestBuildRichRecapSummaryAddsAutomaticAndSubscriptionNotices(t *testing.T) {
	expected := map[string]string{
		i18n.LanguageEnglish: "# Chat recap: TG BOT 測試\n\n" +
			"_Automatic **4-hour** recap_\n\n" +
			"> 📬 This is the scheduled chat recap of **TG BOT 測試** that you subscribed to.\n\n" +
			"<details><summary>Condensed summary</summary>\n\n摘要\n\n</details>\n\n" +
			"> 💡 Message links are not available for basic groups yet; upgrade the group to a supergroup to enable them.\n\n" +
			"<details><summary>Detailed summary</summary>\n\n## 主題\n\n詳細內容\n\n</details>\n\n" +
			"<details><summary>Model info</summary>\n\n" +
			"- Condensed summary: Unavailable\n" +
			"- Detailed summary: Unavailable\n" +
			"- Check model: Unavailable\n\n" +
			"</details>",
		i18n.LanguageTraditionalChinese: "# 【TG BOT 測試】聊天回顧\n\n" +
			"_自動產生 **4 小時**總結_\n\n" +
			"> 📬 這是你訂閱的 **TG BOT 測試** 群組定時聊天回顧。\n\n" +
			"<details><summary>濃縮總結</summary>\n\n摘要\n\n</details>\n\n" +
			"> 💡 一般群組暫時無法提供原訊息連結；升級為超級群組後即可啟用。\n\n" +
			"<details><summary>詳細總結</summary>\n\n## 主題\n\n詳細內容\n\n</details>\n\n" +
			"<details><summary>模型資訊</summary>\n\n" +
			"- 濃縮總結：無法取得\n" +
			"- 詳細總結：無法取得\n" +
			"- 校對模型：無法取得\n\n" +
			"</details>",
	}

	for _, language := range testedRecapLanguages {
		t.Run(language, func(t *testing.T) {
			summary := BuildRichRecapSummary(RichRecapSummaryConfig{
				Locale:                testRecapLocale(t, language),
				Title:                 "TG BOT 測試",
				Hours:                 4,
				Automatic:             true,
				CondensedSummary:      "摘要",
				GeneralGroupNotice:    true,
				SubscriptionChatTitle: "TG BOT 測試",
			})
			messages := ComposeRichRecapMessages(summary, []string{"## 主題\n\n詳細內容"})

			require.Equal(t, []string{expected[language]}, messages)
			require.NotContains(t, messages[0], "#recap")
		})
	}
}

func TestBuildRichRecapSummaryMetadataWithoutHours(t *testing.T) {
	expected := map[string][2]string{
		i18n.LanguageEnglish:            {"_Requested by Zeta_", "_Created automatically_"},
		i18n.LanguageTraditionalChinese: {"_由使用者 Zeta 發起_", "_自動產生_"},
	}

	for _, language := range testedRecapLanguages {
		t.Run(language, func(t *testing.T) {
			locale := testRecapLocale(t, language)

			require.Equal(t, expected[language][0], richRecapMetadata(RichRecapSummaryConfig{Locale: locale, InitiatorName: "Zeta"}))
			require.Equal(t, expected[language][1], richRecapMetadata(RichRecapSummaryConfig{Locale: locale, Automatic: true}))
			require.Empty(t, richRecapMetadata(RichRecapSummaryConfig{Locale: locale}))
		})
	}
}

func TestBuildRichRecapSummaryStripsCondensedLabelBeforeFolding(t *testing.T) {
	summary := BuildRichRecapSummary(RichRecapSummaryConfig{
		Locale:           testRecapLocale(t, i18n.LanguageEnglish),
		Title:            "測試群",
		CondensedSummary: "**濃縮總結**：🤖 今天大家在聊 <b>部署</b> [連結](https://example.com)",
	})

	require.Equal(t, "今天大家在聊 部署 連結", summary.condensed)
}

func TestRichRecapHeadingPreservesCompleteGroupName(t *testing.T) {
	traditional := testRecapLocale(t, i18n.LanguageTraditionalChinese)
	require.Equal(t, "# 【每日聊天回顧】聊天回顧", richRecapHeading(traditional, "每日聊天回顧"))
	require.Equal(t, "# 【聊天回顧】聊天回顧", richRecapHeading(traditional, "聊天回顧"))
	require.Equal(t, "# 【每日聊天回顧】聊天回顧", richRecapHeading(traditional, "【每日聊天回顧】"))
	require.Equal(t, "# 聊天回顧", richRecapHeading(traditional, "  "))

	english := testRecapLocale(t, i18n.LanguageEnglish)
	require.Equal(t, "# Chat recap: 每日聊天回顧", richRecapHeading(english, "每日聊天回顧"))
	require.Equal(t, "# Chat recap: 每日聊天回顧", richRecapHeading(english, "【每日聊天回顧】"))
	require.Equal(t, "# Chat recap", richRecapHeading(english, ""))

	simplified := testRecapLocale(t, i18n.LanguageSimplifiedChinese)
	require.Equal(t, "# 【每日】聊天回顾", richRecapHeading(simplified, "每日"))
	require.Equal(t, "# 聊天回顾", richRecapHeading(simplified, "【 】"))
}

func TestRichRecapHeadingOnlyUnwrapsOneBracketPair(t *testing.T) {
	expected := map[string]map[string]string{
		i18n.LanguageEnglish: {
			// One pair around a name loses the brackets, and a blank pair
			// leaves no name at all.
			"【 每日 】": "# Chat recap: 每日",
			"【】":     "# Chat recap",
			" 【 】 ":  "# Chat recap",
			// Two pairs, a pair inside the name or an unclosed pair are
			// kept as they are.
			"【公告】【閒聊】": "# Chat recap: 【公告】【閒聊】",
			"【A【B】】":   "# Chat recap: 【A【B】】",
			"【公告":      "# Chat recap: 【公告",
		},
		i18n.LanguageTraditionalChinese: {
			"【 每日 】":   "# 【每日】聊天回顧",
			"【】":       "# 聊天回顧",
			" 【 】 ":    "# 聊天回顧",
			"【公告】【閒聊】": "# 【【公告】【閒聊】】聊天回顧",
			"【A【B】】":   "# 【【A【B】】】聊天回顧",
			"【公告":      "# 【【公告】聊天回顧",
		},
	}

	for _, language := range testedRecapLanguages {
		t.Run(language, func(t *testing.T) {
			locale := testRecapLocale(t, language)

			for title, heading := range expected[language] {
				require.Equal(t, heading, richRecapHeading(locale, title), title)
			}
		})
	}
}

func TestRichRecapUserMentionLocalizesUnknownUser(t *testing.T) {
	require.Equal(t, "Unknown user", richRecapUserMention(testRecapLocale(t, i18n.LanguageEnglish), " ", 0))
	require.Equal(t, "[未知使用者](tg://user?id=7)", richRecapUserMention(testRecapLocale(t, i18n.LanguageTraditionalChinese), "", 7))
}

func TestFallbackCondensedSummaryKeepsShortJoinedSummarizations(t *testing.T) {
	result := FallbackCondensedSummary([]string{"第一段總結", "第二段總結"}, "預設摘要")
	require.Equal(t, "第一段總結 第二段總結", result)
}

func TestFallbackCondensedSummaryUsesDefaultWhenSummarizationsAreBlank(t *testing.T) {
	require.Equal(t, "過去 4 小時的群組聊天回顧", FallbackCondensedSummary([]string{"   ", "\n\t"}, "過去 4 小時的群組聊天回顧"))
	require.Equal(t, "預設摘要", FallbackCondensedSummary(nil, "預設摘要"))
}

func TestFallbackCondensedSummaryDoesNotSliceCitationLinks(t *testing.T) {
	prefix := strings.Repeat("聊", 100)
	citation := "[1](https://t.me/c/1234567890/12345)"

	result := FallbackCondensedSummary([]string{prefix + citation}, "預設摘要")

	require.Equal(t, prefix, result)
	require.NotContains(t, result, "[1](")
	require.LessOrEqual(t, utf8.RuneCountInString(result), 120)
}

func TestFallbackCondensedSummaryDoesNotSliceEmphasisSpans(t *testing.T) {
	prefix := strings.Repeat("聊", 115)

	result := FallbackCondensedSummary([]string{prefix + "**重點內容**"}, "預設摘要")

	require.Equal(t, prefix, result)
	require.NotContains(t, result, "*")
}

func TestFallbackCondensedSummaryTruncatesLongTextAtNaturalBreak(t *testing.T) {
	first := strings.Repeat("很", 80) + "。"
	second := strings.Repeat("多", 80)

	result := FallbackCondensedSummary([]string{first, second}, "預設摘要")

	require.Equal(t, first, result)
	require.LessOrEqual(t, utf8.RuneCountInString(result), 120)
}

func TestBuildRichRecapSummaryReportsReusedRecaps(t *testing.T) {
	expected := map[string][2]string{
		i18n.LanguageEnglish: {"Reused recaps", "<details><summary>Model info</summary>\n\n" +
			"- Condensed summary: Unavailable\n- Detailed summary: Unavailable\n- Check model: Unavailable\n" +
			"- Reused recaps: 3 (newest ends 2 h 15 min ago); new messages summarized: 42\n\n</details>"},
		i18n.LanguageTraditionalChinese: {"沿用回顧", "<details><summary>模型資訊</summary>\n\n" +
			"- 濃縮總結：無法取得\n- 詳細總結：無法取得\n- 校對模型：無法取得\n" +
			"- 沿用回顧：3 份（最近一份涵蓋到 2 小時 15 分鐘前），另摘要 42 則訊息\n\n</details>"},
	}

	for _, language := range testedRecapLanguages {
		t.Run(language, func(t *testing.T) {
			config := RichRecapSummaryConfig{Locale: testRecapLocale(t, language), Title: "測試群", Hours: 6, InitiatorName: "Zeta", CondensedSummary: "概覽"}
			require.NotContains(t, strings.Join(ComposeRichRecapMessages(BuildRichRecapSummary(config), nil), ""), expected[language][0])

			config.RecapReuse = &RecapReuse{ReusedRecaps: 3, SummarizedMessages: 42, LastReusedMessageAge: 2*time.Hour + 15*time.Minute + 20*time.Second}
			messages := ComposeRichRecapMessages(BuildRichRecapSummary(config), []string{"詳細內容"})
			require.Len(t, messages, 1)
			require.True(t, strings.HasSuffix(messages[0], expected[language][1]), messages[0])
		})
	}
}

func TestRichRecapReuseLineFormatsAge(t *testing.T) {
	expected := map[string][]string{
		i18n.LanguageEnglish: {
			"- Reused recaps: 1 (newest ends just now); no new messages to summarize",
			"- Reused recaps: 2 (newest ends 5 min ago); new messages summarized: 7",
			"- Reused recaps: 2 (newest ends 3 h ago); new messages summarized: 7",
		},
		i18n.LanguageTraditionalChinese: {
			"- 沿用回顧：1 份（最近一份涵蓋到剛剛），沒有其他訊息需要摘要",
			"- 沿用回顧：2 份（最近一份涵蓋到 5 分鐘前），另摘要 7 則訊息",
			"- 沿用回顧：2 份（最近一份涵蓋到 3 小時前），另摘要 7 則訊息",
		},
	}

	for _, language := range testedRecapLanguages {
		t.Run(language, func(t *testing.T) {
			locale := testRecapLocale(t, language)

			require.Equal(t, expected[language][0], richRecapReuseLine(locale, &RecapReuse{ReusedRecaps: 1, LastReusedMessageAge: 30 * time.Second}))
			require.Equal(t, expected[language][1], richRecapReuseLine(locale, &RecapReuse{ReusedRecaps: 2, SummarizedMessages: 7, LastReusedMessageAge: 5 * time.Minute}))
			require.Equal(t, expected[language][2], richRecapReuseLine(locale, &RecapReuse{ReusedRecaps: 2, SummarizedMessages: 7, LastReusedMessageAge: 3 * time.Hour}))
			require.Empty(t, richRecapReuseLine(locale, &RecapReuse{}))
		})
	}
}

func TestBuildRichRecapSummaryIncludesTranslationModelInfoAcrossAllLocales(t *testing.T) {
	expectedModelInfo := map[string]string{
		i18n.LanguageEnglish: "<details><summary>Model info</summary>\n\n" +
			"- Condensed summary: condensedModel\n" +
			"- Detailed summary: detailModel\n" +
			"- Translation model: " + EscapeRichMarkdownText("gemini-3.5-flash-lite") + "\n" +
			"- Check model: checkModel\n\n" +
			"</details>",
		i18n.LanguageTraditionalChinese: "<details><summary>模型資訊</summary>\n\n" +
			"- 濃縮總結：condensedModel\n" +
			"- 詳細總結：detailModel\n" +
			"- 翻譯模型：" + EscapeRichMarkdownText("gemini-3.5-flash-lite") + "\n" +
			"- 校對模型：checkModel\n\n" +
			"</details>",
		i18n.LanguageSimplifiedChinese: "<details><summary>模型信息</summary>\n\n" +
			"- 浓缩总结：condensedModel\n" +
			"- 详细总结：detailModel\n" +
			"- 翻译模型：" + EscapeRichMarkdownText("gemini-3.5-flash-lite") + "\n" +
			"- 校对模型：checkModel\n\n" +
			"</details>",
	}

	for _, language := range i18n.SupportedUILanguages() {
		t.Run(language, func(t *testing.T) {
			summary := BuildRichRecapSummary(RichRecapSummaryConfig{
				Locale:           testRecapLocale(t, language),
				Title:            "測試群",
				Hours:            2,
				Automatic:        true,
				CondensedSummary: "摘要",
				CondensedTrace: &openai.CondensedExecutionTrace{
					Generation: openai.GenerationModelExecutionTrace{PrimaryUsedModel: "condensedModel"},
					Check: openai.ConditionalModelExecutionTrace{
						Generation: openai.GenerationModelExecutionTrace{PrimaryModel: "checkAlias"},
					},
				},
				RecapTrace: &openai.RecapExecutionTrace{
					Generation: openai.GenerationModelExecutionTrace{PrimaryUsedModel: "detailModel"},
				},
				TranslationTraces: []*openai.TranslationExecutionTrace{
					{
						Generation: openai.GenerationModelExecutionTrace{
							PrimaryModel:     "gemini-3.5-flash-lite",
							PrimaryUsedModel: "gemini-3.5-flash-lite",
						},
						Check: openai.ConditionalModelExecutionTrace{
							Attempted: true,
							Succeeded: true,
							Generation: openai.GenerationModelExecutionTrace{
								PrimaryModel:     "checkAlias",
								PrimaryUsedModel: "checkModel",
							},
						},
					},
				},
			})

			messages := ComposeRichRecapMessages(summary, []string{"詳細內容"})
			require.Len(t, messages, 1)
			require.True(t, strings.HasSuffix(messages[0], expectedModelInfo[language]), messages[0])
		})
	}
}
