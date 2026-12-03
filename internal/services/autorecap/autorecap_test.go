package autorecap

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRecapReplyMarkupOmitsKeyboardForGroupCopies(t *testing.T) {
	service := &AutoRecapService{}

	markup, err := service.recapReplyMarkup(targetChat{chatID: -100123, isPrivateSubscriber: false}, -100123, "測試群")
	require.NoError(t, err)
	require.Nil(t, markup)
}
