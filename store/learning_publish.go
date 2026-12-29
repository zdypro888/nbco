package store

import (
	"context"
	"errors"
	"strings"

	"github.com/zdypro888/nbco/textfmt"
)

var ErrLearningNotPublishable = errors.New("仅支持发布已确认为长期有效的知识、规则或技能")

// PublishLearningCandidate serializes approval against rejection and
// reclassification. The caller may index the asset only after this commits.
func (s *Store) PublishLearningCandidate(ctx context.Context, id, reviewerID int64) (*Knowledge, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	c, err := scanLearningCandidate(tx.QueryRow(ctx, `SELECT `+learningCandidateCols+`
		FROM learning_candidates WHERE id=$1 FOR UPDATE`, id))
	if err != nil {
		return nil, err
	}
	if c.Status != LearningStatusPending {
		return nil, ErrConflict
	}
	title, content := strings.TrimSpace(c.Title), strings.TrimSpace(c.Content)
	if c.MemoryClass != LearningMemoryDurable || title == "" || content == "" {
		return nil, ErrLearningNotPublishable
	}
	tags := textfmt.NormalizeScopeTags(c.Tags, strings.TrimSpace(c.Scope))
	var k *Knowledge
	switch c.Kind {
	case LearningKindKnowledge:
		k, err = insertKnowledge(ctx, tx, KnowledgeKindFact, title, content, tags, reviewerID)
	case LearningKindRule:
		k, _, err = upsertRuleTx(ctx, tx, title, content, tags, reviewerID, false)
	case LearningKindSkill:
		skill, decodeErr := DecodeSkillContent(content)
		if decodeErr != nil {
			return nil, decodeErr
		}
		raw, encodeErr := EncodeSkillContent(skill)
		if encodeErr != nil {
			return nil, encodeErr
		}
		k, err = insertKnowledge(ctx, tx, KnowledgeKindSkill, title, raw, tags, reviewerID)
	default:
		return nil, ErrLearningNotPublishable
	}
	if err != nil {
		return nil, err
	}
	tag, err := tx.Exec(ctx, `UPDATE learning_candidates
		SET status='published', reviewed_by=$2, reviewed_at=now(), published_knowledge_id=$3, updated_at=now()
		WHERE id=$1 AND status='pending' AND memory_class='durable'`, id, reviewerID, k.ID)
	if err != nil {
		return nil, wrapErr(err)
	}
	if tag.RowsAffected() != 1 {
		return nil, ErrConflict
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return k, nil
}
