package telegram

type ChatType string

const (
	ChatTypePrivate    ChatType = "private"
	ChatTypeGroup      ChatType = "group"
	ChatTypeSuperGroup ChatType = "supergroup"
	ChatTypeChannel    ChatType = "channel"
)

// IsGroup reports whether t is a basic group or supergroup chat type.
func (t ChatType) IsGroup() bool {
	return t == ChatTypeGroup || t == ChatTypeSuperGroup
}
