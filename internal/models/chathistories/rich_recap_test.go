package chathistories

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nekomeowww/insights-bot/pkg/bots/tgbot"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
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

func TestNextRecapLanguageFollowsCanonicalRotationAcrossAvailableLanguages(t *testing.T) {
	allThree := []string{i18n.LanguageSimplifiedChinese, "ja", i18n.LanguageEnglish, i18n.LanguageEnglish, i18n.LanguageTraditionalChinese}

	tables := []struct {
		name      string
		current   string
		available []string
		wantNext  string
		wantOK    bool
	}{
		{name: "full cycle en to zh-TW", current: i18n.LanguageEnglish, available: allThree, wantNext: i18n.LanguageTraditionalChinese, wantOK: true},
		{name: "full cycle zh-TW to zh-CN", current: i18n.LanguageTraditionalChinese, available: allThree, wantNext: i18n.LanguageSimplifiedChinese, wantOK: true},
		{name: "full cycle zh-CN to en", current: i18n.LanguageSimplifiedChinese, available: allThree, wantNext: i18n.LanguageEnglish, wantOK: true},
		{name: "degraded en and zh-TW from en", current: i18n.LanguageEnglish, available: []string{i18n.LanguageEnglish, i18n.LanguageTraditionalChinese}, wantNext: i18n.LanguageTraditionalChinese, wantOK: true},
		{name: "degraded en and zh-TW from zh-TW", current: i18n.LanguageTraditionalChinese, available: []string{i18n.LanguageEnglish, i18n.LanguageTraditionalChinese}, wantNext: i18n.LanguageEnglish, wantOK: true},
		{name: "degraded en and zh-CN from en", current: i18n.LanguageEnglish, available: []string{i18n.LanguageEnglish, i18n.LanguageSimplifiedChinese}, wantNext: i18n.LanguageSimplifiedChinese, wantOK: true},
		{name: "degraded en and zh-CN from zh-CN", current: i18n.LanguageSimplifiedChinese, available: []string{i18n.LanguageEnglish, i18n.LanguageSimplifiedChinese}, wantNext: i18n.LanguageEnglish, wantOK: true},
		{name: "degraded zh-TW and zh-CN from zh-TW", current: i18n.LanguageTraditionalChinese, available: []string{i18n.LanguageTraditionalChinese, i18n.LanguageSimplifiedChinese}, wantNext: i18n.LanguageSimplifiedChinese, wantOK: true},
		{name: "degraded zh-TW and zh-CN from zh-CN", current: i18n.LanguageSimplifiedChinese, available: []string{i18n.LanguageTraditionalChinese, i18n.LanguageSimplifiedChinese}, wantNext: i18n.LanguageTraditionalChinese, wantOK: true},
		{name: "single language cannot cycle", current: i18n.LanguageEnglish, available: []string{i18n.LanguageEnglish}, wantNext: "", wantOK: false},
		{name: "duplicate single language cannot cycle", current: i18n.LanguageEnglish, available: []string{i18n.LanguageEnglish, i18n.LanguageEnglish, "fr"}, wantNext: "", wantOK: false},
		{name: "empty available list", current: i18n.LanguageEnglish, available: nil, wantNext: "", wantOK: false},
		{name: "unsupported current language", current: "fr", available: allThree, wantNext: "", wantOK: false},
	}

	for _, table := range tables {
		t.Run(table.name, func(t *testing.T) {
			next, ok := NextRecapLanguage(table.current, table.available)
			require.Equal(t, table.wantOK, ok)
			require.Equal(t, table.wantNext, next)
		})
	}
}

func TestRecapLanguageCallbackDataValidationAndParsing(t *testing.T) {
	data, err := BuildRecapLanguageCallbackData("ab12_cd-34", i18n.LanguageTraditionalChinese)
	require.NoError(t, err)
	require.Equal(t, "rl:ab12_cd-34:zh-TW", data)

	token, lang, ok := ParseRecapLanguageCallbackData(data)
	require.True(t, ok)
	require.Equal(t, "ab12_cd-34", token)
	require.Equal(t, i18n.LanguageTraditionalChinese, lang)

	// Exact 48-byte token limit stays well within Telegram's 64-byte callback_data limit.
	maxToken := strings.Repeat("t", maxRecapLanguageVariantTokenLen)
	maxData, err := BuildRecapLanguageCallbackData(maxToken, i18n.LanguageTraditionalChinese)
	require.NoError(t, err)
	require.LessOrEqual(t, len(maxData), RecapLanguageCallbackDataMaxBytes)

	parsedToken, parsedLang, ok := ParseRecapLanguageCallbackData(maxData)
	require.True(t, ok)
	require.Equal(t, maxToken, parsedToken)
	require.Equal(t, i18n.LanguageTraditionalChinese, parsedLang)

	// One byte over the 48-byte token limit is rejected by both builder and parser.
	overlongToken := maxToken + "x"
	_, err = BuildRecapLanguageCallbackData(overlongToken, i18n.LanguageTraditionalChinese)
	require.Error(t, err)
	_, _, ok = ParseRecapLanguageCallbackData(RecapLanguageCallbackPrefix + overlongToken + ":" + i18n.LanguageTraditionalChinese)
	require.False(t, ok)

	invalidCases := []struct {
		id   string
		lang string
	}{
		{id: "", lang: i18n.LanguageEnglish},
		{id: "   ", lang: i18n.LanguageEnglish},
		{id: "bad:tok", lang: i18n.LanguageEnglish},
		{id: "bad tok", lang: i18n.LanguageEnglish},
		{id: "bad\ntok", lang: i18n.LanguageEnglish},
		{id: "bad\x00tok", lang: i18n.LanguageEnglish},
		{id: "bad/tok", lang: i18n.LanguageEnglish},
		{id: "bad&tok", lang: i18n.LanguageEnglish},
		{id: "bad<tok>", lang: i18n.LanguageEnglish},
		{id: `bad"tok`, lang: i18n.LanguageEnglish},
		{id: "中文tok", lang: i18n.LanguageEnglish},
		{id: "oktok", lang: "fr"},
		{id: "oktok", lang: ""},
	}

	for _, invalid := range invalidCases {
		_, err := BuildRecapLanguageCallbackData(invalid.id, invalid.lang)
		require.Error(t, err, "token=%q lang=%q", invalid.id, invalid.lang)

		_, _, ok := ParseRecapLanguageCallbackData(RecapLanguageCallbackPrefix + invalid.id + ":" + invalid.lang)
		require.False(t, ok, "token=%q lang=%q", invalid.id, invalid.lang)
	}

	_, _, ok = ParseRecapLanguageCallbackData("other:tok:en")
	require.False(t, ok)
}

func TestBuildRecapLanguageButtonRowRendersExactMarkupAndEscapesAttributes(t *testing.T) {
	allThree := []string{i18n.LanguageEnglish, i18n.LanguageTraditionalChinese, i18n.LanguageSimplifiedChinese}

	expected := map[string]string{
		i18n.LanguageEnglish: "<tg-button-row align=\"left\">\n" +
			"<tg-button type=\"callback_data\" data=\"rl:ab12cd34:zh-TW\">🔄 繁體中文</tg-button>\n" +
			"</tg-button-row>",
		i18n.LanguageTraditionalChinese: "<tg-button-row align=\"left\">\n" +
			"<tg-button type=\"callback_data\" data=\"rl:ab12cd34:zh-CN\">🔄 简体中文</tg-button>\n" +
			"</tg-button-row>",
		i18n.LanguageSimplifiedChinese: "<tg-button-row align=\"left\">\n" +
			"<tg-button type=\"callback_data\" data=\"rl:ab12cd34:en\">🔄 English</tg-button>\n" +
			"</tg-button-row>",
	}

	for current, want := range expected {
		t.Run(current, func(t *testing.T) {
			row, err := BuildRecapLanguageButtonRow("ab12cd34", current, allThree)
			require.NoError(t, err)
			require.Equal(t, want, row)
		})
	}

	// Fewer than 2 verified languages omits the button row cleanly without error.
	omitted, err := BuildRecapLanguageButtonRow("", i18n.LanguageEnglish, []string{i18n.LanguageEnglish})
	require.NoError(t, err)
	require.Empty(t, omitted)

	// Non-URL-safe tokens containing HTML-sensitive characters are rejected at build time.
	_, err = BuildRecapLanguageButtonRow(`tok"1&<x>`, i18n.LanguageEnglish, allThree)
	require.Error(t, err)

	// formatRichRecapButtonRow still defensively escapes HTML attributes.
	require.Equal(t,
		"<tg-button-row align=\"left\">\n"+
			"<tg-button type=\"callback_data\" data=\"rl:tok&#34;1&amp;&lt;x&gt;:zh-TW\">🔄 繁體中文</tg-button>\n"+
			"</tg-button-row>",
		formatRichRecapButtonRow(`rl:tok"1&<x>:zh-TW`, "🔄 繁體中文"),
	)

	// Invalid or overlong callback data fails cleanly when cycling is active.
	_, err = BuildRecapLanguageButtonRow(strings.Repeat("z", maxRecapLanguageVariantTokenLen+1), i18n.LanguageEnglish, allThree)
	require.Error(t, err)

	_, err = BuildRecapLanguageButtonRow("ab12cd34", "fr", allThree)
	require.Error(t, err)
}

func TestComposeRichRecapMessagesWithLanguageButtonPlacesButtonBelowFoldsAndOmitsForSingleLanguage(t *testing.T) {
	summary := RichRecapSummary{
		intro:     "# Chat recap: Ops\n\n_Automatic recap_",
		condensed: "Short condensed summary",
		modelInfo: "- Condensed summary: m1\n- Detailed summary: m2",
	}
	detailed := []string{"## Topic\n\nDetail body [1](https://t.me/c/123/456)"}
	allThree := []string{i18n.LanguageEnglish, i18n.LanguageTraditionalChinese, i18n.LanguageSimplifiedChinese}

	messages, err := ComposeRichRecapMessagesWithLanguageButton(summary, detailed, RichRecapLanguageButtonConfig{
		CurrentLanguage:    i18n.LanguageEnglish,
		AvailableLanguages: allThree,
		Token:              "tok123",
	})
	require.NoError(t, err)
	require.Len(t, messages, 1)
	requireValidRichRecapMessages(t, messages)

	wantButton, err := BuildRecapLanguageButtonRow("tok123", i18n.LanguageEnglish, allThree)
	require.NoError(t, err)
	require.True(t, strings.HasSuffix(messages[0], "</details>\n\n"+wantButton), messages[0])
	require.Equal(t, 3, strings.Count(messages[0], "<details>"))

	// Single verified language omits the button completely.
	tokenCalled := false
	singleMessages, err := ComposeRichRecapMessagesWithLanguageButton(summary, detailed, RichRecapLanguageButtonConfig{
		CurrentLanguage:    i18n.LanguageEnglish,
		AvailableLanguages: []string{i18n.LanguageEnglish},
		TokenForPart: func(int) (string, error) {
			tokenCalled = true
			return "unused", nil
		},
	})
	require.NoError(t, err)
	require.False(t, tokenCalled)
	require.Equal(t, ComposeRichRecapMessages(summary, detailed), singleMessages)
	require.NotContains(t, singleMessages[0], "<tg-button-row")

	// Empty recap never emits a button-only orphan message.
	emptyMessages, err := ComposeRichRecapMessagesWithLanguageButton(RichRecapSummary{}, nil, RichRecapLanguageButtonConfig{
		CurrentLanguage:    i18n.LanguageEnglish,
		AvailableLanguages: allThree,
		Token:              "tok123",
	})
	require.NoError(t, err)
	require.Empty(t, emptyMessages)
}

func TestComposeRichRecapMessagesWithLanguageButtonReservesByteBudgetAt30KBBoundary(t *testing.T) {
	allThree := []string{i18n.LanguageEnglish, i18n.LanguageTraditionalChinese, i18n.LanguageSimplifiedChinese}
	buttonRow, err := BuildRecapLanguageButtonRow("tok_edge", i18n.LanguageEnglish, allThree)
	require.NoError(t, err)

	modelInfo := "- Condensed summary: condensedModel\n- Detailed summary: detailModel"
	modelInfoFold := richRecapFold(richRecapModelInfoFoldLabel, modelInfo)
	detailFoldSize := len(richRecapFold(richRecapDetailedFoldLabel, ""))
	reserved := len("\n\n") + len(buttonRow)
	summary := RichRecapSummary{modelInfo: modelInfo}
	cfg := RichRecapLanguageButtonConfig{
		CurrentLanguage:    i18n.LanguageEnglish,
		AvailableLanguages: allThree,
		Token:              "tok_edge",
	}

	// Exact fit: detail + "\n\n" + modelInfoFold + "\n\n" + buttonRow == RichMessageByteLimit.
	exactDetailLen := RichMessageByteLimit - detailFoldSize - len("\n\n") - len(modelInfoFold) - reserved
	fitting, err := ComposeRichRecapMessagesWithLanguageButton(summary, []string{strings.Repeat("a", exactDetailLen)}, cfg)
	require.NoError(t, err)
	require.Len(t, fitting, 1)
	require.Len(t, fitting[0], RichMessageByteLimit)
	requireValidRichRecapMessages(t, fitting)
	require.True(t, strings.HasSuffix(fitting[0], modelInfoFold+"\n\n"+buttonRow))

	// One byte over: modelInfo moves cleanly to part 2 rather than letting the
	// button row split into a button-only trailing orphan message.
	overflowing, err := ComposeRichRecapMessagesWithLanguageButton(summary, []string{strings.Repeat("a", exactDetailLen+1)}, cfg)
	require.NoError(t, err)
	require.Len(t, overflowing, 2)
	requireValidRichRecapMessages(t, overflowing)

	for idx, part := range overflowing {
		require.True(t, strings.HasSuffix(part, "\n\n"+buttonRow), "part %d missing button row", idx)
		plain := RichMarkdownToPlainText(part)
		require.NotEmpty(t, plain, "part %d must never be a button-only orphan", idx)
		require.NotEmpty(t, SplitPlainText(plain, tgbot.MessageLengthLimit), "part %d plain-text fallback must be non-empty", idx)
		require.NotContains(t, plain, "tg-button")
		require.NotContains(t, plain, "rl:")
	}

	require.Contains(t, overflowing[1], modelInfoFold)
}

func TestComposeRichRecapMessagesWithLanguageButtonAssignsIndependentTokenPerPart(t *testing.T) {
	allThree := []string{i18n.LanguageEnglish, i18n.LanguageTraditionalChinese, i18n.LanguageSimplifiedChinese}
	firstBlock := "## Topic A\n\n" + strings.Repeat("a", 17000)
	secondBlock := "## Topic B\n\n" + strings.Repeat("b", 17000)

	seenIndices := make([]int, 0, 2)
	parts, err := ComposeRichRecapMessagesWithLanguageButton(
		RichRecapSummary{intro: "# Chat recap", condensed: "Brief", modelInfo: "- Condensed summary: m1"},
		[]string{firstBlock + "\n\n" + secondBlock},
		RichRecapLanguageButtonConfig{
			CurrentLanguage:    i18n.LanguageEnglish,
			AvailableLanguages: allThree,
			TokenForPart: func(partIndex int) (string, error) {
				seenIndices = append(seenIndices, partIndex)
				return fmt.Sprintf("parttok_%d", partIndex), nil
			},
		},
	)
	require.NoError(t, err)
	require.Len(t, parts, 2)
	require.Equal(t, []int{0, 1}, seenIndices)
	requireValidRichRecapMessages(t, parts)

	require.Contains(t, parts[0], `data="rl:parttok_0:zh-TW"`)
	require.NotContains(t, parts[0], "parttok_1")
	require.Contains(t, parts[1], `data="rl:parttok_1:zh-TW"`)
	require.NotContains(t, parts[1], "parttok_0")
}

func TestComposeMultilingualRichRecapPartsBoundsExpandedVariantAndAlignsShrunkVariant(t *testing.T) {
	t.Run("default 1 part bounds expanded translation to 1 part within 30KB", func(t *testing.T) {
		enSummary := BuildRichRecapSummary(RichRecapSummaryConfig{
			Locale:           testRecapLocale(t, i18n.LanguageEnglish),
			Title:            "Core Group",
			Hours:            4,
			Automatic:        true,
			CondensedSummary: "English condensed summary.",
		})
		zhTWSummary := BuildRichRecapSummary(RichRecapSummaryConfig{
			Locale:           testRecapLocale(t, i18n.LanguageTraditionalChinese),
			Title:            "Core Group",
			Hours:            4,
			Automatic:        true,
			CondensedSummary: "繁體中文濃縮總結。",
		})
		zhCNSummary := BuildRichRecapSummary(RichRecapSummaryConfig{
			Locale:           testRecapLocale(t, i18n.LanguageSimplifiedChinese),
			Title:            "Core Group",
			Hours:            4,
			Automatic:        true,
			CondensedSummary: "简体中文浓缩总结。",
		})

		enDetail := "## Topic\n\n" + strings.Repeat("English discussion item. ", 700) + "[1](https://t.me/c/123/10)"
		// CJK takes 3 bytes per char: ~36 KB exceeds a single 30 KB rich message.
		zhTWDetail := "## 主題\n\n" + strings.Repeat("這是一段很長的繁體中文討論內容，包含參考連結 [1](https://t.me/c/123/10)。", 420)
		zhCNDetail := "## 主题\n\n" + strings.Repeat("这是一段很长的简体中文讨论内容。", 400)

		require.Less(t, len(enDetail), RichMessageByteLimit-2000)
		require.Greater(t, len(zhTWDetail), RichMessageByteLimit)

		partVariants, err := ComposeMultilingualRichRecapParts(
			i18n.LanguageEnglish,
			map[string]RichRecapLanguageVariantInput{
				i18n.LanguageEnglish:            {Summary: enSummary, DetailedSummaries: []string{enDetail}},
				i18n.LanguageTraditionalChinese: {Summary: zhTWSummary, DetailedSummaries: []string{zhTWDetail}},
				i18n.LanguageSimplifiedChinese:  {Summary: zhCNSummary, DetailedSummaries: []string{zhCNDetail}},
			},
			func(partIndex int) (string, error) {
				return fmt.Sprintf("single_%d", partIndex), nil
			},
		)
		require.NoError(t, err)
		require.Len(t, partVariants, 1)

		part := partVariants[0]
		require.Equal(t, "single_0", part.Token)
		require.Equal(t, part.Variants[i18n.LanguageEnglish], part.DefaultMessage)
		require.Len(t, part.Variants, 3)

		// Verify cycling buttons on the shared token: en -> zh-TW -> zh-CN -> en.
		require.Contains(t, part.Variants[i18n.LanguageEnglish], `data="rl:single_0:zh-TW">🔄 繁體中文</tg-button>`)
		require.Contains(t, part.Variants[i18n.LanguageTraditionalChinese], `data="rl:single_0:zh-CN">🔄 简体中文</tg-button>`)
		require.Contains(t, part.Variants[i18n.LanguageSimplifiedChinese], `data="rl:single_0:en">🔄 English</tg-button>`)

		for lang, body := range part.Variants {
			requireValidRichRecapMessages(t, []string{body})
			// Model info fold and condensed fold survive bounding.
			require.GreaterOrEqual(t, strings.Count(body, "<details>"), 3, "lang %s missing folds", lang)
			// Citation links must never be half-cut.
			require.Equal(t, strings.Count(body, "[1]("), strings.Count(body, "[1](https://t.me/c/123/10)"), "lang %s split citation link", lang)

			plain := RichMarkdownToPlainText(body)
			require.NotEmpty(t, SplitPlainText(plain, tgbot.MessageLengthLimit), "lang %s empty plain fallback", lang)
			require.NotContains(t, plain, "tg-button")
			require.NotContains(t, plain, "rl:")
		}
	})

	t.Run("default 2 parts aligns shrunk 1-part translation to 2 independently switchable parts", func(t *testing.T) {
		zhTWSummary := BuildRichRecapSummary(RichRecapSummaryConfig{
			Locale:           testRecapLocale(t, i18n.LanguageTraditionalChinese),
			Title:            "Long Group",
			Hours:            12,
			Automatic:        true,
			CondensedSummary: "繁體濃縮總結。",
		})
		enSummary := BuildRichRecapSummary(RichRecapSummaryConfig{
			Locale:           testRecapLocale(t, i18n.LanguageEnglish),
			Title:            "Long Group",
			Hours:            12,
			Automatic:        true,
			CondensedSummary: "English condensed summary.",
		})

		zhBlocks := make([]string, 0, 220)
		enBlocks := make([]string, 0, 220)

		for idx := 1; idx <= 220; idx++ {
			zhBlocks = append(zhBlocks, fmt.Sprintf("- 【項目 %03d】這是一段比較長的繁體中文詳細討論記錄，用來讓預設語言超過單則 Rich Message 上限。[1](https://t.me/c/123/%d)", idx, idx))
			enBlocks = append(enBlocks, fmt.Sprintf("- [Item %03d] Concise English summary point. [1](https://t.me/c/123/%d)", idx, idx))
		}

		zhDetail := strings.Join(zhBlocks, "\n\n")
		enDetail := strings.Join(enBlocks, "\n\n")

		require.Greater(t, len(zhDetail), RichMessageByteLimit)
		require.Less(t, len(enDetail), RichMessageByteLimit-5000)

		partVariants, err := ComposeMultilingualRichRecapParts(
			i18n.LanguageTraditionalChinese,
			map[string]RichRecapLanguageVariantInput{
				i18n.LanguageTraditionalChinese: {Summary: zhTWSummary, DetailedSummaries: []string{zhDetail}},
				i18n.LanguageEnglish:            {Summary: enSummary, DetailedSummaries: []string{enDetail}},
			},
			func(partIndex int) (string, error) {
				return fmt.Sprintf("multi_%d", partIndex), nil
			},
		)
		require.NoError(t, err)
		require.Len(t, partVariants, 2)

		for idx, part := range partVariants {
			wantToken := fmt.Sprintf("multi_%d", idx)
			require.Equal(t, wantToken, part.Token)
			require.Equal(t, part.Variants[i18n.LanguageTraditionalChinese], part.DefaultMessage)
			require.Len(t, part.Variants, 2)

			// Degraded 2-language rotation: zh-TW <-> en with each part's own token.
			require.Contains(t, part.Variants[i18n.LanguageTraditionalChinese], fmt.Sprintf(`data="rl:%s:en">🔄 English</tg-button>`, wantToken))
			require.Contains(t, part.Variants[i18n.LanguageEnglish], fmt.Sprintf(`data="rl:%s:zh-TW">🔄 繁體中文</tg-button>`, wantToken))

			for lang, body := range part.Variants {
				requireValidRichRecapMessages(t, []string{body})
				plain := RichMarkdownToPlainText(body)
				require.NotEmpty(t, SplitPlainText(plain, tgbot.MessageLengthLimit), "part %d lang %s", idx, lang)
				require.NotContains(t, plain, "tg-button")
				require.NotContains(t, plain, "rl:")
			}
		}

		// Both aligned English parts carry distinct sections of the English detail.
		require.Contains(t, partVariants[0].Variants[i18n.LanguageEnglish], "[Item 001]")
		require.Contains(t, partVariants[1].Variants[i18n.LanguageEnglish], "[Item 220]")
	})

	t.Run("default 2 parts aligns both 1-part and 3-part variants to 2 parts", func(t *testing.T) {
		zhTWSummary := BuildRichRecapSummary(RichRecapSummaryConfig{
			Locale:           testRecapLocale(t, i18n.LanguageTraditionalChinese),
			Title:            "Mega Group",
			Hours:            24,
			Automatic:        true,
			CondensedSummary: "繁體濃縮總結。",
		})
		enSummary := BuildRichRecapSummary(RichRecapSummaryConfig{
			Locale:           testRecapLocale(t, i18n.LanguageEnglish),
			Title:            "Mega Group",
			Hours:            24,
			Automatic:        true,
			CondensedSummary: "English condensed summary.",
		})
		zhCNSummary := BuildRichRecapSummary(RichRecapSummaryConfig{
			Locale:           testRecapLocale(t, i18n.LanguageSimplifiedChinese),
			Title:            "Mega Group",
			Hours:            24,
			Automatic:        true,
			CondensedSummary: "简体浓缩总结。",
		})

		zhTWDetail := "## 主題\n\n" + strings.Repeat("繁體中文討論段落內容。", 1100)                  // ~36 KB -> 2 parts
		enDetail := "## Topic\n\n" + strings.Repeat("Short English note. ", 600)         // ~12 KB -> 1 part
		zhCNDetail := "## 主题\n\n" + strings.Repeat("这是一段非常长的简体中文讨论内容，用来模拟译文膨胀到三段。", 750) // ~74 KB -> 3 parts

		partVariants, err := ComposeMultilingualRichRecapParts(
			i18n.LanguageTraditionalChinese,
			map[string]RichRecapLanguageVariantInput{
				i18n.LanguageTraditionalChinese: {Summary: zhTWSummary, DetailedSummaries: []string{zhTWDetail}},
				i18n.LanguageEnglish:            {Summary: enSummary, DetailedSummaries: []string{enDetail}},
				i18n.LanguageSimplifiedChinese:  {Summary: zhCNSummary, DetailedSummaries: []string{zhCNDetail}},
			},
			func(partIndex int) (string, error) {
				return fmt.Sprintf("mega_%d", partIndex), nil
			},
		)
		require.NoError(t, err)
		require.Len(t, partVariants, 2)

		for idx, part := range partVariants {
			wantToken := fmt.Sprintf("mega_%d", idx)
			require.Equal(t, wantToken, part.Token)
			require.Len(t, part.Variants, 3)
			require.Contains(t, part.Variants[i18n.LanguageTraditionalChinese], fmt.Sprintf(`data="rl:%s:zh-CN">🔄 简体中文</tg-button>`, wantToken))
			require.Contains(t, part.Variants[i18n.LanguageSimplifiedChinese], fmt.Sprintf(`data="rl:%s:en">🔄 English</tg-button>`, wantToken))
			require.Contains(t, part.Variants[i18n.LanguageEnglish], fmt.Sprintf(`data="rl:%s:zh-TW">🔄 繁體中文</tg-button>`, wantToken))

			for lang, body := range part.Variants {
				requireValidRichRecapMessages(t, []string{body})
				plain := RichMarkdownToPlainText(body)
				require.NotEmpty(t, SplitPlainText(plain, tgbot.MessageLengthLimit), "part %d lang %s", idx, lang)
			}
		}
	})

	t.Run("rejects invalid arguments and overlong tokens cleanly", func(t *testing.T) {
		summary := RichRecapSummary{intro: "# Recap", condensed: "Brief"}

		_, err := ComposeRichRecapMessagesAligned(summary, nil, 0, i18n.LanguageEnglish, []string{i18n.LanguageEnglish, i18n.LanguageTraditionalChinese}, nil)
		require.Error(t, err)

		_, err = ComposeRichRecapMessagesAligned(summary, nil, 2, i18n.LanguageEnglish, []string{i18n.LanguageEnglish, i18n.LanguageTraditionalChinese}, []string{"only_one"})
		require.Error(t, err)

		_, err = ComposeMultilingualRichRecapParts("fr", map[string]RichRecapLanguageVariantInput{}, nil)
		require.Error(t, err)

		_, err = ComposeMultilingualRichRecapParts(i18n.LanguageEnglish, map[string]RichRecapLanguageVariantInput{}, nil)
		require.Error(t, err)

		twoInputs := map[string]RichRecapLanguageVariantInput{
			i18n.LanguageEnglish:            {Summary: summary},
			i18n.LanguageTraditionalChinese: {Summary: summary},
		}

		_, err = ComposeMultilingualRichRecapParts(i18n.LanguageEnglish, twoInputs, nil)
		require.Error(t, err)

		// A 58-byte token fits `rl:<tok>:en` (64 bytes) for zh-CN->en, but exceeds
		// 64 bytes for `rl:<tok>:zh-TW` (67 bytes) and must be rejected.
		threeInputs := map[string]RichRecapLanguageVariantInput{
			i18n.LanguageEnglish:            {Summary: summary},
			i18n.LanguageTraditionalChinese: {Summary: summary},
			i18n.LanguageSimplifiedChinese:  {Summary: summary},
		}
		_, err = ComposeMultilingualRichRecapParts(i18n.LanguageSimplifiedChinese, threeInputs, func(int) (string, error) {
			return strings.Repeat("t", 58), nil
		})
		require.Error(t, err)
	})

	t.Run("single verified language degrades cleanly without tokens or buttons", func(t *testing.T) {
		summary := BuildRichRecapSummary(RichRecapSummaryConfig{
			Locale:           testRecapLocale(t, i18n.LanguageEnglish),
			Title:            "Solo Group",
			Hours:            2,
			Automatic:        true,
			CondensedSummary: "Only English survived.",
		})

		tokenCalled := false
		partVariants, err := ComposeMultilingualRichRecapParts(
			i18n.LanguageEnglish,
			map[string]RichRecapLanguageVariantInput{
				i18n.LanguageEnglish: {Summary: summary, DetailedSummaries: []string{"## Topic\n\nDetails"}},
			},
			func(int) (string, error) {
				tokenCalled = true
				return "never", nil
			},
		)
		require.NoError(t, err)
		require.False(t, tokenCalled)
		require.Len(t, partVariants, 1)
		require.Empty(t, partVariants[0].Token)
		require.NotContains(t, partVariants[0].DefaultMessage, "<tg-button-row")
		require.Equal(t, map[string]string{i18n.LanguageEnglish: partVariants[0].DefaultMessage}, partVariants[0].Variants)
	})

	t.Run("accepts max-length URL-safe per-part tokens and rejects malformed tokens", func(t *testing.T) {
		allThree := []string{i18n.LanguageEnglish, i18n.LanguageTraditionalChinese, i18n.LanguageSimplifiedChinese}
		maxToken := strings.Repeat("A", maxRecapLanguageVariantTokenLen)
		row, err := BuildRecapLanguageButtonRow(maxToken, i18n.LanguageEnglish, allThree)
		require.NoError(t, err)

		detailFoldSize := len(richRecapFold(richRecapDetailedFoldLabel, ""))
		detailLen := RichMessageByteLimit - detailFoldSize - len("\n\n") - maxUnescapedButtonRowBytes(i18n.LanguageTraditionalChinese)
		parts, err := ComposeRichRecapMessagesWithLanguageButton(
			RichRecapSummary{},
			[]string{strings.Repeat("a", detailLen)},
			RichRecapLanguageButtonConfig{
				CurrentLanguage:    i18n.LanguageEnglish,
				AvailableLanguages: allThree,
				TokenForPart: func(int) (string, error) {
					return maxToken, nil
				},
			},
		)
		require.NoError(t, err)
		require.Len(t, parts, 1)
		requireValidRichRecapMessages(t, parts)
		require.True(t, strings.HasSuffix(parts[0], "\n\n"+row))

		for _, badToken := range []string{`tok"1&<x>`, "bad/token", "中文token", strings.Repeat("a", maxRecapLanguageVariantTokenLen+1)} {
			_, err = ComposeRichRecapMessagesWithLanguageButton(
				RichRecapSummary{intro: "# Recap"},
				nil,
				RichRecapLanguageButtonConfig{
					CurrentLanguage:    i18n.LanguageEnglish,
					AvailableLanguages: allThree,
					TokenForPart: func(int) (string, error) {
						return badToken, nil
					},
				},
			)
			require.Error(t, err, "badToken=%q", badToken)
		}
	})

	t.Run("bounds oversized condensed fold and splits short variants without duplicating", func(t *testing.T) {
		allTwo := []string{i18n.LanguageEnglish, i18n.LanguageTraditionalChinese}

		oversizedCondensed := RichRecapSummary{
			intro:     "# Chat recap",
			condensed: strings.Repeat("界", RichMessageByteLimit/3+200),
			modelInfo: "- Condensed summary: m1",
		}
		bounded, err := ComposeRichRecapMessagesAligned(oversizedCondensed, nil, 1, i18n.LanguageTraditionalChinese, allTwo, []string{"tok_c"})
		require.NoError(t, err)
		require.Len(t, bounded, 1)
		requireValidRichRecapMessages(t, bounded)
		require.Contains(t, bounded[0], `data="rl:tok_c:en">🔄 English</tg-button>`)
		require.NotEmpty(t, RichMarkdownToPlainText(bounded[0]))

		shortSummary := RichRecapSummary{intro: "Hi there"}
		aligned, err := ComposeRichRecapMessagesAligned(shortSummary, nil, 2, i18n.LanguageEnglish, allTwo, []string{"tok_0", "tok_1"})
		require.NoError(t, err)
		require.Len(t, aligned, 2)
		requireValidRichRecapMessages(t, aligned)
		require.Contains(t, aligned[0], `data="rl:tok_0:zh-TW">🔄 繁體中文</tg-button>`)
		require.Contains(t, aligned[1], `data="rl:tok_1:zh-TW">🔄 繁體中文</tg-button>`)
		require.NotEqual(t, RichMarkdownToPlainText(aligned[0]), RichMarkdownToPlainText(aligned[1]))
		require.Equal(t, "Hi", RichMarkdownToPlainText(aligned[0]))
		require.Equal(t, "there", RichMarkdownToPlainText(aligned[1]))
	})
}

func TestComposeRichRecapMessagesAlignedAvoidsShrinkExpandAndTrailingDuplication(t *testing.T) {
	allTwo := []string{i18n.LanguageEnglish, i18n.LanguageTraditionalChinese}

	t.Run("shrink overshoot expands shrunk inputs into distinct parts instead of duplicating", func(t *testing.T) {
		summary := RichRecapSummary{
			intro:     "# Chat recap",
			condensed: "Brief",
			modelInfo: "- Condensed summary: m1",
		}
		// Total exceeds 2*RichMessageByteLimit (~3 parts), while binary-search truncation
		// snaps back before the protected span to "Line 1.\n\nLine 2." (1 part < targetParts=2).
		overshootDetailed := "Line 1.\n\nLine 2.\n\n**" + strings.Repeat("x", 59450) + "**"

		parts, err := ComposeRichRecapMessagesAligned(summary, []string{overshootDetailed}, 2, i18n.LanguageEnglish, allTwo, []string{"tok_0", "tok_1"})
		require.NoError(t, err)
		require.Len(t, parts, 2)
		requireValidRichRecapMessages(t, parts)

		plain0 := RichMarkdownToPlainText(parts[0])
		plain1 := RichMarkdownToPlainText(parts[1])

		require.NotEmpty(t, plain0)
		require.NotEmpty(t, plain1)
		require.NotEqual(t, plain0, plain1, "trailing part must never be a verbatim duplicate")

		combined := plain0 + "\n" + plain1
		require.Contains(t, combined, "Line 1.")
		require.Contains(t, combined, "Line 2.")
		require.Contains(t, parts[0], `data="rl:tok_0:zh-TW"`)
		require.Contains(t, parts[1], `data="rl:tok_1:zh-TW"`)
	})

	t.Run("short multi-section variant below minPackerLimit splits structurally without duplicating", func(t *testing.T) {
		summary := RichRecapSummary{
			intro:     "# Recap",
			condensed: "Short summary.",
		}
		detailed := []string{"Point A [1](https://t.me/c/123/1)\n\nPoint B [2](https://t.me/c/123/2)"}

		parts, err := ComposeRichRecapMessagesAligned(summary, detailed, 3, i18n.LanguageEnglish, allTwo, []string{"tok_0", "tok_1", "tok_2"})
		require.NoError(t, err)
		require.Len(t, parts, 3)
		requireValidRichRecapMessages(t, parts)

		plains := make([]string, len(parts))
		for idx, part := range parts {
			plains[idx] = RichMarkdownToPlainText(part)
			require.NotEmpty(t, plains[idx], "part %d must have visible text", idx)
			require.Contains(t, part, fmt.Sprintf(`data="rl:tok_%d:zh-TW"`, idx))
		}

		require.NotEqual(t, plains[0], plains[1])
		require.NotEqual(t, plains[1], plains[2])
		require.NotEqual(t, plains[0], plains[2])

		joinedMarkdown := strings.Join(parts, "\n")
		require.Contains(t, joinedMarkdown, "[1](https://t.me/c/123/1)")
		require.Contains(t, joinedMarkdown, "[2](https://t.me/c/123/2)")
	})

	t.Run("single-line variant with protected links splits cleanly without breaking links or duplicating", func(t *testing.T) {
		summary := RichRecapSummary{intro: "# Recap"}
		detailed := []string{"Alpha [1](https://t.me/c/123/10) beta [2](https://t.me/c/123/20)"}

		parts, err := ComposeRichRecapMessagesAligned(summary, detailed, 3, i18n.LanguageEnglish, allTwo, []string{"tok_0", "tok_1", "tok_2"})
		require.NoError(t, err)
		require.Len(t, parts, 3)
		requireValidRichRecapMessages(t, parts)

		seen := make(map[string]struct{}, len(parts))

		for idx, part := range parts {
			plain := RichMarkdownToPlainText(part)
			require.NotEmpty(t, plain)
			_, dup := seen[plain]
			require.False(t, dup, "part %d duplicated another part verbatim", idx)
			seen[plain] = struct{}{}
		}

		joinedMarkdown := strings.Join(parts, "\n")
		require.Contains(t, joinedMarkdown, "[1](https://t.me/c/123/10)")
		require.Contains(t, joinedMarkdown, "[2](https://t.me/c/123/20)")
	})

	t.Run("indivisible single-unit variant returns error instead of duplicating trailing part", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			summary RichRecapSummary
		}{
			{name: "single rune", summary: RichRecapSummary{intro: "X"}},
			{name: "single indivisible link", summary: RichRecapSummary{intro: "[1](https://t.me/c/123/10)"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := ComposeRichRecapMessagesAligned(tc.summary, nil, 2, i18n.LanguageEnglish, allTwo, []string{"tok_0", "tok_1"})
				require.Error(t, err)
			})
		}
	})
}
