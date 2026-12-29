package tools

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zdypro888/nbco/store"
)

func TestSkillSearchAndLoadRespectTheSameScope(t *testing.T) {
	s := openToolsTestStore(t)
	ctx := t.Context()
	owner := mkToolsUser(t, s, "skill-admin", true)
	member := mkToolsUser(t, s, "skill-member", false)
	other := mkToolsUser(t, s, "another-member", false)
	d := Deps{Store: s, TZ: time.UTC}
	item, err := s.CreateSkill(ctx, "monthlycheck", store.NewSkillContent("monthlycheck", "核对月度净额", "先核对退款到账日", "仅限当月"), []string{fmt.Sprintf("scope:user:%d", member.ID)}, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	check := func(u *store.User, visible bool) {
		t.Helper()
		ts := skillTools(d, u)
		results := callToolByName(t, ts, "search_skills", map[string]any{"query": "monthlycheck"})
		details := callToolByName(t, ts, "load_skill", map[string]any{"id": item.ID})
		if strings.Contains(results, "核对月度净额") != visible || strings.Contains(details, "先核对退款到账日") != visible {
			t.Fatalf("search and load of scoped skill for %s: %q, %q", u.Name, results, details)
		}
	}
	check(member, true)
	check(other, false)
	if !CanReadSkill(item, member, WebChatChannel) || CanReadSkill(item, other, WebChatChannel) {
		t.Fatal("web scope differed from API scope")
	}
	if _, err := s.SetKnowledgeActive(ctx, item.ID, false, owner.ID, "归档旧版"); err != nil {
		t.Fatal(err)
	}
	check(member, false)
}

func TestSkillChannelAndAutomaticEligibility(t *testing.T) {
	user := &store.User{ID: 21}
	k := &store.Knowledge{Kind: store.KnowledgeKindSkill, Active: true, Tags: []string{"scope:api"}}
	if !CanReadSkill(k, user, WebChatChannel) || CanReadSkill(k, user, "telegram:group:123") || AutomaticWorkerSkill(k, user) {
		t.Fatal("api scope incorrectly routed")
	}
	k.Tags = []string{"scope:telegram"}
	if !CanReadSkill(k, user, "telegram:group:123") || CanReadSkill(k, user, WebChatChannel) {
		t.Fatal("topic inherited the wrong scope")
	}
	k.Tags = []string{"scope:worker", "requires:superadmin"}
	if CanReadSkill(k, user, "worker") {
		t.Fatal("privileged skill exposed")
	}
	user.IsSuperadmin = true
	if !CanReadSkill(k, user, "worker") || AutomaticWorkerSkill(k, user) {
		t.Fatal("explicit visibility should not imply automatic execution")
	}
}
