package chathistories

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
	"github.com/stretchr/testify/require"
)

func TestResolveRichRecapReferencesUsesWhitelistedSupergroupMessages(t *testing.T) {
	markdown := "Decision {{tg-ref:1,99,2,1,bad,3,4,5,6}}"
	virtualToReal := map[int64]int64{
		1: 101,
		2: 202,
		3: 303,
		4: 404,
		5: 505,
		6: 606,
	}

	resolved := ResolveRichRecapReferences(
		markdown,
		-100123456789,
		telegram.ChatTypeSuperGroup,
		virtualToReal,
	)

	require.Equal(t, "Decision "+strings.Join([]string{
		"[1](https://t.me/c/123456789/101)",
		"[2](https://t.me/c/123456789/202)",
		"[3](https://t.me/c/123456789/303)",
		"[4](https://t.me/c/123456789/404)",
		"[5](https://t.me/c/123456789/505)",
	}, " "), resolved)
	require.NotContains(t, resolved, "606")
	require.NotContains(t, resolved, "tg-ref")
}

func TestEscapeRichMarkdownTextEscapesUserControlledMarkup(t *testing.T) {
	require.Equal(
		t,
		`Group \[alpha\]\_\*\# next`,
		EscapeRichMarkdownText("Group [alpha]_*#\nnext"),
	)
}

func TestResolveRichRecapReferencesRemovesMarkersWithoutSupergroupLinks(t *testing.T) {
	for _, chatType := range []telegram.ChatType{
		telegram.ChatTypePrivate,
		telegram.ChatTypeGroup,
		telegram.ChatTypeChannel,
	} {
		t.Run(string(chatType), func(t *testing.T) {
			resolved := ResolveRichRecapReferences(
				"Decision {{tg-ref:1}} and unknown {{tg-ref:99,bad}}.",
				-100123456789,
				chatType,
				map[int64]int64{1: 101},
			)

			require.NotContains(t, resolved, "tg-ref")
			require.NotContains(t, resolved, "https://t.me/c/")
		})
	}
}

func TestResolveRichRecapReferencesRemovesEmptyOrUnknownMarkers(t *testing.T) {
	resolved := ResolveRichRecapReferences(
		"Empty {{tg-ref:}} unknown {{tg-ref:7}} end",
		-100123456789,
		telegram.ChatTypeSuperGroup,
		map[int64]int64{1: 101},
	)

	require.NotContains(t, resolved, "tg-ref")
	require.NotContains(t, resolved, "https://t.me/c/")
}

func TestSanitizeDetailedRecapMarkdownAllowsOnlyControlledLinksAndBlocks(t *testing.T) {
	raw := "## Topic\n\n<script>alert</script>\n\n- **Decision** [external](https://example.com) {{tg-ref:1}}\n\n> quoted\n\n```go\ncode()\n```\n\nhttps://example.org/raw"

	sanitized := SanitizeDetailedRecapMarkdown(raw)
	resolved := ResolveRichRecapReferences(
		sanitized,
		-100123456789,
		telegram.ChatTypeSuperGroup,
		map[int64]int64{1: 101},
	)

	require.Contains(t, resolved, "## Topic")
	require.Contains(t, resolved, "- **Decision** external [1](https://t.me/c/123456789/101)")
	require.Contains(t, resolved, "quoted")
	require.Contains(t, resolved, "code()")
	require.NotContains(t, resolved, "<script>")
	require.NotContains(t, resolved, "</script>")
	require.NotContains(t, resolved, "```")
	require.NotContains(t, resolved, "https://example.com")
	require.NotContains(t, resolved, "https://example.org")
}

func TestSanitizeDetailedRecapMarkdownNeutralizesMentions(t *testing.T) {
	raw := "## Topic\n\n" +
		"- @alice and @bob_dev pinged @ChannelName\n" +
		"- (@carol) replied, 感謝@eve 支援\n" +
		"- @@dave escalated\n" +
		"@lead_1 opened the thread\n\n" +
		"contact admin@example.com for access"

	sanitized := SanitizeDetailedRecapMarkdown(raw)

	require.NotContains(t, sanitized, "@alice")
	require.NotContains(t, sanitized, "@bob_dev")
	require.NotContains(t, sanitized, "@ChannelName")
	require.NotContains(t, sanitized, "@carol")
	require.NotContains(t, sanitized, "@eve")
	require.NotContains(t, sanitized, "@dave")
	require.NotContains(t, sanitized, "@lead_1")
	require.Contains(t, sanitized, "- alice and bob_dev pinged ChannelName")
	require.Contains(t, sanitized, "- (carol) replied, 感謝eve 支援")
	require.Contains(t, sanitized, "- dave escalated")
	require.Contains(t, sanitized, "lead_1 opened the thread")
	require.Contains(t, sanitized, "admin@example.com")
}

func TestSanitizeCondensedRecapMarkdownNeutralizesMentions(t *testing.T) {
	raw := "# 主題\n\n" +
		"- **參與者**：@alice、@bob_dev\n" +
		"- 結論由 @@carol 拍板\n\n" +
		"回報請寄 support@example.com"

	sanitized := SanitizeCondensedRecapMarkdown(raw)

	require.NotContains(t, sanitized, "@alice")
	require.NotContains(t, sanitized, "@bob_dev")
	require.NotContains(t, sanitized, "@carol")
	require.Contains(t, sanitized, "- **參與者**：alice、bob_dev")
	require.Contains(t, sanitized, "- 結論由 carol 拍板")
	require.Contains(t, sanitized, "support@example.com")
}

func TestSanitizeCondensedRecapMarkdownPreservesReadableRichStructure(t *testing.T) {
	input := "# 測試主題\n\n- **觸發方式**：/recap\n\n| 指標 | 數值 |\n| --- | --- |\n| 次數 | 4 |\n\n<a href=\"https://evil.example\">補充</a>"

	sanitized := SanitizeCondensedRecapMarkdown(input)

	require.Contains(t, sanitized, "### 測試主題")
	require.Contains(t, sanitized, "- **觸發方式**：/recap")
	require.Contains(t, sanitized, "| 指標 | 數值 |")
	require.Contains(t, sanitized, "| 次數 | 4 |")
	require.Contains(t, sanitized, "補充")
	require.NotContains(t, sanitized, "<a")
	require.NotContains(t, sanitized, "https://evil.example")
}

// requireValidRichRecapMessages checks that every message fits the rich
// message limit and closes every fold it opens.
func requireValidRichRecapMessages(t *testing.T, messages []string) {
	t.Helper()

	for index, message := range messages {
		require.LessOrEqual(t, len(message), RichMessageByteLimit, "message %d", index)
		require.Equal(t, strings.Count(message, "<details>"), strings.Count(message, "</details>"), "message %d", index)
		require.Equal(t, strings.Count(message, "<details>"), strings.Count(message, "<summary>"), "message %d", index)
	}
}

func richRecapFold(label, markdown string) string {
	return richRecapFoldOpen(label) + markdown + richRecapFoldClose
}

func TestComposeRichRecapMessagesFoldsEverySectionInOrder(t *testing.T) {
	messages := ComposeRichRecapMessages(RichRecapSummary{
		intro:     "# 【測試群】聊天回顧\n\n_自動產生_",
		condensed: "濃縮摘要 ✨",
		notice:    "> 💡 一般群組提示",
		modelInfo: "- 濃縮總結：condensedModel",
	}, []string{"## 主題\n\n詳細內容 [1](https://t.me/c/123/456)"})

	require.Equal(t, []string{strings.Join([]string{
		"# 【測試群】聊天回顧\n\n_自動產生_",
		richRecapFold(richRecapCondensedFoldLabel, "濃縮摘要 ✨"),
		"> 💡 一般群組提示",
		richRecapFold(richRecapDetailedFoldLabel, "## 主題\n\n詳細內容 [1](https://t.me/c/123/456)"),
		richRecapFold(richRecapModelInfoFoldLabel, "- 濃縮總結：condensedModel"),
	}, "\n\n")}, messages)
}

func TestComposeRichRecapMessagesSplitsAtMarkdownBlockBoundaries(t *testing.T) {
	firstBlock := "## Topic A\n\n" + strings.Repeat("a", 17000)
	secondBlock := "## Topic B\n\n" + strings.Repeat("b", 17000)
	messages := ComposeRichRecapMessages(
		RichRecapSummary{intro: "Condensed summary"},
		[]string{firstBlock + "\n\n" + secondBlock},
	)

	require.Len(t, messages, 2)
	requireValidRichRecapMessages(t, messages)
	for _, message := range messages {
		require.Equal(t, 1, strings.Count(message, richRecapFoldOpen(richRecapDetailedFoldLabel)))
	}
	require.Contains(t, messages[0], "Condensed summary")
	require.Contains(t, messages[0], "## Topic A")
	require.NotContains(t, messages[0], "## Topic B")
	require.NotContains(t, messages[1], "Condensed summary")
	require.Contains(t, messages[1], "## Topic B")
}

func TestComposeRichRecapMessagesCountsUnicodeCharacters(t *testing.T) {
	messages := ComposeRichRecapMessages(
		RichRecapSummary{intro: "摘要"},
		[]string{strings.Repeat("界", RichMessageByteLimit/2)},
	)

	// 界 is one UTF-16 unit but three UTF-8 bytes, so this detail is 1.5 times
	// the byte limit even though it is half the limit in UTF-16 units.
	require.Len(t, messages, 2)
	requireValidRichRecapMessages(t, messages)
	for _, message := range messages {
		require.Equal(t, 1, strings.Count(message, richRecapFoldOpen(richRecapDetailedFoldLabel)))
	}
}

func TestComposeRichRecapMessagesMeasuresLimitInUTF8Bytes(t *testing.T) {
	// 🧾 is one rune and two UTF-16 units but four UTF-8 bytes: counting runes
	// or UTF-16 units would keep this detail inside a single message that
	// Telegram then truncates.
	emojiCount := RichMessageByteLimit / 3
	messages := ComposeRichRecapMessages(RichRecapSummary{}, []string{strings.Repeat("🧾", emojiCount)})

	require.GreaterOrEqual(t, len(messages), 2)
	requireValidRichRecapMessages(t, messages)
	deliveredEmoji := 0
	for _, message := range messages {
		deliveredEmoji += strings.Count(message, "🧾")
	}
	require.Equal(t, emojiCount, deliveredEmoji)
}

func TestComposeRichRecapMessagesKeepsExactByteBoundaryInOneMessage(t *testing.T) {
	wrapperSize := len(richRecapFold(richRecapDetailedFoldLabel, ""))
	boundaryLength := RichMessageByteLimit - wrapperSize

	messages := ComposeRichRecapMessages(RichRecapSummary{}, []string{strings.Repeat("a", boundaryLength)})
	require.Len(t, messages, 1)
	require.Len(t, messages[0], RichMessageByteLimit)

	messages = ComposeRichRecapMessages(RichRecapSummary{}, []string{strings.Repeat("a", boundaryLength+1)})
	require.Len(t, messages, 2)
	requireValidRichRecapMessages(t, messages)
}

func TestComposeRichRecapMessagesDoesNotSplitCitationLinks(t *testing.T) {
	citation := "[1](https://t.me/c/123/456)"
	wrapperLength := len(richRecapFold(richRecapDetailedFoldLabel, ""))
	introPrefixLength := len("摘要\n\n")
	firstBodyLimit := RichMessageByteLimit - wrapperLength - introPrefixLength
	detail := strings.Repeat("a", firstBodyLimit-10) + " " + citation + strings.Repeat("b", 20)

	messages := ComposeRichRecapMessages(RichRecapSummary{intro: "摘要"}, []string{detail})
	require.Len(t, messages, 2)
	require.Equal(t, 1, strings.Count(strings.Join(messages, ""), citation))
	require.NotContains(t, messages[0], "https://")
	require.Contains(t, messages[1], citation)
	requireValidRichRecapMessages(t, messages)
}

func TestComposeRichRecapMessagesPutsModelInfoOnlyAtEndOfLastPart(t *testing.T) {
	modelInfo := "- 濃縮總結：condensedModel\n- 詳細總結：detailModel\n- 校對模型：checkModel"
	detail := "## Topic A\n\n" + strings.Repeat("a", 17000) + "\n\n## Topic B\n\n" + strings.Repeat("b", 17000)

	messages := ComposeRichRecapMessages(
		RichRecapSummary{intro: "# 聊天回顧", condensed: "濃縮摘要", modelInfo: modelInfo},
		[]string{detail},
	)

	require.Len(t, messages, 2)
	requireValidRichRecapMessages(t, messages)
	require.NotContains(t, messages[0], richRecapModelInfoFoldLabel)
	require.True(t, strings.HasSuffix(messages[1], "\n\n"+richRecapFold(richRecapModelInfoFoldLabel, modelInfo)), messages[1])
	require.Equal(t, 1, strings.Count(messages[1], "<summary>"+richRecapModelInfoFoldLabel+"</summary>"))
	require.True(t, strings.HasPrefix(messages[1], richRecapFoldOpen(richRecapDetailedFoldLabel)+"## Topic B"), messages[1])
}

func TestComposeRichRecapMessagesMovesModelInfoToOwnMessageWhenLastPartIsFull(t *testing.T) {
	modelInfo := "- 濃縮總結：condensedModel"
	modelInfoFold := richRecapFold(richRecapModelInfoFoldLabel, modelInfo)
	detailFoldSize := len(richRecapFold(richRecapDetailedFoldLabel, ""))
	summary := RichRecapSummary{modelInfo: modelInfo}

	// The model information fold still fits exactly after the detail.
	fitting := strings.Repeat("a", RichMessageByteLimit-detailFoldSize-len("\n\n")-len(modelInfoFold))
	messages := ComposeRichRecapMessages(summary, []string{fitting})
	require.Len(t, messages, 1)
	require.Len(t, messages[0], RichMessageByteLimit)
	require.True(t, strings.HasSuffix(messages[0], modelInfoFold))

	// One more byte and the fold moves, whole, into its own final message.
	messages = ComposeRichRecapMessages(summary, []string{fitting + "a"})
	require.Len(t, messages, 2)
	requireValidRichRecapMessages(t, messages)
	require.NotContains(t, messages[0], richRecapModelInfoFoldLabel)
	require.Equal(t, modelInfoFold, messages[1])
}

func TestComposeRichRecapMessagesWithoutDetailedSummary(t *testing.T) {
	messages := ComposeRichRecapMessages(
		RichRecapSummary{intro: "# 聊天回顧", condensed: "濃縮摘要", modelInfo: "- 濃縮總結：condensedModel"},
		[]string{"", "  \n"},
	)

	require.Equal(t, []string{
		"# 聊天回顧\n\n" +
			richRecapFold(richRecapCondensedFoldLabel, "濃縮摘要") + "\n\n" +
			richRecapFold(richRecapModelInfoFoldLabel, "- 濃縮總結：condensedModel"),
	}, messages)
	require.NotContains(t, messages[0], richRecapDetailedFoldLabel)
}

func TestComposeRichRecapMessagesSplitsOversizedCondensedFoldIntoCompleteFolds(t *testing.T) {
	block := strings.Repeat("界", 4000) // 12000 bytes
	condensed := block + "\n\n" + block + "\n\n" + block
	modelInfo := "- 濃縮總結：condensedModel"

	messages := ComposeRichRecapMessages(
		RichRecapSummary{intro: "# 聊天回顧", condensed: condensed, modelInfo: modelInfo},
		[]string{"詳細內容"},
	)

	require.Len(t, messages, 2)
	requireValidRichRecapMessages(t, messages)
	require.True(t, strings.HasPrefix(messages[0], "# 聊天回顧\n\n"+richRecapFoldOpen(richRecapCondensedFoldLabel)), messages[0])
	require.True(t, strings.HasSuffix(messages[0], richRecapFoldClose))
	require.True(t, strings.HasPrefix(messages[1], richRecapFoldOpen(richRecapCondensedFoldLabel)), messages[1])
	require.Contains(t, messages[1], richRecapFold(richRecapDetailedFoldLabel, "詳細內容"))
	require.True(t, strings.HasSuffix(messages[1], richRecapFold(richRecapModelInfoFoldLabel, modelInfo)))
	require.Equal(t, 3*4000, strings.Count(strings.Join(messages, ""), "界"))
}

func TestComposeRichRecapMessagesSplitsSingleOversizedCondensedBlock(t *testing.T) {
	condensed := strings.Repeat("界", RichMessageByteLimit/3+100)

	messages := ComposeRichRecapMessages(
		RichRecapSummary{intro: "# 聊天回顧", condensed: condensed, modelInfo: "- 濃縮總結：condensedModel"},
		nil,
	)

	require.Len(t, messages, 2)
	requireValidRichRecapMessages(t, messages)
	for _, message := range messages {
		require.Equal(t, 1, strings.Count(message, richRecapFoldOpen(richRecapCondensedFoldLabel)))
	}

	require.Equal(t, RichMessageByteLimit/3+100, strings.Count(strings.Join(messages, ""), "界"))
	require.True(t, strings.HasSuffix(messages[1], richRecapFold(richRecapModelInfoFoldLabel, "- 濃縮總結：condensedModel")))
}

func TestComposeRichRecapMessagesKeepsEveryBlockOfLongCJKRecap(t *testing.T) {
	// A CJK recap with citation links that exceeds the byte limit while staying
	// under 32768 UTF-16 units. Under UTF-16 counting it was sent as a single
	// message and Telegram dropped its tail.
	blocks := make([]string, 0, 240)

	for index := 1; index <= 240; index++ {
		if index%4 == 1 {
			blocks = append(blocks, fmt.Sprintf("## 主題 %03d", index))
		}

		blocks = append(blocks, fmt.Sprintf(
			"- 【項目 %03d】這是模擬聊天回顧的條列內容，包含人名、數字與說明文字。 [1](https://t.me/c/123/%d) [2](https://t.me/c/123/%d)",
			index, index*2, index*2+1,
		))
	}

	detail := strings.Join(blocks, "\n\n")
	require.Greater(t, len(detail), RichMessageByteLimit)
	require.Less(t, len([]rune(detail)), 32768)

	messages := ComposeRichRecapMessages(RichRecapSummary{intro: "濃縮摘要"}, []string{detail})

	require.GreaterOrEqual(t, len(messages), 2)
	requireValidRichRecapMessages(t, messages)

	for _, message := range messages {
		require.Equal(t, 1, strings.Count(message, richRecapFoldOpen(richRecapDetailedFoldLabel)))
	}

	joined := strings.Join(messages, "\n")

	for index := 1; index <= 240; index++ {
		require.Equal(t, 1, strings.Count(joined, fmt.Sprintf("【項目 %03d】", index)), "item %d", index)
	}

	require.Equal(t, 480, strings.Count(joined, "](https://t.me/c/123/"))
}

func TestRuneCountWithinUTF8Bytes(t *testing.T) {
	runes := []rune("a界🧾")

	require.Equal(t, 0, runeCountWithinUTF8Bytes(runes, 0))
	require.Equal(t, 1, runeCountWithinUTF8Bytes(runes, 3))
	require.Equal(t, 2, runeCountWithinUTF8Bytes(runes, 4))
	require.Equal(t, 2, runeCountWithinUTF8Bytes(runes, 7))
	require.Equal(t, 3, runeCountWithinUTF8Bytes(runes, 8))
}

func TestComposeRichRecapMessagesHandlesMissingSections(t *testing.T) {
	require.Equal(t, []string{"Only intro"}, ComposeRichRecapMessages(RichRecapSummary{intro: "Only intro"}, nil))
	require.Empty(t, ComposeRichRecapMessages(RichRecapSummary{}, nil))
	require.NotNil(t, ComposeRichRecapMessages(RichRecapSummary{}, nil))
}

func TestComposeRichRecapMessagesMovesOversizedIntroIntoItsOwnMessages(t *testing.T) {
	intro := strings.Repeat("濃", RichMessageByteLimit/3+1)

	messages := ComposeRichRecapMessages(RichRecapSummary{intro: intro}, []string{"Detailed summary"})

	require.Len(t, messages, 2)
	requireValidRichRecapMessages(t, messages)
	require.NotContains(t, messages[0], "<details>")
	require.True(t, strings.HasSuffix(messages[1], richRecapFold(richRecapDetailedFoldLabel, "Detailed summary")))
	require.Equal(t, RichMessageByteLimit/3+1, strings.Count(strings.Join(messages, ""), "濃"))
}
