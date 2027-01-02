package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/zdypro888/nbco/ai"
	"github.com/zdypro888/nbco/semantic"
	"github.com/zdypro888/nbco/store"
	"github.com/zdypro888/nbco/vectorstore"
	"golang.org/x/sync/errgroup"
)

// Keep one catalog and let the agent choose a read model. No search term or
// user role changes the meaning of an exact selection.
func dataReadTools(d Deps, u *store.User) []ai.Tool {
	return []ai.Tool{
		immediateTool(tool("query_data", "只读业务数据。核对清单、状态和数量时指定 source 和精确 filters，留空 search，返回当前权限范围、筛选后总数及分页。例如控制中心待处理材料用 material_cases 和 active=true，每组含文件，mine=true 限本人。接收记录、索引、决策、任务各有独立状态。空 source 查看目录及合法值。search 只找候选。",
			obj(map[string]any{
				"source":  p("string", "目录中的数据源，留空查目录，'*' 跨源找候选"),
				"search":  p("string", "语义和词法检索，仅返回排名候选。精确清单和统计请省略"),
				"filters": map[string]any{"type": "object", "maxProperties": 20, "description": "目录字段精确匹配。单值，使用源声明的字段和取值"},
				"limit":   boundedIntParam("默认 30，每页 1 到 100 条", 1, 100),
				"offset":  boundedIntParam("默认 0，精确查询最大 10000，搜索候选最大 499", 0, store.MaxDataOffset),
			}), func(ctx context.Context, raw json.RawMessage) (string, error) {
				if d.Store == nil {
					return rejectedToolResult("unavailable", "当前入口没有数据库连接，无法读取数据。"), nil
				}
				var args struct {
					Source  string         `json:"source"`
					Search  string         `json:"search"`
					Filters map[string]any `json:"filters"`
					Limit   int            `json:"limit"`
					Offset  int            `json:"offset"`
				}
				args.Limit = 30
				if err := decode(raw, &args); err != nil {
					return invalidToolArgumentsResult(err), nil
				}
				source, search := strings.TrimSpace(args.Source), strings.TrimSpace(args.Search)
				if source == "" {
					if search != "" || len(args.Filters) > 0 || args.Offset != 0 {
						return rejectedToolResult("invalid_query", "请指定 source 后查询，空 source 只列目录。"), nil
					}
					return renderDataSources(store.DataSources(u.IsSuperadmin)), nil
				}
				filters, msg := normalizeDataReadFilters(args.Filters)
				if msg != "" {
					return rejectedToolResult("invalid_filter", msg), nil
				}
				if args.Limit < 1 || args.Limit > 100 || args.Offset < 0 || args.Offset > store.MaxDataOffset || search != "" && args.Offset >= 500 {
					return rejectedToolResult("invalid_query", "limit 为 1 到 100，offset 为 0 到 10000。搜索仅覆盖前 500 个候选，更深分页请指定数据源、留空 search 并用 filters。"), nil
				}
				if source == "*" {
					if len(filters) > 0 || search == "" {
						return rejectedToolResult("invalid_query", "跨源检索需要 search 且不能使用 filters。精确读取请指定单一数据源。"), nil
					}
					plan := planSemanticSearch(ctx, d, u, search, semanticSourcesForUser(u.IsSuperadmin))
					rows, err := queryAllVisibleData(ctx, d, u, search, plan, args.Limit, args.Offset)
					if err != nil {
						return "", err
					}
					return renderCrossSourceRows(plan, rows, args.Offset), nil
				}
				desc, ok := store.VisibleDataSource(source, u.IsSuperadmin)
				if !ok {
					return rejectedToolResult("unavailable", "数据源不存在或当前身份无权读取，请先把 source 留空查看可用目录。"), nil
				}
				for k, v := range filters {
					if err := desc.ValidateFilter(k, v); err != nil {
						return invalidToolArgumentsResult(err), nil
					}
				}
				q := store.DataReadQuery{Source: source, Filters: filters, Limit: args.Limit, Offset: args.Offset}
				if search == "" {
					readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
					defer cancel()
					page, err := d.Store.ReadDataPage(readCtx, u.ID, u.IsSuperadmin, q)
					if err != nil {
						return dataReadError(err)
					}
					return renderExactPage(page)
				}
				return searchDataSource(ctx, d, u, desc, q, search)
			})),
	}
}

func dataReadError(err error) (string, error) {
	if errors.Is(err, store.ErrInvalidDataQuery) {
		return invalidToolArgumentsResult(err), nil
	}
	return "", err
}

// Do not let the outer tool budget discard whole records while still
// advancing next_offset past them. Only preview truly oversized single rows.
func renderExactPage(page *store.DataPage) (string, error) {
	rows := page.Rows
	page.Trim(0)
	meta, err := json.Marshal(page)
	if err != nil {
		return "", err
	}
	overhead := utf8.RuneCount(meta) + 32
	if overhead > toolOutputLimit-256 {
		return rejectedToolResult("invalid_query", "筛选条件过长，请减少条件后查询。"), nil
	}
	count := toolRowsWithinBudget(rows, overhead)
	if count == 0 && len(rows) > 0 {
		id, _ := store.DataRowEntityID(page.Source, rows[0])
		preview := []rune(string(rows[0]))
		// JSON escaping may take six bytes per rune.
		prefix := min(len(preview), (toolOutputLimit-overhead-128)/6)
		rows[0], err = json.Marshal(map[string]any{"row_truncated": true, "entity_id": id, "preview": string(preview[:prefix])})
		if err != nil {
			return "", err
		}
		count = 1
	}
	page.Trim(count)
	raw, err := json.Marshal(page)
	return string(raw), err
}

func searchDataSource(ctx context.Context, d Deps, u *store.User, desc store.DataSource, q store.DataReadQuery, search string) (string, error) {
	plan := planSemanticSearch(ctx, d, u, search, nil)
	readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Merge both rankings before slicing. Slicing the two independently can
	// repeat a hit on different pages or drop the other retriever's results.
	limit, offset := q.Limit, q.Offset
	wanted := min(limit+offset, 500)
	q.Terms = plan.Terms
	q.Offset, q.Limit = 0, wanted
	lexical, err := d.Store.ReadData(readCtx, u.ID, u.IsSuperadmin, q)
	if err != nil {
		return dataReadError(err)
	}
	semanticRows, method := semanticRowsForSource(ctx, d, u, q.Source, search, q.Filters, wanted)
	rows := mergeRankedDataRows(q.Source, semanticRows, lexical, wanted)
	rows = rows[min(offset, len(rows)):]
	return "visibility=" + desc.Visibility + " · " + desc.Description + " · " + method + "\n" + renderDataRows(q.Source, plan, q.Filters, offset, rows), nil
}

type rankedDataRow struct {
	Source string
	Row    json.RawMessage
}

func semanticRowsForSource(ctx context.Context, d Deps, u *store.User, source, query string, filters map[string]string, wanted int) ([]json.RawMessage, string) {
	if _, ok := store.DataSourceIDField(source); !ok || d.Semantic == nil || !d.Semantic.Enabled() {
		return nil, "仅词法检索"
	}
	searchCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	overfetch := min(max(wanted*10, 100), 500)
	hits, err := d.Semantic.Search(searchCtx, query, dataSemanticFilter(source, u), overfetch, 0)
	if err != nil {
		slog.Warn("Qdrant 数据检索失败，保留 PostgreSQL 词法结果", "source", source, "err", err)
		return nil, "语义检索或复核未完成，仅保留词法候选"
	}
	ids := make([]string, 0, len(hits))
	for _, hit := range hits {
		if hit.Source == source {
			ids = append(ids, hit.EntityID)
		}
	}
	if len(ids) == 0 {
		return nil, "词法与语义检索"
	}
	rows, err := d.Store.ReadData(searchCtx, u.ID, u.IsSuperadmin, store.DataReadQuery{
		Source: source, EntityIDs: ids, Filters: filters, Limit: min(len(ids), 500),
	})
	if err != nil {
		slog.Warn("语义候选 PostgreSQL 权限复核失败", "source", source, "err", err)
		return nil, "语义检索或复核未完成，仅保留词法候选"
	}
	byID := make(map[string]json.RawMessage, len(rows))
	for _, row := range rows {
		if id, ok := store.DataRowEntityID(source, row); ok {
			byID[id] = row
		}
	}
	ranked := make([]json.RawMessage, 0, min(wanted, len(rows)))
	for _, id := range ids {
		if row := byID[id]; row != nil {
			ranked = append(ranked, row)
			delete(byID, id)
			if len(ranked) == wanted {
				break
			}
		}
	}
	return ranked, "词法与语义检索"
}

type crossSourceCandidates struct {
	rows          []rankedDataRow
	sources       []string
	unavailable   []string
	vector        bool
	partialVector bool
}

func queryAllVisibleData(ctx context.Context, d Deps, u *store.User, query string, plan semanticSearchPlan, limit, offset int) (crossSourceCandidates, error) {
	sources := semanticSourcesForUser(u.IsSuperadmin)
	if len(plan.Kinds) > 0 {
		sources = slices.DeleteFunc(sources, func(source string) bool { return !slices.Contains(plan.Kinds, source) })
	}
	result := crossSourceCandidates{sources: sources}
	if len(sources) == 0 {
		return result, nil
	}
	if offset < 0 || offset >= 500 {
		return result, store.ErrInvalidDataQuery
	}
	wanted := min(limit+offset, 500)
	var semanticCandidates []rankedDataRow
	if d.Semantic != nil && d.Semantic.Enabled() {
		searchCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		overfetch := min(max(wanted*12, 120), 500)
		hits, err := searchVisibleSemanticSources(searchCtx, d, u, query, sources, overfetch)
		result.vector = true
		if err != nil {
			result.partialVector = true
			slog.Warn("部分语义检索未完成，保留其余授权候选", "err", err)
		}
		if len(hits) > 0 {
			var partial bool
			semanticCandidates, partial = visibleRowsForHits(searchCtx, d, u, hits, overfetch)
			result.partialVector = result.partialVector || partial
		}
	}
	// Lexical RRF remains useful for exact wording and must cover every source
	// selected by the planner. Qdrant hits cannot safely prune lexical recall.
	lexicalCandidates, missing, lexicalErr := lexicalRowsAcrossSources(ctx, d, u, plan.Terms, sources, wanted, plan.Recent)
	if lexicalErr != nil {
		return result, lexicalErr
	}
	result.unavailable = missing
	combined := mergeCrossRankedDataRows(semanticCandidates, lexicalCandidates, wanted)
	result.rows = combined[min(offset, len(combined)):]
	return result, nil
}

func searchVisibleSemanticSources(ctx context.Context, d Deps, u *store.User, query string, sources []string, limit int) ([]vectorstore.Hit, error) {
	queryVector, err := d.Semantic.QueryVector(ctx, query)
	if err != nil {
		return nil, err
	}
	perSource := min(max(limit/max(1, len(sources))*4, 24), 160)
	// Sources with row-level ACLs cannot express their full permission graph in
	// Qdrant. Non-admin searches therefore overfetch each source, reauthorize in
	// PostgreSQL, and only then apply the global result limit.
	if !u.IsSuperadmin {
		perSource = max(perSource, 80)
	}
	var hits []vectorstore.Hit
	var searchErrors []error
	var mu sync.Mutex
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(6)
	for _, source := range sources {
		source := source
		group.Go(func() error {
			items, searchErr := d.Semantic.SearchVector(groupCtx, queryVector, dataSemanticFilter(source, u), perSource, 0)
			if searchErr != nil {
				mu.Lock()
				searchErrors = append(searchErrors, fmt.Errorf("%s: %w", source, searchErr))
				mu.Unlock()
				return nil
			}
			mu.Lock()
			hits = append(hits, items...)
			mu.Unlock()
			return nil
		})
	}
	_ = group.Wait()
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		if hits[i].Source != hits[j].Source {
			return hits[i].Source < hits[j].Source
		}
		return hits[i].EntityID < hits[j].EntityID
	})
	return hits, errors.Join(searchErrors...)
}

func dataSemanticFilter(source string, user *store.User) vectorstore.Filter {
	filter := vectorstore.Filter{Must: map[string]any{vectorstore.PayloadSource: source}}
	if user == nil || user.IsSuperadmin {
		return filter
	}
	if source == semantic.SourceChatMessage {
		filter.Must[vectorstore.PayloadSessionUser] = user.ID
		filter.Must[vectorstore.PayloadConversationScope] = "private"
	}
	if source == semantic.SourceKnowledge {
		filter.MustNot = map[string]any{vectorstore.PayloadKind: store.KnowledgeKindPolicy}
	}
	return filter
}

func lexicalRowsAcrossSources(ctx context.Context, d Deps, u *store.User, terms, sources []string, wanted int, recent bool) ([]rankedDataRow, []string, error) {
	if (len(terms) == 0 && !recent) || len(sources) == 0 {
		return nil, nil, nil
	}
	perSource := min(max(wanted, 12), 60)
	rowsBySource := make(map[string][]json.RawMessage, len(sources))
	var readErrors []error
	var missing []string
	var mu sync.Mutex
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(6)
	for _, source := range sources {
		source := source
		group.Go(func() error {
			rows, err := d.Store.ReadData(groupCtx, u.ID, u.IsSuperadmin, store.DataReadQuery{
				Source: source, Terms: terms, Limit: perSource,
			})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				readErrors = append(readErrors, fmt.Errorf("%s: %w", source, err))
				missing = append(missing, source)
			} else {
				rowsBySource[source] = rows
			}
			return nil
		})
	}
	_ = group.Wait()
	sort.Strings(missing)
	if len(rowsBySource) == 0 && len(readErrors) > 0 {
		return nil, missing, errors.Join(readErrors...)
	}
	if len(readErrors) > 0 {
		slog.Warn("部分词法数据源查询失败，保留其余授权结果", "failed", len(readErrors), "total", len(sources), "err", errors.Join(readErrors...))
	}
	capRows := min(max(wanted*6, 60), 500)
	return interleaveLexicalRows(sources, rowsBySource, capRows), missing, nil
}

func interleaveLexicalRows(sources []string, rowsBySource map[string][]json.RawMessage, limit int) []rankedDataRow {
	if limit <= 0 {
		return nil
	}
	out := make([]rankedDataRow, 0, limit)
	for rank := 0; ; rank++ {
		added := false
		for _, source := range sources {
			rows := rowsBySource[source]
			if rank >= len(rows) {
				continue
			}
			out = append(out, rankedDataRow{Source: source, Row: rows[rank]})
			added = true
			if len(out) == limit {
				return out
			}
		}
		if !added {
			return out
		}
	}
}

func semanticSourcesForUser(isSuperadmin bool) []string {
	var out []string
	for _, source := range store.DataSources(isSuperadmin) {
		if _, ok := store.DataSourceIDField(source.Name); ok {
			out = append(out, source.Name)
		}
	}
	return out
}

func visibleRowsForHits(ctx context.Context, d Deps, u *store.User, hits []vectorstore.Hit, limit int) ([]rankedDataRow, bool) {
	bySource := make(map[string][]string)
	for _, hit := range hits {
		bySource[hit.Source] = append(bySource[hit.Source], hit.EntityID)
	}
	visible := make(map[string]json.RawMessage)
	var readErrors []error
	var mu sync.Mutex
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(6)
	for source, ids := range bySource {
		source, ids := source, ids
		if _, ok := store.DataSourceIDField(source); !ok {
			continue
		}
		group.Go(func() error {
			rows, err := d.Store.ReadData(groupCtx, u.ID, u.IsSuperadmin, store.DataReadQuery{
				Source: source, EntityIDs: ids, Limit: min(len(ids), 500),
			})
			if err != nil {
				mu.Lock()
				readErrors = append(readErrors, fmt.Errorf("%s: %w", source, err))
				mu.Unlock()
				return nil
			}
			mu.Lock()
			defer mu.Unlock()
			for _, row := range rows {
				if id, ok := store.DataRowEntityID(source, row); ok {
					visible[source+"\x00"+id] = row
				}
			}
			return nil
		})
	}
	_ = group.Wait()
	if len(readErrors) > 0 {
		slog.Warn("部分语义命中授权回查失败，丢弃不可核实命中", "failed", len(readErrors), "total", len(bySource), "err", errors.Join(readErrors...))
	}
	out := make([]rankedDataRow, 0, min(limit, len(visible)))
	for _, hit := range hits {
		key := hit.Source + "\x00" + hit.EntityID
		if row := visible[key]; row != nil {
			out = append(out, rankedDataRow{Source: hit.Source, Row: row})
			delete(visible, key)
			if len(out) == limit {
				break
			}
		}
	}
	return out, len(readErrors) > 0
}

func mergeRankedDataRows(source string, primary, secondary []json.RawMessage, limit int) []json.RawMessage {
	type fused struct {
		row      json.RawMessage
		key      string
		score    float64
		bestRank int
	}
	items := make(map[string]*fused, len(primary)+len(secondary))
	for _, rows := range [][]json.RawMessage{primary, secondary} {
		for rank, row := range rows {
			key := string(row)
			if id, ok := store.DataRowEntityID(source, row); ok {
				key = id
			}
			item := items[key]
			if item == nil {
				item = &fused{row: row, key: key, bestRank: rank}
				items[key] = item
			}
			item.score += 1 / float64(60+rank+1)
			item.bestRank = min(item.bestRank, rank)
		}
	}
	ranked := make([]*fused, 0, len(items))
	for _, item := range items {
		ranked = append(ranked, item)
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].score != ranked[j].score {
			return ranked[i].score > ranked[j].score
		}
		if ranked[i].bestRank != ranked[j].bestRank {
			return ranked[i].bestRank < ranked[j].bestRank
		}
		return ranked[i].key < ranked[j].key
	})
	if limit > len(ranked) {
		limit = len(ranked)
	}
	out := make([]json.RawMessage, 0, max(0, limit))
	for _, item := range ranked[:max(0, limit)] {
		out = append(out, item.row)
	}
	return out
}

func mergeCrossRankedDataRows(primary, secondary []rankedDataRow, limit int) []rankedDataRow {
	type fused struct {
		item     rankedDataRow
		key      string
		score    float64
		bestRank int
	}
	items := make(map[string]*fused, len(primary)+len(secondary))
	for _, rows := range [][]rankedDataRow{primary, secondary} {
		seenInRetrieval := make(map[string]bool, len(rows))
		for rank, row := range rows {
			key, ok := store.DataRowCanonicalKey(row.Source, row.Row)
			if !ok {
				key = row.Source + "\x00" + string(row.Row)
			}
			item := items[key]
			if item == nil {
				item = &fused{item: row, key: key, bestRank: rank}
				items[key] = item
			} else if canonicalSource, _, found := strings.Cut(key, "\x00"); found &&
				row.Source == canonicalSource && item.item.Source != canonicalSource {
				// Keep the authoritative row even when a lexical-only retrieval sees
				// its projection first because of source ordering.
				item.item = row
			}
			if seenInRetrieval[key] {
				continue
			}
			seenInRetrieval[key] = true
			item.score += 1 / float64(60+rank+1)
			item.bestRank = min(item.bestRank, rank)
		}
	}
	ranked := make([]*fused, 0, len(items))
	for _, item := range items {
		ranked = append(ranked, item)
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].score != ranked[j].score {
			return ranked[i].score > ranked[j].score
		}
		if ranked[i].bestRank != ranked[j].bestRank {
			return ranked[i].bestRank < ranked[j].bestRank
		}
		return ranked[i].key < ranked[j].key
	})
	if limit > len(ranked) {
		limit = len(ranked)
	}
	out := make([]rankedDataRow, 0, max(0, limit))
	selected := make(map[*fused]bool, max(0, limit))
	perSource := make(map[string]int)
	sourceQuota := max(2, (limit+2)/3)
	for _, item := range ranked {
		if len(out) == limit {
			break
		}
		if perSource[item.item.Source] >= sourceQuota {
			continue
		}
		selected[item] = true
		perSource[item.item.Source]++
		out = append(out, item.item)
	}
	// Diversity is a ranking preference, not a hard result cap. If the query
	// genuinely matches only one source, fill the remaining slots from it.
	for _, item := range ranked {
		if len(out) == limit {
			break
		}
		if !selected[item] {
			out = append(out, item.item)
		}
	}
	return out
}

func normalizeDataReadFilters(in map[string]any) (map[string]string, string) {
	if len(in) == 0 {
		return nil, ""
	}
	out := make(map[string]string, len(in))
	for key, value := range in {
		key = strings.TrimSpace(key)
		if key == "" {
			return nil, "filters 不能包含空字段名。"
		}
		if _, exists := out[key]; exists {
			return nil, "filters 字段名不能重复。"
		}
		switch value := value.(type) {
		case string:
			out[key] = value
		case json.Number:
			if id, ok := parseSchemaInteger(value.String()); ok {
				out[key] = strconv.FormatInt(id, 10)
			} else {
				out[key] = value.String()
			}
		case float64:
			out[key] = strconv.FormatFloat(value, 'f', -1, 64)
		case bool:
			out[key] = strconv.FormatBool(value)
		default:
			return nil, fmt.Sprintf("filters.%s 只能是字符串、数字或布尔值。", key)
		}
	}
	return out, ""
}

func renderDataSources(sources []store.DataSource) string {
	if len(sources) == 0 {
		return "当前身份没有可用数据源。"
	}
	var b strings.Builder
	b.WriteString("当前身份可用的数据源（查询时 source 使用英文名）：\n")
	for _, source := range sources {
		fmt.Fprintf(&b, "- %s [%s] %s\n  fields=%s\n", source.Name, source.Visibility, source.Description, strings.Join(source.Fields, ","))
		for _, field := range source.Fields {
			if values := source.FilterValues[field]; len(values) > 0 {
				fmt.Fprintf(&b, "  %s=%s\n", field, strings.Join(values, "|"))
			}
		}
	}
	b.WriteString("company 表示公司范围，personal 仅本人，authorized 按来源逐行授权。清单统计用单一 source 和 filters，省略 search。total 为筛选后总量，mine_total 为其中本人所有的数量，count 仅为本页行数。has_more=true 时按 next_offset 继续，refine_required=true 时需缩小筛选范围。search 和跨源检索仅找候选。")
	return strings.TrimSpace(b.String())
}

func renderDataRows(source string, plan semanticSearchPlan, filters map[string]string, offset int, rows []json.RawMessage) string {
	if len(rows) == 0 {
		return fmt.Sprintf("数据源 %s 本页未召回候选，不能据此判断总数为零。核对状态和数量请省略 search。offset=%d terms=%q filters=%v。", source, offset, plan.Terms, filters)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "数据源=%s，仅为检索候选，统计请省略 search。AI查询计划 terms=%q recent=%t；filters=%v；offset=%d。\n", source, plan.Terms, plan.Recent, filters, max(0, offset))
	for _, row := range rows {
		b.Write(row)
		b.WriteByte('\n')
	}
	b.WriteString("以上记录已经按当前调用者权限裁剪；内部ID可作为后续工具参数，不能把未返回的字段或记录推断为存在。")
	return strings.TrimSpace(b.String())
}

func renderCrossSourceRows(plan semanticSearchPlan, result crossSourceCandidates, offset int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "跨源检索仅为授权候选，不代表总量。状态和数量请按具体 source 和 filters 核实。offset=%d terms=%q sources=%s。\n", offset, plan.Terms, strings.Join(result.sources, ","))
	if len(result.unavailable) > 0 {
		fmt.Fprintf(&b, "以下来源词法查询未完成，请单独复核 %s。\n", strings.Join(result.unavailable, ","))
	}
	if result.partialVector {
		b.WriteString("部分或全部语义检索未完成，仅保留已核实候选。\n")
	} else if !result.vector {
		b.WriteString("仅词法检索。\n")
	}
	if len(result.rows) == 0 {
		return b.String() + "本页没有召回候选，不能据此判断业务记录为零。"
	}
	for _, item := range result.rows {
		fmt.Fprintf(&b, "source=%s %s\n", item.Source, item.Row)
	}
	b.WriteString("以上只包含当前调用者可见的行和字段；请根据 source 与稳定ID调用领域工具继续核实或执行。")
	return strings.TrimSpace(b.String())
}
