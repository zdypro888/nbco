package store

import (
	"testing"
	"time"
)

func TestOnlyIdenticalLiveExternalResultsCanSettleTwice(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	expires := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	for _, key := range []string{"first-wins", "recovery-wins", "expired"} {
		if _, won, err := s.BeginExternalAction(ctx, key, "kind", "payload"); err != nil || !won {
			t.Fatal(won, err)
		}
		first, second := s.CompleteExternalActionWithResult, s.CompleteRecoverableExternalActionWithResult
		if key == "recovery-wins" {
			first, second = second, first
		}
		if key == "expired" {
			if err := first(ctx, key, "same", expires.Add(-2*time.Hour)); err != nil {
				t.Fatal(err)
			}
			if err := second(ctx, key, "same", expires); err == nil {
				t.Fatal("expired result reopened")
			}
			continue
		}
		if err := first(ctx, key, "same", expires); err != nil {
			t.Fatal(err)
		}
		if err := second(ctx, key, "same", expires.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if err := s.CompleteRecoverableExternalActionWithResult(ctx, key, "different", expires); err == nil {
			t.Fatal("winner overwritten")
		}
		receipt, won, err := s.BeginExternalAction(ctx, key, "kind", "payload")
		if err != nil || won || receipt.ResultText != "same" || receipt.ResultUntil == nil || !receipt.ResultUntil.Equal(expires) {
			t.Fatalf("%+v %t %v", receipt, won, err)
		}
	}
}
