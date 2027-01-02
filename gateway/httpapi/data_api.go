package httpapi

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/zdypro888/nbco/store"
)

type dataSourceView struct {
	store.DataSource
	StableIDField string `json:"stable_id_field,omitempty"`
}

func (s *Server) handleDataSources(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sources": visibleDataSourceViews(u.IsSuperadmin)})
}

func (s *Server) handleReadData(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	query, err := dataReadQueryFromRequest(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	page, err := s.store.ReadDataPage(r.Context(), u.ID, u.IsSuperadmin, query)
	if errors.Is(err, store.ErrInvalidDataQuery) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "数据源不存在或当前身份无权读取"})
		return
	}
	if err != nil {
		slog.Error("权限感知数据 API 读取失败", "user", u.ID, "source", query.Source, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取数据失败"})
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func visibleDataSourceViews(isSuperadmin bool) []dataSourceView {
	sources := store.DataSources(isSuperadmin)
	views := make([]dataSourceView, 0, len(sources))
	for _, source := range sources {
		idField, _ := store.DataSourceIDField(source.Name)
		views = append(views, dataSourceView{DataSource: source, StableIDField: idField})
	}
	return views
}

func dataReadQueryFromRequest(r *http.Request) (store.DataReadQuery, error) {
	if r == nil {
		return store.DataReadQuery{}, errors.New("请求不能为空")
	}
	source := strings.TrimSpace(r.PathValue("source"))
	if source == "" {
		return store.DataReadQuery{}, errors.New("source 不能为空")
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return store.DataReadQuery{}, errors.New("查询参数编码无效")
	}
	for _, name := range []string{"limit", "offset"} {
		if len(values[name]) > 1 {
			return store.DataReadQuery{}, fmt.Errorf("%s 只能提供一个值", name)
		}
	}
	for _, name := range []string{"q", "id"} {
		for _, value := range values[name] {
			if strings.TrimSpace(value) == "" || !utf8.ValidString(value) || utf8.RuneCountInString(value) > 200 || strings.ContainsRune(value, 0) {
				return store.DataReadQuery{}, fmt.Errorf("%s 需为 1 到 200 字的有效文本", name)
			}
		}
	}
	for key := range values {
		if key == "q" || key == "id" || key == "limit" || key == "offset" || strings.HasPrefix(key, "filter.") {
			continue
		}
		return store.DataReadQuery{}, fmt.Errorf("不支持查询参数 %s", key)
	}
	if len(values["q"]) > 8 {
		return store.DataReadQuery{}, errors.New("q 最多提供 8 次")
	}
	if len(values["id"]) > 500 {
		return store.DataReadQuery{}, errors.New("id 最多提供 500 次")
	}
	limit, err := boundedQueryInt(values.Get("limit"), 30, 1, 100, "limit")
	if err != nil {
		return store.DataReadQuery{}, err
	}
	offset, err := boundedQueryInt(values.Get("offset"), 0, 0, store.MaxDataOffset, "offset")
	if err != nil {
		return store.DataReadQuery{}, err
	}
	filters := make(map[string]string)
	for key, entries := range values {
		field, ok := strings.CutPrefix(key, "filter.")
		if !ok {
			continue
		}
		field = strings.TrimSpace(field)
		if field == "" {
			return store.DataReadQuery{}, errors.New("filter. 后必须提供字段名")
		}
		if _, dup := filters[field]; dup || len(entries) != 1 {
			return store.DataReadQuery{}, fmt.Errorf("filter.%s 只能提供一个值", field)
		}
		filters[field] = entries[0]
	}
	if len(filters) > 20 {
		return store.DataReadQuery{}, errors.New("单次最多使用 20 个精确过滤字段")
	}
	return store.DataReadQuery{
		Source: source, Terms: values["q"], EntityIDs: values["id"], Filters: filters,
		Limit: limit, Offset: offset,
	}, nil
}

// Endpoints with a single scope or time window reject ambiguous inputs.
// URL.Query otherwise silently drops malformed fields and picks the first value.
func listQuery(w http.ResponseWriter, r *http.Request, allowed ...string) (url.Values, bool) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "查询参数编码无效"})
		return nil, false
	}
	for k, v := range values {
		if len(v) != 1 || !slices.Contains(allowed, k) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "查询参数重复或不支持，请核对筛选条件"})
			return nil, false
		}
	}
	return values, true
}

func boundedQueryInt(raw string, fallback, minValue, maxValue int, name string) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < minValue || value > maxValue {
		return 0, fmt.Errorf("%s 必须是 %d 到 %d 的整数", name, minValue, maxValue)
	}
	return value, nil
}
