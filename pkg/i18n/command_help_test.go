package i18n

import (
	"html"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
)

// commandHelpKeyPattern matches the help texts of commands, which the bot
// also sets as the descriptions of its Telegram command menu.
var commandHelpKeyPattern = regexp.MustCompile(`^(system\.)?commands\.groups\.[A-Za-z0-9]+\.commands\.[A-Za-z0-9]+\.help$`)

// htmlTagPattern matches the HTML tags help texts may use for /help; the
// command menu drops them (tgbot.PlainCommandDescription).
var htmlTagPattern = regexp.MustCompile(`<[^>]*>`)

// TestCommandHelpTextsFitTheCommandMenu checks what Telegram requires of a
// command description once its HTML is dropped: 3 to 256 characters. Help
// texts take no template fields, as the menu renders them without data.
func TestCommandHelpTextsFitTheCommandMenu(t *testing.T) {
	for _, lang := range SupportedUILanguages() {
		t.Run(lang, func(t *testing.T) {
			templates := readMessageTemplates(t, filepath.Join(localesDir(), lang+".yaml"))
			found := 0

			for id, text := range templates {
				if !commandHelpKeyPattern.MatchString(id) {
					continue
				}

				found++
				plain := strings.Join(strings.Fields(html.UnescapeString(htmlTagPattern.ReplaceAllString(text, ""))), " ")
				length := utf8.RuneCountInString(plain)

				assert.GreaterOrEqual(t, length, 3, "%s: %s is too short for a command description", lang, id)
				assert.LessOrEqual(t, length, 256, "%s: %s is too long for a command description", lang, id)
				assert.NotContains(t, text, "{{", "%s: %s uses a template field", lang, id)
			}

			assert.NotZero(t, found, "%s: no command help texts found", lang)
		})
	}
}
