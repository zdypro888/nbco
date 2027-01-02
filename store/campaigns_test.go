package store

import (
	"errors"
	"slices"
	"testing"
)

func TestMissingRequiredFieldsReturnsEmptySlice(t *testing.T) {
	got := missingRequiredFields([]string{"手机"}, map[string]string{"手机": "13800000000"})
	if got == nil {
		t.Fatal("missingRequiredFields must return an empty slice, not nil, so pgx stores '{}' instead of SQL NULL")
	}
	if len(got) != 0 {
		t.Fatalf("expected no missing fields, got %v", got)
	}
}

func TestProfileAndCollectionCommitTogether(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	if err := s.UpdateProfile(ctx, -1, "missing", map[string]string{"orphan": "x"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing user: %v", err)
	}
	names, err := s.ListInfoFields(ctx)
	if err != nil || slices.Contains(names, "orphan") {
		t.Fatalf("orphan definition after rollback: %v, %v", names, err)
	}
	boss, a, b := mkUser(t, s, "boss", true), mkUser(t, s, "a", false), mkUser(t, s, "b", false)
	c, err := s.CreateDataCollectionCampaign(ctx, "fields", "", []string{"region"}, boss.ID, []int64{a.ID, b.ID})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := s.RefreshDataCollectionCampaign(ctx, c.ID); err != nil || n != 2 {
		t.Fatalf("initial targets: %d %v", n, err)
	}
	if err := s.UpdateProfile(ctx, a.ID, "after", map[string]string{"region": "NA"}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.RefreshDataCollectionCampaignsForUser(ctx, a.ID); err != nil || n != 1 {
		t.Fatalf("member targets: %d %v", n, err)
	}
	if u, err := s.UserByID(ctx, a.ID); err != nil || u.Name != "after" || u.Info["region"] != "NA" {
		t.Fatalf("profile: %+v %v", u, err)
	}
	verify := func(complete bool) {
		t.Helper()
		targets, err := s.DataCollectionCampaignTargets(ctx, c.ID)
		if err != nil || len(targets) != 2 {
			t.Fatalf("targets: %+v %v", targets, err)
		}
		for _, row := range targets {
			want := complete && row.UserID == a.ID
			if (row.Status == DataCampaignTargetCompleted) != want || (row.CompletedAt != nil) != want || (len(row.MissingFields) == 0) != want {
				t.Fatalf("target: %+v", row)
			}
		}
	}
	verify(true)
	if err := s.UpdateProfile(ctx, a.ID, "", map[string]string{"region": ""}); err != nil {
		t.Fatal(err)
	}
	verify(false)
}
