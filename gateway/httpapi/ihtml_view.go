package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	ihtml "github.com/zdypro888/ihtml"
	"github.com/zdypro888/nbco/store"
)

// One host contract for the private-channel agent, web assistant and reviewer.
const workspaceGuide = ihtml.PageAuthoringGuide + `
宿主已提供导航、切页、页面设置和助手。内容从有意义的标题与主要工作开始，不复制导航，不使用视口固定悬浮层。容器可能与旁边的助手共用宽度。让最重要的信息在 320px 容器和桌面上都容易找到，长文本、长数字、缺失值和键盘操作都应可用。
新建、改版和局部修改都沿用宿主的玻璃主题。ui-page 和表格行保持透明，背景与模糊由宿主统一绘制。用留白和细分隔线组织内容，不给整页、表格、手机卡片铺白底，不叠加模糊或厚重阴影。
默认组合 ui-section、ui-toolbar、ui-table-wrap 和 ui-table。需要自定义样式时，卡片用 var(--ui-surface)，表头用 var(--ui-surface-muted)，分隔线用 var(--ui-border)，文字用 var(--ui-text) 和 var(--ui-text-muted)。可滚动的表格容器加 tabindex="0" 并提供可辨识的名称。吸顶表头用 var(--ui-surface-sticky, var(--ui-surface)) 遮住下方内容。手机视图保留字段名和单位。
检查玻璃和减少透明度两种模式的可读性。保留图表、状态的语义色和用户指定的样式。仅打印预览、原样单据等确需白纸底的内容在局部容器标记 data-nbco-paper。
普通询问直接回答。用户明确要求保存或调整界面时，先检查 ui_list_state，保留未要求改动的内容。新建页面应使用未占用的名称。
只读清单优先考虑 ui_publish_page 的 views（与 items 二选一）。query_data 留空 source 查看有权使用的数据源、范围、字段和筛选值。用直接记录业务状态的数据源，明确区分本人和更广的可见范围。每个视图只声明标题、source、columns 和可选的精确 filters。宿主组件 nbco-data-view 内的 template 存放 JSON 配置，宿主负责按当前身份读取、搜索、翻页、刷新、加载/空/错状态和响应式布局，无需为组件补写脚本或样式。不可在配置中存入密钥、原始业务行或无权限的数据。视图是分页明细，不能把本页数量当总量。需要汇总、图表或定制交互时用 items。
`

type dataView struct {
	Title   string `json:"title"`
	Source  string `json:"source"`
	Columns []struct {
		Field  string `json:"field"`
		Label  string `json:"label"`
		Format string `json:"format,omitempty"`
	} `json:"columns"`
	Filters []struct {
		Field string `json:"field"`
		Value string `json:"value"`
	} `json:"filters,omitempty"`
}

func dataViewsSchema() map[string]any {
	array := func(item map[string]any, low, high int) map[string]any {
		return map[string]any{"type": "array", "items": item, "minItems": low, "maxItems": high}
	}
	field := property("string", "使用数据源目录里的字段名")
	column := objectSchema(map[string]any{
		"field": field, "label": property("string", "简短列名，最多 32 字"),
		"format": map[string]any{"type": "string", "enum": []string{"text", "number", "datetime"}, "description": "默认 text，首列作为手机列表的标题"},
	}, "field", "label")
	filter := objectSchema(map[string]any{"field": field, "value": property("string", "非空精确匹配值")}, "field", "value")
	view := objectSchema(map[string]any{
		"title": property("string", "视图标题，最多 80 字"), "source": property("string", "query_data 目录中的单个数据源名称"),
		"columns": array(column, 1, 8), "filters": array(filter, 0, 6),
	}, "title", "source", "columns")
	schema := array(view, 1, 4)
	schema["description"] = "按需生成可搜索、翻页、刷新的只读清单。由宿主按当前权限加载，不传源码、URL 或整行数据。与 items 二选一。"
	return schema
}

func (v dataView) validate(admin bool) error {
	source, ok := store.VisibleDataSource(v.Source, admin)
	if !ok {
		return errors.New("数据源不存在或当前身份无权读取，请先用 query_data 查看目录")
	}
	if strings.TrimSpace(v.Title) == "" || utf8.RuneCountInString(v.Title) > 80 || len(v.Columns) < 1 || len(v.Columns) > 8 || len(v.Filters) > 6 {
		return errors.New("请提供 1–80 字标题、1–8 列和最多 6 个精确筛选条件")
	}
	seen := map[string]bool{}
	for _, c := range v.Columns {
		if !slices.Contains(source.Fields, c.Field) || seen[c.Field] {
			return fmt.Errorf("未知或重复列 %q，请核对 %s 字段", c.Field, source.Name)
		}
		seen[c.Field] = true
		if strings.TrimSpace(c.Label) == "" || utf8.RuneCountInString(c.Label) > 32 {
			return errors.New("列名需为 1–32 字")
		}
		switch c.Format {
		case "", "text", "number", "datetime":
		default:
			return errors.New("列格式仅支持 text、number 和 datetime")
		}
	}
	clear(seen)
	for _, f := range v.Filters {
		if err := source.ValidateFilter(f.Field, f.Value); err != nil {
			return err
		}
		if seen[f.Field] || strings.TrimSpace(f.Value) == "" || strings.TrimSpace(f.Value) != f.Value || len(f.Value) > 256 {
			return fmt.Errorf("请核对筛选字段 %q 与匹配值，同一字段只允许一个不超过 256 字节的非空值", f.Field)
		}
		seen[f.Field] = true
	}
	return nil
}

// The same HTML Item lifecycle supplies revisions, audit and atomic updates.
// Store instructions for a host component, never a snapshot of permissioned rows.
func dataViewItems(page ihtml.Page, raw json.RawMessage, admin bool) ([]ihtml.Item, error) {
	if err := page.Validate(); err != nil {
		return nil, err
	}
	if page.TemplateID != "" {
		return nil, errors.New("views 使用自适应布局。自定义模板请使用 items")
	}
	var views []dataView
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields() // Never silently drop an unsupported filter.
	if err := decoder.Decode(&views); err != nil {
		return nil, fmt.Errorf("views 配置无效，%w", err)
	}
	if len(views) < 1 || len(views) > 4 {
		return nil, errors.New("请提供 1–4 个数据视图")
	}
	items := make([]ihtml.Item, 0, len(views))
	for i, v := range views {
		if err := v.validate(admin); err != nil {
			return nil, fmt.Errorf("第 %d 个视图，%w", i+1, err)
		}
		// json.Marshal escapes <, > and & so values cannot end the template.
		config, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		items = append(items, ihtml.Item{
			ID: fmt.Sprintf("nbco-view-%s-%d", page.Name, i+1), Type: "html", Page: page.Name,
			Title: v.Title, Order: i + 1, Content: "<nbco-data-view><template>" + string(config) + "</template>正在载入视图…</nbco-data-view>",
		})
	}
	return items, nil
}
