package chathistories

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nekomeowww/insights-bot/internal/thirdparty/openai"
	"github.com/stretchr/testify/require"
)

func TestBuildRichRecapSummaryUsesClickableInitiatorAndClearHierarchy(t *testing.T) {
	summary := BuildRichRecapSummary(RichRecapSummaryConfig{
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

	// Without a detailed summary the recap is the header followed by the
	// model information fold.
	require.Equal(t, []string{"# 【TG BOT \\[測試\\]】聊天回顧\n\n" +
		"_用戶 [TestUser\\(測試\\)](tg://user?id=42) 發起 **1 小時**總結_\n\n" +
		"<details><summary>濃縮總結</summary>\n\n" +
		"### 測試主題\n\n" +
		"- **觸發方式**：/recap\n\n" +
		"</details>\n\n" +
		"<details><summary>模型資訊</summary>\n\n" +
		"- 濃縮總結：condensedModel\n" +
		"- 詳細總結：detailModel\n" +
		"- 校對模型：checkModel\n\n" +
		"</details>"}, ComposeRichRecapMessages(summary, nil))
}

func TestBuildRichRecapSummaryAddsAutomaticAndSubscriptionNotices(t *testing.T) {
	summary := BuildRichRecapSummary(RichRecapSummaryConfig{
		Title:                 "TG BOT 測試",
		Hours:                 4,
		Automatic:             true,
		CondensedSummary:      "摘要",
		GeneralGroupNotice:    true,
		SubscriptionChatTitle: "TG BOT 測試",
	})
	messages := ComposeRichRecapMessages(summary, []string{"## 主題\n\n詳細內容"})

	require.Equal(t, []string{"# 【TG BOT 測試】聊天回顧\n\n" +
		"_自動產生 **4 小時**總結_\n\n" +
		"> 📬 這是您訂閱的 **TG BOT 測試** 群組定時聊天回顧。\n\n" +
		"<details><summary>濃縮總結</summary>\n\n摘要\n\n</details>\n\n" +
		"> 💡 一般群組來源暫時不顯示原訊息引用；升級為 supergroup 後即可建立連結。\n\n" +
		"<details><summary>詳細總結</summary>\n\n## 主題\n\n詳細內容\n\n</details>\n\n" +
		"<details><summary>模型資訊</summary>\n\n" +
		"- 濃縮總結：資訊不可用\n" +
		"- 詳細總結：資訊不可用\n" +
		"- 校對模型：資訊不可用\n\n" +
		"</details>"}, messages)
	require.NotContains(t, messages[0], "#recap")
}

func TestBuildRichRecapSummaryStripsCondensedLabelBeforeFolding(t *testing.T) {
	summary := BuildRichRecapSummary(RichRecapSummaryConfig{
		Title:            "測試群",
		CondensedSummary: "**濃縮總結**：🤖 今天大家在聊 <b>部署</b> [連結](https://example.com)",
	})

	require.Equal(t, "今天大家在聊 部署 連結", summary.condensed)
}

func TestRichRecapHeadingPreservesCompleteGroupName(t *testing.T) {
	require.Equal(t, "# 【每日聊天回顧】聊天回顧", richRecapHeading("每日聊天回顧"))
	require.Equal(t, "# 【聊天回顧】聊天回顧", richRecapHeading("聊天回顧"))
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
	config := RichRecapSummaryConfig{Title: "測試群", Hours: 6, InitiatorName: "Zeta", CondensedSummary: "概覽"}
	require.NotContains(t, strings.Join(ComposeRichRecapMessages(BuildRichRecapSummary(config), nil), ""), "沿用回顧")

	config.RecapReuse = &RecapReuse{ReusedRecaps: 3, SummarizedMessages: 42, LastReusedMessageAge: 2*time.Hour + 15*time.Minute + 20*time.Second}
	messages := ComposeRichRecapMessages(BuildRichRecapSummary(config), []string{"詳細內容"})
	require.Len(t, messages, 1)
	require.True(t, strings.HasSuffix(messages[0], "<details><summary>模型資訊</summary>\n\n"+
		"- 濃縮總結：資訊不可用\n- 詳細總結：資訊不可用\n- 校對模型：資訊不可用\n"+
		"- 沿用回顧：3 份（最近一份涵蓋到 2 小時 15 分前），另摘要 42 則訊息\n\n</details>"), messages[0])
}

func TestRichRecapReuseLineFormatsAge(t *testing.T) {
	require.Equal(t, "- 沿用回顧：1 份（最近一份涵蓋到剛剛），沒有其他訊息需要摘要", richRecapReuseLine(&RecapReuse{ReusedRecaps: 1, LastReusedMessageAge: 30 * time.Second}))
	require.Equal(t, "- 沿用回顧：2 份（最近一份涵蓋到 5 分鐘前），另摘要 7 則訊息", richRecapReuseLine(&RecapReuse{ReusedRecaps: 2, SummarizedMessages: 7, LastReusedMessageAge: 5 * time.Minute}))
	require.Equal(t, "- 沿用回顧：2 份（最近一份涵蓋到 3 小時前），另摘要 7 則訊息", richRecapReuseLine(&RecapReuse{ReusedRecaps: 2, SummarizedMessages: 7, LastReusedMessageAge: 3 * time.Hour}))
	require.Empty(t, richRecapReuseLine(&RecapReuse{}))
}
