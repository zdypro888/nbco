package notify

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/zdypro888/nbco/store"
)

type taskRefKey struct{}
type eventOriginKey struct{}
type eventOrigin struct {
	At     time.Time
	Review store.ReviewTarget
}

// WithEventOrigin carries display metadata without changing the delivery
// identity or the already committed external message.
func WithEventOrigin(ctx context.Context, at time.Time, review store.ReviewTarget) context.Context {
	return context.WithValue(ctx, eventOriginKey{}, eventOrigin{At: at, Review: review})
}

// WithTaskRef adds a typed, optional link to a task notification. Recipients
// must still be able to see that task when reading the message.
func WithTaskRef(ctx context.Context, id int64) context.Context {
	return context.WithValue(ctx, taskRefKey{}, id)
}

type webInbox struct{ db *store.Store }

// NewHubWithInbox configures a private destination for API-only accounts.
// If a primary provider is configured, readiness still reflects its handshake.
func NewHubWithInbox(db *store.Store, provider string) *Hub {
	return &Hub{inbox: &webInbox{db}, provider: strings.TrimSpace(provider)}
}

// Select the channel before claiming the transport receipt. A failed external
// attempt is never followed by another send via a different destination.
func (h *Hub) channelFor(ctx context.Context, userID int64) (Notifier, error) {
	h.mu.RLock()
	n := h.n
	h.mu.RUnlock()
	if h.inbox != nil {
		if h.provider == "" && n == nil {
			return h.inbox, nil
		}
		if h.provider != "" {
			ref, err := h.inbox.db.ChatRef(ctx, userID, h.provider)
			if errors.Is(err, store.ErrNotFound) || (err == nil && strings.TrimSpace(ref) == "") {
				return h.inbox, nil
			}
			if err != nil {
				return nil, err
			}
		}
	}
	if n == nil {
		return nil, errors.New("通知通道尚未就绪")
	}
	return n, nil
}

func (h *Hub) fileChannelFor(ctx context.Context, userID int64) (FileNotifier, error) {
	n, err := h.channelFor(ctx, userID)
	if err != nil {
		return nil, err
	}
	fn, ok := n.(FileNotifier)
	if !ok {
		return nil, errors.New("当前通知通道不支持发送文件")
	}
	return fn, nil
}

func (w *webInbox) Send(ctx context.Context, userID int64, text string) error {
	_, err := w.deliver(ctx, "", userID, 0, text, "")
	return err
}

func (w *webInbox) SendFile(ctx context.Context, userID, fileID int64, caption string) error {
	if fileID <= 0 {
		return store.ErrNotFound
	}
	_, err := w.deliver(ctx, "", userID, fileID, caption, "")
	return err
}

func (w *webInbox) deliver(ctx context.Context, key string, userID, fileID int64, text, identity string) (DeliveryResult, error) {
	taskID, _ := ctx.Value(taskRefKey{}).(int64)
	msg := store.InboxDelivery{UserID: userID, TaskID: taskID, FileID: fileID, Text: text}
	if origin, ok := ctx.Value(eventOriginKey{}).(eventOrigin); ok {
		if !origin.At.IsZero() {
			msg.EventAt = &origin.At
		}
		if origin.Review.TaskID > 0 {
			msg.TaskID = origin.Review.TaskID
			msg.ReviewRevision = origin.Review.Revision
		}
	}
	var hash string
	if key != "" {
		sum := sha256.Sum256([]byte(identity))
		hash = hex.EncodeToString(sum[:])
	}
	receipt, created, err := w.db.DeliverInbox(ctx, msg, key, hash)
	if receipt == nil {
		return DeliveryResult{}, err
	}
	return DeliveryResult{State: receipt.Status, Delivered: receipt.Status == store.NotificationDeliveryDelivered, Replayed: !created}, err
}
