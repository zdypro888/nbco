package store

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestPrivateDeliveryOrderAndIdentity(t *testing.T) {
	ctx, s := t.Context(), openTestStore(t)
	if _, err := s.CreateUser(ctx, "member", false, Identity{Provider: "telegram", ExternalID: "12", ChatRef: "12"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	save := func(botID, chatID int64, when time.Time, id int64, blocked bool) {
		t.Helper()
		if err := s.ObserveTelegramPrivate(ctx, botID, chatID, when, id, blocked); err != nil {
			t.Fatal(err)
		}
	}
	check := func(count int, blocked bool) {
		t.Helper()
		var n int
		var got bool
		if err := s.pool.QueryRow(ctx, `SELECT count(*),coalesce(bool_or(blocked) FILTER (WHERE bot_id=31),false) FROM telegram_private_delivery`).Scan(&n, &got); err != nil || n != count || got != blocked {
			t.Fatalf("contact count=%d blocked=%v err=%v", n, got, err)
		}
	}
	save(31, 13, now, 11, true) // no such link
	save(31, -12, now, 11, true)
	save(0, 12, now, 11, true)
	check(0, false)
	save(31, 12, now, 11, true)
	save(31, 12, now, 10, false)
	save(31, 12, now, 11, false) // duplicate
	save(31, 12, now.Add(-time.Second), 99, false)
	check(1, true)
	save(31, 12, now, 12, false)
	save(31, 12, now.Add(500*time.Millisecond), 0, true) // response in same second
	check(1, false)
	save(31, 12, now.Add(time.Second), 0, true)
	save(32, 12, now.Add(time.Second), 1, false)
	check(2, true)
	save(31, 12, now.Add(time.Hour), 1, false)
	check(2, false)
}

func TestPrivateDeliveryUpgradeOnlySeedsCorroboratedBlocks(t *testing.T) {
	ctx, s := t.Context(), openTestStore(t)
	const blocked = "Forbidden: bot was blocked by the user"
	for i := 1; i <= 7; i++ {
		id := fmt.Sprint(i)
		if _, err := s.CreateUser(ctx, "member"+id, false, Identity{Provider: "telegram", ExternalID: id, ChatRef: id}); err != nil {
			t.Fatal(err)
		}
		member := func(updateID int, status string) {
			t.Helper()
			payload := fmt.Sprintf(`{"my_chat_member":{"date":1700000000,"chat":{"id":%d,"type":"private"},"from":{"id":%d},"new_chat_member":{"user":{"id":31,"is_bot":true},"status":%q}}}`, i, i, status)
			mustExec(t, s, `INSERT INTO telegram_inbound_updates(update_id,payload,payload_hash,status) VALUES($1,$2,'x','done')`, updateID, payload)
		}
		if i != 2 {
			member(i, "kicked")
		}
		if i == 3 {
			member(30, "member")
		}
		if i == 4 {
			mustExec(t, s, `INSERT INTO telegram_inbound_updates(update_id,payload,payload_hash,status) VALUES (40,'{"message":{"chat":{"id":4,"type":"private"},"from":{"id":4},"date":1700000001}}','x','done')`)
		}
		reason := blocked
		if i == 5 {
			reason = "Forbidden: missing permissions"
		}
		if i != 6 {
			mustExec(t, s, `INSERT INTO telegram_delivery_parts(delivery_key,part_index,part_count,chat_id,content_hash,status,last_error,updated_at)
               VALUES ($1,0,1,$2,'hash','failed',$3,now()-interval '5 minutes')`, id, i, reason)
		}
		if i == 7 {
			mustExec(t, s, `INSERT INTO telegram_delivery_parts(delivery_key,part_index,part_count,chat_id,content_hash,status)
               VALUES ('later',0,1,7,'hash','delivered')`)
		}
	}
	raw, err := migrationsFS.ReadFile("migrations/0109_telegram_private_delivery.sql")
	if err != nil {
		t.Fatal(err)
	}
	_, body, ok := strings.Cut(string(raw), "WITH membership AS")
	if !ok {
		t.Fatal("migration missing backfill")
	}
	mustExec(t, s, "WITH membership AS"+body)
	var count int
	var match bool
	if err := s.pool.QueryRow(ctx, `SELECT count(*),coalesce(bool_and(bot_id=31 AND chat_id=1 AND blocked),false) FROM telegram_private_delivery`).Scan(&count, &match); err != nil || count != 1 || !match {
		t.Fatalf("unexpected backfill: %d %v %v", count, match, err)
	}
}
