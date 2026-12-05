package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nekomeowww/insights-bot/internal/configs"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	goopenai "github.com/sashabaranov/go-openai"
	"github.com/stretchr/testify/require"
)

// These mirror the new-api gateway rules that attach web tools (search and
// page reading) or code execution when the last user message matches.
const (
	gatewayWebTriggers  = `上網|聯網|联网|搜尋|搜索`
	gatewayCodeTriggers = `代碼|代码|程式碼|求解|計算|计算|驗證|验证|驗算|验算`
)

// chatWithEveryTrigger is chat text that would switch on every gateway tool
// if it reached the last user message.
const chatWithEveryTrigger = "上網 聯網 联网 搜尋 搜索 代碼 代码 程式碼 求解 計算 计算 驗證 验证 驗算 验算"

func TestFixedFinalInstructionsCarryNoGatewayTrigger(t *testing.T) {
	for _, instruction := range []string{
		recapFinalInstruction,
		recapMergeFinalInstruction,
		condensedFinalInstruction,
		checkCondensedOutputFinalInstruction,
		checkDetailedRecapFinalInstruction,
	} {
		require.NotRegexp(t, gatewayWebTriggers, instruction)
		require.NotRegexp(t, gatewayCodeTriggers, instruction)
	}

	require.Regexp(t, gatewayWebTriggers, recapFactCheckUserInstruction)
	require.NotRegexp(t, gatewayCodeTriggers, recapFactCheckUserInstruction)
}

func TestChatDerivedMessagesKeepContentOutOfTheFinalMessage(t *testing.T) {
	for _, webTools := range []bool{false, true} {
		messages := chatDerivedMessages("system", chatWithEveryTrigger, recapFinalInstruction, webTools)

		require.Len(t, messages, 3)
		require.Equal(t, goopenai.ChatMessageRoleSystem, messages[0].Role)
		require.Equal(t, goopenai.ChatMessageRoleUser, messages[1].Role)
		require.Equal(t, chatWithEveryTrigger, messages[1].Content)
		require.Equal(t, goopenai.ChatMessageRoleUser, messages[2].Role)
		require.True(t, strings.HasPrefix(messages[2].Content, recapFinalInstruction))
		require.NotRegexp(t, gatewayCodeTriggers, messages[2].Content)

		if webTools {
			require.Contains(t, messages[2].Content, "上網")
		} else {
			require.NotRegexp(t, gatewayWebTriggers, messages[2].Content)
		}
	}
}

// recapRequestKind names the call a request belongs to from its system prompt.
func recapRequestKind(system string) string {
	switch {
	case system == CheckDetailedRecapSystemPrompt:
		return "cleanup"
	case system == CheckCondensedOutputSystemPrompt:
		return "condensed repair"
	case strings.HasPrefix(system, ChatHistorySummarizationSystemPrompt):
		return "detailed"
	case strings.HasPrefix(system, ChatHistoriesRecapMergeSystemPrompt):
		return "merge"
	case strings.HasPrefix(system, SarcasticCondensedSystemPrompt):
		return "condensed"
	default:
		return "unknown"
	}
}

func TestRecapRequestsLetOnlyTheBotSwitchOnWebTools(t *testing.T) {
	for _, factCheck := range []bool{false, true} {
		t.Run(fmt.Sprintf("fact check %v", factCheck), func(t *testing.T) {
			var mutex sync.Mutex
			var requests []goopenai.ChatCompletionRequest

			server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
				var payload goopenai.ChatCompletionRequest
				if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
					http.Error(writer, err.Error(), http.StatusBadRequest)
					return
				}

				mutex.Lock()
				requests = append(requests, payload)
				mutex.Unlock()

				// Every answer repeats the chat's trigger words, so the cleanup
				// and repair calls also receive them as chat-derived content.
				content := "## " + chatWithEveryTrigger + "\n\n- " + chatWithEveryTrigger + " {{tg-ref:1}}"

				switch payload.Model {
				case "condensed-model":
					// Two lines are invalid condensed output, which sends it to repair.
					content = chatWithEveryTrigger + "\n" + chatWithEveryTrigger
				case "check-model":
					if recapRequestKind(payload.Messages[0].Content) == "cleanup" {
						content = `{"remove":[],"reason":""}`
					} else {
						content = "群友聊了" + chatWithEveryTrigger + "。"
					}
				}

				writer.Header().Set("Content-Type", "application/json")
				require.NoError(t, json.NewEncoder(writer).Encode(map[string]any{
					"model": payload.Model,
					"choices": []map[string]any{{
						"message":       map[string]string{"role": "assistant", "content": content},
						"finish_reason": "stop",
					}},
				}))
			}))
			t.Cleanup(server.Close)

			recapClient, err := NewClient(false)(NewClientParams{
				Config: &configs.Config{
					OpenAI: configs.SectionOpenAI{
						Host:                        server.URL,
						ModelName:                   "recap-model",
						SarcasticCondensedModelName: "condensed-model",
						CheckModelName:              "check-model",
						RecapFactCheckEnabled:       factCheck,
					},
				},
				Logger: client.logger,
			})
			require.NoError(t, err)

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			t.Cleanup(cancel)

			history := "msgId:1: Zeta sent: " + chatWithEveryTrigger

			_, err = recapClient.SummarizeChatHistories(ctx, history, i18n.LanguageTraditionalChinese)
			require.NoError(t, err)
			_, err = recapClient.MergeChatHistoriesRecaps(ctx, []string{
				"## A\n\n- " + chatWithEveryTrigger + " {{tg-ref:1}}",
				"## B\n\n- " + chatWithEveryTrigger + " {{tg-ref:1}}",
			}, i18n.LanguageTraditionalChinese)
			require.NoError(t, err)
			_, err = recapClient.SarcasticCondense(ctx, history, i18n.LanguageTraditionalChinese)
			require.NoError(t, err)

			mutex.Lock()
			defer mutex.Unlock()

			seen := map[string]bool{}

			for _, request := range requests {
				kind := recapRequestKind(request.Messages[0].Content)
				seen[kind] = true

				require.Len(t, request.Messages, 3, kind)
				require.Equal(t, goopenai.ChatMessageRoleUser, request.Messages[1].Role, kind)
				require.Contains(t, request.Messages[1].Content, chatWithEveryTrigger, kind)

				final := request.Messages[2]
				require.Equal(t, goopenai.ChatMessageRoleUser, final.Role, kind)
				require.NotContains(t, final.Content, chatWithEveryTrigger, kind)
				require.NotRegexp(t, gatewayCodeTriggers, final.Content, kind)

				generates := kind == "detailed" || kind == "merge" || kind == "condensed"
				if factCheck && generates {
					require.Contains(t, final.Content, "上網", kind)
				} else {
					require.NotRegexp(t, gatewayWebTriggers, final.Content, kind)
				}
			}

			for _, kind := range []string{"detailed", "merge", "condensed", "cleanup", "condensed repair"} {
				require.True(t, seen[kind], "no %s request was sent", kind)
			}

			require.False(t, seen["unknown"])
		})
	}
}
