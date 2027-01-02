package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/perm"
	"github.com/zdypro888/nbco/store"
)

// profileTools 自己的信息与画像。
func profileTools(d Deps, u *store.User) []ai.Tool {
	return []ai.Tool{
		tool("get_my_profile", "查询自己的基本信息（不含画像）。", obj(nil),
			func(ctx context.Context, _ json.RawMessage) (string, error) {
				me, err := d.Store.UserByID(ctx, u.ID)
				if err != nil {
					return "", err
				}
				return renderUser(me), nil
			}),

		tool("update_my_profile", "更新自己的基本信息。传字段名到值的映射；仅用 JSON null 或空字符串清除字段，文字原样保留；常见别名会自动归一。",
			obj(map[string]any{
				"name":   p("string", "新名字（可选）"),
				"fields": infoFieldsSchema("动态字段名→值"),
			}),
			func(ctx context.Context, raw json.RawMessage) (string, error) {
				var args struct {
					Name   string             `json:"name"`
					Fields map[string]*string `json:"fields"`
				}
				if err := decode(raw, &args); err != nil {
					return err.Error(), nil
				}
				return updateProfile(ctx, d.Store, u.ID, args.Name, args.Fields)
			}),

		tool("get_my_infos", "查看自己的自我介绍列表。", obj(nil),
			func(ctx context.Context, _ json.RawMessage) (string, error) {
				ps, err := d.Store.ProfilesBy(ctx, u.ID, u.ID)
				if err != nil {
					return "", err
				}
				return renderProfiles(ps), nil
			}),

		tool("save_my_infos", "保存自己的自我介绍列表（整体替换）。",
			obj(map[string]any{"infos": arr("string", "自我介绍条目")}, "infos"),
			func(ctx context.Context, raw json.RawMessage) (string, error) {
				var args struct {
					Infos []string `json:"infos"`
				}
				if err := decode(raw, &args); err != nil {
					return err.Error(), nil
				}
				if err := d.Store.ReplaceProfiles(ctx, u.ID, u.ID, args.Infos); err != nil {
					return "", err
				}
				return fmt.Sprintf("已保存 %d 条自我介绍。", len(args.Infos)), nil
			}),

		tool("view_user_infos", "查看某用户的画像（自我介绍+他人评价）。只返回你有权查看的部分。",
			obj(map[string]any{"user_id": p("integer", "目标用户ID")}, "user_id"),
			func(ctx context.Context, raw json.RawMessage) (string, error) {
				var args struct {
					UserID int64 `json:"user_id"`
				}
				if err := decode(raw, &args); err != nil {
					return err.Error(), nil
				}
				subject, err := d.Store.UserByID(ctx, args.UserID)
				if err != nil {
					return "目标用户不存在。", nil
				}
				all, err := d.Store.ProfilesOn(ctx, subject.ID)
				if err != nil {
					return "", err
				}
				viewerActive, err := d.Store.PermsOf(ctx, u.ID)
				if err != nil {
					return "", err
				}
				subjectPassive, err := d.Store.PassivePermsToward(ctx, subject.ID)
				if err != nil {
					return "", err
				}
				var visible []store.Profile
				for _, pr := range all {
					if perm.CanViewProfile(u.ID, subject.ID, pr.AuthorID, u.IsSuperadmin, viewerActive, subjectPassive) {
						visible = append(visible, pr)
					}
				}
				if len(visible) == 0 {
					return "没有你可见的画像。", nil
				}
				var b strings.Builder
				fmt.Fprintf(&b, "%s 的画像：\n", subject.Name)
				for _, pr := range visible {
					who := "他人评价"
					if pr.AuthorID == subject.ID {
						who = "自我介绍"
					}
					fmt.Fprintf(&b, "- [%s] %s\n", who, pr.Content)
				}
				return b.String(), nil
			}),

		tool("get_my_infos_on_user", "查看我对某用户写的画像列表。",
			obj(map[string]any{"user_id": p("integer", "目标用户ID")}, "user_id"),
			func(ctx context.Context, raw json.RawMessage) (string, error) {
				var args struct {
					UserID int64 `json:"user_id"`
				}
				if err := decode(raw, &args); err != nil {
					return err.Error(), nil
				}
				ps, err := d.Store.ProfilesBy(ctx, args.UserID, u.ID)
				if err != nil {
					return "", err
				}
				return renderProfiles(ps), nil
			}),

		tool("save_infos_on_user", "保存我对某用户的画像列表（整体替换）。需要 write_profile 主动权限。",
			obj(map[string]any{
				"user_id": p("integer", "目标用户ID"),
				"infos":   arr("string", "画像条目"),
			}, "user_id", "infos"),
			func(ctx context.Context, raw json.RawMessage) (string, error) {
				var args struct {
					UserID int64    `json:"user_id"`
					Infos  []string `json:"infos"`
				}
				if err := decode(raw, &args); err != nil {
					return invalidToolArgumentsResult(err), nil
				}
				if !maintenanceTargetAllowed(ctx, args.UserID) {
					return rejectedToolResult("out_of_scope", "目标成员不在本次画像盘点范围内。"), nil
				}
				if _, err := mustUser(ctx, d.Store, args.UserID); err != nil {
					return rejectedToolResult("unknown_user", err.Error()), nil
				}
				if !u.IsSuperadmin {
					grants, err := d.Store.PermsOf(ctx, u.ID)
					if err != nil {
						return "", err
					}
					if !perm.CheckActive(grants, perm.ActWriteProfile, args.UserID) {
						return rejectedToolResult("permission_denied", "你没有对该用户的 write_profile 权限。"), nil
					}
				}
				changed, err := d.Store.ReplaceProfilesIfChanged(ctx, args.UserID, u.ID, args.Infos)
				if err != nil {
					return "", err
				}
				message := fmt.Sprintf("已保存 %d 条画像。", len(args.Infos))
				if !changed {
					message = "画像内容相同，未重复保存。"
				}
				return completedToolResult(ctx, message, map[string]any{
					"user_id": args.UserID, "author_id": u.ID, "operation": "replace",
					"saved_count": len(args.Infos), "changed": changed,
				}), nil
			}),
	}
}

func renderUser(u *store.User) string {
	var b strings.Builder
	fmt.Fprintf(&b, "员工ID: %d\n名字: %s\n状态: %s\n", u.ID, u.Name, renderUserStatus(u.Status))
	if u.IsSuperadmin {
		b.WriteString("身份: 超级管理员\n")
	} else if u.IsWorker {
		b.WriteString("身份: AI worker\n")
	}
	// 字段按名排序，输出稳定（利于模型缓存与人眼比对）。
	keys := make([]string, 0, len(u.Info))
	for k := range u.Info {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, "%s: %s\n", k, u.Info[k])
	}
	return b.String()
}

func renderUserStatus(status string) string {
	switch status {
	case store.UserActive:
		return "正常"
	case store.UserDisabled:
		return "已停用"
	default:
		return status
	}
}

type infoFieldLookup struct {
	exact map[string]string
	lower map[string]string
}

func newInfoFieldLookup(defined []string) infoFieldLookup {
	l := infoFieldLookup{
		exact: map[string]string{},
		lower: map[string]string{},
	}
	for _, f := range defined {
		name := strings.TrimSpace(f)
		if name == "" {
			continue
		}
		l.exact[name] = name
		l.lower[strings.ToLower(name)] = name
	}
	return l
}

func (l infoFieldLookup) canonical(name string) (string, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", false
	}
	if v, ok := l.exact[name]; ok {
		return v, true
	}
	if v, ok := l.lower[strings.ToLower(name)]; ok {
		return v, true
	}
	// Only suggest a default when the instance has no field of its own.
	canonical := defaultInfoFieldCanonical(name)
	if v, ok := l.lower[strings.ToLower(canonical)]; ok {
		return v, true
	}
	return canonical, false
}

func normalizeInfoFields(fields map[string]string, defined []string) (map[string]string, string) {
	if len(fields) == 0 {
		return nil, ""
	}
	lookup := newInfoFieldLookup(defined)
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := map[string]string{}
	for _, rawKey := range keys {
		field, _ := lookup.canonical(rawKey)
		if field == "" || strings.ContainsRune(field, 0) {
			return nil, "请提供有效的资料字段名。"
		}
		value := normalizeInfoValue(field, fields[rawKey], lookup)
		if value == "" && fields[rawKey] != "" {
			return nil, "字段内容不能只有空白。清除请传 JSON null 或空字符串。"
		}
		if prior, ok := out[field]; ok && prior != value {
			return nil, fmt.Sprintf("字段 %q 的多个别名提供了不同的值，请核对后再提交。", field)
		}
		out[field] = value
	}
	return out, ""
}

func infoFieldsSchema(description string) map[string]any {
	return map[string]any{
		"type":                 "object",
		"description":          description,
		"additionalProperties": map[string]any{"type": []string{"string", "null"}, "description": "字段值。清除请传 JSON null 或空字符串。其他字符串作为内容保存。"},
	}
}

func normalizeInfoFieldsPtr(fields map[string]*string, defined []string) (map[string]string, string) {
	plain := make(map[string]string, len(fields))
	for k, v := range fields {
		if v == nil {
			plain[k] = ""
			continue
		}
		plain[k] = *v
	}
	return normalizeInfoFields(plain, defined)
}

func normalizeInfoFieldsPtrForWrite(ctx context.Context, s *store.Store, fields map[string]*string) (map[string]string, string, error) {
	if len(fields) == 0 {
		return nil, "", nil
	}
	defined, err := s.ListInfoFields(ctx)
	if err != nil {
		return nil, "", err
	}
	out, msg := normalizeInfoFieldsPtr(fields, defined)
	return out, msg, nil
}

func updateProfile(ctx context.Context, s *store.Store, id int64, name string, raw map[string]*string) (string, error) {
	fields, msg, err := normalizeInfoFieldsPtrForWrite(ctx, s, raw)
	if err != nil || msg != "" {
		return msg, err
	}
	if err := s.UpdateProfile(ctx, id, strings.TrimSpace(name), fields); err != nil {
		return "", err
	}
	return "已更新。", nil
}

func defaultInfoFieldCanonical(name string) string {
	key := strings.ToLower(strings.TrimSpace(name))
	switch key {
	case "手机号", "电话", "phone", "mobile", "tel":
		return "手机"
	case "邮箱", "email", "mail":
		return "邮箱"
	case "岗位", "职务", "position", "title":
		return "职位"
	case "部门", "department", "dept", "组别", "小组", "group", "team":
		return "组别"
	case "昵称", "外号", "nick", "nickname":
		return "昵称"
	case "姓名", "真实姓名", "真名", "real_name":
		return "真实姓名"
	case "角色", "role":
		return "role"
	default:
		return strings.TrimSpace(name)
	}
}

func normalizeInfoValue(field, value string, lookup infoFieldLookup) string {
	value = strings.TrimSpace(value)
	if prefix, rest, ok := splitInfoFieldPrefix(value); ok {
		if canonical, _ := lookup.canonical(prefix); canonical == field && rest != "" {
			value = strings.TrimSpace(rest)
		}
	}
	return value
}

func splitInfoFieldPrefix(value string) (string, string, bool) {
	for _, sep := range []string{"：", ":"} {
		if i := strings.Index(value, sep); i > 0 {
			return strings.TrimSpace(value[:i]), strings.TrimSpace(value[i+len(sep):]), true
		}
	}
	return "", "", false
}

func renderProfiles(ps []store.Profile) string {
	if len(ps) == 0 {
		return "（空）"
	}
	var b strings.Builder
	for i, pr := range ps {
		fmt.Fprintf(&b, "%d. %s\n", i+1, pr.Content)
	}
	return b.String()
}
