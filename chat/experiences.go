package chat

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	"github.com/zdypro888/ihtml/experience"

	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/textfmt"
	"github.com/zdypro888/nbco/tools"
)

type experienceReader interface {
	UserByID(context.Context, int64) (*store.User, error)
	KnowledgeByID(context.Context, int64) (*store.Knowledge, error)
}

// The schema version is shared by every v1 skill. Bind a specific publication
// (including access tags) to the turn and private engine checkpoint instead.
func experienceRef(k *store.Knowledge) experience.Reference {
	raw, _ := json.Marshal([]any{k.Title, k.Content, k.Tags})
	return experience.Reference{
		Name:     fmt.Sprintf("nbco-skill-%d", k.ID),
		Revision: fmt.Sprintf("%d:%x", k.UpdatedAt.UnixMicro(), sha256.Sum256(raw)),
	}
}

func selectExperiences(reader experienceReader, user *store.User, channel string, skills []*store.Knowledge) *experience.Selection {
	if reader == nil || user == nil || user.ID <= 0 || user.Status != store.UserActive || len(skills) == 0 {
		return nil
	}
	userID := user.ID
	candidates := make([]experience.Candidate, 0, len(skills))
	seen := make(map[int64]bool)
	for _, k := range filterApplicableSkills(skills, channel, user) {
		if k.ID <= 0 || seen[k.ID] {
			continue
		}
		p, err := store.DecodeSkillContent(k.Content)
		if err != nil {
			slog.Warn("skill 内容格式无效，本轮跳过", "skill", k.ID)
			continue
		}
		description := strings.TrimSpace(k.Title) + "；触发条件：" + p.Trigger + "；用途：" + p.Summary
		candidates = append(candidates, experience.Candidate{Reference: experienceRef(k), Description: strings.TrimSpace(textfmt.TruncateRunes(description, 360))})
		seen[k.ID] = true
		if len(candidates) == skillCandidateLimit {
			break
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	// Capture only the authenticated identity and channel. Retrieval has
	// already finished and its context may be canceled when the tool runs.
	selection, err := experience.NewSelection(candidates, func(ctx context.Context, ref experience.Reference) (experience.Reference, string, error) {
		deny := experience.ErrUnavailable
		id, ok := skillKnowledgeID(ref.Name)
		if !ok {
			return experience.Reference{}, "", deny
		}
		ctx, cancel := context.WithTimeout(ctx, retrievalFetchTimeout)
		defer cancel()
		live, err := reader.UserByID(ctx, userID)
		if err != nil || live == nil || live.ID != userID || live.Status != store.UserActive {
			return experience.Reference{}, "", deny
		}
		k, err := reader.KnowledgeByID(ctx, id)
		if err != nil || !tools.CanReadSkill(k, live, channel) {
			return experience.Reference{}, "", deny
		}
		actual := experienceRef(k)
		if actual != ref {
			return actual, "", deny
		}
		parts, err := store.DecodeSkillContent(k.Content)
		if err != nil {
			return actual, "", deny
		}
		return actual, "# " + strings.TrimSpace(k.Title) + "\n\n" + store.RenderSkillContent(parts), nil
	})
	if err != nil {
		slog.Warn("技能候选校验失败，本轮跳过", "err", err)
		return nil
	}
	return selection
}

// Preserve a successful pre-approval load only for that same revision.
// Attribution is distinct from adoption and final business acceptance.
func turnExposures(selection *experience.Selection, resume *approvalResume) []experience.Exposure {
	out := selection.Exposures()
	if resume == nil || resume.progress == nil {
		return out
	}
	for i, e := range out {
		for _, prior := range resume.progress.ExperienceExposures {
			if prior.Loaded && prior.Reference == e.Reference {
				out[i].Loaded = true
				break
			}
		}
	}
	return out
}
