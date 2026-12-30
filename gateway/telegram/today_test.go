package telegram

import (
	"strings"
	"testing"

	"github.com/zdypro888/nbco/store"
)

func TestPrivateTodayHasSafeLinks(t *testing.T) {
	s, conn := openTelegramAuditStore(t)
	ctx := t.Context()
	u, err := s.CreateUser(ctx, "负责人", true, store.Identity{Provider: "test", ExternalID: "today"})
	if err != nil {
		t.Fatal(err)
	}
	g := &Gateway{store: s, publicBaseURL: "https://example.org/work/"}
	if !isTelegramPrivateDirectCommand("/today") || !strings.Contains(g.todaySummary(ctx, u.ID), "目前没有") {
		t.Fatal("empty day")
	}
	if _, err = conn.Exec(ctx, `INSERT INTO material_cases(owner_id,source,source_ref,title) VALUES($1,'upload','first','<文件>')`, u.ID); err != nil {
		t.Fatal(err)
	}
	body := g.todaySummary(ctx, u.ID)
	if !strings.Contains(body, "&lt;文件&gt;") || !strings.Contains(body, "/work/?view=command&amp;material=") || !strings.Contains(body, "/work/?view=command") {
		t.Fatal(body)
	}
}
