package chathistories

import (
	"errors"
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nekomeowww/insights-bot/pkg/bots/tgbot"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
)

// RichMessageByteLimit caps the Markdown source of one rich message in UTF-8
// bytes. Telegram keeps about 32768 bytes of text and link URLs per rich
// message and silently drops whatever follows, so the source stays below that
// with headroom. Counting UTF-16 units let CJK recaps overshoot almost
// threefold and lose their tail.
const RichMessageByteLimit = 30000

const (
	// RecapLanguageCallbackPrefix identifies direct in-bubble language-switch
	// callback queries (`rl:<token>:<targetLang>`).
	RecapLanguageCallbackPrefix = "rl:"

	// RecapLanguageCallbackDataMaxBytes enforces Telegram's 64-byte limit on
	// callback_data payloads.
	RecapLanguageCallbackDataMaxBytes = 64

	richRecapButtonIcon = "🔄 "
)

// recapLanguageRotationOrder defines the canonical language cycling sequence
// (`en -> zh-TW -> zh-CN -> en`).
var recapLanguageRotationOrder = []string{
	i18n.LanguageEnglish,
	i18n.LanguageTraditionalChinese,
	i18n.LanguageSimplifiedChinese,
}

// textBudget measures text against a delivery limit in one unit of length.
type textBudget struct {
	size        func(text string) int
	runesWithin func(runes []rune, limit int) int
}

var (
	// utf16UnitBudget matches how Telegram measures ordinary messages.
	utf16UnitBudget = textBudget{
		size:        tgbot.MessageLengthInUTF16Units,
		runesWithin: tgbot.RuneCountWithinUTF16Units,
	}
	// utf8ByteBudget matches how Telegram measures rich messages.
	utf8ByteBudget = textBudget{
		size:        func(text string) int { return len(text) },
		runesWithin: runeCountWithinUTF8Bytes,
	}
)

// runeCountWithinUTF8Bytes reports how many leading runes fit within maxBytes
// once encoded as UTF-8. A rune that would exceed the budget is left out.
func runeCountWithinUTF8Bytes(runes []rune, maxBytes int) int {
	size := 0

	for index, r := range runes {
		runeSize := utf8.RuneLen(r)
		if runeSize < 0 {
			// Invalid runes are encoded as the replacement character.
			runeSize = utf8.RuneLen(utf8.RuneError)
		}

		size += runeSize
		if size > maxBytes {
			return index
		}
	}

	return len(runes)
}

// Default summary labels of the collapsible recap folds. They mirror the
// English locale (modules.telegram.recap.richRecap.folds.*) and only apply
// to a RichRecapSummary that BuildRichRecapSummary did not produce, so the
// sections stay folded even then.
const (
	richRecapCondensedFoldLabel = "Condensed summary"
	richRecapDetailedFoldLabel  = "Detailed summary"
	richRecapModelInfoFoldLabel = "Model info"
)

// richRecapFoldLabels holds the summary lines of the collapsible folds in
// the recap's UI language.
type richRecapFoldLabels struct {
	condensed string
	detailed  string
	modelInfo string
}

// newRichRecapFoldLabels localizes the fold labels.
func newRichRecapFoldLabels(locale RecapLocale) richRecapFoldLabels {
	return richRecapFoldLabels{
		condensed: locale.T("modules.telegram.recap.richRecap.folds.condensed"),
		detailed:  locale.T("modules.telegram.recap.richRecap.folds.detailed"),
		modelInfo: locale.T("modules.telegram.recap.richRecap.folds.modelInfo"),
	}
}

// withDefaults fills empty labels with the English defaults: an empty label
// would leave its section unfolded.
func (l richRecapFoldLabels) withDefaults() richRecapFoldLabels {
	if l.condensed == "" {
		l.condensed = richRecapCondensedFoldLabel
	}
	if l.detailed == "" {
		l.detailed = richRecapDetailedFoldLabel
	}
	if l.modelInfo == "" {
		l.modelInfo = richRecapModelInfoFoldLabel
	}

	return l
}

const (
	richRecapFoldClose      = "\n\n</details>"
	richRecapBlockSeparator = "\n\n"
	maxReferencesPerMarker  = 5
)

// richRecapFoldOpen starts a native collapsible block whose summary line
// shows label.
func richRecapFoldOpen(label string) string {
	return "<details><summary>" + label + "</summary>\n\n"
}

var richRecapReferencePattern = regexp.MustCompile(`\{\{tg-ref:([^{}\r\n]*)\}\}`)
var richMarkdownHTMLTagPattern = regexp.MustCompile(`(?i)</?[a-z][^>\r\n]*>`)
var richMarkdownInlineLinkPattern = regexp.MustCompile(`!?\[([^\]\r\n]+)\]\([^)\r\n]+\)`)
var richMarkdownBareURLPattern = regexp.MustCompile(`https?://[^\s<>()]+`)
var richMarkdownLinkSpanPattern = regexp.MustCompile(`!?\[[^\]\r\n]*\]\([^)\s]+\)`)

// Telegram parses "@word" as a live mention entity only when the "@" sits at
// the start of the text or after a non-word character, so email-like tokens
// (word character before "@") stay untouched. "@+" collapses stacked "@@name"
// so stripping can never leave a fresh mention behind.
var richMarkdownMentionPattern = regexp.MustCompile(`(^|[^0-9A-Za-z_])@+([0-9A-Za-z_])`)

// richMarkdownInlineSpanPatterns capture the visible text of inline Rich
// Markdown decorations in group 1 so the text survives when a decoration is
// stripped.
var richMarkdownInlineSpanPatterns = []*regexp.Regexp{
	regexp.MustCompile(`\*\*((?:\\.|[^*\r\n])*)\*\*`),
	regexp.MustCompile(`__((?:\\.|[^_\r\n])*)__`),
	regexp.MustCompile(`~~((?:\\.|[^~\r\n])*)~~`),
	regexp.MustCompile("`([^`\\r\\n]*)`"),
	regexp.MustCompile(`\*((?:\\.|[^*\r\n])*)\*`),
	regexp.MustCompile(`_((?:\\.|[^_\r\n])*)_`),
}

var richMarkdownProtectedSpanPatterns = append(
	[]*regexp.Regexp{richMarkdownLinkSpanPattern},
	richMarkdownInlineSpanPatterns...,
)

// richMarkdownEscapableCharacters is the single set of characters escaped by
// EscapeRichMarkdownText and reversed by UnescapeRichMarkdownText.
const richMarkdownEscapableCharacters = "\\*_{}[]()#+-.!|><~`"

var richMarkdownTextEscaper = newRichMarkdownTextEscaper()

func newRichMarkdownTextEscaper() *strings.Replacer {
	pairs := make([]string, 0, len(richMarkdownEscapableCharacters)*2)
	for _, character := range richMarkdownEscapableCharacters {
		pairs = append(pairs, string(character), `\`+string(character))
	}

	return strings.NewReplacer(pairs...)
}

// EscapeRichMarkdownText escapes untrusted plain text for insertion into Rich
// Markdown generated by the application.
func EscapeRichMarkdownText(text string) string {
	text = strings.ReplaceAll(text, "\r\n", " ")
	text = strings.ReplaceAll(text, "\r", " ")
	text = strings.ReplaceAll(text, "\n", " ")
	return richMarkdownTextEscaper.Replace(strings.TrimSpace(text))
}

// UnescapeRichMarkdownText removes the escapes added by EscapeRichMarkdownText
// so the text can be rendered on plain-text surfaces.
func UnescapeRichMarkdownText(text string) string {
	runes := []rune(text)

	var builder strings.Builder

	builder.Grow(len(text))

	for index := 0; index < len(runes); index++ {
		if runes[index] == '\\' && index+1 < len(runes) &&
			strings.ContainsRune(richMarkdownEscapableCharacters, runes[index+1]) {
			index++
		}

		builder.WriteRune(runes[index])
	}

	return builder.String()
}

func formatChatID(chatID int64) string {
	chatIDStr := strconv.FormatInt(chatID, 10)
	if strings.HasPrefix(chatIDStr, "-100") {
		return strings.TrimPrefix(chatIDStr, "-100")
	}

	return chatIDStr
}

// SanitizeDetailedRecapMarkdown keeps the supported recap structure while
// removing model-authored HTML and links. Controlled source markers are
// resolved into whitelisted Telegram links after this function returns.
func SanitizeDetailedRecapMarkdown(markdown string) string {
	return sanitizeRichRecapMarkdown(markdown, func(line string) string {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, ">") {
			line = strings.TrimSpace(strings.TrimLeft(trimmed, ">"))
		}

		if strings.HasPrefix(strings.TrimSpace(line), "* ") {
			indentLength := len(line) - len(strings.TrimLeft(line, " \t"))
			line = line[:indentLength] + "- " + strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "* "))
		}

		if strings.Contains(line, "|") {
			line = strings.ReplaceAll(line, "|", "\\|")
		}

		return line
	})
}

// SanitizeCondensedRecapMarkdown preserves the richer visual vocabulary used
// by condensed recaps while removing model-authored HTML and links.
func SanitizeCondensedRecapMarkdown(markdown string) string {
	return sanitizeRichRecapMarkdown(markdown, func(line string) string {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "* ") {
			line = "- " + strings.TrimSpace(strings.TrimPrefix(trimmed, "* "))
			trimmed = strings.TrimSpace(line)
		}

		if strings.HasPrefix(trimmed, "# ") || strings.HasPrefix(trimmed, "## ") {
			line = "### " + strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
		}

		return line
	})
}

// sanitizeRichRecapMarkdown strips model-authored HTML, links, and code fences
// shared by every recap flavor, then lets transformLine rewrite what remains.
func sanitizeRichRecapMarkdown(markdown string, transformLine func(line string) string) string {
	markdown = normalizeRichMarkdown(markdown)
	markdown = richMarkdownInlineLinkPattern.ReplaceAllString(markdown, "$1")
	markdown = richMarkdownHTMLTagPattern.ReplaceAllString(markdown, "")
	markdown = richMarkdownBareURLPattern.ReplaceAllString(markdown, "")
	markdown = neutralizeRichMarkdownMentions(markdown)

	lines := strings.Split(markdown, "\n")
	sanitizedLines := make([]string, 0, len(lines))

	for _, line := range lines {
		if richMarkdownFenceMarker(strings.TrimSpace(line)) != "" {
			continue
		}

		sanitizedLines = append(sanitizedLines, strings.TrimRight(transformLine(line), " \t"))
	}

	return normalizeRichMarkdown(strings.Join(sanitizedLines, "\n"))
}

// ResolveRichRecapReferences replaces controlled virtual-message markers with
// links to real Telegram messages. Markers are removed for chat types that do
// not support private supergroup links.
func ResolveRichRecapReferences(
	markdown string,
	chatID int64,
	chatType telegram.ChatType,
	virtualToReal map[int64]int64,
) string {
	return richRecapReferencePattern.ReplaceAllStringFunc(markdown, func(marker string) string {
		if chatType != telegram.ChatTypeSuperGroup {
			return ""
		}

		matches := richRecapReferencePattern.FindStringSubmatch(marker)
		if len(matches) != 2 {
			return ""
		}

		links := make([]string, 0, maxReferencesPerMarker)
		seenRealIDs := make(map[int64]struct{}, maxReferencesPerMarker)
		for _, rawID := range strings.Split(matches[1], ",") {
			virtualID, err := strconv.ParseInt(strings.TrimSpace(rawID), 10, 64)
			if err != nil || virtualID <= 0 {
				continue
			}

			realID, exists := virtualToReal[virtualID]
			if !exists || realID <= 0 {
				continue
			}
			if _, duplicated := seenRealIDs[realID]; duplicated {
				continue
			}

			seenRealIDs[realID] = struct{}{}
			links = append(links, fmt.Sprintf(
				"[%d](https://t.me/c/%s/%d)",
				len(links)+1,
				formatChatID(chatID),
				realID,
			))
			if len(links) == maxReferencesPerMarker {
				break
			}
		}

		return strings.Join(links, " ")
	})
}

// ComposeRichRecapMessages lays out a recap and splits it into rich messages
// of at most RichMessageByteLimit bytes. This is the single place that defines
// the layout: the visible intro, the condensed summary fold, the visible
// general-group notice, the detailed summary fold, and the model information
// fold, which always closes the last message. A fold that does not fit in one
// message is split into several complete folds, so no message ends inside a
// <details> element.
func ComposeRichRecapMessages(summary RichRecapSummary, detailedSummaries []string) []string {
	return composeRichRecapMessagesWithLimit(summary, detailedSummaries, RichMessageByteLimit)
}

func composeRichRecapMessagesWithLimit(summary RichRecapSummary, detailedSummaries []string, limit int) []string {
	packer := richRecapPacker{limit: limit}
	labels := summary.labels.withDefaults()

	packer.add("", summary.intro, true)
	packer.add(labels.condensed, summary.condensed, false)
	packer.add("", summary.notice, true)
	packer.add(labels.detailed, joinRichMarkdownSummaries(detailedSummaries), false)
	packer.add(labels.modelInfo, summary.modelInfo, true)

	return packer.finish()
}

// normalizeAvailableRecapLanguages filters languages to supported canonical
// codes, deduplicated in canonical rotation order (en -> zh-TW -> zh-CN).
func normalizeAvailableRecapLanguages(languages []string) []string {
	present := make(map[string]struct{}, len(recapLanguageRotationOrder))

	for _, lang := range languages {
		if i18n.IsSupportedUILanguage(lang) {
			present[lang] = struct{}{}
		}
	}

	ordered := make([]string, 0, len(present))

	for _, lang := range recapLanguageRotationOrder {
		if _, ok := present[lang]; ok {
			ordered = append(ordered, lang)
		}
	}

	return ordered
}

// NextRecapLanguage returns the next verified language after currentLanguage in
// the canonical cycle `en -> zh-TW -> zh-CN -> en`. It returns ("", false) when
// fewer than two verified supported languages are available or currentLanguage
// is unsupported.
func NextRecapLanguage(currentLanguage string, availableLanguages []string) (string, bool) {
	available := normalizeAvailableRecapLanguages(availableLanguages)
	if len(available) < 2 {
		return "", false
	}

	currentIndex := -1

	for idx, lang := range recapLanguageRotationOrder {
		if lang == currentLanguage {
			currentIndex = idx

			break
		}
	}

	if currentIndex < 0 {
		return "", false
	}

	availableSet := make(map[string]struct{}, len(available))
	for _, lang := range available {
		availableSet[lang] = struct{}{}
	}

	cycleLen := len(recapLanguageRotationOrder)
	for offset := 1; offset < cycleLen; offset++ {
		candidate := recapLanguageRotationOrder[(currentIndex+offset)%cycleLen]
		if _, ok := availableSet[candidate]; ok {
			return candidate, true
		}
	}

	return "", false
}

func isValidRecapLanguageToken(token string) bool {
	if token == "" {
		return false
	}

	for _, r := range token {
		if r == ':' || unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}

	return true
}

// BuildRecapLanguageCallbackData formats and validates a direct language-switch
// callback_data string (`rl:<token>:<targetLanguage>`), enforcing Telegram's
// 64-byte limit.
func BuildRecapLanguageCallbackData(token string, targetLanguage string) (string, error) {
	if !isValidRecapLanguageToken(token) {
		return "", errors.New("invalid recap language callback token")
	}

	if !i18n.IsSupportedUILanguage(targetLanguage) {
		return "", fmt.Errorf("unsupported recap target language %q", targetLanguage)
	}

	data := RecapLanguageCallbackPrefix + token + ":" + targetLanguage
	if len(data) > RecapLanguageCallbackDataMaxBytes {
		return "", fmt.Errorf("recap language callback data exceeds %d bytes (%d)", RecapLanguageCallbackDataMaxBytes, len(data))
	}

	return data, nil
}

// ParseRecapLanguageCallbackData validates and splits a `rl:<token>:<targetLang>`
// callback payload.
func ParseRecapLanguageCallbackData(data string) (string, string, bool) {
	if len(data) > RecapLanguageCallbackDataMaxBytes {
		return "", "", false
	}

	rest, ok := strings.CutPrefix(data, RecapLanguageCallbackPrefix)
	if !ok {
		return "", "", false
	}

	token, targetLanguage, ok := strings.Cut(rest, ":")
	if !ok || strings.Contains(targetLanguage, ":") {
		return "", "", false
	}

	if !isValidRecapLanguageToken(token) || !i18n.IsSupportedUILanguage(targetLanguage) {
		return "", "", false
	}

	return token, targetLanguage, true
}

// BuildRecapLanguageButtonRow builds the uncollapsed left-aligned in-bubble
// Telegram Rich Message language-cycling button row for the given token and
// current language. When fewer than two verified languages are available, it
// returns an empty string and nil error so callers omit the button row.
func BuildRecapLanguageButtonRow(token string, currentLanguage string, availableLanguages []string) (string, error) {
	available := normalizeAvailableRecapLanguages(availableLanguages)
	if len(available) < 2 {
		return "", nil
	}

	nextLanguage, ok := NextRecapLanguage(currentLanguage, available)
	if !ok {
		return "", fmt.Errorf("unsupported current recap language %q", currentLanguage)
	}

	callbackData, err := BuildRecapLanguageCallbackData(token, nextLanguage)
	if err != nil {
		return "", err
	}

	label := richRecapButtonIcon + i18n.UILanguageNativeName(nextLanguage)

	return formatRichRecapButtonRow(callbackData, label), nil
}

func formatRichRecapButtonRow(callbackData, label string) string {
	safeLabel := strings.ReplaceAll(label, "\r\n", " ")
	safeLabel = strings.ReplaceAll(safeLabel, "\r", " ")
	safeLabel = strings.ReplaceAll(safeLabel, "\n", " ")

	return fmt.Sprintf(
		"<tg-button-row align=\"left\">\n<tg-button type=\"callback_data\" data=\"%s\">%s</tg-button>\n</tg-button-row>",
		html.EscapeString(callbackData),
		html.EscapeString(safeLabel),
	)
}

func maxUnescapedButtonRowBytes(nextLanguage string) int {
	maxData := strings.Repeat("a", RecapLanguageCallbackDataMaxBytes)
	label := richRecapButtonIcon + i18n.UILanguageNativeName(nextLanguage)

	return len(formatRichRecapButtonRow(maxData, label))
}

// RichRecapLanguageButtonConfig controls appending an in-bubble language
// cycling button row to each composed rich recap message while reserving its
// byte budget inside RichMessageByteLimit.
type RichRecapLanguageButtonConfig struct {
	// CurrentLanguage is the canonical language code of the rendered recap.
	CurrentLanguage string
	// AvailableLanguages lists the verified available canonical language codes.
	// When fewer than two verified languages are present, no button is appended.
	AvailableLanguages []string
	// Token is embedded in every part when TokenForPart is nil.
	Token string
	// TokenForPart returns an independent callback token for each zero-based
	// part index on multi-part (>30 KB) recaps. When set, it takes precedence
	// over Token and is called at most once per part.
	TokenForPart func(partIndex int) (string, error)
}

// RichRecapLanguageVariantInput supplies the localized summary and detailed
// sections for one verified language variant of a group recap.
type RichRecapLanguageVariantInput struct {
	Summary           RichRecapSummary
	DetailedSummaries []string
}

// RichRecapPartVariants holds one delivered rich message part and every
// verified localized variant sharing that part's callback token.
type RichRecapPartVariants struct {
	// Token is the per-part callback token embedded in every variant's cycling
	// button for this part (empty when fewer than two languages are available).
	Token string
	// DefaultMessage is the rendered Rich Markdown for the group's default
	// language (equal to Variants[defaultLanguage]).
	DefaultMessage string
	// Variants maps canonical language code to rendered Rich Markdown for this
	// part, each within RichMessageByteLimit bytes.
	Variants map[string]string
}

// ComposeRichRecapMessagesWithLanguageButton lays out a recap while reserving
// button-row byte budget inside RichMessageByteLimit so a button row can never
// flush into a standalone button-only trailing orphan message. When fewer than
// two verified languages are available, no button row is appended.
func ComposeRichRecapMessagesWithLanguageButton(
	summary RichRecapSummary,
	detailedSummaries []string,
	button RichRecapLanguageButtonConfig,
) ([]string, error) {
	available := normalizeAvailableRecapLanguages(button.AvailableLanguages)
	if len(available) < 2 {
		return ComposeRichRecapMessages(summary, detailedSummaries), nil
	}

	if button.TokenForPart != nil {
		parts, _, err := composeRichRecapWithPerPartTokens(summary, detailedSummaries, button.CurrentLanguage, available, button.TokenForPart)

		return parts, err
	}

	buttonRow, err := BuildRecapLanguageButtonRow(button.Token, button.CurrentLanguage, available)
	if err != nil {
		return nil, err
	}

	contentLimit := RichMessageByteLimit - len(richRecapBlockSeparator) - len(buttonRow)
	if contentLimit < minPackerLimitForSummary(summary) {
		return nil, errors.New("recap button row leaves insufficient message byte budget")
	}

	parts := composeRichRecapMessagesWithLimit(summary, detailedSummaries, contentLimit)
	if len(parts) == 0 {
		return []string{}, nil
	}

	result := make([]string, len(parts))
	for idx, part := range parts {
		result[idx] = part + richRecapBlockSeparator + buttonRow
	}

	return result, nil
}

// ComposeRichRecapMessagesAligned composes one language variant aligned to
// exact targetParts parts within RichMessageByteLimit, attaching each part's
// cycling button using tokens[partIndex] when at least two verified languages
// are available. Variants that expand beyond targetParts are cleanly bounded
// without breaking folds or links; variants that shrink below targetParts are
// split evenly across targetParts parts.
func ComposeRichRecapMessagesAligned(
	summary RichRecapSummary,
	detailedSummaries []string,
	targetParts int,
	currentLanguage string,
	availableLanguages []string,
	tokens []string,
) ([]string, error) {
	if targetParts <= 0 {
		return nil, fmt.Errorf("target recap part count must be positive, got %d", targetParts)
	}

	available := normalizeAvailableRecapLanguages(availableLanguages)
	buttonRows := make([]string, 0, targetParts)
	contentLimit := RichMessageByteLimit

	if len(available) >= 2 {
		if len(tokens) != targetParts {
			return nil, fmt.Errorf("expected %d tokens for %d recap parts, got %d", targetParts, targetParts, len(tokens))
		}

		maxRowBytes := 0

		for _, token := range tokens {
			row, err := BuildRecapLanguageButtonRow(token, currentLanguage, available)
			if err != nil {
				return nil, err
			}

			buttonRows = append(buttonRows, row)
			if len(row) > maxRowBytes {
				maxRowBytes = len(row)
			}
		}

		contentLimit = RichMessageByteLimit - len(richRecapBlockSeparator) - maxRowBytes
		if contentLimit < minPackerLimitForSummary(summary) {
			return nil, errors.New("recap button row leaves insufficient message byte budget")
		}
	}

	bodies := packRichRecapToPartCount(summary, detailedSummaries, targetParts, contentLimit)
	if len(bodies) == 0 {
		return []string{}, nil
	}

	if len(buttonRows) == 0 {
		return bodies, nil
	}

	result := make([]string, len(bodies))
	for idx, body := range bodies {
		result[idx] = body + richRecapBlockSeparator + buttonRows[idx]
	}

	return result, nil
}

// ComposeMultilingualRichRecapParts composes the default-language recap and
// aligns every other verified language variant to the exact same part count.
// When at least two verified languages are present, each part receives its own
// token from tokenForPart and an independent in-bubble cycling button within
// RichMessageByteLimit. When fewer than two verified languages are present, no
// buttons are attached and tokenForPart is not invoked.
func ComposeMultilingualRichRecapParts(
	defaultLanguage string,
	inputs map[string]RichRecapLanguageVariantInput,
	tokenForPart func(partIndex int) (string, error),
) ([]RichRecapPartVariants, error) {
	if !i18n.IsSupportedUILanguage(defaultLanguage) {
		return nil, fmt.Errorf("unsupported default recap language %q", defaultLanguage)
	}

	defaultInput, ok := inputs[defaultLanguage]
	if !ok {
		return nil, fmt.Errorf("missing default recap language %q in inputs", defaultLanguage)
	}

	rawLanguages := make([]string, 0, len(inputs))
	for lang := range inputs {
		rawLanguages = append(rawLanguages, lang)
	}

	available := normalizeAvailableRecapLanguages(rawLanguages)
	if len(available) < 2 {
		defaultParts := ComposeRichRecapMessages(defaultInput.Summary, defaultInput.DetailedSummaries)
		result := make([]RichRecapPartVariants, len(defaultParts))

		for idx, part := range defaultParts {
			result[idx] = RichRecapPartVariants{
				DefaultMessage: part,
				Variants: map[string]string{
					defaultLanguage: part,
				},
			}
		}

		return result, nil
	}

	defaultParts, tokens, err := composeRichRecapWithPerPartTokens(
		defaultInput.Summary,
		defaultInput.DetailedSummaries,
		defaultLanguage,
		available,
		tokenForPart,
	)
	if err != nil {
		return nil, err
	}

	if len(defaultParts) == 0 {
		return []RichRecapPartVariants{}, nil
	}

	targetParts := len(defaultParts)
	renderedByLang := make(map[string][]string, len(available))
	renderedByLang[defaultLanguage] = defaultParts

	for _, lang := range available {
		if lang == defaultLanguage {
			continue
		}

		variantInput := inputs[lang]

		alignedParts, err := ComposeRichRecapMessagesAligned(
			variantInput.Summary,
			variantInput.DetailedSummaries,
			targetParts,
			lang,
			available,
			tokens,
		)
		if err != nil {
			return nil, fmt.Errorf("compose aligned recap variant for %s: %w", lang, err)
		}

		if len(alignedParts) != targetParts {
			return nil, fmt.Errorf("recap variant for %s produced %d parts, expected %d", lang, len(alignedParts), targetParts)
		}

		renderedByLang[lang] = alignedParts
	}

	result := make([]RichRecapPartVariants, targetParts)

	for idx := range targetParts {
		variants := make(map[string]string, len(available))
		for _, lang := range available {
			variants[lang] = renderedByLang[lang][idx]
		}

		result[idx] = RichRecapPartVariants{
			Token:          tokens[idx],
			DefaultMessage: renderedByLang[defaultLanguage][idx],
			Variants:       variants,
		}
	}

	return result, nil
}

func composeRichRecapWithPerPartTokens(
	summary RichRecapSummary,
	detailedSummaries []string,
	currentLanguage string,
	available []string,
	tokenForPart func(partIndex int) (string, error),
) ([]string, []string, error) {
	if tokenForPart == nil {
		return nil, nil, errors.New("tokenForPart callback is required when language cycling is enabled")
	}

	nextLanguage, ok := NextRecapLanguage(currentLanguage, available)
	if !ok {
		return nil, nil, fmt.Errorf("unsupported current recap language %q", currentLanguage)
	}

	reserved := len(richRecapBlockSeparator) + maxUnescapedButtonRowBytes(nextLanguage)
	tokens := make([]string, 0, 1)

	for {
		contentLimit := RichMessageByteLimit - reserved
		if contentLimit < minPackerLimitForSummary(summary) {
			return nil, nil, errors.New("recap button row leaves insufficient message byte budget")
		}

		parts := composeRichRecapMessagesWithLimit(summary, detailedSummaries, contentLimit)
		if len(parts) == 0 {
			return []string{}, []string{}, nil
		}

		for len(tokens) < len(parts) {
			token, err := tokenForPart(len(tokens))
			if err != nil {
				return nil, nil, fmt.Errorf("generate token for recap part %d: %w", len(tokens), err)
			}

			tokens = append(tokens, token)
		}

		rows := make([]string, len(parts))
		maxRowBytes := 0
		overflow := false

		for idx, part := range parts {
			row, err := BuildRecapLanguageButtonRow(tokens[idx], currentLanguage, available)
			if err != nil {
				return nil, nil, err
			}

			rows[idx] = row
			if len(row) > maxRowBytes {
				maxRowBytes = len(row)
			}

			if len(part)+len(richRecapBlockSeparator)+len(row) > RichMessageByteLimit {
				overflow = true
			}
		}

		if !overflow {
			result := make([]string, len(parts))
			for idx, part := range parts {
				result[idx] = part + richRecapBlockSeparator + rows[idx]
			}

			return result, tokens[:len(parts)], nil
		}

		newReserved := len(richRecapBlockSeparator) + maxRowBytes
		if newReserved <= reserved {
			return nil, nil, errors.New("recap button row exceeds message byte budget")
		}

		reserved = newReserved
	}
}

const richRecapTruncationEllipsis = "…"

func minPackerLimitForSummary(summary RichRecapSummary) int {
	labels := summary.labels.withDefaults()
	maxWrapper := 0

	for _, label := range []string{labels.condensed, labels.detailed, labels.modelInfo} {
		wrapper := len(richRecapFoldOpen(label)) + len(richRecapFoldClose)
		if wrapper > maxWrapper {
			maxWrapper = wrapper
		}
	}

	return maxWrapper + 64
}

func allPartsWithinLimit(parts []string, limit int) bool {
	if len(parts) == 0 {
		return false
	}

	for _, part := range parts {
		if len(part) == 0 || len(part) > limit {
			return false
		}
	}

	return true
}

func truncateRichMarkdownForBudget(text string, maxBytes int) string {
	text = normalizeRichMarkdown(text)
	if text == "" || maxBytes <= 0 {
		return ""
	}

	if len(text) <= maxBytes {
		return text
	}

	headBudget := maxBytes - len(richRecapTruncationEllipsis)
	if headBudget <= 0 {
		return ""
	}

	head, _ := splitFragmentAtPreferredCut(text, headBudget, utf8ByteBudget, richMarkdownProtectedSpanPatterns)
	head = strings.TrimRight(head, " \t\n")

	if head == "" || len(head)+len(richRecapTruncationEllipsis) > maxBytes {
		return ""
	}

	return head + richRecapTruncationEllipsis
}

func packRichRecapToPartCount(summary RichRecapSummary, detailedSummaries []string, targetParts int, contentLimit int) []string {
	bodies := composeRichRecapMessagesWithLimit(summary, detailedSummaries, contentLimit)
	if len(bodies) == 0 || len(bodies) == targetParts {
		return bodies
	}

	if len(bodies) > targetParts {
		bodies = shrinkRichRecapToPartCount(summary, detailedSummaries, bodies, targetParts, contentLimit)
	}

	if len(bodies) < targetParts {
		bodies = expandRichRecapToPartCount(summary, detailedSummaries, bodies, targetParts, contentLimit)
	}

	return bodies
}

func binarySearchBoundedRichRecap(
	text string,
	targetParts int,
	contentLimit int,
	compose func(trimmed string) []string,
) []string {
	lo := 0
	hi := len(text)

	var best []string

	for lo <= hi {
		mid := lo + (hi-lo)/2
		candidate := compose(truncateRichMarkdownForBudget(text, mid))

		if len(candidate) <= targetParts && allPartsWithinLimit(candidate, contentLimit) {
			best = candidate
			lo = mid + 1

			continue
		}

		hi = mid - 1
	}

	return best
}

func shrinkRichRecapToPartCount(
	summary RichRecapSummary,
	detailedSummaries []string,
	current []string,
	targetParts int,
	contentLimit int,
) []string {
	joinedDetailed := joinRichMarkdownSummaries(detailedSummaries)
	if joinedDetailed != "" {
		best := binarySearchBoundedRichRecap(joinedDetailed, targetParts, contentLimit, func(trimmed string) []string {
			if trimmed == "" {
				return composeRichRecapMessagesWithLimit(summary, nil, contentLimit)
			}

			return composeRichRecapMessagesWithLimit(summary, []string{trimmed}, contentLimit)
		})
		if len(best) > 0 {
			return best
		}
	}

	if summary.condensed != "" {
		best := binarySearchBoundedRichRecap(summary.condensed, targetParts, contentLimit, func(trimmed string) []string {
			trimmedSummary := summary
			trimmedSummary.condensed = trimmed

			return composeRichRecapMessagesWithLimit(trimmedSummary, nil, contentLimit)
		})
		if len(best) > 0 {
			return best
		}
	}

	if summary.intro != "" {
		best := binarySearchBoundedRichRecap(summary.intro, targetParts, contentLimit, func(trimmed string) []string {
			trimmedSummary := summary
			trimmedSummary.condensed = ""
			trimmedSummary.intro = trimmed

			return composeRichRecapMessagesWithLimit(trimmedSummary, nil, contentLimit)
		})
		if len(best) > 0 {
			return best
		}
	}

	return current[:targetParts]
}

func expandRichRecapToPartCount(
	summary RichRecapSummary,
	detailedSummaries []string,
	current []string,
	targetParts int,
	contentLimit int,
) []string {
	minLimit := minPackerLimitForSummary(summary)
	if minLimit > contentLimit {
		minLimit = contentLimit
	}

	lo := minLimit
	hi := contentLimit

	var exactBest []string

	for lo <= hi {
		mid := lo + (hi-lo)/2
		candidate := composeRichRecapMessagesWithLimit(summary, detailedSummaries, mid)

		if len(candidate) > targetParts || !allPartsWithinLimit(candidate, contentLimit) {
			lo = mid + 1

			continue
		}

		if len(candidate) == targetParts {
			exactBest = candidate
		}

		hi = mid - 1
	}

	if len(exactBest) == targetParts {
		return exactBest
	}

	padded := append([]string(nil), current...)
	for len(padded) < targetParts {
		padded = append(padded, padded[len(padded)-1])
	}

	return padded
}

// richRecapPacker fills rich messages section by section, keeping each
// message within limit UTF-8 bytes.
type richRecapPacker struct {
	limit    int
	messages []string
	current  string
}

// room reports how many bytes the next section can still take in the current
// message once the separator in front of it is counted.
func (p *richRecapPacker) room() int {
	if p.current == "" {
		return p.limit
	}

	return p.limit - len(p.current) - len(richRecapBlockSeparator)
}

func (p *richRecapPacker) append(markdown string) {
	if p.current != "" {
		p.current += richRecapBlockSeparator
	}

	p.current += markdown
}

func (p *richRecapPacker) flush() {
	if p.current == "" {
		return
	}

	p.messages = append(p.messages, p.current)
	p.current = ""
}

// add places one section, folded under label unless label is empty. A
// section that does not fit in the room left is split at Markdown block
// boundaries, starting in the current message, and every piece of a folded
// section gets its own complete fold. A keepWhole section moves to a fresh
// message instead whenever it fits there.
func (p *richRecapPacker) add(label, markdown string, keepWhole bool) {
	markdown = normalizeRichMarkdown(markdown)
	if markdown == "" {
		return
	}

	open, closing := "", ""
	if label != "" {
		open, closing = richRecapFoldOpen(label), richRecapFoldClose
	}

	whole := open + markdown + closing
	if len(whole) <= p.room() {
		p.append(whole)
		return
	}

	if keepWhole {
		p.flush()

		if len(whole) <= p.room() {
			p.append(whole)
			return
		}
	}

	wrapperSize := len(open) + len(closing)
	laterLimit := p.limit - wrapperSize
	firstLimit := p.room() - wrapperSize

	// Too little room is left for even one rune: start in a fresh message.
	if firstLimit < utf8.UTFMax {
		p.flush()

		firstLimit = laterLimit
	}

	for index, chunk := range packRichMarkdownBlocks(splitRichMarkdownBlocks(markdown), firstLimit, laterLimit) {
		if index > 0 {
			p.flush()
		}

		p.append(open + chunk + closing)
	}
}

func (p *richRecapPacker) finish() []string {
	p.flush()

	if p.messages == nil {
		return []string{}
	}

	return p.messages
}

// neutralizeRichMarkdownMentions drops the "@" prefix from model-emitted
// @username tokens so recap deliveries never notify the mentioned users.
func neutralizeRichMarkdownMentions(markdown string) string {
	return richMarkdownMentionPattern.ReplaceAllString(markdown, "${1}${2}")
}

func normalizeRichMarkdown(markdown string) string {
	markdown = strings.ReplaceAll(markdown, "\r\n", "\n")
	markdown = strings.ReplaceAll(markdown, "\r", "\n")
	return strings.TrimSpace(markdown)
}

func joinRichMarkdownSummaries(summaries []string) string {
	nonEmpty := make([]string, 0, len(summaries))
	for _, summary := range summaries {
		if normalized := normalizeRichMarkdown(summary); normalized != "" {
			nonEmpty = append(nonEmpty, normalized)
		}
	}

	return strings.Join(nonEmpty, "\n\n")
}

func splitRichMarkdownBlocks(markdown string) []string {
	markdown = normalizeRichMarkdown(markdown)
	if markdown == "" {
		return []string{}
	}

	lines := strings.Split(markdown, "\n")
	blocks := make([]string, 0)
	currentLines := make([]string, 0)
	inFence := false
	fenceMarker := ""

	flush := func() {
		block := strings.TrimSpace(strings.Join(currentLines, "\n"))
		if block != "" {
			blocks = append(blocks, block)
		}
		currentLines = currentLines[:0]
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if marker := richMarkdownFenceMarker(trimmed); marker != "" {
			if !inFence {
				inFence = true
				fenceMarker = marker
			} else if strings.HasPrefix(trimmed, fenceMarker) {
				inFence = false
				fenceMarker = ""
			}
			currentLines = append(currentLines, line)
			continue
		}

		if trimmed == "" && !inFence {
			flush()
			continue
		}
		currentLines = append(currentLines, line)
	}
	flush()

	return mergeStandaloneHeadings(blocks)
}

func richMarkdownFenceMarker(line string) string {
	if strings.HasPrefix(line, "```") {
		return "```"
	}
	if strings.HasPrefix(line, "~~~") {
		return "~~~"
	}
	return ""
}

func mergeStandaloneHeadings(blocks []string) []string {
	merged := make([]string, 0, len(blocks))
	for index := 0; index < len(blocks); index++ {
		if isStandaloneMarkdownHeading(blocks[index]) && index+1 < len(blocks) {
			merged = append(merged, blocks[index]+"\n\n"+blocks[index+1])
			index++
			continue
		}
		merged = append(merged, blocks[index])
	}
	return merged
}

func isStandaloneMarkdownHeading(block string) bool {
	if strings.Contains(block, "\n") {
		return false
	}
	trimmed := strings.TrimSpace(block)
	for level := 1; level <= 6; level++ {
		if strings.HasPrefix(trimmed, strings.Repeat("#", level)+" ") {
			return true
		}
	}
	return false
}

func packRichMarkdownBlocks(blocks []string, firstLimit, laterLimit int) []string {
	if len(blocks) == 0 || firstLimit <= 0 || laterLimit <= 0 {
		return []string{}
	}

	chunks := make([]string, 0, 1)
	current := ""
	currentCount := 0
	currentLimit := firstLimit

	for _, originalBlock := range blocks {
		remainingBlock := originalBlock
		remainingCount := utf8ByteBudget.size(remainingBlock)

		for remainingBlock != "" {
			separator := ""
			separatorCount := 0

			if current != "" {
				separator = "\n\n"
				separatorCount = len(separator)
			}

			if currentCount+separatorCount+remainingCount <= currentLimit {
				current += separator + remainingBlock
				currentCount += separatorCount + remainingCount
				remainingBlock = ""

				continue
			}

			if current != "" {
				chunks = append(chunks, current)
				current = ""
				currentCount = 0
				currentLimit = laterLimit

				continue
			}

			head, tail := splitFragmentAtPreferredCut(remainingBlock, currentLimit, utf8ByteBudget, richMarkdownProtectedSpanPatterns)
			if head == "" {
				return chunks
			}

			chunks = append(chunks, head)
			currentLimit = laterLimit
			remainingBlock = tail
			remainingCount = utf8ByteBudget.size(remainingBlock)
		}
	}

	if current != "" {
		chunks = append(chunks, current)
	}
	return chunks
}

// splitFragmentAtPreferredCut cuts fragment into a head that fits limit, as
// measured by budget, and the remaining tail. It prefers sentence boundaries
// and avoids cuts inside spans matched by protectedPatterns.
func splitFragmentAtPreferredCut(fragment string, limit int, budget textBudget, protectedPatterns []*regexp.Regexp) (string, string) {
	runes := []rune(fragment)
	runeLimit := budget.runesWithin(runes, limit)
	if runeLimit >= len(runes) {
		return fragment, ""
	}
	if runeLimit < 1 {
		// Never stall on a single rune wider than the remaining budget.
		runeLimit = 1
	}

	cut := preferredFragmentCut(runes, runeLimit)
	cut = adjustCutForProtectedSpans(fragment, runes, cut, runeLimit, protectedPatterns)

	head := strings.TrimSpace(string(runes[:cut]))
	tail := strings.TrimSpace(string(runes[cut:]))
	if head == "" {
		head = string(runes[:runeLimit])
		tail = strings.TrimSpace(string(runes[runeLimit:]))
	}
	return head, tail
}

func preferredFragmentCut(runes []rune, limit int) int {
	cut := limit
	for index := limit - 1; index >= limit/2; index-- {
		switch runes[index] {
		case '\n', ' ', '\t', '。', '！', '？', '；':
			cut = index + 1
			index = -1
		}
	}

	return cut
}

func adjustCutForProtectedSpans(fragment string, runes []rune, cut, limit int, protectedPatterns []*regexp.Regexp) int {
	// Only spans overlapping the cut can move it, so bound the scan instead of
	// rescanning the whole fragment on every chunk. Spans longer than the
	// window cannot fit inside one chunk and are hard-cut regardless.
	if len(runes) > 2*limit {
		fragment = string(runes[:2*limit])
	}

	protectedStart := cut
	protectedEnd := 0

	for _, pattern := range protectedPatterns {
		for _, match := range pattern.FindAllStringIndex(fragment, -1) {
			start := utf8.RuneCountInString(fragment[:match[0]])
			end := start + utf8.RuneCountInString(fragment[match[0]:match[1]])

			if start >= cut || cut >= end {
				continue
			}
			if start > 0 && start < protectedStart {
				protectedStart = start
			}
			if start == 0 && end <= limit && end > protectedEnd {
				protectedEnd = end
			}
		}
	}

	adjusted := protectedStart
	if adjusted == cut && protectedEnd != 0 {
		adjusted = protectedEnd
	}
	if adjusted > 0 && adjusted < len(runes) && runes[adjusted-1] == '\\' {
		adjusted--
	}
	if adjusted <= 0 || adjusted > limit {
		return cut
	}
	return adjusted
}
