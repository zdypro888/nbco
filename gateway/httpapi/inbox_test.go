package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zdypro888/nbco/notify"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/tools"
)

func TestInboxWatchDeliveryAndRead(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	ctx := t.Context()
	admin, user := newTeamClient(t, db, boss), newTeamClient(t, db, member)
	path := "/api/inbox?count=1&known="
	user.request("GET", path+"-1", "", "", 400)
	user.request("GET", path+"bad", "", "", 400)
	if admin.inbox("?count=1&known=9").Unread != 0 {
		t.Fatal("wrong initial count")
	}

	start := func(known string) <-chan *httptest.ResponseRecorder {
		wait, cancel := context.WithTimeout(ctx, 3*time.Second)
		t.Cleanup(cancel)
		r := httptest.NewRequestWithContext(wait, "GET", path+known, nil)
		r.Header.Set("Authorization", "Bearer "+user.token)
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			w := httptest.NewRecorder()
			user.h.ServeHTTP(w, r)
			done <- w
		}()
		return done
	}
	check := func(done <-chan *httptest.ResponseRecorder, count int) {
		t.Helper()
		res := <-done
		var body struct {
			Unread int
			Watch  bool
		}
		if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &body) != nil || !body.Watch || body.Unread != count ||
			strings.Contains(res.Body.String(), "个人通知") {
			t.Fatal(res.Code, res.Body.String())
		}
	}
	// Cover both the write-before-subscribe and subscribe-before-write paths.
	tab1, tab2 := start("0"), start("0")
	msg := store.InboxDelivery{UserID: member.ID, Text: "个人通知"}
	ch, release := db.WatchInbox(member.ID)
	defer release()
	if _, ok, err := db.DeliverInbox(ctx, msg, "inbox-wake-1", "msg-1"); err != nil || !ok {
		t.Fatal(err)
	}
	select {
	case <-ch:
	default:
		t.Fatal("delivery committed without waking the user")
	}
	check(tab1, 1)
	check(tab2, 1)
	check(start("0"), 1)
	page := user.inbox("")
	ch, release = db.WatchInbox(member.ID)
	defer release()
	if _, ok, err := db.DeliverInbox(ctx, msg, "inbox-wake-1", "msg-1"); err != nil || ok {
		t.Fatal("duplicate", err)
	}
	ids := []int64{page.Messages[0].ID}
	if err := db.MarkInboxRead(ctx, boss.ID, ids); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ch:
		t.Fatal("spurious replay or foreign read signal")
	default:
	}
	tab1 = start("1")
	if err := db.MarkInboxRead(ctx, member.ID, ids); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ch:
	default:
		t.Fatal("read did not wake the user")
	}
	check(tab1, 0)
	stop := make(chan struct{})
	close(stop)
	user.h = (&Server{store: db, stopInboxWatch: stop}).Handler()
	user.request("GET", path+"0", "", "", 503)
}

func (c teamClient) inbox(query string) store.InboxPage {
	c.t.Helper()
	body := c.request("GET", "/api/inbox"+query, "", "", 200)
	var page store.InboxPage
	if err := json.Unmarshal([]byte(body), &page); err != nil {
		c.t.Fatal(err)
	}
	return page
}

func TestInboxDeliveryAndReadScope(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	ctx := t.Context()
	admin, user := newTeamClient(t, db, boss), newTeamClient(t, db, member)
	hub := notify.NewHubWithInbox(db, "")
	if !hub.Ready() {
		t.Fatal("standalone inbox unavailable")
	}
	server := &Server{store: db, fileStorePath: t.TempDir(), deps: tools.Deps{Store: db, Notifier: hub, TZ: time.UTC}}
	admin.h = server.Handler()
	user.h = admin.h
	p, err := db.CreateProject(ctx, "project", "", boss.ID)
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"title":"工作","description":"first","assignee_id":%d,"project_id":%d}`, member.ID, p.ID)
	result := admin.tool("assign_task", body, "provision")
	if result.Status != "succeeded" {
		t.Fatal(result)
	}
	admin.tool("assign_task", body, "provision")
	page := user.inbox("")
	if page.Unread != 1 || len(page.Messages) != 1 || page.Messages[0].TaskID != int64(result.Data["task_id"].(float64)) ||
		!strings.Contains(page.Messages[0].Text, "工作") || page.Messages[0].Read {
		t.Fatal(page)
	}
	if got := user.request("GET", "/api/me", "", "", 200); !strings.Contains(got, `"unread_notifications":1`) {
		t.Fatal(got)
	}
	if got := admin.inbox(""); got.Unread != 0 || len(got.Messages) != 0 {
		t.Fatalf("cross-account messages: %+v", got)
	}
	first := page.Messages[0].ID
	mark := fmt.Sprintf(`{"ids":[%d]}`, first)
	admin.request("POST", "/api/inbox/read", mark, "not-mine", 200)
	if user.inbox("?count=1").Unread != 1 {
		t.Fatal("another user marked a message")
	}
	user.request("GET", "/api/inbox?before=-1", "", "", 400)
	user.request("POST", "/api/inbox/read", `{"ids":[0]}`, "invalid", 400)
	user.request("POST", "/api/inbox/read", `{"ids":[]}`, "empty", 400)

	const count = 20
	for i := 0; i < count; i++ {
		if err := hub.Send(ctx, member.ID, fmt.Sprintf("notice %d", i)); err != nil {
			t.Fatal(err)
		}
	}
	user.request("POST", "/api/inbox/read", mark, "read", 200)
	user.request("POST", "/api/inbox/read", mark, "read", 200)
	page = user.inbox("")
	if page.Unread != count || len(page.Messages) != 20 || page.NextBefore == 0 || page.Messages[0].Text != "notice 19" {
		t.Fatal(page)
	}
	page = user.inbox(fmt.Sprintf("?before=%d", page.NextBefore))
	if len(page.Messages) != 1 || page.Messages[0].ID != first || !page.Messages[0].Read || page.NextBefore != 0 {
		t.Fatal(page)
	}
	if _, err := db.Pool().Exec(ctx, `UPDATE inbox_messages SET read_at=now()-interval '100 days' WHERE id=$1`, first); err != nil {
		t.Fatal(err)
	}
	for _, dry := range []bool{true, false} {
		const age = 90 * 24 * time.Hour
		r, err := db.MaintainRetainedOperationalData(ctx, time.Now(), age, age, age, age, age, dry)
		if err != nil || r.Details["read_inbox_messages"] != 1 {
			t.Fatal(r, err)
		}
	}
	page = user.inbox("")
	if page.NextBefore != 0 || page.Unread != count {
		t.Fatal(page)
	}

	fileID := admin.upload("private.txt", "only for recipient", "outgoing")
	if d, err := notify.SendFileOnce(ctx, db, hub, "posted", member.ID, fileID, "附件"); err != nil || !d.Delivered {
		t.Fatal(d, err)
	}
	message := user.inbox("").Messages[0]
	if message.FileName != "private.txt" {
		t.Fatal(message)
	}
	url := fmt.Sprintf("/api/inbox/%d/file", message.ID)
	if user.request("GET", url, "", "", 200) != "only for recipient" {
		t.Fatal("wrong body")
	}
	admin.request("GET", url, "", "", 404)
	user.request("GET", fmt.Sprintf("/api/files/%d", fileID), "", "", 403)
	user.request("GET", fmt.Sprintf("/api/inbox/%d/file", page.Messages[0].ID), "", "", 404)
}

func TestInboxReceiptAtomicityAndPrimaryChannel(t *testing.T) {
	db, boss, member := openAdminAPIFixture(t)
	ctx := t.Context()
	hub := notify.NewHubWithInbox(db, "telegram")
	if hub.Ready() {
		t.Fatal("missing configured primary considered ready")
	}
	if d, err := notify.SendOnce(ctx, db, hub, "unique", member.ID, "hello"); err == nil || d.Settled() {
		t.Fatal("unreachable user acknowledged", d, err)
	}
	user := newTeamClient(t, db, member)
	// A failed local insertion leaves the receipt unclaimed and safe to retry.
	if d, err := notify.SendFileOnce(ctx, db, hub, "missing", member.ID, 888888, "absent"); err == nil || d.Settled() {
		t.Fatal(d, err)
	}
	var rows int
	if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM notification_deliveries WHERE delivery_key IN ('unique','missing')`).Scan(&rows); err != nil || rows != 0 {
		t.Fatal(rows, err)
	}
	type outcome struct {
		d   notify.DeliveryResult
		err error
	}
	results := make(chan outcome, 10)
	for i := 0; i < 10; i++ {
		go func() {
			d, err := notify.SendOnce(ctx, db, hub, "unique", member.ID, "hello")
			results <- outcome{d, err}
		}()
	}
	originals := 0
	for i := 0; i < 10; i++ {
		o := <-results
		if o.err != nil || !o.d.Delivered {
			t.Fatal(o)
		}
		if !o.d.Replayed {
			originals++
		}
	}
	if originals != 1 || user.inbox("").Unread != 1 {
		t.Fatal(originals)
	}
	if _, err := notify.SendOnce(ctx, db, hub, "unique", member.ID, "changed"); !errors.Is(err, store.ErrConflict) {
		t.Fatal(err)
	}

	var external int
	hub.Set(notify.Func(func(context.Context, int64, string) error { external++; return errors.New("ambiguous delivery") }))
	if !hub.Ready() {
		t.Fatal("installed primary not ready")
	}
	if err := hub.Send(ctx, member.ID, "web only"); err != nil || external != 0 {
		t.Fatal(err, external)
	}
	if _, err := db.Pool().Exec(ctx, `INSERT INTO identities(user_id,provider,external_id,chat_ref) VALUES ($1,'telegram','42','42')`, member.ID); err != nil {
		t.Fatal(err)
	}
	if d, err := notify.SendOnce(ctx, db, hub, "unique", member.ID, "hello"); err != nil || !d.Replayed || !d.Delivered || external != 0 {
		t.Fatal(d, err)
	}
	if d, err := notify.SendOnce(ctx, db, hub, "external", member.ID, "only once"); err == nil || !d.Settled() || d.Delivered || external != 1 {
		t.Fatal(d, err)
	}
	if d, err := notify.SendOnce(ctx, db, hub, "external", member.ID, "only once"); err != nil || !d.Replayed || d.Delivered || external != 1 {
		t.Fatal(d, err)
	}
	if page := user.inbox(""); page.Unread != 2 {
		t.Fatal(page)
	}
	if _, err := db.Pool().Exec(ctx, `DELETE FROM identities WHERE user_id=$1 AND provider='telegram'`, member.ID); err != nil {
		t.Fatal(err)
	}
	if d, err := notify.SendOnce(ctx, db, hub, "external", member.ID, "only once"); err != nil || !d.Replayed || d.Delivered {
		t.Fatal(d, err)
	}
	if page := user.inbox(""); page.Unread != 2 {
		t.Fatal(page)
	}
	if err := hub.Send(ctx, boss.ID, "no token"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
}
