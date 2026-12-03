package i18n

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/nicksnyder/go-i18n/v2/i18n"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	yaml "gopkg.in/yaml.v3"
)

// localizationCallKeyArgument maps the names of the localization calls to
// the position of their message key argument: Context.T and RecapLocale.T
// take the key first, the others take a chat or language first.
var localizationCallKeyArgument = map[string]int{
	"T":             0,
	"TForChat":      1,
	"TWithLanguage": 1,
	"TWithTag":      1,
}

// messageKeyLiteralPattern matches string literals shaped like message keys
// of the top-level sections used by the application, so keys that reach a
// localization call through a variable or a helper are checked as well.
var messageKeyLiteralPattern = regexp.MustCompile(`^(system|commands|modules)(\.[A-Za-z0-9]+)+$`)

// skippedSourceDirs are not application source: generated code, VCS data,
// agent worktrees and build output.
var skippedSourceDirs = []string{".git", ".claude", "ent", "vendor", "node_modules", "build", "release"}

// collectLiteralMessageKeys parses every non-test Go file under root and
// returns the literal message keys it finds, each with one position that
// uses it.
func collectLiteralMessageKeys(t *testing.T, root string) map[string]string {
	t.Helper()

	keys := make(map[string]string)
	fset := token.NewFileSet()

	record := func(lit *ast.BasicLit) {
		if lit == nil || lit.Kind != token.STRING {
			return
		}

		value, err := strconv.Unquote(lit.Value)
		if err != nil {
			return
		}
		if _, seen := keys[value]; !seen {
			keys[value] = fset.Position(lit.Pos()).String()
		}
	}

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && lo.Contains(skippedSourceDirs, d.Name()) {
				return filepath.SkipDir
			}

			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}

		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}

		ast.Inspect(file, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.CallExpr:
				var name string

				switch fun := n.Fun.(type) {
				case *ast.SelectorExpr:
					name = fun.Sel.Name
				case *ast.Ident:
					name = fun.Name
				}

				index, ok := localizationCallKeyArgument[name]
				if ok && index < len(n.Args) {
					if lit, isLit := n.Args[index].(*ast.BasicLit); isLit {
						record(lit)
					}
				}
			case *ast.BasicLit:
				if n.Kind != token.STRING {
					return true
				}

				value, err := strconv.Unquote(n.Value)
				if err == nil && messageKeyLiteralPattern.MatchString(value) {
					record(n)
				}
			}

			return true
		})

		return nil
	})
	require.NoError(t, err)

	return keys
}

// TestLiteralMessageKeysExistInEnglishLocale guards against keys that drift
// away from en.yaml, the source locale: a missing key renders as the raw key
// to every user.
func TestLiteralMessageKeysExistInEnglishLocale(t *testing.T) {
	english := readMessageIDs(t, filepath.Join(localesDir(), LanguageEnglish+".yaml"))
	keys := collectLiteralMessageKeys(t, filepath.Join("..", ".."))

	// The scan must have found the keys used across the bots, otherwise it
	// silently checks nothing.
	require.Greater(t, len(keys), 120)
	require.Contains(t, keys, "system.errors.unexpected")
	require.Contains(t, keys, "commands.groups.summarization.commands.smr.reading")
	require.Contains(t, keys, "commands.groups.recap.commands.language.toast")
	require.Contains(t, keys, "modules.telegram.recap.richRecap.heading")
	// Keys passed through helpers, such as the start-chat guides, are found
	// by their shape.
	require.Contains(t, keys, "commands.groups.recap.commands.subscribeRecap.neverStartedChat")

	missing := make([]string, 0)

	for key, position := range keys {
		if _, ok := english[key]; !ok {
			missing = append(missing, key+" ("+position+")")
		}
	}

	sort.Strings(missing)
	assert.Empty(t, missing, "message keys used in code but missing in en.yaml")
}

var templatePlaceholderPattern = regexp.MustCompile(`\{\{-?\s*\.([A-Za-z0-9_]+)`)

func readMessageTemplates(t *testing.T, path string) map[string]string {
	t.Helper()

	buf, err := os.ReadFile(path)
	require.NoError(t, err)

	file, err := i18n.ParseMessageFileBytes(buf, path, map[string]i18n.UnmarshalFunc{"yaml": yaml.Unmarshal})
	require.NoError(t, err)

	templates := make(map[string]string, len(file.Messages))
	for _, m := range file.Messages {
		templates[m.ID] = m.Other
	}

	return templates
}

func templatePlaceholders(template string) []string {
	names := lo.Uniq(lo.Map(templatePlaceholderPattern.FindAllStringSubmatch(template, -1), func(match []string, _ int) string {
		return match[1]
	}))
	sort.Strings(names)

	return names
}

// TestLocalePlaceholderParity requires every translation to use the same
// template fields as English: a field missing from the data renders as
// "<no value>", and a field missing from a translation drops information.
func TestLocalePlaceholderParity(t *testing.T) {
	dir := localesDir()
	english := readMessageTemplates(t, filepath.Join(dir, LanguageEnglish+".yaml"))

	for _, lang := range SupportedUILanguages() {
		if lang == LanguageEnglish {
			continue
		}

		t.Run(lang, func(t *testing.T) {
			translated := readMessageTemplates(t, filepath.Join(dir, lang+".yaml"))

			for id, template := range english {
				other, ok := translated[id]
				if !ok {
					// Missing keys are reported by TestLocaleKeyParity.
					continue
				}

				assert.Equal(t, templatePlaceholders(template), templatePlaceholders(other), "%s: %s uses different template fields", lang, id)
			}
		})
	}
}
