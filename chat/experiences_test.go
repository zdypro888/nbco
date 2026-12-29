package chat

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zdypro888/ihtml/experience"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
)

type experienceFixture struct {
	user  store.User
	skill store.Knowledge
	reads int
	err   error
}

func (s *experienceFixture) UserByID(_ context.Context, id int64) (*store.User, error) {
	if id != s.user.ID {
		return nil, store.ErrNotFound
	}
	return &s.user, s.err
}

func (s *experienceFixture) KnowledgeByID(_ context.Context, id int64) (*store.Knowledge, error) {
	s.reads++
	if id != s.skill.ID {
		return nil, store.ErrNotFound
	}
	return &s.skill, s.err
}

func newExperienceFixture(t *testing.T) *experienceFixture {
	t.Helper()
	raw, err := store.EncodeSkillContent(store.NewSkillContent("周报", "整理进度", "先核对任务负责人", ""))
	if err != nil {
		t.Fatal(err)
	}
	return &experienceFixture{user: store.User{ID: 3, Status: store.UserActive, IsSuperadmin: true},
		skill: store.Knowledge{ID: 9, Kind: store.KnowledgeKindSkill, Title: "周报步骤", Active: true, Content: raw,
			Tags: []string{"scope:api", "requires:superadmin"}, UpdatedAt: time.Unix(1234, 0)}}
}

func (s *experienceFixture) selection(channel string) *experience.Selection {
	return selectExperiences(s, &s.user, channel, []*store.Knowledge{nil, &s.skill, &s.skill})
}

func TestExperienceLoadIsScopedAndReauthorized(t *testing.T) {
	ctx := t.Context()
	f := newExperienceFixture(t)
	if f.selection("telegram") != nil {
		t.Fatal("cross-channel candidate")
	}
	s := f.selection(tools.WebChatChannel)
	if len(s.Candidates()) != 1 || strings.Contains(s.Candidates()[0].Description, "先核对") || s.Exposures()[0].Loaded {
		t.Fatal("duplicate candidate or premature load")
	}
	for _, name := range []string{" 9", "9", "nbco-skill-09", "nbco-skill-+9", "nbco-skill-9 ", "unknown", "nbco-skill-10"} {
		if got, err := s.Load(ctx, name); !errors.Is(err, experience.ErrUnavailable) || got != "" {
			t.Fatalf("loaded %q", name)
		}
	}
	if f.reads != 0 {
		t.Fatal("non-candidates reached storage")
	}
	for _, mutate := range []func(*experienceFixture){
		func(f *experienceFixture) { f.skill.Active = false },
		func(f *experienceFixture) { f.user.IsSuperadmin = false },
		func(f *experienceFixture) { f.user.Status = store.UserDisabled },
		func(f *experienceFixture) { f.skill.Tags = []string{"scope:worker"} },
		func(f *experienceFixture) {
			f.skill.Content = strings.ReplaceAll(f.skill.Content, "负责人", "名称")
		},
		func(f *experienceFixture) { f.skill.UpdatedAt = f.skill.UpdatedAt.Add(time.Second) },
		func(f *experienceFixture) { f.err = errors.New("private database diagnostic") },
	} {
		f := newExperienceFixture(t)
		s := f.selection("api")
		mutate(f)
		if got, err := s.Load(ctx, "nbco-skill-9"); err != experience.ErrUnavailable || got != "" || s.Exposures()[0].Loaded {
			t.Fatalf("stale or denied load: %q, %v", got, err)
		}
	}
	for i := 0; i < 2; i++ {
		if body, err := s.Load(ctx, "nbco-skill-9"); err != nil || !strings.Contains(body, "先核对任务负责人") {
			t.Fatalf("load: %q, %v", body, err)
		}
	}
	f.skill.Active = false
	if got, err := s.Load(ctx, "nbco-skill-9"); got != "" || err != experience.ErrUnavailable || f.reads != 3 {
		t.Fatal("read survived revocation")
	}
	usages := conversationAssetUsages(nil, turnExposures(s, nil), nil, AutomationExecution{}, store.AssetOutcomeFailed)
	if len(usages) != 2 || usages[1].Phase != store.AssetPhaseLoaded || usages[1].TurnOutcome != store.AssetOutcomeFailed {
		t.Fatalf("usages: %+v", usages)
	}
}

func TestExperienceApprovalKeepsOnlyMatchingRevision(t *testing.T) {
	f := newExperienceFixture(t)
	s := f.selection("api")
	if _, err := s.Load(t.Context(), "nbco-skill-9"); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(ai.TurnResult{ExperienceExposures: turnExposures(s, nil)})
	if err != nil || strings.Contains(string(raw), "周报") || strings.Contains(string(raw), "先核对") {
		t.Fatal("approval attribution stored content")
	}
	r := &approvalResume{progress: &ai.TurnResult{}}
	if err := json.Unmarshal(raw, r.progress); err != nil {
		t.Fatal(err)
	}
	next := f.selection("api")
	if !turnExposures(next, r)[0].Loaded || next.Exposures()[0].Loaded {
		t.Fatal("resume lost prior exposure or mutated current scope")
	}
	f.skill.Title += "修订"
	updated := f.selection("api")
	if updated.Scope() == next.Scope() || turnExposures(updated, r)[0].Loaded {
		t.Fatal("load attributed to a later revision")
	}
}
