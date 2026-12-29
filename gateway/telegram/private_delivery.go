package telegram

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/zdypro888/nbco/store"
)

// SuppressBlockedReminder runs before any transport claim. The bot ID scopes
// the decision even before GetMe completes, including after bot replacement.
func (g *Gateway) SuppressBlockedReminder(ctx context.Context, d *store.ScheduleDelivery) (bool, error) {
	return g.store.SuppressBlockedTelegramReminder(ctx, g.bot.ID(), d)
}

// Only the recipient's own private message or a membership event concerning
// this bot can change private reachability. Group events have a separate owner.
func privateContactUpdate(update *models.Update, botID int64) (chatID int64, at time.Time, blocked bool) {
	if botID <= 0 || update == nil || update.ID <= 0 {
		return
	}
	if m := update.MyChatMember; m != nil {
		u := memberUser(&m.NewChatMember)
		if m.Chat.Type != models.ChatTypePrivate || m.Chat.ID <= 0 || m.From.ID != m.Chat.ID || m.From.IsBot ||
			u == nil || !u.IsBot || u.ID != botID || m.Date <= 0 {
			return
		}
		switch m.NewChatMember.Type {
		case models.ChatMemberTypeBanned, models.ChatMemberTypeMember:
			return m.Chat.ID, time.Unix(int64(m.Date), 0), m.NewChatMember.Type == models.ChatMemberTypeBanned
		}
		return
	}
	if m := update.Message; m != nil && m.Chat.Type == models.ChatTypePrivate && m.Chat.ID > 0 &&
		m.From != nil && m.From.ID == m.Chat.ID && !m.From.IsBot && m.Date > 0 {
		return m.Chat.ID, time.Unix(int64(m.Date), 0), false
	}
	return
}

func (g *Gateway) observePrivateUpdate(ctx context.Context, update *models.Update) error {
	if g.bot == nil {
		return nil
	}
	chatID, at, blocked := privateContactUpdate(update, g.bot.ID())
	if chatID == 0 {
		return nil
	}
	return g.store.ObserveTelegramPrivate(ctx, g.bot.ID(), chatID, at, update.ID, blocked)
}

func botBlockedByRecipient(err error) bool {
	return errors.Is(err, bot.ErrorForbidden) && strings.Contains(strings.ToLower(err.Error()), "forbidden: bot was blocked by the user")
}

// Observe an actual SendMessage call only, never a replay of an old receipt.
// Use the start time so a late reply cannot undo a newer membership update.
// Observation failure must not turn a successful send into a retry.
func (g *Gateway) observePrivateSend(ctx context.Context, chatID int64, started time.Time, sendErr error) {
	if chatID <= 0 || g.store == nil || g.bot == nil || (sendErr != nil && !botBlockedByRecipient(sendErr)) {
		return
	}
	ackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := g.store.ObserveTelegramPrivate(ackCtx, g.bot.ID(), chatID, started, 0, sendErr != nil); err != nil {
		slog.Warn("记录 Telegram 私聊投递状态失败", "err", err)
	}
}
