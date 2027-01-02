package tools

import (
	"slices"
	"strings"
	"testing"
)

func TestProfileWritePreservesLiteralValuesAndCanonicalFields(t *testing.T) {
	s := openToolsTestStore(t)
	u := mkToolsUser(t, s, "employee", false)
	admin := mkToolsUser(t, s, "admin", true)
	ctx := t.Context()
	d := Deps{Store: s}
	self := profileTools(d, u)
	admins := adminTools(d, admin)
	check := func(fields map[string]string) {
		t.Helper()
		got, err := s.UserByID(ctx, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		for k, want := range fields {
			if v, ok := got.Info[k]; !ok || v != want {
				t.Errorf("field %q=%q exists=%t want %q", k, v, ok, want)
			}
		}
	}
	update := func(fields map[string]any) string {
		return callToolByName(t, self, "update_my_profile", map[string]any{"fields": fields})
	}
	update(map[string]any{"地区代码": "APAC"})
	update(map[string]any{"地区代码": "NA", "昵称": "无", "状态标记": "-", "可选": "null", "结论": "删除"})
	check(map[string]string{"地区代码": "NA", "昵称": "无", "状态标记": "-", "可选": "null", "结论": "删除"})
	update(map[string]any{"部门": "研发", "mobile": "123"})
	check(map[string]string{"组别": "研发", "手机": "123"})
	callToolByName(t, admins, "update_user_info", map[string]any{"user_id": u.ID, "fields": map[string]any{"team": "产品", "tel": "456"}})
	check(map[string]string{"组别": "产品", "手机": "456"})
	callToolByName(t, admins, "bulk_update_user_info", map[string]any{"updates": []any{map[string]any{"user_id": u.ID, "fields": map[string]any{"department": "销售", "phone": "789"}}}})
	check(map[string]string{"组别": "销售", "手机": "789"})
	update(map[string]any{"地区代码": nil, "昵称": "", "未定义字段": nil})
	after, err := s.UserByID(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"地区代码", "昵称"} {
		if _, ok := after.Info[k]; ok {
			t.Errorf("explicit clearing did not remove %s", k)
		}
	}
	names, err := s.ListInfoFields(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(names, "未定义字段") {
		t.Error("clear created a field")
	}
	if err := s.AddInfoField(ctx, "部门"); err != nil {
		t.Fatal(err)
	}
	update(map[string]any{"部门": "自定义", "team": "增长"})
	check(map[string]string{"组别": "增长", "部门": "自定义"})
}

func TestProfileConflictDoesNotCommitPartialWrites(t *testing.T) {
	s := openToolsTestStore(t)
	u := mkToolsUser(t, s, "before", false)
	ts := profileTools(Deps{Store: s}, u)
	for _, f := range []map[string]any{{"新字段": "x", "手机": "1", "mobile": "2"}, {"新字段": "x", " ": "无效"}, {"新字段": "x", "手机": "  "}} {
		msg := callToolByName(t, ts, "update_my_profile", map[string]any{"name": "after", "fields": f})
		if strings.Contains(msg, "已更新") {
			t.Errorf("accepted conflicting write %v", f)
		}
	}
	v, err := s.UserByID(t.Context(), u.ID)
	if err != nil {
		t.Fatal(err)
	}
	names, err := s.ListInfoFields(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if v.Name != "before" || len(v.Info) != 0 || slices.Contains(names, "新字段") {
		t.Fatalf("partial update name=%q fields=%v names=%v", v.Name, v.Info, names)
	}
}
