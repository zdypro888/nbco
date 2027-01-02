package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/zdypro888/nbco/evalspec"
)

type WorkerCapability struct {
	WorkerID     int64
	Engine       string
	CLIName      string
	CLIVersion   string
	OS           string
	Arch         string
	Hostname     string
	Workdir      string
	Capabilities []string
	Metadata     json.RawMessage
	UpdatedAt    time.Time
}

type WorkerCapabilityInput struct {
	WorkerID     int64
	Engine       string
	CLIName      string
	CLIVersion   string
	OS           string
	Arch         string
	Hostname     string
	Workdir      string
	Capabilities []string
	Metadata     json.RawMessage
}

const workerCapabilityCols = `worker_id, engine, cli_name, cli_version, os, arch, hostname, workdir, capabilities, metadata, updated_at`

func scanWorkerCapability(row interface{ Scan(...any) error }) (*WorkerCapability, error) {
	var c WorkerCapability
	if err := row.Scan(&c.WorkerID, &c.Engine, &c.CLIName, &c.CLIVersion, &c.OS, &c.Arch, &c.Hostname, &c.Workdir, &c.Capabilities, &c.Metadata, &c.UpdatedAt); err != nil {
		return nil, wrapErr(err)
	}
	return &c, nil
}

func (s *Store) UpsertWorkerCapability(ctx context.Context, in WorkerCapabilityInput) (*WorkerCapability, error) {
	// An older client may omit its platform. The hub's own OS and CPU
	// cannot describe a remote worker and would mislead dispatch.
	if len(in.Metadata) == 0 {
		in.Metadata = json.RawMessage(`{}`)
	}
	in.Capabilities = normalizeStringList(in.Capabilities)
	return scanWorkerCapability(s.pool.QueryRow(ctx,
		`INSERT INTO worker_capabilities
		   (worker_id, engine, cli_name, cli_version, os, arch, hostname, workdir, capabilities, metadata)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
		 ON CONFLICT (worker_id) DO UPDATE SET
		   engine = EXCLUDED.engine,
		   cli_name = EXCLUDED.cli_name,
		   cli_version = EXCLUDED.cli_version,
		   os = EXCLUDED.os,
		   arch = EXCLUDED.arch,
		   hostname = EXCLUDED.hostname,
		   workdir = EXCLUDED.workdir,
		   capabilities = EXCLUDED.capabilities,
		   metadata = EXCLUDED.metadata,
		   updated_at = now()
		 RETURNING `+workerCapabilityCols,
		in.WorkerID, in.Engine, in.CLIName, in.CLIVersion, in.OS, in.Arch, in.Hostname, in.Workdir, in.Capabilities, in.Metadata))
}

func (s *Store) WorkerCapabilityByID(ctx context.Context, workerID int64) (*WorkerCapability, error) {
	return scanWorkerCapability(s.pool.QueryRow(ctx,
		`SELECT `+workerCapabilityCols+` FROM worker_capabilities WHERE worker_id = $1`, workerID))
}

func (s *Store) WorkerCapabilities(ctx context.Context, workerIDs []int64) (map[int64]*WorkerCapability, error) {
	out := map[int64]*WorkerCapability{}
	if len(workerIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT `+workerCapabilityCols+` FROM worker_capabilities WHERE worker_id = ANY($1)`, workerIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		c, err := scanWorkerCapability(rows)
		if err != nil {
			return nil, err
		}
		out[c.WorkerID] = c
	}
	return out, rows.Err()
}

type KnowledgeVersion struct {
	ID          int64
	KnowledgeID int64
	Version     int
	Title       string
	Content     string
	Tags        []string
	Kind        string
	Pinned      bool
	Active      bool
	ChangedBy   *int64
	ChangeNote  string
	CreatedAt   time.Time
}

const knowledgeVersionCols = `id, knowledge_id, version, title, content, tags, kind, pinned, active, changed_by, change_note, created_at`

func scanKnowledgeVersion(row interface{ Scan(...any) error }) (*KnowledgeVersion, error) {
	var v KnowledgeVersion
	if err := row.Scan(&v.ID, &v.KnowledgeID, &v.Version, &v.Title, &v.Content, &v.Tags, &v.Kind, &v.Pinned, &v.Active, &v.ChangedBy, &v.ChangeNote, &v.CreatedAt); err != nil {
		return nil, wrapErr(err)
	}
	return &v, nil
}

func snapshotKnowledgeRow(ctx context.Context, q pgx.Tx, id int64, changedBy *int64, note string) error {
	k, err := scanKnowledge(q.QueryRow(ctx, `SELECT `+knowledgeCols+` FROM knowledge WHERE id = $1 FOR UPDATE`, id))
	if err != nil {
		return err
	}
	var next int
	if err := q.QueryRow(ctx,
		`SELECT COALESCE(MAX(version), 0) + 1 FROM knowledge_versions WHERE knowledge_id = $1`, id).Scan(&next); err != nil {
		return err
	}
	_, err = q.Exec(ctx,
		`INSERT INTO knowledge_versions (knowledge_id, version, title, content, tags, kind, pinned, active, changed_by, change_note)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
		 ON CONFLICT (knowledge_id, version) DO NOTHING`,
		id, next, k.Title, k.Content, k.Tags, k.Kind, k.Pinned, k.Active, changedBy, note)
	return err
}

func (s *Store) KnowledgeVersions(ctx context.Context, knowledgeID int64, limit int) ([]*KnowledgeVersion, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.pool.Query(ctx,
		`SELECT `+knowledgeVersionCols+` FROM knowledge_versions WHERE knowledge_id = $1 ORDER BY version DESC LIMIT $2`,
		knowledgeID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*KnowledgeVersion
	for rows.Next() {
		v, err := scanKnowledgeVersion(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Store) RollbackKnowledge(ctx context.Context, knowledgeID int64, version int, changedBy int64) (*Knowledge, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	v, err := scanKnowledgeVersion(tx.QueryRow(ctx,
		`SELECT `+knowledgeVersionCols+` FROM knowledge_versions WHERE knowledge_id = $1 AND version = $2`,
		knowledgeID, version))
	if err != nil {
		return nil, err
	}
	by := changedBy
	if err := snapshotKnowledgeRow(ctx, tx, knowledgeID, &by, fmt.Sprintf("rollback to version %d", version)); err != nil {
		return nil, err
	}
	k, err := scanKnowledge(tx.QueryRow(ctx,
		`UPDATE knowledge
		    SET title = $2, content = $3, tags = $4, kind = $5,
		        pinned = $6, active = $7, embedding = NULL, embed_model = '', updated_at = now()
		  WHERE id = $1
		  RETURNING `+knowledgeCols,
		knowledgeID, v.Title, v.Content, v.Tags, v.Kind, v.Pinned, v.Active))
	if err != nil {
		return nil, err
	}
	return k, tx.Commit(ctx)
}

type MaterialEntity struct {
	ID                int64
	FileID            *int64
	EntityType        string
	Name              string
	Content           string
	Evidence          json.RawMessage
	Confidence        float32
	SourceCandidateID *int64
	SourceType        string
	SourceRef         string
	SourceItemKey     string
	CreatedBy         *int64
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

const materialEntityCols = `id, file_id, entity_type, name, content, evidence, confidence, source_candidate_id, source_type, source_ref, source_item_key, created_by, created_at, updated_at`

func scanMaterialEntity(row interface{ Scan(...any) error }) (*MaterialEntity, error) {
	var e MaterialEntity
	if err := row.Scan(&e.ID, &e.FileID, &e.EntityType, &e.Name, &e.Content, &e.Evidence, &e.Confidence,
		&e.SourceCandidateID, &e.SourceType, &e.SourceRef, &e.SourceItemKey,
		&e.CreatedBy, &e.CreatedAt, &e.UpdatedAt); err != nil {
		return nil, wrapErr(err)
	}
	return &e, nil
}

func (s *Store) CreateMaterialEntity(ctx context.Context, e MaterialEntity) (*MaterialEntity, error) {
	entity, _, err := s.UpsertMaterialEntity(ctx, e)
	return entity, err
}

// UpsertMaterialEntity makes a derived result replay-safe when its source
// identity is present. Canonical/manual entities omit that identity and retain
// ordinary insert semantics.
func (s *Store) UpsertMaterialEntity(ctx context.Context, e MaterialEntity) (*MaterialEntity, bool, error) {
	if len(e.Evidence) == 0 {
		e.Evidence = json.RawMessage(`{}`)
	}
	e.SourceType = strings.TrimSpace(e.SourceType)
	e.SourceRef = strings.TrimSpace(e.SourceRef)
	e.SourceItemKey = strings.TrimSpace(e.SourceItemKey)
	identified := e.SourceType != "" || e.SourceRef != "" || e.SourceItemKey != ""
	if identified && (e.SourceType == "" || e.SourceRef == "" || e.SourceItemKey == "") {
		return nil, false, ErrConflict
	}
	entity, err := scanMaterialEntity(s.pool.QueryRow(ctx,
		`INSERT INTO material_entities
		   (file_id, entity_type, name, content, evidence, confidence, source_candidate_id,
		    source_type, source_ref, source_item_key, created_by)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		 ON CONFLICT DO NOTHING
		 RETURNING `+materialEntityCols,
		e.FileID, e.EntityType, e.Name, e.Content, e.Evidence, e.Confidence, e.SourceCandidateID,
		e.SourceType, e.SourceRef, e.SourceItemKey, e.CreatedBy))
	if err == nil {
		return entity, true, nil
	}
	if !identified || !errors.Is(err, ErrNotFound) {
		return nil, false, err
	}
	entity, err = scanMaterialEntity(s.pool.QueryRow(ctx,
		`SELECT `+materialEntityCols+` FROM material_entities
		  WHERE source_type=$1 AND source_ref=$2 AND source_item_key=$3`,
		e.SourceType, e.SourceRef, e.SourceItemKey))
	return entity, false, err
}

func (s *Store) ListMaterialEntities(ctx context.Context, entityType string, limit int) ([]*MaterialEntity, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	sql := `SELECT ` + materialEntityCols + ` FROM material_entities WHERE TRUE`
	args := []any{}
	if strings.TrimSpace(entityType) != "" {
		args = append(args, strings.TrimSpace(entityType))
		sql += ` AND entity_type = $1`
	}
	args = append(args, limit)
	sql += ` ORDER BY id DESC LIMIT $` + fmt.Sprint(len(args))
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*MaterialEntity
	for rows.Next() {
		e, err := scanMaterialEntity(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

type DecisionItem struct {
	ID        int64
	OwnerID   int64
	Kind      string
	Title     string
	Detail    string
	RefType   string
	RefID     *int64
	Priority  string
	Status    string
	CreatedAt time.Time
	UpdatedAt time.Time
}

const decisionItemCols = `id, owner_id, kind, title, detail, ref_type, ref_id, priority, status, created_at, updated_at`

func scanDecisionItem(row interface{ Scan(...any) error }) (*DecisionItem, error) {
	var d DecisionItem
	if err := row.Scan(&d.ID, &d.OwnerID, &d.Kind, &d.Title, &d.Detail, &d.RefType, &d.RefID, &d.Priority, &d.Status, &d.CreatedAt, &d.UpdatedAt); err != nil {
		return nil, wrapErr(err)
	}
	return &d, nil
}

// UpsertDecisionItem 插入或刷新决策项。冲突键 (owner_id, kind, ref_type, ref_id)：
// 已 closed 的项不会被重开（status 仅在仍是 open 时保持 open）。
// 注意：ref_id 为 NULL 时唯一约束不生效（Postgres NULL≠NULL），会插重复行——
// 所有调用方目前都传非 nil ref_id；新增调用方若无需 ref，应自行保证幂等或改用非空哨兵值。
func (s *Store) UpsertDecisionItem(ctx context.Context, d DecisionItem) (*DecisionItem, error) {
	if d.Priority == "" {
		d.Priority = "normal"
	}
	if d.Status == "" {
		d.Status = "open"
	}
	return scanDecisionItem(s.pool.QueryRow(ctx,
		`INSERT INTO decision_items (owner_id, kind, title, detail, ref_type, ref_id, priority, status)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
		 ON CONFLICT (owner_id, kind, ref_type, ref_id) DO UPDATE SET
		   title = EXCLUDED.title,
		   detail = EXCLUDED.detail,
		   priority = EXCLUDED.priority,
		   status = CASE WHEN decision_items.status = 'open' THEN 'open' ELSE decision_items.status END,
		   updated_at = now()
		 RETURNING `+decisionItemCols,
		d.OwnerID, d.Kind, d.Title, d.Detail, d.RefType, d.RefID, d.Priority, d.Status))
}

// Evaluate task decisions against the queue owner's current role, including
// when an administrator reads multiple owners in a single query.
var liveDecisionSQL = `(d.status <> 'open' OR d.ref_type <> 'task' OR EXISTS (
  SELECT 1 FROM tasks t JOIN users u ON u.id=t.assignee_id
  WHERE t.id=d.ref_id AND CASE d.kind
    WHEN 'review' THEN ` + strings.ReplaceAll(taskAwaitingReviewSQL, "$1", "d.owner_id") + `
    WHEN 'overdue_task' THEN t.assigner_id=d.owner_id AND t.status IN ('pending','in_progress','awaiting_input') AND t.deadline < now()
    WHEN 'orphaned_task' THEN t.assigner_id=d.owner_id AND t.status IN ('pending','in_progress','awaiting_input') AND u.status <> 'active'
    ELSE TRUE END))`

func (s *Store) ListDecisionItems(ctx context.Context, ownerID int64, status string, limit int) ([]*DecisionItem, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	if status == "" {
		status = "open"
	}
	rows, err := s.pool.Query(ctx,
		`SELECT `+decisionItemCols+` FROM decision_items d
          WHERE d.owner_id = $1 AND d.status = $2 AND `+liveDecisionSQL+`
		  ORDER BY (priority = 'high') DESC, id DESC LIMIT $3`, ownerID, status, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*DecisionItem
	for rows.Next() {
		d, err := scanDecisionItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Also close obsolete review requests after a reviewer is removed. Other
// kinds have no revision and retain their existing dismissal semantics.
func closeStaleTaskDecisionsTx(ctx context.Context, tx pgx.Tx, ownerID int64) error {
	_, err := tx.Exec(ctx,
		`UPDATE decision_items d
		    SET status = 'closed', updated_at = now()
		  WHERE d.owner_id = $1 AND d.status = 'open' AND d.ref_type = 'task'
		    AND NOT EXISTS (SELECT 1 FROM tasks t WHERE t.id = d.ref_id
		        AND (d.kind <> 'review' OR (`+taskAwaitingReviewSQL+`)))`, ownerID)
	if err != nil {
		return wrapErr(err)
	}
	return nil
}

// BuildDecisionQueue reconciles just this owner's work. A refresh that finds
// no changes leaves updated_at and manually dismissed items untouched.
func (s *Store) BuildDecisionQueue(ctx context.Context, ownerID int64) (int, error) {
	var changed int
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Lock in ID order before writing decisions. A concurrent acceptance
		// either wins first, or closes every review copy in its transaction.
		tag, err := tx.Exec(ctx, `
			INSERT INTO decision_items (owner_id, kind, title, detail, ref_type, ref_id, priority, review_revision)
			SELECT $1, item.kind, item.prefix || t.title, item.detail, 'task', t.id, 'high',
			       CASE WHEN item.kind = 'review' THEN t.revision END
			FROM tasks t JOIN users u ON u.id = t.assignee_id
			CROSS JOIN (VALUES
			  ('review', '验收任务：', '任务已提交待验收，需要通过或打回。'),
			  ('overdue_task', '处理过期任务：', '任务已过截止时间，建议调整期限、改派或要求汇报。'),
			  ('orphaned_task', '改派孤儿任务：', '执行人已停用，任务无人接手。建议改派给可执行的成员。')
			) item(kind,prefix,detail)
			WHERE (item.kind='review' AND `+taskAwaitingReviewSQL+`)
			   OR (t.assigner_id=$1 AND t.status IN ('pending','in_progress','awaiting_input')
			       AND ((item.kind='overdue_task' AND t.deadline < now())
			         OR (item.kind='orphaned_task' AND u.status <> 'active')))
			ORDER BY t.id, item.kind FOR SHARE OF t
			ON CONFLICT (owner_id,kind,ref_type,ref_id) DO UPDATE SET
			  title=excluded.title, detail=excluded.detail, priority=excluded.priority,
			  status=CASE WHEN excluded.kind='review' AND decision_items.review_revision IS DISTINCT FROM excluded.review_revision
			              THEN 'open' ELSE decision_items.status END,
			  review_revision=excluded.review_revision, updated_at=now()
			WHERE (decision_items.title,decision_items.detail,decision_items.priority,decision_items.review_revision)
			   IS DISTINCT FROM (excluded.title,excluded.detail,excluded.priority,excluded.review_revision)`, ownerID)
		if err != nil {
			return err
		}
		changed = int(tag.RowsAffected())
		return closeStaleTaskDecisionsTx(ctx, tx, ownerID)
	})
	if err != nil {
		return 0, err
	}
	return changed, nil
}

// OrphanedTasks 查「执行人已停用」的开放任务（pending/in_progress）——吊销/宕机的 worker
// 名下无人接手的任务。按 assigner 聚合返回，供调度/决策队列提醒分配者改派。
func (s *Store) OrphanedTasks(ctx context.Context) ([]*Task, error) {
	return s.queryTasks(ctx,
		`SELECT `+taskColsWithAlias("t")+` FROM tasks t
		 JOIN users u ON u.id = t.assignee_id
		 WHERE t.status IN ('pending', 'in_progress', 'awaiting_input') AND u.status <> 'active'
		 ORDER BY t.id`)
}

// CloseDecisionItem 关闭决策项（status='closed'）。改派/验收完成后用，避免已处理项留在队列。
func (s *Store) CloseDecisionItem(ctx context.Context, id, ownerID int64) error {
	return s.execOne(ctx,
		`UPDATE decision_items SET status = 'closed', updated_at = now()
		 WHERE id = $1 AND owner_id = $2 AND status = 'open'`, id, ownerID)
}

// CloseDecisionsByRef 关闭某 owner 名下指向指定 ref 的全部 open 决策项。
// 改派成功后用（ref_type='task', ref_id=任务ID）——把 orphaned_task/overdue_task 等
// 同指该任务的项一并关掉。返回关闭行数。
func (s *Store) CloseDecisionsByRef(ctx context.Context, ownerID int64, refType string, refID int64) (int64, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE decision_items SET status = 'closed', updated_at = now()
		 WHERE owner_id = $1 AND ref_type = $2 AND ref_id = $3 AND status = 'open'`,
		ownerID, refType, refID)
	if err != nil {
		return 0, wrapErr(err)
	}
	return tag.RowsAffected(), nil
}

// CloseDecisionsByKindRef 只关指定 kind 的决策项（改派用：只关 orphaned_task，保留仍有效的 overdue_task）。
func (s *Store) CloseDecisionsByKindRef(ctx context.Context, ownerID int64, kind, refType string, refID int64) (int64, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE decision_items SET status = 'closed', updated_at = now()
		 WHERE owner_id = $1 AND kind = $2 AND ref_type = $3 AND ref_id = $4 AND status = 'open'`,
		ownerID, kind, refType, refID)
	if err != nil {
		return 0, wrapErr(err)
	}
	return tag.RowsAffected(), nil
}

type OrgGroup struct {
	ID          int64
	Name        string
	Description string
	ManagerID   *int64
	CreatedBy   *int64
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

const orgGroupCols = `id, name, description, manager_id, created_by, created_at, updated_at`

func scanOrgGroup(row interface{ Scan(...any) error }) (*OrgGroup, error) {
	var g OrgGroup
	if err := row.Scan(&g.ID, &g.Name, &g.Description, &g.ManagerID, &g.CreatedBy, &g.CreatedAt, &g.UpdatedAt); err != nil {
		return nil, wrapErr(err)
	}
	return &g, nil
}

func (s *Store) CreateOrgGroup(ctx context.Context, name, desc string, managerID, createdBy *int64) (*OrgGroup, error) {
	return scanOrgGroup(s.pool.QueryRow(ctx,
		`INSERT INTO org_groups (name, description, manager_id, created_by)
		 VALUES ($1,$2,$3,$4) RETURNING `+orgGroupCols, name, desc, managerID, createdBy))
}

func (s *Store) ListOrgGroups(ctx context.Context, limit int) ([]*OrgGroup, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `SELECT `+orgGroupCols+` FROM org_groups ORDER BY id LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*OrgGroup
	for rows.Next() {
		g, err := scanOrgGroup(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *Store) AddOrgGroupMember(ctx context.Context, groupID, userID int64, role string) error {
	if role == "" {
		role = "member"
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx,
		`INSERT INTO org_group_members (group_id, user_id, role) VALUES ($1,$2,$3)
		 ON CONFLICT (group_id, user_id) DO UPDATE SET role = EXCLUDED.role`,
		groupID, userID, role); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE org_groups SET updated_at = now() WHERE id = $1`, groupID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) BindTelegramGroupProject(ctx context.Context, chatID, projectID, boundBy int64, note string) error {
	_, err := s.pool.Exec(ctx,
		`INSERT INTO telegram_group_projects (chat_id, project_id, bound_by, note)
		 VALUES ($1,$2,$3,$4)
		 ON CONFLICT (chat_id) DO UPDATE SET project_id = EXCLUDED.project_id, bound_by = EXCLUDED.bound_by, note = EXCLUDED.note, updated_at = now()`,
		chatID, projectID, boundBy, note)
	return err
}

func (s *Store) TelegramGroupProject(ctx context.Context, chatID int64) (*Project, error) {
	var projectID int64
	if err := s.pool.QueryRow(ctx, `SELECT project_id FROM telegram_group_projects WHERE chat_id = $1 AND project_id IS NOT NULL`, chatID).Scan(&projectID); err != nil {
		return nil, wrapErr(err)
	}
	return s.ProjectByID(ctx, projectID)
}

type ConversationEvalCase struct {
	ID         int64           `json:"id"`
	Name       string          `json:"name"`
	Channel    string          `json:"channel"`
	UserInput  string          `json:"user_input"`
	Assertions json.RawMessage `json:"assertions"`
	Enabled    bool            `json:"enabled"`
	CreatedBy  *int64          `json:"created_by,omitempty"`
	CreatedAt  time.Time       `json:"created_at"`
	UpdatedAt  time.Time       `json:"updated_at"`
}

const conversationEvalCaseCols = `id, name, channel, user_input, assertions, enabled, created_by, created_at, updated_at`

func scanConversationEvalCase(row interface{ Scan(...any) error }) (*ConversationEvalCase, error) {
	var c ConversationEvalCase
	if err := row.Scan(&c.ID, &c.Name, &c.Channel, &c.UserInput, &c.Assertions, &c.Enabled, &c.CreatedBy, &c.CreatedAt, &c.UpdatedAt); err != nil {
		return nil, wrapErr(err)
	}
	return &c, nil
}

func (s *Store) CreateConversationEvalCase(ctx context.Context, c ConversationEvalCase) (*ConversationEvalCase, error) {
	if c.Channel == "" {
		c.Channel = "telegram"
	}
	if len(c.Assertions) == 0 {
		c.Assertions = json.RawMessage(`{}`)
	}
	c.Name, c.UserInput, c.Channel = strings.TrimSpace(c.Name), strings.TrimSpace(c.UserInput), strings.TrimSpace(c.Channel)
	if c.Name == "" || !evalspec.Synthetic(c.Name, 100) {
		return nil, errors.New("请输入 100 字内的脱敏案例名称")
	}
	if _, _, err := evalspec.Parse(c.Channel, c.UserInput, c.Assertions); err != nil {
		return nil, err
	}
	return scanConversationEvalCase(s.pool.QueryRow(ctx,
		`INSERT INTO conversation_eval_cases (name, channel, user_input, assertions, enabled, created_by)
		 VALUES ($1,$2,$3,$4,$5,$6)
		 RETURNING `+conversationEvalCaseCols,
		c.Name, c.Channel, c.UserInput, c.Assertions, c.Enabled, c.CreatedBy))
}

func (s *Store) ListConversationEvalCases(ctx context.Context, enabledOnly bool, limit int) ([]*ConversationEvalCase, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	sql := `SELECT ` + conversationEvalCaseCols + ` FROM conversation_eval_cases`
	args := []any{}
	if enabledOnly {
		sql += ` WHERE enabled`
	}
	args = append(args, limit)
	sql += ` ORDER BY id DESC LIMIT $` + fmt.Sprint(len(args))
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*ConversationEvalCase
	for rows.Next() {
		c, err := scanConversationEvalCase(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) ConversationEvalCaseByID(ctx context.Context, id int64) (*ConversationEvalCase, error) {
	return scanConversationEvalCase(s.pool.QueryRow(ctx,
		`SELECT `+conversationEvalCaseCols+` FROM conversation_eval_cases WHERE id = $1`, id))
}

type ConversationEvalRun struct {
	ID        int64           `json:"id"`
	CaseID    *int64          `json:"case_id,omitempty"`
	CaseName  string          `json:"case_name,omitempty"`
	Status    string          `json:"status"`
	Output    string          `json:"output"`
	Details   json.RawMessage `json:"details"`
	RanBy     *int64          `json:"ran_by,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
}

const conversationEvalRunCols = `r.id, r.case_id, COALESCE(c.name,''), r.status, r.output, r.details, r.ran_by, r.created_at`

func scanConversationEvalRun(row interface{ Scan(...any) error }) (*ConversationEvalRun, error) {
	var run ConversationEvalRun
	if err := row.Scan(&run.ID, &run.CaseID, &run.CaseName, &run.Status, &run.Output,
		&run.Details, &run.RanBy, &run.CreatedAt); err != nil {
		return nil, wrapErr(err)
	}
	return &run, nil
}

func (s *Store) CreateConversationEvalRun(ctx context.Context, run ConversationEvalRun) (*ConversationEvalRun, error) {
	status := strings.TrimSpace(run.Status)
	if status == "" {
		status = "error"
	}
	if len(run.Details) == 0 || !json.Valid(run.Details) {
		run.Details = json.RawMessage(`{}`)
	}
	return scanConversationEvalRun(s.pool.QueryRow(ctx,
		`WITH inserted AS (
		 INSERT INTO conversation_eval_runs (case_id, status, output, details, ran_by)
		 VALUES ($1,$2,$3,$4,$5) RETURNING *
		) SELECT `+conversationEvalRunCols+`
		    FROM inserted r LEFT JOIN conversation_eval_cases c ON c.id = r.case_id`,
		run.CaseID, status, run.Output, run.Details, run.RanBy))
}

func (s *Store) ListConversationEvalRuns(ctx context.Context, limit int) ([]*ConversationEvalRun, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.pool.Query(ctx,
		`SELECT `+conversationEvalRunCols+`
		   FROM conversation_eval_runs r
		   LEFT JOIN conversation_eval_cases c ON c.id = r.case_id
		  ORDER BY r.id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*ConversationEvalRun, 0, limit)
	for rows.Next() {
		run, err := scanConversationEvalRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

type ConversationEvalStats struct {
	EnabledCases int64      `json:"enabled_cases"`
	TestedCases  int64      `json:"tested_cases"`
	PassingCases int64      `json:"passing_cases"`
	FailingCases int64      `json:"failing_cases"`
	LastRunAt    *time.Time `json:"last_run_at,omitempty"`
}

func (s *Store) ConversationEvalStats(ctx context.Context) (*ConversationEvalStats, error) {
	var stats ConversationEvalStats
	err := s.pool.QueryRow(ctx,
		`WITH latest AS (
		   SELECT DISTINCT ON (case_id) case_id, status, created_at
		     FROM conversation_eval_runs WHERE case_id IS NOT NULL AND (details->>'variant') IS DISTINCT FROM 'candidate'
		    ORDER BY case_id, id DESC
		 )
		 SELECT count(*) FILTER (WHERE c.enabled),
		        count(l.case_id) FILTER (WHERE c.enabled),
		        count(*) FILTER (WHERE c.enabled AND l.status = 'passed'),
		        count(*) FILTER (WHERE c.enabled AND l.case_id IS NOT NULL AND l.status <> 'passed'),
		        max(l.created_at)
		   FROM conversation_eval_cases c LEFT JOIN latest l ON l.case_id = c.id`).
		Scan(&stats.EnabledCases, &stats.TestedCases, &stats.PassingCases, &stats.FailingCases, &stats.LastRunAt)
	return &stats, wrapErr(err)
}

func normalizeStringList(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(strings.ToLower(s))
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}
