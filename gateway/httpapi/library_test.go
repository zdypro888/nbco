package httpapi

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/zdypro888/nbco/store"
)

func TestWebFileLibrary(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	admin := newTeamClient(t, db, boss)
	user := newTeamClient(t, db, member)
	ctx := t.Context()
	type page struct {
		Files []fileJSON `json:"files"`
		Next  int64      `json:"next_before"`
	}
	read := func(c teamClient, query string) page {
		t.Helper()
		raw := c.request("GET", "/api/files?"+query, "", "", 200)
		var p page
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	create := func(owner int64, name string) int64 {
		t.Helper()
		f, err := db.CreateFile(ctx, &store.File{
			CreatedBy: &owner, Source: store.FileSourceTaskDelivery, OriginalName: name,
			MIMEType: "text/plain", SizeBytes: 1, StoragePath: "private/" + name, SHA256: strings.Repeat("a", 64),
		})
		if err != nil {
			t.Fatal(err)
		}
		return f.ID
	}
	old := create(member.ID, "进度_100%Done.txt")
	if _, err := db.Pool().Exec(ctx, `UPDATE files SET created_at=now()-interval '135 days' WHERE id=$1`, old); err != nil {
		t.Fatal(err)
	}
	create(boss.ID, "进度_100%Done.txt")
	create(member.ID, "进度X100aDone.txt")
	for i := range 59 {
		create(member.ID, fmt.Sprintf("附件%d.txt", i))
	}
	if recent := read(user, "limit=60"); len(recent.Files) != 60 || recent.Next != 0 {
		t.Fatalf("recent page %d, cursor %d", len(recent.Files), recent.Next)
	}
	const scope = "scope=library&limit=60"
	first := read(user, scope)
	if len(first.Files) != 60 || first.Next != first.Files[59].ID {
		t.Fatalf("first page %d, cursor %d", len(first.Files), first.Next)
	}
	create(member.ID, fmt.Sprintf("新上传 #%d.txt", old))
	second := read(user, fmt.Sprintf("%s&before=%d", scope, first.Next))
	if len(second.Files) != 1 || second.Next != 0 || second.Files[0].ID != old || second.Files[0].Purpose != "task_delivery" {
		t.Fatalf("second page %+v", second)
	}
	for _, q := range []string{"_100%done", fmt.Sprintf("#%d", old)} {
		p := read(user, scope+"&q="+url.QueryEscape(q))
		if len(p.Files) != 1 || p.Files[0].ID != old {
			t.Fatalf("literal %q = %+v", q, p)
		}
	}
	if p := read(user, scope+"&since_hours=48&q=Done"); len(p.Files) != 1 || p.Files[0].ID == old {
		t.Fatalf("time filter %+v", p)
	}
	if p := read(admin, scope+"&q="+url.QueryEscape(fmt.Sprintf("#%d", old))); len(p.Files) != 0 {
		t.Fatalf("foreign upload in personal list %+v", p)
	}
	for _, invalid := range []string{"scope=everyone", "before=-1", "before=0", "q=%00", "q=%ff", "q=" + strings.Repeat("a", 201)} {
		user.request("GET", "/api/files?"+invalid, "", "", 400)
	}
}
