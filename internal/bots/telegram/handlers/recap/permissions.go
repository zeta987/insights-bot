package recap

import (
	"errors"
	"fmt"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/samber/lo"

	"github.com/nekomeowww/insights-bot/pkg/bots/tgbot"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
)

// Permission sentinels. They are language neutral: permissionErrorMessage
// turns them into localized text when they reach a user.
var (
	// errOperationCanNotBeDone marks a refusal that is explained to the user.
	errOperationCanNotBeDone = errors.New("operation can not be done")
	// errAdministratorPermissionRequired marks a user who is neither the
	// creator nor an administrator of the group. Taps on configuration
	// buttons from such users are skipped without a message.
	errAdministratorPermissionRequired = errors.New("administrator permission required")
	// errCreatorPermissionRequired marks an administrator trying to change a
	// setting reserved to the group creator.
	errCreatorPermissionRequired = errors.New("creator permission required")
	// errBotIsNotAdministrator marks a group where the bot lost its
	// administrator role and no longer records messages.
	errBotIsNotAdministrator = errors.New("bot is not an administrator")
	// errGroupChatRequired marks a chat that is neither a group nor a
	// supergroup.
	errGroupChatRequired = errors.New("group or supergroup required")
)

// chatMemberChecker is the part of *tgbot.Bot that the permission checks
// use, so they can be tested without Telegram.
type chatMemberChecker interface {
	IsBotAdministrator(chatID int64) (bool, error)
	IsUserMemberStatus(chatID int64, userID int64, status []telegram.MemberStatus) (bool, error)
	IsGroupAnonymousBot(user *tgbotapi.User) bool
}

var _ chatMemberChecker = (*tgbot.Bot)(nil)

func isGroupChat(chatType telegram.ChatType) bool {
	return lo.Contains([]telegram.ChatType{telegram.ChatTypeGroup, telegram.ChatTypeSuperGroup}, chatType)
}

// refusal wraps reason so that callers can match both the reason and
// errOperationCanNotBeDone.
func refusal(reason error) error {
	return fmt.Errorf("%w: %w", errOperationCanNotBeDone, reason)
}

// checkBotIsAdmin requires the bot to be an administrator of chatID, which it
// needs to record messages.
func checkBotIsAdmin(checker chatMemberChecker, chatID int64) error {
	is, err := checker.IsBotAdministrator(chatID)
	if err != nil {
		return err
	}
	if !is {
		return refusal(errBotIsNotAdministrator)
	}

	return nil
}

// checkGroupAdmin requires user to be the creator or an administrator of a
// group or supergroup, or an anonymous administrator posting as the group.
func checkGroupAdmin(checker chatMemberChecker, chatID int64, chatType telegram.ChatType, user *tgbotapi.User) error {
	if !isGroupChat(chatType) {
		return refusal(errGroupChatRequired)
	}
	if user == nil {
		return errAdministratorPermissionRequired
	}
	if checker.IsGroupAnonymousBot(user) {
		return nil
	}

	is, err := checker.IsUserMemberStatus(chatID, user.ID, []telegram.MemberStatus{
		telegram.MemberStatusCreator,
		telegram.MemberStatusAdministrator,
	})
	if err != nil {
		return err
	}
	if !is {
		return refusal(errAdministratorPermissionRequired)
	}

	return nil
}

// checkToggle guards turning chat recaps on or off: the bot must be an
// administrator, and user the creator, an administrator or an anonymous
// administrator.
func checkToggle(checker chatMemberChecker, chatID int64, chatType telegram.ChatType, user *tgbotapi.User) error {
	err := checkBotIsAdmin(checker, chatID)
	if err != nil {
		return err
	}

	return checkGroupAdmin(checker, chatID, chatType, user)
}

// checkAssignMode guards the creator-only recap settings: the bot must be an
// administrator and user the group creator. Administrators get
// errCreatorPermissionRequired, everyone else
// errAdministratorPermissionRequired.
func checkAssignMode(checker chatMemberChecker, chatID int64, chatType telegram.ChatType, user *tgbotapi.User) error {
	err := checkBotIsAdmin(checker, chatID)
	if err != nil {
		return err
	}
	if !isGroupChat(chatType) {
		return refusal(errGroupChatRequired)
	}
	if user == nil {
		return errAdministratorPermissionRequired
	}

	isCreator, err := checker.IsUserMemberStatus(chatID, user.ID, []telegram.MemberStatus{telegram.MemberStatusCreator})
	if err != nil {
		return err
	}
	if isCreator {
		return nil
	}

	isAdmin, err := checker.IsUserMemberStatus(chatID, user.ID, []telegram.MemberStatus{telegram.MemberStatusAdministrator})
	if err != nil {
		return err
	}
	if !isAdmin && !checker.IsGroupAnonymousBot(user) {
		return refusal(errAdministratorPermissionRequired)
	}

	return refusal(errCreatorPermissionRequired)
}

// checkLanguagePermission guards the UI language setting: user must be the
// creator, an administrator or an anonymous administrator of a group or
// supergroup. Unlike the recap settings it does not need the bot to be an
// administrator, so /language works in groups that do not use recaps.
func checkLanguagePermission(checker chatMemberChecker, chatID int64, chatType telegram.ChatType, user *tgbotapi.User) error {
	return checkGroupAdmin(checker, chatID, chatType, user)
}

// permissionErrorMessage localizes a refusal from the checks above in the
// language of c. It returns an empty string for any other error.
func permissionErrorMessage(c *tgbot.Context, err error) string {
	switch {
	case errors.Is(err, errBotIsNotAdministrator):
		return c.T("commands.groups.recap.commands.configureRecap.errors.botNotAdmin")
	case errors.Is(err, errGroupChatRequired):
		return c.T("commands.groups.recap.commands.configureRecap.errors.groupsOnly")
	case errors.Is(err, errCreatorPermissionRequired):
		return c.T("commands.groups.recap.commands.configureRecap.errors.creatorRequired")
	case errors.Is(err, errAdministratorPermissionRequired):
		return c.T("commands.groups.recap.commands.configureRecap.errors.adminRequired")
	default:
		return ""
	}
}
