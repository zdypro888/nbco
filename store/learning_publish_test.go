package store

import (
	"errors"
	"slices"
	"testing"
)

func TestConcurrentLearningApproval(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	boss := mkUser(t, s, "reviewer", true)
	for _, reject := range []bool{false, true} {
		title := "双重发布"
		if reject {
			title = "发布与驳回"
		}
		c, err := s.CreateLearningCandidate(ctx, LearningCandidateInput{
			Title: title, Content: "先核对数据，再更新汇总", Kind: LearningKindKnowledge, MemoryClass: LearningMemoryDurable})
		if err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		ch := make(chan error, 2)
		for i := range 2 {
			go func() {
				<-start
				if reject && i == 0 {
					ch <- s.RejectLearningCandidate(ctx, c.ID, boss.ID)
				} else {
					_, err := s.PublishLearningCandidate(ctx, c.ID, boss.ID)
					ch <- err
				}
			}()
		}
		close(start)
		first, second := <-ch, <-ch
		if first != nil {
			first, second = second, first
		}
		if first != nil || (!errors.Is(second, ErrConflict) && !errors.Is(second, ErrNotFound)) {
			t.Fatalf("expected exactly one winner %v %v", first, second)
		}
		current, err := s.LearningCandidateByID(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		var total int
		if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM knowledge WHERE title=$1", title).Scan(&total); err != nil {
			t.Fatal(err)
		}
		if current.Status == LearningStatusPublished {
			if total != 1 || current.PublishedKnowledgeID == nil {
				t.Fatalf("published %v count %d", current, total)
			}
		} else if current.Status != LearningStatusRejected || total != 0 || current.PublishedKnowledgeID != nil {
			t.Fatalf("orphaned asset %v count %d", current, total)
		}
	}
}

func TestLearningPublicationNormalizesScopeAndKeepsSnapshots(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	boss := mkUser(t, s, "reviewer", true)
	raw, err := EncodeSkillContent(NewSkillContent("月报", "摘要", "核验来源", ""))
	if err != nil {
		t.Fatal(err)
	}
	original, err := s.CreateRule(ctx, "月报", "旧内容", []string{"scope:worker"}, boss.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{LearningKindRule, LearningKindSkill, LearningKindKnowledge, LearningKindScript} {
		c, err := s.CreateLearningCandidate(ctx, LearningCandidateInput{Kind: kind, Title: "月报", Content: raw, Scope: "worker",
			Tags: []string{"scope:global", "财务", "scope:user:2", "财务"}, MemoryClass: LearningMemoryDurable})
		if err != nil {
			t.Fatal(err)
		}
		k, err := s.PublishLearningCandidate(ctx, c.ID, boss.ID)
		if kind == LearningKindScript {
			if !errors.Is(err, ErrLearningNotPublishable) || k != nil {
				t.Fatalf("script published %v %v", k, err)
			}
			continue
		}
		if err != nil || !slices.Equal(k.Tags, []string{"scope:worker", "财务"}) {
			t.Fatalf("published asset %v %v", k, err)
		}
		if kind == LearningKindRule && k.ID != original.ID {
			t.Fatal("lost logical rule identity")
		}
	}
	var old string
	if err := s.pool.QueryRow(ctx, "SELECT content FROM knowledge_versions WHERE knowledge_id=$1", original.ID).Scan(&old); err != nil || old != "旧内容" {
		t.Fatalf("missing previous rule %q %v", old, err)
	}
}
