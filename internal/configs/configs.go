package configs

import (
	"log"
	"os"
	"strconv"
	"strings"

	"github.com/nekomeowww/xo"
	"github.com/samber/lo"
	goopenai "github.com/sashabaranov/go-openai"
)

const (
	EnvTimezoneShiftSeconds = "TIMEZONE_SHIFT_SECONDS"

	EnvTelegramBotToken       = "TELEGRAM_BOT_TOKEN"       //nolint:gosec
	EnvTelegramBotWebhookURL  = "TELEGRAM_BOT_WEBHOOK_URL" //nolint:gosec
	EnvTelegramBotWebhookPort = "TELEGRAM_BOT_WEBHOOK_PORT"
	EnvTelegramBotAPIEndpoint = "TELEGRAM_BOT_API_ENDPOINT"

	EnvSlackClientID     = "SLACK_CLIENT_ID"
	EnvSlackClientSecret = "SLACK_CLIENT_SECRET"
	EnvSlackWebhookPort  = "SLACK_WEBHOOK_PORT"

	EnvDiscordBotToken       = "DISCORD_BOT_TOKEN" //nolint:gosec
	EnvDiscordBotPublicKey   = "DISCORD_BOT_PUBLIC_KEY"
	EnvDiscordBotWebhookPort = "DISCORD_BOT_WEBHOOK_PORT"

	EnvOpenAIAPISecret                           = "OPENAI_API_SECRET" //nolint:gosec
	EnvOpenAIAPIHost                             = "OPENAI_API_HOST"
	EnvOpenAIAPIModelName                        = "OPENAI_API_MODEL_NAME"
	EnvOpenAIAPIModelNameBackup                  = "OPENAI_API_MODEL_NAME_backup"
	EnvOpenAIAPITokenLimit                       = "OPENAI_API_TOKEN_LIMIT"                      //nolint:gosec
	EnvOpenAIAPIChatHistoriesRecapTokenLimit     = "OPENAI_API_CHAT_HISTORIES_RECAP_TOKEN_LIMIT" //nolint:gosec
	EnvCheckModel                                = "CHECK_MODEL"
	EnvCheckModelBackup                          = "CHECK_MODEL_backup"
	EnvOpenAICheckModelForceFailure              = "OPENAI_FORCE_CHECK_MODEL_FAILURE"
	EnvOpenAIForceCondensedPrimaryFailureForTest = "OPENAI_FORCE_CONDENSED_PRIMARY_FAILURE_FOR_TEST"
	EnvOpenAIVerbosePayloadLogs                  = "OPENAI_VERBOSE_PAYLOAD_LOGS"

	EnvPineconeProjectName          = "PINECONE_PROJECT_NAME"
	EnvPineconeEnvironment          = "PINECONE_ENVIRONMENT"
	EnvPineconeAPIKey               = "PINECONE_API_KEY" //nolint:gosec
	EnvPineconeChatHistoryIndexName = "PINECONE_CHAT_HISTORY_INDEX_NAME"

	EnvDBConnectionString = "DB_CONNECTION_STR"

	EnvRedisHost               = "REDIS_HOST"
	EnvRedisPort               = "REDIS_PORT"
	EnvRedisTLSEnabled         = "REDIS_TLS_ENABLED"
	EnvRedisUsername           = "REDIS_USERNAME"
	EnvRedisPassword           = "REDIS_PASSWORD"
	EnvRedisDB                 = "REDIS_DB"
	EnvRedisClientCacheEnabled = "REDIS_CLIENT_CACHE_ENABLED"

	EnvLogLevel    = "LOG_LEVEL"
	EnvLogFilePath = "LOG_FILE_PATH"

	EnvHardLimitManualRecapRatePerSeconds      = "HARD_LIMIT_MANUAL_RECAP_RATE_PER_SECONDS"
	EnvHardLimitSummarizeWebpageRatePerSeconds = "HARD_LIMIT_SMR_WEBPAGE_RATE_PER_SECONDS"

	EnvLocalesDir = "LOCALES_DIR"

	// Auto recap testing
	EnvAutoRecapTestChatID  = "AUTO_RECAP_TEST_CHAT_ID"
	EnvAutoRecapTestEnabled = "AUTO_RECAP_TEST_ENABLED"

	// Sarcastic condensed system prompt
	EnvSarcasticCondensedSystemPrompt = "SARCASTIC_CONDENSED_SYSTEM_PROMPT"
	// Sarcastic condensed user prompt
	EnvSarcasticCondensedUserPrompt = "SARCASTIC_CONDENSED_USER_PROMPT"
	// Sarcastic condensed model name
	EnvSarcasticCondensedModelName = "SARCASTIC_CONDENSED_MODEL_NAME"
	// Sarcastic condensed backup model name
	EnvSarcasticCondensedModelNameBackup = "SARCASTIC_CONDENSED_MODEL_NAME_backup"
	// Chat histories summarization language
	EnvChatHistoriesSummarizationLanguage = "CHAT_HISTORIES_SUMMARIZATION_LANGUAGE"
	// Manual recaps reuse earlier recaps of the same window unless this is "0" or "false".
	EnvChatHistoriesRecapReuseEnabled = "CHAT_HISTORIES_RECAP_REUSE_ENABLED"
	// Recap models may search the web and read pages to verify public claims unless this is "0" or "false".
	EnvRecapFactCheckEnabled = "RECAP_FACT_CHECK_ENABLED"
	// Recap translation model name and optional comma-separated backups.
	EnvRecapTranslationModelName       = "RECAP_TRANSLATION_MODEL_NAME"
	EnvRecapTranslationModelNameBackup = "RECAP_TRANSLATION_MODEL_NAME_backup"

	// Media understanding: recording media messages and describing them with a model.
	EnvMediaUnderstandingEnabled         = "MEDIA_UNDERSTANDING_ENABLED"
	EnvMediaUnderstandingModelName       = "MEDIA_UNDERSTANDING_MODEL_NAME"
	EnvMediaUnderstandingModelNameBackup = "MEDIA_UNDERSTANDING_MODEL_NAME_backup"
	EnvMediaUnderstandingMaxFileMB       = "MEDIA_UNDERSTANDING_MAX_FILE_MB"
	EnvMediaUnderstandingMaxVoiceSeconds = "MEDIA_UNDERSTANDING_MAX_VOICE_SECONDS"
	EnvMediaUnderstandingMaxVideoSeconds = "MEDIA_UNDERSTANDING_MAX_VIDEO_SECONDS"
)

const (
	// DefaultRecapTranslationModelName is the default model used to translate group recaps.
	DefaultRecapTranslationModelName = "gemini-3.5-flash-lite"

	defaultMediaUnderstandingMaxFileMB       = 10
	maxMediaUnderstandingMaxFileMB           = 20 // getFile limit of the cloud Bot API
	defaultMediaUnderstandingMaxVoiceSeconds = 300
	defaultMediaUnderstandingMaxVideoSeconds = 180
)

type SectionPineconeIndexes struct {
	ChatHistoryIndexName string
}

type SectionPinecone struct {
	ProjectName string
	Environment string
	APIKey      string

	Indexes SectionPineconeIndexes
}

type SectionSlack struct {
	Port         string
	ClientID     string
	ClientSecret string
}

type SectionDiscord struct {
	Port      string
	Token     string
	PublicKey string
}

type SectionDB struct {
	ConnectionString string
}
type SectionTelegram struct {
	BotToken       string
	BotWebhookURL  string
	BotWebhookPort string
	BotAPIEndpoint string
	// APIID and APIHash log the bot in to MTProto to find deleted messages.
	APIID   int
	APIHash string
}

type SectionRedis struct {
	Host               string
	Port               string
	TLSEnabled         bool
	Username           string
	Password           string
	DB                 int64
	ClientCacheEnabled bool
}

type SectionHardLimit struct {
	ManualRecapRatePerSeconds      int64
	SummarizeWebpageRatePerSeconds int64
}

type SectionOpenAI struct {
	Secret                              string
	Host                                string
	ModelName                           string
	ModelNameBackup                     string
	TokenLimit                          int64
	ChatHistoriesRecapTokenLimit        int64
	SarcasticCondensedModelName         string
	SarcasticCondensedModelNameBackup   string
	CheckModelName                      string
	CheckModelNameBackup                string
	ForceCheckModelFailure              bool
	ForceCondensedPrimaryFailureForTest bool
	EnableVerbosePayloadLogs            bool
	ChatHistoriesSummarizationLanguage  string
	// ChatHistoriesRecapReuseEnabled lets manual recaps merge earlier recaps
	// of the same chat instead of summarizing every message again.
	ChatHistoriesRecapReuseEnabled bool
	// RecapFactCheckEnabled lets recap models use the gateway's web search
	// and page reading to verify consequential public claims.
	RecapFactCheckEnabled bool
	// RecapTranslationModelName selects the primary model used to translate group recaps.
	RecapTranslationModelName string
	// RecapTranslationModelNameBackup lists optional comma-separated backup
	// models tried in order when the primary translation model fails.
	RecapTranslationModelNameBackup string
}

// SectionMediaUnderstanding controls how media messages enter chat histories.
// When Enabled is false, media without text is not recorded at all, as before.
type SectionMediaUnderstanding struct {
	Enabled   bool
	ModelName string
	// ModelNameBackup lists models, separated by commas, that describe the
	// media in turn when a call to the media model fails.
	ModelNameBackup string
	MaxFileBytes    int64
	MaxVoiceSeconds int
	MaxVideoSeconds int
}

type Config struct {
	TimezoneShiftSeconds int64
	Telegram             SectionTelegram
	OpenAI               SectionOpenAI
	MediaUnderstanding   SectionMediaUnderstanding
	Pinecone             SectionPinecone
	CloverDBPath         string
	DB                   SectionDB
	Slack                SectionSlack
	Discord              SectionDiscord
	Redis                SectionRedis
	LogLevel             string
	LogFilePath          string
	HardLimit            SectionHardLimit
	LocalesDir           string

	// Auto recap testing
	AutoRecapTestChatID  int64
	AutoRecapTestEnabled bool

	// Sarcastic condensed system prompt
	SarcasticCondensedSystemPrompt string
	// Sarcastic condensed user prompt
	SarcasticCondensedUserPrompt string
}

// parseEnabledByDefault reads a switch that is on unless set to "0" or "false".
func parseEnabledByDefault(value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))

	return value != "0" && value != "false"
}

func parseRecapTranslationModelName(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return DefaultRecapTranslationModelName
	}

	return trimmed
}

func parseMediaUnderstanding(getEnv func(string) string) SectionMediaUnderstanding {
	enabled := getEnv(EnvMediaUnderstandingEnabled)

	maxFileMB, err := strconv.ParseInt(getEnv(EnvMediaUnderstandingMaxFileMB), 10, 64)
	if err != nil || maxFileMB <= 0 {
		maxFileMB = defaultMediaUnderstandingMaxFileMB
	}
	if maxFileMB > maxMediaUnderstandingMaxFileMB {
		maxFileMB = maxMediaUnderstandingMaxFileMB
	}

	maxVoiceSeconds, err := strconv.Atoi(getEnv(EnvMediaUnderstandingMaxVoiceSeconds))
	if err != nil || maxVoiceSeconds <= 0 {
		maxVoiceSeconds = defaultMediaUnderstandingMaxVoiceSeconds
	}

	maxVideoSeconds, err := strconv.Atoi(getEnv(EnvMediaUnderstandingMaxVideoSeconds))
	if err != nil || maxVideoSeconds <= 0 {
		maxVideoSeconds = defaultMediaUnderstandingMaxVideoSeconds
	}

	return SectionMediaUnderstanding{
		Enabled:         enabled == "true" || enabled == "1",
		ModelName:       strings.TrimSpace(getEnv(EnvMediaUnderstandingModelName)),
		ModelNameBackup: strings.TrimSpace(getEnv(EnvMediaUnderstandingModelNameBackup)),
		MaxFileBytes:    maxFileMB << 20,
		MaxVoiceSeconds: maxVoiceSeconds,
		MaxVideoSeconds: maxVideoSeconds,
	}
}

func NewConfig() func() (*Config, error) {
	return func() (*Config, error) {
		getEnv := func(varName string) string {
			return os.Getenv(varName)
		}

		envLogLevel := getEnv(EnvLogLevel)

		redisDB, redisDBParseErr := strconv.ParseInt(getEnv(EnvRedisDB), 10, 64)
		log.Printf("failed to parse redis db %v: %v, should be number", getEnv(EnvRedisDB), redisDBParseErr)
		if redisDB < 0 {
			redisDB = 0

			log.Printf("redis db %v is less than 0, fallbacks to 0", getEnv(EnvRedisDB))
		}

		timezoneShiftSeconds, timezoneShiftSecondsParseErr := strconv.ParseInt(getEnv(EnvTimezoneShiftSeconds), 10, 64)
		log.Printf("failed to parse %s %v: %v, should be number", EnvTimezoneShiftSeconds, getEnv(EnvTimezoneShiftSeconds), timezoneShiftSecondsParseErr)

		manualRecapRatePerSecondsHardLimit, manualRecapHardLimitParseErr := strconv.ParseInt(getEnv(EnvHardLimitManualRecapRatePerSeconds), 10, 64)
		log.Printf("failed to parse %s %v: %v, should be number", EnvHardLimitManualRecapRatePerSeconds, getEnv(EnvHardLimitManualRecapRatePerSeconds), manualRecapHardLimitParseErr)

		if manualRecapRatePerSecondsHardLimit < 0 {
			manualRecapRatePerSecondsHardLimit = 0

			log.Printf("%s value %v is less than 0, fallbacks to 0", EnvHardLimitManualRecapRatePerSeconds, getEnv(EnvHardLimitManualRecapRatePerSeconds))
		}

		summarizeWebpageRatePerSecondsHardLimit, summarizeWebpageHardLimitParseErr := strconv.ParseInt(getEnv(EnvHardLimitSummarizeWebpageRatePerSeconds), 10, 64)
		log.Printf("failed to parse %s %v: %v, should be number", EnvHardLimitSummarizeWebpageRatePerSeconds, getEnv(EnvHardLimitSummarizeWebpageRatePerSeconds), summarizeWebpageHardLimitParseErr)

		if summarizeWebpageRatePerSecondsHardLimit < 0 {
			summarizeWebpageRatePerSecondsHardLimit = 0

			log.Printf("%s value %v is less than 0, fallbacks to 0", EnvHardLimitSummarizeWebpageRatePerSeconds, getEnv(EnvHardLimitSummarizeWebpageRatePerSeconds))
		}

		tokenLimit, tokenLimitParseErr := strconv.ParseInt(getEnv(EnvOpenAIAPITokenLimit), 10, 64)
		if tokenLimitParseErr != nil {
			log.Printf("failed to parse %s %v: %v, should be number", EnvOpenAIAPITokenLimit, getEnv(EnvOpenAIAPITokenLimit), tokenLimitParseErr)
		}
		if tokenLimit <= 0 {
			tokenLimit = 4096

			log.Printf("%s value %v is less than or equal to 0, fallbacks to 4096", EnvOpenAIAPITokenLimit, getEnv(EnvOpenAIAPITokenLimit))
		}

		chatHistoriesRecapTokenLimit, chatHistoriesRecapTokenLimitParseErr := strconv.ParseInt(getEnv(EnvOpenAIAPIChatHistoriesRecapTokenLimit), 10, 64)
		if chatHistoriesRecapTokenLimitParseErr != nil {
			log.Printf("failed to parse %s %v: %v, should be number", EnvOpenAIAPIChatHistoriesRecapTokenLimit, getEnv(EnvOpenAIAPIChatHistoriesRecapTokenLimit), chatHistoriesRecapTokenLimitParseErr)
		}
		if chatHistoriesRecapTokenLimit <= 0 {
			chatHistoriesRecapTokenLimit = 2000

			log.Printf("%s value %v is less than or equal to 0, fallbacks to 2000", EnvOpenAIAPIChatHistoriesRecapTokenLimit, getEnv(EnvOpenAIAPIChatHistoriesRecapTokenLimit))
		}
		if chatHistoriesRecapTokenLimit > tokenLimit {
			chatHistoriesRecapTokenLimit = tokenLimit

			log.Printf("%s value %v is greater than token limit, fallbacks to %v", EnvOpenAIAPIChatHistoriesRecapTokenLimit, getEnv(EnvOpenAIAPIChatHistoriesRecapTokenLimit), tokenLimit)
		}

		autoRecapTestChatID, _ := strconv.ParseInt(getEnv(EnvAutoRecapTestChatID), 10, 64)
		autoRecapTestEnabled := getEnv(EnvAutoRecapTestEnabled) == "true" || getEnv(EnvAutoRecapTestEnabled) == "1"
		telegramAPIID, telegramAPIHash := parseTelegramAPICredentials(getEnv)

		return &Config{
			MediaUnderstanding:   parseMediaUnderstanding(getEnv),
			TimezoneShiftSeconds: lo.Ternary(timezoneShiftSecondsParseErr == nil, lo.Ternary(timezoneShiftSeconds != 0, timezoneShiftSeconds, 0), 0),
			Telegram: SectionTelegram{
				BotToken:       getEnv(EnvTelegramBotToken),
				BotWebhookURL:  getEnv(EnvTelegramBotWebhookURL),
				BotWebhookPort: getEnv(EnvTelegramBotWebhookPort),
				BotAPIEndpoint: getEnv(EnvTelegramBotAPIEndpoint),
				APIID:          telegramAPIID,
				APIHash:        telegramAPIHash,
			},
			Slack: SectionSlack{
				Port:         getEnv(EnvSlackWebhookPort),
				ClientID:     getEnv(EnvSlackClientID),
				ClientSecret: getEnv(EnvSlackClientSecret),
			},
			OpenAI: SectionOpenAI{
				Secret:                              getEnv(EnvOpenAIAPISecret),
				Host:                                getEnv(EnvOpenAIAPIHost),
				ModelName:                           lo.Ternary(getEnv(EnvOpenAIAPIModelName) == "", goopenai.GPT3Dot5Turbo, getEnv(EnvOpenAIAPIModelName)),
				ModelNameBackup:                     getEnv(EnvOpenAIAPIModelNameBackup),
				TokenLimit:                          lo.Ternary(tokenLimitParseErr == nil, lo.Ternary(tokenLimit != 0, tokenLimit, 4096), 4096),
				ChatHistoriesRecapTokenLimit:        lo.Ternary(chatHistoriesRecapTokenLimitParseErr == nil, lo.Ternary(chatHistoriesRecapTokenLimit != 0, chatHistoriesRecapTokenLimit, 2000), 2000),
				SarcasticCondensedModelName:         getEnv(EnvSarcasticCondensedModelName),
				SarcasticCondensedModelNameBackup:   getEnv(EnvSarcasticCondensedModelNameBackup),
				CheckModelName:                      getEnv(EnvCheckModel),
				CheckModelNameBackup:                getEnv(EnvCheckModelBackup),
				ForceCheckModelFailure:              getEnv(EnvOpenAICheckModelForceFailure) == "true" || getEnv(EnvOpenAICheckModelForceFailure) == "1",
				ForceCondensedPrimaryFailureForTest: getEnv(EnvOpenAIForceCondensedPrimaryFailureForTest) == "true" || getEnv(EnvOpenAIForceCondensedPrimaryFailureForTest) == "1",
				EnableVerbosePayloadLogs:            getEnv(EnvOpenAIVerbosePayloadLogs) == "true" || getEnv(EnvOpenAIVerbosePayloadLogs) == "1",
				ChatHistoriesSummarizationLanguage:  getEnv(EnvChatHistoriesSummarizationLanguage),
				ChatHistoriesRecapReuseEnabled:      parseEnabledByDefault(getEnv(EnvChatHistoriesRecapReuseEnabled)),
				RecapFactCheckEnabled:               parseEnabledByDefault(getEnv(EnvRecapFactCheckEnabled)),
				RecapTranslationModelName:           parseRecapTranslationModelName(getEnv(EnvRecapTranslationModelName)),
				RecapTranslationModelNameBackup:     strings.TrimSpace(getEnv(EnvRecapTranslationModelNameBackup)),
			},
			Pinecone: SectionPinecone{
				ProjectName: getEnv(EnvPineconeProjectName),
				Environment: getEnv(EnvPineconeEnvironment),
				APIKey:      getEnv(EnvPineconeAPIKey),
				Indexes: SectionPineconeIndexes{
					ChatHistoryIndexName: getEnv(EnvPineconeChatHistoryIndexName),
				},
			},
			DB: SectionDB{
				ConnectionString: getEnv(EnvDBConnectionString),
			},
			Discord: SectionDiscord{
				Port:      getEnv(EnvDiscordBotWebhookPort),
				Token:     getEnv(EnvDiscordBotToken),
				PublicKey: getEnv(EnvDiscordBotPublicKey),
			},
			Redis: SectionRedis{
				Host:               getEnv(EnvRedisHost),
				Port:               getEnv(EnvRedisPort),
				TLSEnabled:         getEnv(EnvRedisTLSEnabled) == "true" || getEnv(EnvRedisTLSEnabled) == "1",
				Username:           getEnv(EnvRedisUsername),
				Password:           getEnv(EnvRedisPassword),
				DB:                 lo.Ternary(redisDBParseErr == nil, lo.Ternary(redisDB != 0, redisDB, 0), 0),
				ClientCacheEnabled: getEnv(EnvRedisClientCacheEnabled) == "true" || getEnv(EnvRedisClientCacheEnabled) == "1",
			},
			LogLevel:    lo.Ternary(envLogLevel == "", "info", envLogLevel),
			LogFilePath: getEnv(EnvLogFilePath),
			HardLimit: SectionHardLimit{
				ManualRecapRatePerSeconds:      manualRecapRatePerSecondsHardLimit,
				SummarizeWebpageRatePerSeconds: summarizeWebpageRatePerSecondsHardLimit,
			},
			LocalesDir:                     getEnv(EnvLocalesDir),
			AutoRecapTestChatID:            autoRecapTestChatID,
			AutoRecapTestEnabled:           autoRecapTestEnabled,
			SarcasticCondensedSystemPrompt: getEnv(EnvSarcasticCondensedSystemPrompt),
			SarcasticCondensedUserPrompt:   getEnv(EnvSarcasticCondensedUserPrompt),
		}, nil
	}
}

func NewTestConfig() func() *Config {
	return func() *Config {
		return &Config{
			DB: SectionDB{
				ConnectionString: lo.Ternary(
					os.Getenv(EnvDBConnectionString) == "",
					"postgresql://postgres:123456@localhost:5432/postgres?search_path=public&sslmode=disable",
					os.Getenv(EnvDBConnectionString),
				),
			},
			Redis: SectionRedis{
				Host:               lo.Ternary(os.Getenv(EnvRedisHost) == "", "localhost", os.Getenv(EnvRedisHost)),
				Port:               lo.Ternary(os.Getenv(EnvRedisPort) == "", "6379", os.Getenv(EnvRedisPort)),
				TLSEnabled:         false,
				ClientCacheEnabled: false,
			},
			LogLevel:   "debug",
			LocalesDir: xo.RelativePathOf("../locales"),
		}
	}
}
