package telegram

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestChatTypeIsGroup(t *testing.T) {
	tests := []struct {
		chatType ChatType
		want     bool
	}{
		{chatType: ChatTypeGroup, want: true},
		{chatType: ChatTypeSuperGroup, want: true},
		{chatType: ChatTypePrivate, want: false},
		{chatType: ChatTypeChannel, want: false},
		{chatType: ChatType(""), want: false},
		{chatType: ChatType("unknown"), want: false},
	}

	for _, tt := range tests {
		assert.Equal(t, tt.want, tt.chatType.IsGroup(), "chatType=%q", tt.chatType)
	}
}
