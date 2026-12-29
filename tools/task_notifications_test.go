package tools

import (
	"context"
	"slices"
	"testing"

	"github.com/zdypro888/nbco/store"
)

type taskRecipientRecorder struct {
	recipients []int64
}

func (r *taskRecipientRecorder) Send(_ context.Context, userID int64, _ string) error {
	r.recipients = append(r.recipients, userID)
	return nil
}

func TestTaskNoticeForActivePeopleOnly(t *testing.T) {
	receiver := new(taskRecipientRecorder)
	deps := Deps{Notifier: receiver}
	for _, user := range []*store.User{
		nil,
		{ID: 1, Status: store.UserActive, IsWorker: true},
		{ID: 2, Status: store.UserDisabled},
		{ID: 3, Status: store.UserActive},
	} {
		notifyTaskUser(t.Context(), deps, 9, user, "review")
	}
	if !slices.Equal(receiver.recipients, []int64{3}) {
		t.Errorf("notice recipients = %v", receiver.recipients)
	}
}
