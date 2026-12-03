package recap

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/pkg/bots/tgbot"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/logger"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
)

const anonymousBotID int64 = 1087968824

// fakeChecker answers permission questions from fixed member statuses.
type fakeChecker struct {
	botIsAdmin bool
	botErr     error
	statuses   map[int64]telegram.MemberStatus
	memberErr  error
	calls      int
}

func (f *fakeChecker) IsBotAdministrator(int64) (bool, error) {
	return f.botIsAdmin, f.botErr
}

func (f *fakeChecker) IsUserMemberStatus(_ int64, userID int64, status []telegram.MemberStatus) (bool, error) {
	f.calls++
	if f.memberErr != nil {
		return false, f.memberErr
	}

	return lo.Contains(status, f.statuses[userID]), nil
}

func (f *fakeChecker) IsGroupAnonymousBot(user *tgbotapi.User) bool {
	return user != nil && user.ID == anonymousBotID
}

func newFakeChecker() *fakeChecker {
	return &fakeChecker{
		botIsAdmin: true,
		statuses: map[int64]telegram.MemberStatus{
			1: telegram.MemberStatusCreator,
			2: telegram.MemberStatusAdministrator,
			3: telegram.MemberStatusMember,
		},
	}
}

var (
	creator   = &tgbotapi.User{ID: 1}
	admin     = &tgbotapi.User{ID: 2}
	member    = &tgbotapi.User{ID: 3}
	anonymous = &tgbotapi.User{ID: anonymousBotID}
)

func TestCheckLanguagePermission(t *testing.T) {
	checker := newFakeChecker()
	// The language setting works while the bot is not an administrator.
	checker.botIsAdmin = false

	require.NoError(t, checkLanguagePermission(checker, -100, telegram.ChatTypeSuperGroup, creator))
	require.NoError(t, checkLanguagePermission(checker, -100, telegram.ChatTypeGroup, admin))

	calls := checker.calls

	require.NoError(t, checkLanguagePermission(checker, -100, telegram.ChatTypeSuperGroup, anonymous))
	assert.Equal(t, calls, checker.calls, "anonymous admins need no member lookup")

	err := checkLanguagePermission(checker, -100, telegram.ChatTypeSuperGroup, member)
	require.ErrorIs(t, err, errAdministratorPermissionRequired)
	require.ErrorIs(t, err, errOperationCanNotBeDone)

	require.ErrorIs(t, checkLanguagePermission(checker, -100, telegram.ChatTypeSuperGroup, nil), errAdministratorPermissionRequired)

	err = checkLanguagePermission(checker, 42, telegram.ChatTypePrivate, creator)
	require.ErrorIs(t, err, errGroupChatRequired)
	require.NotErrorIs(t, err, errAdministratorPermissionRequired)

	lookupErr := errors.New("member lookup failed")
	checker.memberErr = lookupErr
	err = checkLanguagePermission(checker, -100, telegram.ChatTypeSuperGroup, admin)
	require.ErrorIs(t, err, lookupErr)
	require.NotErrorIs(t, err, errAdministratorPermissionRequired)
}

func TestCheckToggle(t *testing.T) {
	checker := newFakeChecker()

	require.NoError(t, checkToggle(checker, -100, telegram.ChatTypeSuperGroup, creator))
	require.NoError(t, checkToggle(checker, -100, telegram.ChatTypeSuperGroup, admin))
	require.NoError(t, checkToggle(checker, -100, telegram.ChatTypeSuperGroup, anonymous))
	require.ErrorIs(t, checkToggle(checker, -100, telegram.ChatTypeSuperGroup, member), errAdministratorPermissionRequired)

	checker.botIsAdmin = false
	err := checkToggle(checker, -100, telegram.ChatTypeSuperGroup, creator)
	require.ErrorIs(t, err, errBotIsNotAdministrator)
	require.ErrorIs(t, err, errOperationCanNotBeDone)
}

func TestCheckAssignMode(t *testing.T) {
	checker := newFakeChecker()

	require.NoError(t, checkAssignMode(checker, -100, telegram.ChatTypeSuperGroup, creator))

	// Administrators are told that only the creator may change the setting.
	err := checkAssignMode(checker, -100, telegram.ChatTypeSuperGroup, admin)
	require.ErrorIs(t, err, errCreatorPermissionRequired)
	require.ErrorIs(t, err, errOperationCanNotBeDone)
	require.NotErrorIs(t, err, errAdministratorPermissionRequired)

	require.ErrorIs(t, checkAssignMode(checker, -100, telegram.ChatTypeSuperGroup, anonymous), errCreatorPermissionRequired)

	// Members are skipped silently by the callers.
	require.ErrorIs(t, checkAssignMode(checker, -100, telegram.ChatTypeSuperGroup, member), errAdministratorPermissionRequired)
	require.ErrorIs(t, checkAssignMode(checker, 42, telegram.ChatTypePrivate, creator), errGroupChatRequired)
}

var (
	testLocalizerOnce sync.Once
	testLocalizer     *i18n.I18n
	errTestLocalizer  error
)

func newTestLocalizer(t *testing.T) *i18n.I18n {
	t.Helper()

	testLocalizerOnce.Do(func() {
		l, err := logger.NewLogger(zap.WarnLevel, "recap-handler-test", "", nil)
		if err != nil {
			errTestLocalizer = err
			return
		}

		testLocalizer, errTestLocalizer = i18n.NewI18n(
			i18n.WithLocalesDir(filepath.Join("..", "..", "..", "..", "..", "locales")),
			i18n.WithLogger(l),
		)
	})
	require.NoError(t, errTestLocalizer)

	return testLocalizer
}

// newGroupContext returns a context for an update in a supergroup whose UI
// language is resolved by languages.
func newGroupContext(t *testing.T, chatID int64, languages map[int64]string) *tgbot.Context {
	t.Helper()

	l, err := logger.NewLogger(zap.WarnLevel, "recap-handler-test", "", nil)
	require.NoError(t, err)

	c := tgbot.NewContext(nil, tgbotapi.Update{
		Message: &tgbotapi.Message{
			MessageID: 7,
			From:      &tgbotapi.User{ID: 42, LanguageCode: "en"},
			Chat:      &tgbotapi.Chat{ID: chatID, Type: string(telegram.ChatTypeSuperGroup), Title: "Test group"},
		},
	}, l, newTestLocalizer(t), nil)
	c.SetLanguageResolver(func(chatID int64) string { return languages[chatID] })

	return c
}

func TestPermissionErrorMessageIsLocalizedAtRenderTime(t *testing.T) {
	expected := map[string]map[error]string{
		i18n.LanguageEnglish: {
			errBotIsNotAdministrator:           "The bot is not a <b>group admin</b>",
			errGroupChatRequired:               "Only admins of <b>groups</b>",
			errCreatorPermissionRequired:       "Only the <b>group creator</b>",
			errAdministratorPermissionRequired: "requires <b>admin</b> permission",
		},
		i18n.LanguageTraditionalChinese: {
			errBotIsNotAdministrator:           "Bot 目前不是<b>群組管理員</b>",
			errGroupChatRequired:               "只有<b>群組</b>和<b>超級群組</b>的管理員",
			errCreatorPermissionRequired:       "只有<b>群組建立者</b>",
			errAdministratorPermissionRequired: "需要<b>管理員</b>權限",
		},
	}

	for language, messages := range expected {
		t.Run(language, func(t *testing.T) {
			c := newGroupContext(t, -100, map[int64]string{-100: language})

			for sentinel, fragment := range messages {
				message := permissionErrorMessage(c, refusal(sentinel))
				assert.Contains(t, message, fragment)
				// The sentinel itself stays language neutral.
				assert.NotContains(t, sentinel.Error(), fragment)
			}

			assert.Empty(t, permissionErrorMessage(c, errors.New("network down")))
		})
	}
}
