package store

import "testing"

func TestInboxWatchIsPersonalAndReleasesWaiters(t *testing.T) {
	s := &Store{}
	first, closeFirst := s.WatchInbox(1)
	also, closeAlso := s.WatchInbox(1)
	bystander, closeOther := s.WatchInbox(2)
	closeFirst()
	closeFirst()
	s.inboxWritten(1)
	for _, ch := range []<-chan struct{}{first, also} {
		select {
		case <-ch:
		default:
			t.Fatal("tab did not wake")
		}
	}
	select {
	case <-bystander:
		t.Fatal("unrelated member woke up")
	default:
	}
	// A late release of an older request must not remove the next waiter.
	next, closeNext := s.WatchInbox(1)
	closeAlso()
	select {
	case <-next:
		t.Fatal("replayed a stale signal")
	default:
	}
	s.inboxWritten(1)
	select {
	case <-next:
	default:
		t.Fatal("lost newer subscription")
	}
	closeNext()
	closeOther()
	if len(s.inboxChanges.active) != 0 {
		t.Fatal("retained an idle subscription")
	}
}
