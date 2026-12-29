package telegram

import (
	"errors"
	"fmt"
	"testing"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

func TestPrivateDeliverySignalsAreSpecificToRecipientAndBot(t *testing.T) {
	self := &models.User{ID: 31, IsBot: true}
	chat := models.Chat{ID: 12, Type: models.ChatTypePrivate}
	sender := models.User{ID: chat.ID}
	kicked := models.ChatMember{Type: models.ChatMemberTypeBanned, Banned: &models.ChatMemberBanned{User: self}}
	member := models.ChatMember{Type: models.ChatMemberTypeMember, Member: &models.ChatMemberMember{User: self}}
	m := &models.ChatMemberUpdated{Chat: chat, From: sender, Date: 3100, NewChatMember: kicked}
	u := &models.Update{ID: 1, MyChatMember: m}
	check := func(want int64, block bool) {
		t.Helper()
		id, at, blocked := privateContactUpdate(u, 31)
		if id != want || blocked != block || id != 0 && at.Unix() != 3100 {
			t.Fatalf("update returned %d %v %v", id, at, blocked)
		}
	}
	check(12, true)
	m.Chat.Type = models.ChatTypeSupergroup
	check(0, false)
	m.Chat = chat
	m.From.ID = 13
	check(0, false)
	m.From = sender
	self.ID = 32
	check(0, false)
	self.ID = 31
	m.NewChatMember = member
	check(12, false)
	m.NewChatMember = models.ChatMember{Type: models.ChatMemberTypeLeft}
	check(0, false)
	u.MyChatMember = nil
	u.Message = &models.Message{Chat: chat, From: &sender, Text: "/start", Date: 3100}
	check(12, false)
	u.Message.Chat.Type = models.ChatTypeGroup
	check(0, false)
	u.Message.Chat = chat
	sender.IsBot = true
	check(0, false)
	sender.IsBot = false
	sender.ID = 14
	check(0, false)
	u.Message.From = nil
	check(0, false)
}

func TestTelegramBlockRequiresExplicitForbiddenResponse(t *testing.T) {
	const reason = "Forbidden: bot was blocked by the user"
	if !botBlockedByRecipient(fmt.Errorf("send: %w, %s", bot.ErrorForbidden, reason)) {
		t.Fatal("missing refusal")
	}
	for _, err := range []error{nil, errors.New(reason), bot.ErrorForbidden,
		fmt.Errorf("%w, Forbidden: insufficient permissions", bot.ErrorForbidden),
		fmt.Errorf("%w, %s", bot.ErrorBadRequest, reason)} {
		if botBlockedByRecipient(err) {
			t.Errorf("unexpected refusal for %v", err)
		}
	}
}
