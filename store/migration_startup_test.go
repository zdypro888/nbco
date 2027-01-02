package store

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// A private schema tests first boot without altering the shared migration ledger.
func migrationSandbox(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("NBCO_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("NBCO_TEST_PG_DSN not set")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	schema := fmt.Sprintf("nbco_boot_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "DROP SCHEMA "+pgx.Identifier{schema}.Sanitize()+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	cfg.MaxConns = 6
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return &Store{pool: pool}
}

func TestMigrationStartupConcurrencyAndRecovery(t *testing.T) {
	s := migrationSandbox(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	pool := s.pool
	files := fstest.MapFS{
		"migrations/0001_boot.sql":  {Data: []byte("CREATE TABLE boots (id int PRIMARY KEY); SELECT pg_sleep(0.02); INSERT INTO boots VALUES (1)")},
		"migrations/0003_later.sql": {Data: []byte("INSERT INTO boots VALUES (3)")},
	}
	const replicas = 6
	start, results := make(chan struct{}), make(chan error, replicas)
	for range replicas {
		go func() { <-start; results <- s.applyMigrations(ctx, files) }()
	}
	close(start)
	for range replicas {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if t.Failed() {
		return
	}
	// A gap is applied despite the presence of a later version. A bad file
	// leaves neither its first statement nor its receipt after rollback.
	files["migrations/0002_gap.sql"] = &fstest.MapFile{Data: []byte("INSERT INTO boots VALUES (2); SELECT 1/0")}
	if err := s.applyMigrations(ctx, files); err == nil || !strings.Contains(err.Error(), "0002_gap.sql") {
		t.Fatalf("want migration failure, got %v", err)
	}
	files["migrations/0002_gap.sql"].Data = []byte("INSERT INTO boots VALUES (2)")
	for range 2 {
		if err := s.applyMigrations(ctx, files); err != nil {
			t.Fatal(err)
		}
	}
	var steps, versions int
	if err := pool.QueryRow(ctx, "SELECT (SELECT count(*) FROM boots), (SELECT count(*) FROM schema_migrations)").Scan(&steps, &versions); err != nil || steps != 3 || versions != 3 {
		t.Fatalf("applied=%d versions=%d err=%v", steps, versions, err)
	}
}

// BenchmarkMigrateCurrent measures the warm migration check alone. Connection
// establishment and applying any pending migrations happen before the timer.
func BenchmarkMigrateCurrent(b *testing.B) {
	dsn := os.Getenv("NBCO_TEST_PG_DSN")
	if dsn == "" {
		b.Skip("NBCO_TEST_PG_DSN not set")
	}
	s, err := Open(b.Context(), dsn)
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	for b.Loop() {
		if err := s.migrate(b.Context()); err != nil {
			b.Fatal(err)
		}
	}
}

func TestUpgradeFrom0100PreservesWork(t *testing.T) {
	s := migrationSandbox(t)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	files := fstest.MapFS{}
	advance := func(through string) {
		t.Helper()
		for _, file := range entries {
			path := "migrations/" + file.Name()
			if files[path] != nil || file.Name()[:4] > through {
				continue
			}
			contents, err := migrationsFS.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			files[path] = &fstest.MapFile{Data: contents}
		}
		if err := s.applyMigrations(ctx, files); err != nil {
			t.Fatal(err)
		}
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := s.Pool().Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	advance("0100")
	// The same submission was dismissed in #1. In #2 the team resubmitted
	// after dismissal, so only this decision must reopen on refresh.
	exec(`INSERT INTO users(name, is_superadmin) VALUES ('负责人',true),('成员',false);
	INSERT INTO projects(name, creator_id) VALUES ('已有项目',1);
	INSERT INTO tasks(project_id,assigner_id,assignee_id,title,status,revision,submitted_at)
		VALUES (1,1,2,'本次已关闭','done',3,now()-interval '3 hours'),
		       (1,1,2,'已重提','done',7,now()-interval '1 hour');
	INSERT INTO decision_items(owner_id,kind,title,ref_type,ref_id,status,updated_at)
		SELECT 1,'review',title,'task',id,'closed',now()-interval '2 hours' FROM tasks ORDER BY id;
	INSERT INTO files(original_name,sha256,storage_path,created_by) VALUES ('原稿.txt',repeat('a',64),'archive/draft',2);
	INSERT INTO chat_sessions(user_id,channel,engine) VALUES(2,'web:ihtml','eino');
	INSERT INTO chat_messages(session_id,role,content) VALUES (1,'user','已完成吗'),(1,'assistant','已提交验收');
	INSERT INTO conversation_turns(source_key_hash,user_id,session_id,channel,user_message_id,assistant_message_id,status)
		VALUES (repeat('b',64),2,1,'web:ihtml',1,2,'completed')`)
	advance("0102")
	exec(`INSERT INTO inbox_messages(user_id,body,file_id,task_id) VALUES(1,'旧通知',1,2)`)
	advance("0104")
	exec(`INSERT INTO task_progress(task_id,author_id,content) VALUES(2,1,'🔍 验收未通过：旧版备注')`)
	advance("0105")
	exec(`INSERT INTO tasks(project_id,assigner_id,assignee_id,title,status,revision)
		VALUES (1,1,2,'过往验收','accepted',5);
		INSERT INTO task_progress(task_id,author_id,content,review_outcome)
		VALUES(3,1,'✅ 验收通过。','accepted');
		INSERT INTO ai_usage(user_id,kind,input_tokens,output_tokens) VALUES (2,'worker_llm',15,6)`)
	advance("0110")
	const source = "def run(args): return 'legacy'"
	if _, err := s.Pool().Exec(ctx, `INSERT INTO script_tools
		(name,description,runtime,input_schema,source,created_by,enabled,last_test_ok,tested_source_hash)
		VALUES ('legacy_script','既有脚本','starlark','{"type":"object"}',$1,1,true,true,$2)`,
		source, ScriptToolSourceHash(source)); err != nil {
		t.Fatal(err)
	}
	advance("0113")
	// Old installations could void a receipt and submit the same file again.
	// Keep both audit trails and reserve the hash just once for the live entry.
	exec(`INSERT INTO expenses(owner_id,spent_on,details,source,file_id,receipt_hash,status,revision)
		SELECT 2, '2026-10-12', '{"date":"2026-10-12","currency":"CNY","total":40,"items":[{"name":"纸","amount":40}]}',
		       'receipt',1,repeat('a',64),status,rev FROM (VALUES ('void',2),('posted',1)) v(status,rev);
		INSERT INTO expense_events(expense_id,revision,actor_id,action,snapshot)
			SELECT id,revision,2,CASE WHEN status='void' THEN 'void' ELSE 'record' END,details FROM expenses`)
	advance("0121")
	exec(`INSERT INTO expense_policies(proposed_by,category,body,require_note,status,reviewed_by,reviewed_at)
   VALUES (1,'材料','补充用途',true,'active',1,now()),(1,'','核对名称',false,'draft',NULL,NULL);
   INSERT INTO day_reminders(user_id,kind,source_id,version,remind_at)
   VALUES (1,'task',2,7,now()+interval '1 hour')`)
	advance("0123")
	// A historical text report must stay closed. Its prose cannot establish
	// which source facts were actually reviewed on an individual member.
	exec(`INSERT INTO automation_runs(automation_key,occurrence_key,subject_id,status,outcome,result_text)
		VALUES ('profile_refresh_last_month','2026-12:b01',1,'done','succeeded','legacy report'),
		       ('profile_refresh_last_month','2026-12:summary',1,'done','no_change','legacy close')`)
	// A second startup and queue refresh must leave the same result.
	for range 2 {
		if err := s.migrate(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := s.BuildDecisionQueue(ctx, 1); err != nil {
			t.Fatal(err)
		}
	}
	// Reopen with the previous migration set and issue its unmodified
	// INSERT. A rollback of the executable must not need a schema downgrade.
	advance("0124")
	exec(`INSERT INTO ai_usage(user_id,session_id,kind,model,input_tokens,output_tokens,goal_id,conversation_turn_id)
		VALUES (2,1,'web','same-model',3,4,NULL,1)`)
	tag, err := s.Pool().Exec(ctx, `INSERT INTO ai_usage(user_id,session_id,kind,conversation_turn_id,route,phase,turn_attempt)
		VALUES (2,1,'web',1,'unknown','legacy',0),
			   (2,1,'web',1,'codex','main',1),
			   (2,1,'web',1,'api','repair',1),
			   (2,1,'web',1,'api','repair',1),
			   (2,1,'web',1,'codex','resume',2),
			   (2,1,'web',1,'codex','resume',3)
		ON CONFLICT DO NOTHING`)
	if err != nil || tag.RowsAffected() != 4 {
		t.Fatalf("usage uniqueness must distinguish phases and attempts: %v, %v", tag, err)
	}
	script, err := s.ScriptToolByName(ctx, "legacy_script")
	if err != nil || script.Personal || script.Version != 1 || !script.Enabled || !script.LastTestOK ||
		script.Source != source || script.TestedSourceHash != ScriptToolSourceHash(source) ||
		script.CandidateID != nil || len(script.Packages) != 0 || script.TestedRuntimeID != "" {
		t.Fatalf("legacy script test and activation changed: %+v err=%v", script, err)
	}
	var preserved bool
	if err := s.Pool().QueryRow(ctx, `SELECT
		(SELECT count(*) FROM expense_proofs)=2
		AND (SELECT count(*) FROM expense_proofs p JOIN expenses e ON e.id=p.expense_id
		     WHERE p.file_id=e.file_id AND p.receipt_hash=e.receipt_hash AND p.active=(e.status='posted'))=2
		AND (SELECT count(*) FROM expense_events WHERE note='' AND snapshot->>'total'='40')=2
		AND (SELECT count(*) FROM task_flow_spans WHERE ended_at IS NULL)=3
		AND (SELECT count(*) FROM task_flow_spans p JOIN tasks t ON p.task_id=t.id
		     WHERE NOT p.partial AND p.started_at=t.submitted_at AND p.status='done')=2
		AND EXISTS (SELECT 1 FROM task_flow_spans WHERE task_id=3 AND partial)
		AND NOT EXISTS (SELECT 1 FROM automation_item_reviews)
		AND (SELECT count(*) FROM automation_runs WHERE automation_key='profile_refresh_last_month'
		     AND status='done' AND result_text IN ('legacy report','legacy close'))=2
		AND NOT EXISTS (SELECT 1 FROM day_entries)
  AND EXISTS (SELECT 1 FROM day_reminders WHERE user_id=1 AND kind='task' AND source_id=2 AND version=7)
  AND (SELECT count(*) FROM expense_policies WHERE settings IS NULL AND scope_key IS NULL)=2
  AND NOT EXISTS (SELECT 1 FROM connection_access)
		AND NOT EXISTS (SELECT 1 FROM script_shares)
		AND (SELECT count(*) FROM conversation_eval_cases WHERE assertions->>'fixture' IN ('expense','commitment')
		     AND NOT enabled AND reviewed_by IS NULL)=2`).Scan(&preserved); err != nil || !preserved {
		t.Fatalf("legacy receipts, waiting history or opt-in defaults changed on upgrade: %v", err)
	}
	month := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	report, err := s.ExpenseReport(ctx, 2, false, month)
	if err != nil || len(report.Totals) != 1 || report.Totals[0].Posted != 4000 || report.Posted != 1 || len(report.Policies) != 1 || !report.Policies[0].RequireNote || report.Policies[0].Settings != nil {
		t.Fatalf("upgraded expense totals %+v, err %v", report, err)
	}
	var decisions string
	var retained bool
	if err := s.Pool().QueryRow(ctx, `SELECT
		EXISTS (SELECT 1 FROM ai_usage WHERE user_id=2 AND input_tokens=15 AND output_tokens=6
			AND worker_attempt_id IS NULL AND route='unknown' AND phase='legacy' AND reason='' AND turn_attempt=0)
		AND EXISTS (SELECT 1 FROM task_progress WHERE task_id=3 AND review_outcome='accepted')
		AND NOT EXISTS (SELECT 1 FROM worker_practices)
		AND NOT EXISTS (SELECT 1 FROM worker_practice_trials)`).Scan(&retained); err != nil || !retained {
		t.Fatalf("historical usage and reviews must survive without invented practice assignments: %v", err)
	}
	latest, feedback, err := s.LatestTaskUpdates(ctx, []int64{1, 2})
	if err != nil || len(feedback) != 0 || latest[2].Content != "🔍 验收未通过：旧版备注" {
		t.Fatalf("legacy progress changed: %v, %v, %v", latest, feedback, err)
	}
	if err := s.Pool().QueryRow(ctx, `SELECT string_agg(concat(id,':',ref_id,':',status,':',review_revision),',' ORDER BY id)
	FROM decision_items WHERE kind='review'`).Scan(&decisions); err != nil || decisions != "1:1:closed:3,2:2:open:7" {
		t.Fatalf("review results %q, err %v", decisions, err)
	}
	inbox, err := s.InboxPage(ctx, 1, 0)
	if err != nil || inbox.Unread != 1 || len(inbox.Messages) != 1 || inbox.Messages[0].FileName != "原稿.txt" || inbox.Messages[0].Superseded || inbox.Messages[0].EventAt != nil {
		t.Fatalf("legacy inbox %+v, err %v", inbox, err)
	}
	h, err := s.ConversationHistoryPage(ctx, 2, "web:ihtml", 0)
	if err != nil || h.SessionID != 1 || len(h.Items) != 1 || h.Items[0].Answer != "已提交验收" {
		t.Fatalf("legacy chat %+v, err %v", h, err)
	}
}
