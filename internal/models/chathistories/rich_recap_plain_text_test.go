package chathistories

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nekomeowww/insights-bot/internal/thirdparty/openai"
	"github.com/nekomeowww/insights-bot/pkg/bots/tgbot"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
)

func TestSplitPlainTextKeepsCitationLabelAndURLTogether(t *testing.T) {
	const limit = tgbot.MessageLengthLimit

	citation := "1 (https://t.me/c/123/456)"
	text := strings.Repeat("a", limit-10) + " " + citation

	parts := SplitPlainText(text, limit)
	require.Len(t, parts, 2)
	assert.NotContains(t, parts[0], "https://")
	assert.Equal(t, citation, parts[1])

	for _, part := range parts {
		assert.LessOrEqual(t, tgbot.MessageLengthInUTF16Units(part), limit)
	}
}

func TestSplitPlainTextMeasuresLimitInUTF16CodeUnits(t *testing.T) {
	// 🧾 is one rune but two UTF-16 code units: rune counting would keep all
	// of them in one chunk that Telegram rejects as too long.
	text := strings.Repeat("🧾", tgbot.MessageLengthLimit/2+1)

	parts := SplitPlainText(text, tgbot.MessageLengthLimit)

	require.Len(t, parts, 2)
	for _, part := range parts {
		require.LessOrEqual(t, tgbot.MessageLengthInUTF16Units(part), tgbot.MessageLengthLimit)
	}
	require.Equal(t, text, strings.Join(parts, ""))
}

func TestSplitPlainTextKeepsExactUTF16BoundaryInOnePart(t *testing.T) {
	text := strings.Repeat("🧾", tgbot.MessageLengthLimit/2)

	parts := SplitPlainText(text, tgbot.MessageLengthLimit)

	require.Equal(t, []string{text}, parts)
}

func TestSplitPlainTextKeepsLeadingCitationWholeWhenItFits(t *testing.T) {
	citation := strings.Repeat("x", 32) + " (https://t.me/c/123/456)"
	text := citation + strings.Repeat("y", 20)

	require.Equal(t, []string{citation, strings.Repeat("y", 20)}, SplitPlainText(text, 60))
}

func TestRichMarkdownToPlainTextKeepsTelegramUserLabelWithoutTarget(t *testing.T) {
	rich := "# 🧾 聊天回顧\n\n_用戶 [TestUser](tg://user?id=42) 發起 **1 小時**總結_"

	require.Equal(t, "🧾 聊天回顧\n\n用戶 TestUser 發起 1 小時總結", RichMarkdownToPlainText(rich))
}

func TestRichMarkdownToPlainTextReadsEveryRecapFold(t *testing.T) {
	expected := map[string][]string{
		i18n.LanguageEnglish: {
			"Chat recap: 測試群",
			"TestUser requested a 2-hour recap",
			"Condensed summary",
			"今日重點",
			"- 部署完成",
			"💡 Message links are not available for basic groups yet; upgrade the group to a supergroup to enable them.",
			"Detailed summary",
			"討論",
			"- 參考 1 (https://t.me/c/123/45)",
			"Model info",
			"- Condensed summary: gpt-6.1-sol\n" +
				"- Detailed summary: detailModel\n" +
				"- Check model: Not configured\n" +
				"- Reused recaps: 1 (newest ends 5 min ago); no new messages to summarize",
		},
		i18n.LanguageTraditionalChinese: {
			"【測試群】聊天回顧",
			"使用者 TestUser 發起 2 小時總結",
			"濃縮總結",
			"今日重點",
			"- 部署完成",
			"💡 一般群組來源暫時不顯示原訊息引用；升級為 supergroup 後即可建立連結。",
			"詳細總結",
			"討論",
			"- 參考 1 (https://t.me/c/123/45)",
			"模型資訊",
			"- 濃縮總結：gpt-6.1-sol\n" +
				"- 詳細總結：detailModel\n" +
				"- 校對模型：未設定\n" +
				"- 沿用回顧：1 份（最近一份涵蓋到 5 分鐘前），沒有其他訊息需要摘要",
		},
	}

	for _, language := range testedRecapLanguages {
		t.Run(language, func(t *testing.T) {
			summary := BuildRichRecapSummary(RichRecapSummaryConfig{
				Locale:             testRecapLocale(t, language),
				Title:              "測試群",
				Hours:              2,
				InitiatorName:      "TestUser",
				InitiatorUserID:    42,
				CondensedSummary:   "### 今日重點\n\n- **部署**完成",
				GeneralGroupNotice: true,
				CondensedTrace: &openai.CondensedExecutionTrace{
					Generation: openai.GenerationModelExecutionTrace{PrimaryModel: "gpt-6.1-sol"},
				},
				RecapTrace: &openai.RecapExecutionTrace{
					Generation: openai.GenerationModelExecutionTrace{PrimaryModel: "detailModel"},
				},
				RecapReuse: &RecapReuse{ReusedRecaps: 1, LastReusedMessageAge: 5 * time.Minute},
			})
			messages := ComposeRichRecapMessages(summary, []string{"## 討論\n\n- 參考 [1](https://t.me/c/123/45)"})
			require.Len(t, messages, 1)

			require.Equal(t, strings.Join(expected[language], "\n\n"), RichMarkdownToPlainText(messages[0]))
		})
	}
}

func TestUnescapeRichMarkdownTextReversesEscapeForEveryEscapableCharacter(t *testing.T) {
	original := "plain " + richMarkdownEscapableCharacters + " text"

	require.Equal(t, original, UnescapeRichMarkdownText(EscapeRichMarkdownText(original)))
}
