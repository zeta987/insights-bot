package tgbot

import (
	"html"
	"regexp"
	"slices"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/pkg/i18n"
)

// CommandMenuLanguage pairs a language_code of the command menu Telegram
// shows when typing "/" with the UI language its descriptions are in.
type CommandMenuLanguage struct {
	// Code is the two-letter language code Telegram matches users by; empty
	// for the menu of every user without a menu in their language.
	Code string
	// Language is a canonical UI language code of pkg/i18n.
	Language string
}

// CommandMenuLanguages are the command menus the bot sets. Telegram takes
// two-letter codes only, so one Chinese menu serves both scripts; it is in
// Traditional Chinese, the language of the groups this bot serves.
var CommandMenuLanguages = []CommandMenuLanguage{
	{Code: "", Language: i18n.LanguageEnglish},
	{Code: "zh", Language: i18n.LanguageTraditionalChinese},
}

// MaxCommandDescriptionRunes is the longest command description Telegram
// accepts.
const MaxCommandDescriptionRunes = 256

// builtinCommands are the dispatcher's own commands. The menu lists them
// after the commands of the bot's features.
var builtinCommands = []string{"start", "help", "cancel"}

var htmlTagPattern = regexp.MustCompile(`<[^>]*>`)

// PlainCommandDescription turns a help text, written as Telegram HTML for
// /help, into the plain text a command menu shows: tags are dropped, entities
// such as &lt; are decoded and runs of white space become one space.
func PlainCommandDescription(help string) string {
	text := html.UnescapeString(htmlTagPattern.ReplaceAllString(help, ""))

	return strings.Join(strings.Fields(text), " ")
}

// CommandMenu returns the registered commands with their help texts in
// language, as plain text, for descriptions: first the commands of the bot's
// features in the order they were registered, then the dispatcher's own.
// Hidden commands, and commands without a help text, which Telegram would
// refuse, are left out.
func (d *Dispatcher) CommandMenu(language string) []tgbotapi.BotCommand {
	c := &Context{Logger: d.Logger, I18n: d.I18n, language: language}

	groups := append(slices.Clone(d.helpCommand.commandGroups), d.helpCommand.defaultGroup)
	features := make([]tgbotapi.BotCommand, 0)
	builtins := make([]tgbotapi.BotCommand, 0, len(builtinCommands))
	seen := make(map[string]bool)

	for _, group := range groups {
		for _, command := range visibleCommands(group.commands) {
			if command.HelpMessage == nil || seen[command.Command] {
				continue
			}

			description := []rune(PlainCommandDescription(command.HelpMessage(c)))
			if len(description) == 0 {
				continue
			}
			if len(description) > MaxCommandDescriptionRunes {
				description = description[:MaxCommandDescriptionRunes]
			}

			seen[command.Command] = true
			entry := tgbotapi.BotCommand{Command: command.Command, Description: string(description)}

			if slices.Contains(builtinCommands, command.Command) {
				builtins = append(builtins, entry)
			} else {
				features = append(features, entry)
			}
		}
	}

	slices.SortStableFunc(builtins, func(a, b tgbotapi.BotCommand) int {
		return slices.Index(builtinCommands, a.Command) - slices.Index(builtinCommands, b.Command)
	})

	return append(features, builtins...)
}

// SyncCommandMenu sets the command menus of CommandMenuLanguages from the
// registered commands, replacing whatever was set by hand with BotFather. A
// menu that cannot be set is logged and left as it was: the bot runs on
// without it.
func (b *BotService) SyncCommandMenu() {
	for _, menu := range CommandMenuLanguages {
		commands := b.dispatcher.CommandMenu(menu.Language)
		if len(commands) == 0 {
			continue
		}

		config := tgbotapi.NewSetMyCommands(commands...)
		config.LanguageCode = menu.Code

		if _, err := b.Request(config); err != nil {
			b.logger.Warn("failed to set the command menu of the bot",
				zap.String("language_code", menu.Code),
				zap.Error(err),
			)

			continue
		}

		b.logger.Info("set the command menu of the bot",
			zap.String("language_code", menu.Code),
			zap.Int("commands", len(commands)),
		)
	}
}
