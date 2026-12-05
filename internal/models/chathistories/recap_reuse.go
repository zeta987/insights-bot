package chathistories

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/google/uuid"
	"github.com/samber/lo"
	goopenai "github.com/sashabaranov/go-openai"
	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/ent"
	"github.com/nekomeowww/insights-bot/ent/chathistories"
	"github.com/nekomeowww/insights-bot/ent/logchathistoriesrecap"
	"github.com/nekomeowww/insights-bot/ent/predicate"
	"github.com/nekomeowww/insights-bot/internal/thirdparty/openai"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
)

const (
	// maxReusedRecapOverlap is how many messages an earlier recap may share
	// with recaps already chosen. Automatic recaps that run back to back can
	// share a few messages at their edges.
	maxReusedRecapOverlap = 5
	// maxReusableRecapCandidates caps how many stored recaps are considered.
	maxReusableRecapCandidates = 50
	// recapMergeAttempts is how many times the merge call is tried before
	// falling back to summarizing every message.
	recapMergeAttempts = 2
)

// RecapReuse describes how a recap reused earlier recaps of the same chat.
type RecapReuse struct {
	// ReusedRecaps is how many earlier recaps were merged.
	ReusedRecaps int
	// SummarizedMessages is how many messages no earlier recap covered; they
	// were summarized again before merging.
	SummarizedMessages int
	// LastReusedMessageAge is how long before the recap the last message
	// covered by an earlier recap was sent.
	LastReusedMessageAge time.Duration
}

// ManualRecapResult is a detailed recap ready for delivery.
type ManualRecapResult struct {
	LogID     uuid.UUID
	Summaries []string
	// UnresolvedSummaries holds the detailed recap parts before
	// {{tg-ref:...}} reference expansion, aligned with Summaries.
	UnresolvedSummaries []string
	// VirtualToReal maps virtual message IDs in UnresolvedSummaries to real
	// Telegram message IDs for ResolveRichRecapReferences.
	VirtualToReal map[int64]int64
	Trace         *openai.RecapExecutionTrace
	// Reuse is nil when every message was summarized.
	Reuse *RecapReuse
	// CondensedSource is the merged detailed recap without source markers.
	// It is set with Reuse, since the condensed summary of a merged recap is
	// generated from it instead of from the messages.
	CondensedSource string
}

// reusableRecap is a stored recap chosen for a window, with the positions of
// the first and last window messages it covers.
type reusableRecap struct {
	log   *ent.LogChatHistoriesRecap
	start int
	end   int
}

// SummarizeRecapWindowReusingRecaps summarizes the messages of a manual recap
// in language (canonical code, defaulting to "en"). When earlier recaps of the
// same chat written in the same language cover part of the window, only the
// other messages are summarized and the results are merged. An earlier recap
// whose message range contains a message the window left out as deleted is
// never reused. When there is nothing to reuse, reuse is turned off, or
// merging fails, every message is summarized as SummarizeRecapWindow does.
// Either way the recap is stamped with the time the window was read.
func (m *Model) SummarizeRecapWindowReusingRecaps(chatID int64, chatType telegram.ChatType, window RecapWindow, language string) (*ManualRecapResult, error) {
	histories, snapshotAt := window.Histories, window.SnapshotAt
	canonicalLanguage := canonicalRecapLanguage(language)

	if m.config != nil && m.config.OpenAI.ChatHistoriesRecapReuseEnabled && len(histories) > 0 {
		result, err := m.summarizeReusingRecaps(snapshotAt, chatID, chatType, histories, window.DroppedMessageIDs, canonicalLanguage)
		if err != nil {
			m.logger.Warn("♻️ failed to reuse earlier recaps, summarizing every message",
				zap.Int64("chat_id", chatID),
				zap.Error(err),
			)
		} else if result != nil {
			return result, nil
		}
	}

	summary, err := m.summarizeChatHistoriesAt(snapshotAt, chatID, chatType, histories, window.DroppedMessageIDs, canonicalLanguage)
	if err != nil {
		return nil, err
	}

	return &ManualRecapResult{
		LogID:               summary.LogID,
		Summaries:           summary.Summaries,
		UnresolvedSummaries: summary.UnresolvedSummaries,
		VirtualToReal:       summary.VirtualToReal,
		Trace:               summary.Trace,
	}, nil
}

// GenRecapCondensed generates the condensed summary of a recap in language
// (canonical code, defaulting to "en"). A recap that reused earlier recaps is
// condensed from its merged detailed text, so the condensed and detailed
// summaries tell the same story.
func (m *Model) GenRecapCondensed(chatID int64, histories []*ent.ChatHistories, result *ManualRecapResult, language string) (string, *openai.CondensedExecutionTrace, error) {
	if result != nil && result.Reuse != nil && strings.TrimSpace(result.CondensedSource) != "" {
		return m.GenSarcasticCondensedFromText(chatID, result.CondensedSource, language)
	}

	return m.GenSarcasticCondensed(chatID, histories, language)
}

// summarizeReusingRecaps returns nil without an error when no earlier recap
// can be reused. dropped are the sorted message IDs the window left out as
// deleted; see RecapWindow.DroppedMessageIDs.
func (m *Model) summarizeReusingRecaps(snapshotAt int64, chatID int64, chatType telegram.ChatType, histories []*ent.ChatHistories, dropped []int64, language string) (*ManualRecapResult, error) {
	candidates, err := m.findReusableRecapCandidates(chatID, histories, language)
	if err != nil {
		return nil, fmt.Errorf("find earlier recaps: %w", err)
	}

	chosen := chooseReusableRecaps(histories, rejectRecapsCoveringMessages(candidates, dropped))
	if len(chosen) == 0 {
		m.logger.Info("♻️ no earlier recap to reuse",
			zap.Int64("chat_id", chatID),
			zap.Int("candidates", len(candidates)),
			zap.Int("dropped_messages", len(dropped)),
		)

		return nil, nil
	}

	uncovered := uncoveredHistories(histories, chosen)
	reuse := &RecapReuse{
		ReusedRecaps:         len(chosen),
		SummarizedMessages:   len(uncovered),
		LastReusedMessageAge: lastReusedMessageAge(histories, chosen),
	}

	m.logger.Info("♻️ reusing earlier recaps",
		zap.Int64("chat_id", chatID),
		zap.Int("reused_recaps", len(chosen)),
		zap.Int("window_messages", len(histories)),
		zap.Int("uncovered_messages", len(uncovered)),
	)

	return m.mergeReusedRecaps(snapshotAt, chatID, chatType, histories, chosen, uncovered, reuse, language)
}

func (m *Model) findReusableRecapCandidates(chatID int64, histories []*ent.ChatHistories, language string) ([]*ent.LogChatHistoriesRecap, error) {
	firstMessageID, lastMessageID := messageIDRange(histories)
	windowStart := lo.MinBy(histories, func(a, b *ent.ChatHistories) bool { return a.ChattedAt < b.ChattedAt }).ChattedAt
	canonicalLanguage := canonicalRecapLanguage(language)

	return m.ent.LogChatHistoriesRecap.
		Query().
		Where(
			logchathistoriesrecap.ChatID(chatID),
			logchathistoriesrecap.RecapType(int(RecapTypeForGroup)),
			logchathistoriesrecap.Language(canonicalLanguage),
			logchathistoriesrecap.ReusedRecapCount(0),
			logchathistoriesrecap.FirstMessageIDGT(0),
			logchathistoriesrecap.FirstMessageIDGTE(firstMessageID),
			logchathistoriesrecap.LastMessageIDLTE(lastMessageID),
			logchathistoriesrecap.CreatedAtGTE(windowStart),
			logchathistoriesrecap.RecapOutputsNEQ(""),
			noMessageEditedSinceRecap(),
		).
		Order(
			logchathistoriesrecap.ByLastMessageID(sql.OrderDesc()),
			logchathistoriesrecap.ByCreatedAt(sql.OrderDesc()),
		).
		Limit(maxReusableRecapCandidates).
		All(context.Background())
}

// noMessageEditedSinceRecap keeps recaps none of whose messages was edited or
// tombstoned since the recap's window was read, since such a recap may still
// carry the earlier text. A recap's created_at is the snapshot of its window
// (RecapWindow.SnapshotAt), and an edit stamped in that very millisecond may
// have been written after the read, so it counts as later. Tombstones stay
// as rows, so they are found here although recap windows leave them out.
// After its insert, updated_at only moves on edits and tombstones; media
// enrichment leaves it alone. Messages Telegram reports deleted keep their
// row as it was, so this does not find them; see
// rejectRecapsCoveringMessages.
func noMessageEditedSinceRecap() predicate.LogChatHistoriesRecap {
	return func(s *sql.Selector) {
		builder := sql.Dialect(s.Dialect())
		histories := builder.Table(chathistories.Table)

		s.Where(sql.NotExists(
			builder.Select(histories.C(chathistories.FieldID)).
				From(histories).
				Where(sql.And(
					sql.ColumnsEQ(histories.C(chathistories.FieldChatID), s.C(logchathistoriesrecap.FieldChatID)),
					sql.ColumnsGTE(histories.C(chathistories.FieldMessageID), s.C(logchathistoriesrecap.FieldFirstMessageID)),
					sql.ColumnsLTE(histories.C(chathistories.FieldMessageID), s.C(logchathistoriesrecap.FieldLastMessageID)),
					sql.ColumnsGTE(histories.C(chathistories.FieldUpdatedAt), s.C(logchathistoriesrecap.FieldCreatedAt)),
				)),
		))
	}
}

// rejectRecapsCoveringMessages leaves out the candidates whose message range
// contains one of messageIDs, which must be sorted. Such a recap may carry
// the text of a message that was deleted on Telegram, as its stored row keeps
// its text, so nothing of it may reach a merge.
func rejectRecapsCoveringMessages(candidates []*ent.LogChatHistoriesRecap, messageIDs []int64) []*ent.LogChatHistoriesRecap {
	if len(messageIDs) == 0 {
		return candidates
	}

	return lo.Reject(candidates, func(candidate *ent.LogChatHistoriesRecap, _ int) bool {
		index, _ := slices.BinarySearch(messageIDs, candidate.FirstMessageID)

		return index < len(messageIDs) && messageIDs[index] <= candidate.LastMessageID
	})
}

// chooseReusableRecaps picks earlier recaps for the window, starting from the
// one that ends last. A recap is skipped when it shares more than
// maxReusedRecapOverlap messages with recaps already picked, or when every
// message it covers is already covered. The result is ordered by position in
// the window.
func chooseReusableRecaps(histories []*ent.ChatHistories, candidates []*ent.LogChatHistoriesRecap) []reusableRecap {
	// Positions are found by binary search over message IDs.
	if !slices.IsSortedFunc(histories, func(a, b *ent.ChatHistories) int { return cmp.Compare(a.MessageID, b.MessageID) }) {
		return nil
	}

	sorted := slices.Clone(candidates)
	slices.SortStableFunc(sorted, func(a, b *ent.LogChatHistoriesRecap) int {
		if a.LastMessageID != b.LastMessageID {
			return cmp.Compare(b.LastMessageID, a.LastMessageID)
		}

		return cmp.Compare(b.CreatedAt, a.CreatedAt)
	})

	covered := make([]bool, len(histories))
	chosen := make([]reusableRecap, 0, len(sorted))

	for _, candidate := range sorted {
		if candidate.FirstMessageID <= 0 || candidate.LastMessageID < candidate.FirstMessageID ||
			strings.TrimSpace(candidate.RecapOutputs) == "" {
			continue
		}

		start, _ := slices.BinarySearchFunc(histories, candidate.FirstMessageID, compareHistoryMessageID)

		end, found := slices.BinarySearchFunc(histories, candidate.LastMessageID, compareHistoryMessageID)
		if !found {
			end--
		}
		if start > end {
			continue
		}

		overlap := lo.CountBy(covered[start:end+1], func(isCovered bool) bool { return isCovered })
		if overlap > maxReusedRecapOverlap || overlap == end-start+1 {
			continue
		}

		for index := start; index <= end; index++ {
			covered[index] = true
		}

		chosen = append(chosen, reusableRecap{log: candidate, start: start, end: end})
	}

	slices.SortFunc(chosen, func(a, b reusableRecap) int { return a.start - b.start })

	return chosen
}

func compareHistoryMessageID(history *ent.ChatHistories, messageID int64) int {
	return cmp.Compare(history.MessageID, messageID)
}

// uncoveredHistories returns the window messages that no chosen recap covers.
func uncoveredHistories(histories []*ent.ChatHistories, chosen []reusableRecap) []*ent.ChatHistories {
	covered := make([]bool, len(histories))

	for _, recap := range chosen {
		for index := recap.start; index <= recap.end; index++ {
			covered[index] = true
		}
	}

	return lo.Filter(histories, func(_ *ent.ChatHistories, index int) bool { return !covered[index] })
}

// lastReusedMessageAge is how long ago the last message covered by a chosen
// recap was sent.
func lastReusedMessageAge(histories []*ent.ChatHistories, chosen []reusableRecap) time.Duration {
	lastEnd := lo.MaxBy(chosen, func(a, b reusableRecap) bool { return a.end > b.end }).end
	age := time.Since(time.UnixMilli(histories[lastEnd].ChattedAt))

	return max(age, 0)
}

// The application writes one link per source message, separated by single
// spaces, so consecutive links come from one source marker.
var (
	storedRecapReferencePattern    = regexp.MustCompile(`\[\d+\]\(https://t\.me/c/(\d+)/(\d+)\)`)
	storedRecapReferenceRunPattern = regexp.MustCompile(`\[\d+\]\(https://t\.me/c/\d+/\d+\)(?: \[\d+\]\(https://t\.me/c/\d+/\d+\))*`)
)

// recapMarkerSpace hands out virtual message IDs shared by every part of a
// merge, so markers from different parts never collide.
type recapMarkerSpace struct {
	virtualToReal map[int64]int64
	realToVirtual map[int64]int64
	nextVirtualID int64
}

func newRecapMarkerSpace() *recapMarkerSpace {
	return &recapMarkerSpace{
		virtualToReal: make(map[int64]int64),
		realToVirtual: make(map[int64]int64),
		nextVirtualID: 1,
	}
}

func (s *recapMarkerSpace) virtualID(realID int64) int64 {
	if virtualID, ok := s.realToVirtual[realID]; ok {
		return virtualID
	}

	virtualID := s.nextVirtualID
	s.nextVirtualID++
	s.virtualToReal[virtualID] = realID
	s.realToVirtual[realID] = virtualID

	return virtualID
}

// appendHistories formats histories with fresh virtual IDs.
func (s *recapMarkerSpace) appendHistories(histories []*ent.ChatHistories) string {
	prompt, nextVirtualID := appendRichRecapPrompt(histories, s.virtualToReal, s.nextVirtualID)
	s.nextVirtualID = nextVirtualID

	return prompt
}

// storedRecapToMarkers turns a stored detailed recap back into model input:
// links to messages of chatID become source markers in space, links to other
// chats are dropped, and the escaping added by SanitizeDetailedRecapMarkdown
// is undone so sanitizing the merged recap does not escape it twice.
func storedRecapToMarkers(recap string, chatID int64, space *recapMarkerSpace) string {
	chatPath := formatChatID(chatID)

	converted := storedRecapReferenceRunPattern.ReplaceAllStringFunc(recap, func(run string) string {
		virtualIDs := make([]string, 0, maxReferencesPerMarker)

		for _, match := range storedRecapReferencePattern.FindAllStringSubmatch(run, -1) {
			if match[1] != chatPath || len(virtualIDs) == maxReferencesPerMarker {
				continue
			}

			realID, err := strconv.ParseInt(match[2], 10, 64)
			if err != nil || realID <= 0 {
				continue
			}

			virtualID := strconv.FormatInt(space.virtualID(realID), 10)
			if !lo.Contains(virtualIDs, virtualID) {
				virtualIDs = append(virtualIDs, virtualID)
			}
		}

		if len(virtualIDs) == 0 {
			return ""
		}

		return "{{tg-ref:" + strings.Join(virtualIDs, ",") + "}}"
	})

	return strings.TrimSpace(strings.ReplaceAll(converted, `\|`, "|"))
}

// stripRecapMarkers removes source markers and the spaces left before them.
func stripRecapMarkers(markdown string) string {
	stripped := richRecapReferencePattern.ReplaceAllString(markdown, "")
	lines := strings.Split(stripped, "\n")

	for index, line := range lines {
		lines[index] = strings.TrimRight(line, " \t")
	}

	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func (m *Model) mergeReusedRecaps(
	snapshotAt int64,
	chatID int64,
	chatType telegram.ChatType,
	histories []*ent.ChatHistories,
	chosen []reusableRecap,
	uncovered []*ent.ChatHistories,
	reuse *RecapReuse,
	language string,
) (*ManualRecapResult, error) {
	canonicalLanguage := canonicalRecapLanguage(language)
	space := newRecapMarkerSpace()
	parts := make([]string, 0, len(chosen)+1)
	partStarts := make([]int64, 0, len(chosen)+1)

	for _, recap := range chosen {
		parts = append(parts, storedRecapToMarkers(recap.log.RecapOutputs, chatID, space))
		partStarts = append(partStarts, histories[recap.start].MessageID)
	}

	tokenLimit := int(m.config.OpenAI.TokenLimit - m.config.OpenAI.ChatHistoriesRecapTokenLimit)
	if m.exceedsTokenLimit(strings.Join(parts, "\n\n"), tokenLimit) {
		return nil, errors.New("earlier recaps do not fit in one merge request")
	}

	trace := &openai.RecapExecutionTrace{}

	var usage goopenai.Usage

	if len(uncovered) > 0 {
		partial, partialUsage, partialTrace, err := m.summarizeChatHistories(chatID, space.appendHistories(uncovered), canonicalLanguage)
		addUsage(&usage, partialUsage)
		mergeRecapExecutionTrace(trace, partialTrace)

		if err != nil {
			return nil, fmt.Errorf("summarize messages no earlier recap covers: %w", err)
		}

		partialRecap := joinRichMarkdownSummaries(partial)
		if partialRecap == "" {
			return nil, errors.New("summary of messages no earlier recap covers is empty")
		}

		parts = append(parts, partialRecap)
		partStarts = append(partStarts, uncovered[0].MessageID)
	}

	parts = orderMergeParts(parts, partStarts)

	if m.exceedsTokenLimit(strings.Join(parts, "\n\n"), tokenLimit) {
		return nil, errors.New("recaps to merge do not fit in one merge request")
	}

	merged, mergeUsage, err := m.mergeRecapParts(chatID, parts, canonicalLanguage, trace)
	addUsage(&usage, mergeUsage)

	if err != nil {
		return nil, fmt.Errorf("merge recaps: %w", err)
	}

	sanitized := SanitizeDetailedRecapMarkdown(merged)
	resolved := strings.TrimSpace(ResolveRichRecapReferences(sanitized, chatID, chatType, space.virtualToReal))

	if resolved == "" {
		return nil, errors.New("merged recap is empty after sanitizing")
	}

	logID, err := m.saveReusedRecap(snapshotAt, chatID, histories, strings.Join(parts, "\n\n"), resolved, usage, m.recapModelName(trace), len(chosen), canonicalLanguage)
	if err != nil {
		return nil, err
	}

	return &ManualRecapResult{
		LogID:               logID,
		Summaries:           []string{resolved},
		UnresolvedSummaries: []string{strings.ReplaceAll(sanitized, `\|`, "|")},
		VirtualToReal:       space.virtualToReal,
		Trace:               trace,
		Reuse:               reuse,
		CondensedSource:     stripRecapMarkers(sanitized),
	}, nil
}

// orderMergeParts orders parts by the first message each one covers.
func orderMergeParts(parts []string, starts []int64) []string {
	indexes := lo.Range(len(parts))
	slices.SortStableFunc(indexes, func(a, b int) int { return cmp.Compare(starts[a], starts[b]) })

	return lo.Map(indexes, func(index int, _ int) string { return parts[index] })
}

func (m *Model) exceedsTokenLimit(content string, tokenLimit int) bool {
	if tokenLimit <= 0 {
		return true
	}

	return len(m.openAI.SplitContentBasedByTokenLimitations(content, tokenLimit)) > 1
}

func addUsage(total *goopenai.Usage, usage goopenai.Usage) {
	total.PromptTokens += usage.PromptTokens
	total.CompletionTokens += usage.CompletionTokens
	total.TotalTokens += usage.TotalTokens
}

// mergeRecapParts asks the recap model to merge parts in language and adds
// what the call did to trace.
func (m *Model) mergeRecapParts(chatID int64, parts []string, language string, trace *openai.RecapExecutionTrace) (string, goopenai.Usage, error) {
	canonicalLanguage := canonicalRecapLanguage(language)

	var (
		merged    string
		usage     goopenai.Usage
		lastTrace *openai.RecapExecutionTrace
	)

	_, _, err := lo.AttemptWithDelay(recapMergeAttempts, time.Second, func(tried int, _ time.Duration) error {
		lastTrace = &openai.RecapExecutionTrace{}

		response, err := m.openAI.MergeChatHistoriesRecaps(
			openai.WithRecapExecutionTrace(context.Background(), lastTrace),
			parts,
			canonicalLanguage,
		)
		if response != nil {
			addUsage(&usage, response.Usage)
		}

		if err == nil && (response == nil || len(response.Choices) == 0 || strings.TrimSpace(response.Choices[0].Message.Content) == "") {
			err = errors.New("recap model returned an empty merged recap")
		}
		if err != nil {
			m.logger.Warn("♻️ failed to merge recaps",
				zap.Int64("chat_id", chatID),
				zap.Int("tried", tried),
				zap.Error(err),
			)

			return err
		}

		merged = strings.TrimSpace(response.Choices[0].Message.Content)

		return nil
	})

	// The trace shows the attempt that answered, or the last one that failed.
	mergeRecapExecutionTrace(trace, lastTrace)

	return merged, usage, err
}

// saveReusedRecap stores a merged recap stamped with snapshotAt, the time its
// window was read; see RecapWindow.SnapshotAt.
func (m *Model) saveReusedRecap(
	snapshotAt int64,
	chatID int64,
	histories []*ent.ChatHistories,
	inputs string,
	outputs string,
	usage goopenai.Usage,
	modelName string,
	reusedRecaps int,
	language string,
) (uuid.UUID, error) {
	firstMessageID, lastMessageID := messageIDRange(histories)

	saved, err := m.ent.LogChatHistoriesRecap.
		Create().
		SetChatID(chatID).
		SetRecapInputs(inputs).
		SetRecapOutputs(outputs).
		SetCompletionTokenUsage(usage.CompletionTokens).
		SetPromptTokenUsage(usage.PromptTokens).
		SetTotalTokenUsage(usage.TotalTokens).
		SetFromPlatform(int(FromPlatformTelegram)).
		SetRecapType(int(RecapTypeForGroup)).
		SetModelName(modelName).
		SetLanguage(canonicalRecapLanguage(language)).
		SetFirstMessageID(firstMessageID).
		SetLastMessageID(lastMessageID).
		SetReusedRecapCount(reusedRecaps).
		SetCreatedAt(snapshotAt).
		Save(context.Background())
	if err != nil {
		return uuid.Nil, err
	}

	return saved.ID, nil
}
