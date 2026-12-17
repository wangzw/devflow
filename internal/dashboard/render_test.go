package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/wangzw/devflow/internal/testkit/browser"
)

func openRenderPage(t *testing.T) context.Context {
	t.Helper()
	base := servePage(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusInternalServerError)
	}))
	ctx := browser.New(t, browser.WithManualTimers())
	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/")); err != nil {
		t.Fatalf("打开页面失败：%v", err)
	}
	const load = `(async () => { window.__render = (await import("/render.js")).render; return true; })()`
	loadCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := browser.Retry(loadCtx, func(ctx context.Context) error {
		_, err := chromedp.Run(ctx, chromedp.Evaluate[bool](load, chromedp.EvalAwaitPromise))
		return err
	}); err != nil {
		t.Fatalf("加载 render.js 失败：%v", err)
	}
	return ctx
}

func renderJSON(t *testing.T, ctx context.Context, data []byte, project string) {
	t.Helper()
	dataLiteral, err := json.Marshal(string(data))
	if err != nil {
		t.Fatalf("编码 JSON 失败：%v", err)
	}
	projectLiteral, err := json.Marshal(project)
	if err != nil {
		t.Fatalf("编码 project 失败：%v", err)
	}
	expr := fmt.Sprintf(
		`(async () => { await window.__render(JSON.parse(%s), %s); return true; })()`,
		dataLiteral, projectLiteral,
	)
	if _, err := chromedp.Run(ctx, chromedp.Evaluate[bool](expr, chromedp.EvalAwaitPromise)); err != nil {
		t.Fatalf("调用 render 失败：%v", err)
	}
}

func renderValue(t *testing.T, ctx context.Context, value any, project string) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("编码测试数据失败：%v", err)
	}
	renderJSON(t, ctx, data, project)
}

func renderSample(t *testing.T, ctx context.Context, name, project string) {
	t.Helper()
	renderJSON(t, ctx, sample(t, name), project)
}

func evalValue[T any](t *testing.T, ctx context.Context, expr string) T {
	t.Helper()
	evalCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var value T
	err := browser.Retry(evalCtx, func(ctx context.Context) error {
		got, err := chromedp.Run(ctx, chromedp.Evaluate[T](expr, chromedp.EvalAwaitPromise))
		if err != nil {
			return err
		}
		value = got
		return nil
	})
	if err != nil {
		t.Fatalf("求值 %s 失败：%v", expr, err)
	}
	return value
}

func jsLiteral(value string) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}

func queryText(t *testing.T, ctx context.Context, selector string) string {
	t.Helper()
	expr := fmt.Sprintf(
		`(() => { const el = document.querySelector(%s); return el ? el.textContent : null; })()`,
		jsLiteral(selector),
	)
	value := evalValue[*string](t, ctx, expr)
	if value == nil {
		t.Fatalf("找不到元素 %s", selector)
	}
	return *value
}

func attrValues(t *testing.T, ctx context.Context, selector, attr string) []string {
	t.Helper()
	expr := fmt.Sprintf(
		`Array.from(document.querySelectorAll(%s)).map(el => el.dataset[%s] ?? "")`,
		jsLiteral(selector), jsLiteral(attr),
	)
	return evalValue[[]string](t, ctx, expr)
}

func countNodes(t *testing.T, ctx context.Context, selector string) int {
	t.Helper()
	return evalValue[int](t, ctx, fmt.Sprintf(`document.querySelectorAll(%s).length`, jsLiteral(selector)))
}

func assertContains(t *testing.T, text, want, context string) {
	t.Helper()
	if !strings.Contains(text, want) {
		t.Errorf("%s 应包含 %q，实际为 %q", context, want, text)
	}
}

func assertNotContains(t *testing.T, text, unwanted, context string) {
	t.Helper()
	if strings.Contains(text, unwanted) {
		t.Errorf("%s 不应包含 %q，实际为 %q", context, unwanted, text)
	}
}

var nullishRE = regexp.MustCompile(`\b(null|undefined|NaN)\b`)

func assertNoNullish(t *testing.T, ctx context.Context) {
	t.Helper()
	text := queryText(t, ctx, "body")
	if match := nullishRE.FindString(text); match != "" {
		t.Errorf("页面上出现了 %q：%q", match, text)
	}
}

// TestRenderWalkthrough checks every row of the walkthrough table and the
// remaining blocks of the walkthrough sample.
func TestRenderWalkthrough(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "example/app")

	waiting := queryText(t, ctx, `#waiting [data-id="1"]`)
	for _, want := range []string{
		"example/app", "要决定", "是否部署到测试环境",
		"单元 19 已经通过本地核对", "部署到测试环境", "只在本地核对",
		"单元 19", "已等 3 小时",
	} {
		assertContains(t, waiting, want, "等人处理")
	}
	contextText := queryText(t, ctx, `#waiting [data-id="1"] .context`)
	assertContains(t, contextText, "还剩测试环境。\n部署要占用测试环境", "背景")
	if whiteSpace := evalValue[string](t, ctx, `getComputedStyle(document.querySelector('#waiting .context')).whiteSpace`); whiteSpace != "pre-wrap" {
		t.Errorf("多行文字的 white-space = %q，应为 pre-wrap", whiteSpace)
	}

	task := queryText(t, ctx, `#active [data-id="9"]`)
	for _, want := range []string{
		"任务 9", "交付 Dashboard 网页", "example/app#9",
		"owner：architect", "6 个单元，2 个已落地",
	} {
		assertContains(t, task, want, "任务 9")
	}

	unitLines := map[string]string{
		"12": "已上车，engineer-1，40 分钟，平时 45 分钟",
		"17": "进行中，engineer-2，1 小时 20 分，平时暂无",
		"18": "已派发，engineer-2，等单元 17 落地",
		"19": "已派发，engineer-1，等人决定：是否部署到测试环境",
	}
	for id, want := range unitLines {
		got := queryText(t, ctx, fmt.Sprintf(`#active [data-id="9"] [data-id="%s"] .line`, id))
		if got != want {
			t.Errorf("单元 %s 的一行 = %q，应为 %q", id, got, want)
		}
	}
	unit18 := queryText(t, ctx, `#active [data-id="9"] [data-id="18"]`)
	assertNotContains(t, unit18, "平时", "单元 18")
	assertNotContains(t, unit18, "分钟", "单元 18")
	assertNotContains(t, unit18, "小时", "单元 18")

	unit21 := queryText(t, ctx, `#active [data-id="21"]`)
	assertContains(t, unit21, "进行中，engineer-1，2 小时，平时 1 小时", "单元 21")
	afterTasks := evalValue[bool](t, ctx, `(() => {
		const task = document.querySelector('#active [data-id="9"]');
		const unit = document.querySelector('#active [data-id="21"]');
		return Boolean(task && unit && !task.contains(unit) && (task.compareDocumentPosition(unit) & Node.DOCUMENT_POSITION_FOLLOWING));
	})()`)
	if !afterTasks {
		t.Error("没有上级的单元 21 应排在任务 9 之后")
	}

	anomaly := queryText(t, ctx, `#anomalies [data-id="3"]`)
	for _, want := range []string{"issue #57 没有登记", "1 小时前发现", "异常：issue 没有登记"} {
		assertContains(t, anomaly, want, "异常")
	}

	stats := queryText(t, ctx, `#stats [data-project="example/app"]`)
	for _, want := range []string{
		"example/app", "各阶段用时", "单元，进行中", "中位数 1 小时，12 次",
		"退回次数", "3 次", "CI 耗时", "中位数 10 分钟，20 次",
		"token 用量", "120000",
	} {
		assertContains(t, stats, want, "统计")
	}
	assertNotContains(t, stats, "进行中之后", "统计")

	finished := queryText(t, ctx, `#finished [data-id="13"]`)
	for _, want := range []string{
		"单元 13", "浏览器测试装置", "已落地",
		"结束于 2026-12-16 15:45:00", "18 小时 15 分前",
	} {
		assertContains(t, finished, want, "最近完成")
	}

	decision := queryText(t, ctx, `#decisions [data-id="9"]`)
	for _, want := range []string{
		"统计的走势图用什么画？", "用 SVG 内联生成", "用 Canvas 绘制",
		"理由", "也不需要额外的依赖", "撤销的办法", "改回 Canvas 绘制，重写 trend.js。",
		"architect", "2026-12-17 08:00:00", "单元 17",
	} {
		assertContains(t, decision, want, "最近决策")
	}
	serviceDecision := queryText(t, ctx, `#decisions [data-id="8"]`)
	for _, want := range []string{"服务", "无所属条目"} {
		assertContains(t, serviceDecision, want, "最近决策 8")
	}

	session := queryText(t, ctx, `#sessions [data-name="engineer-1"]`)
	for _, want := range []string{
		"engineer-1", "2026-12-17 09:55:00", "2026-12-16 09:00:00",
		"作为 owner 负责的单元（0）", "作为 assignee 负责的单元（3）",
		"单元 12", "单元 19", "单元 21",
	} {
		assertContains(t, session, want, "会话 engineer-1")
	}

	assertNoNullish(t, ctx)
}

// TestRenderBoardedUnit checks that a boarded unit shows only its status,
// session, time in that state and usual time.
func TestRenderBoardedUnit(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "example/app")

	line := queryText(t, ctx, `#active [data-id="12"] .line`)
	const want = "已上车，engineer-1，40 分钟，平时 45 分钟"
	if line != want {
		t.Errorf("已上车单元的一行 = %q，应为 %q", line, want)
	}
	unit := queryText(t, ctx, `#active [data-id="12"]`)
	for _, forbidden := range []string{"合并列车", "排队", "检查结果", "merge-train"} {
		assertNotContains(t, unit, forbidden, "已上车单元")
	}
}

// TestRenderEmptyBlocks checks that every block of an empty response shows a
// heading and the empty marker without any item.
func TestRenderEmptyBlocks(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "empty", "")

	sections := map[string]string{
		"waiting":   "等人处理",
		"active":    "正在进行",
		"anomalies": "异常",
		"stats":     "统计",
		"finished":  "最近完成",
		"decisions": "最近决策",
		"sessions":  "会话",
	}
	for id, title := range sections {
		text := queryText(t, ctx, "#"+id)
		assertContains(t, text, title, "区块 "+id)
		empties := attrTexts(t, ctx, fmt.Sprintf("#%s [data-empty]", id))
		if !slices.Equal(empties, []string{"没有"}) {
			t.Errorf("区块 %s 的空标记 = %v，应为 [没有]", id, empties)
		}
		if n := countNodes(t, ctx, fmt.Sprintf("#%s [data-id], #%s [data-name], #%s [data-project]", id, id, id)); n != 0 {
			t.Errorf("区块 %s 不该有内容项，实际 %d 个", id, n)
		}
	}
	assertNoNullish(t, ctx)
}

func attrTexts(t *testing.T, ctx context.Context, selector string) []string {
	t.Helper()
	expr := fmt.Sprintf(
		`Array.from(document.querySelectorAll(%s)).map(el => el.textContent)`,
		jsLiteral(selector),
	)
	return evalValue[[]string](t, ctx, expr)
}

// TestRenderNullFields checks that null fields and an empty options list have
// their own wording and no null, undefined or NaN appears on the page.
func TestRenderNullFields(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	const data = `{
		"now": "2026-12-17T10:00:00+08:00",
		"projects": ["example/app"],
		"waiting": [{
			"project": "example/app", "id": 1, "kind": "blocker",
			"question": "需要决定", "context": "", "options": [],
			"recommendation": null, "raised_by": null,
			"raised_at": "2026-12-17T09:00:00+08:00", "item": null
		}],
		"active": {
			"tasks": [{
				"project": "example/app",
				"item": {"id": 5, "kind": "task", "title": "没有 owner 的任务", "issue": null, "status": "进行中"},
				"owner": null, "summary": null,
				"units": [{
					"project": "example/app",
					"item": {"id": 6, "kind": "unit", "title": "没有会话的单元", "issue": null, "status": "已派发"},
					"session": null, "session_role": null,
					"status_at": "2026-12-17T09:00:00+08:00",
					"usual_seconds": null, "usual_count": 0, "blocked": []
				}]
			}],
			"units": []
		},
		"anomalies": [{
			"project": "example/app", "id": 1, "kind": "overdue", "item": null,
			"text": "有一条异常", "since": "2026-12-17T09:00:00+08:00", "recipients": []
		}],
		"stats": [],
		"finished": [],
		"decisions": [{
			"project": "example/app", "id": 2, "question": "问题",
			"options": [], "choice": "", "reason": "", "undo": "",
			"by": null, "at": "2026-12-17T09:30:00+08:00", "item": null
		}],
		"sessions": [{
			"name": "engineer-new", "owner_units": [], "assignee_units": [],
			"last_recorded": null, "registered_at": "2026-12-17T09:00:00+08:00"
		}]
	}`
	renderJSON(t, ctx, []byte(data), "example/app")

	waiting := queryText(t, ctx, `#waiting [data-id="1"]`)
	for _, want := range []string{"要解决", "无所属条目", "没有选项", "暂无", "未指定会话", "已等 1 小时"} {
		assertContains(t, waiting, want, "等人处理")
	}
	task := queryText(t, ctx, `#active [data-id="5"]`)
	for _, want := range []string{"owner：未指定", "暂无"} {
		assertContains(t, task, want, "任务 5")
	}
	unitLine := queryText(t, ctx, `#active [data-id="6"] .line`)
	const wantLine = "已派发，未指定会话，1 小时，平时暂无"
	if unitLine != wantLine {
		t.Errorf("单元 6 的一行 = %q，应为 %q", unitLine, wantLine)
	}
	anomaly := queryText(t, ctx, `#anomalies [data-id="1"]`)
	for _, want := range []string{"无所属条目", "接收者", "没有", "1 小时前发现"} {
		assertContains(t, anomaly, want, "异常")
	}
	decision := queryText(t, ctx, `#decisions [data-id="2"]`)
	for _, want := range []string{"没有选项", "未指定会话", "无所属条目", "2026-12-17 09:30:00"} {
		assertContains(t, decision, want, "最近决策")
	}
	session := queryText(t, ctx, `#sessions [data-name="engineer-new"]`)
	for _, want := range []string{"最近一次登记", "还没有", "登记名字的时间", "2026-12-17 09:00:00"} {
		assertContains(t, session, want, "会话")
	}
	if got := attrTexts(t, ctx, `#sessions [data-name="engineer-new"] dt`); !slices.Equal(got, []string{"最近一次登记", "登记名字的时间"}) {
		t.Errorf("会话的字段标签 = %v，应为 [最近一次登记 登记名字的时间]", got)
	}
	assertNoNullish(t, ctx)
}

// TestRenderEscapesUntrustedText checks that HTML and quotes from the data are
// shown as literal text and no element or script is created from them.
func TestRenderEscapesUntrustedText(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	const (
		evilScript = `<script>window.__xss = "script"</script>`
		evilImg    = `<img src=x onerror="window.__xss = 'img'">`
		quoted     = `引号 "双引号" 和 '单引号' <b>粗体</b>`
	)
	unitItem := func(id int, title string) map[string]any {
		return map[string]any{"id": id, "kind": "unit", "title": title, "issue": evilImg, "status": "进行中"}
	}
	data := map[string]any{
		"now":      "2026-12-17T10:00:00+08:00",
		"projects": []any{"example/app"},
		"waiting": []any{map[string]any{
			"project": "example/app", "id": 1, "kind": "decision",
			"question": evilScript, "context": evilImg + "\n第二行",
			"options": []any{evilScript, quoted}, "recommendation": evilImg,
			"raised_by": evilScript, "raised_at": "2026-12-17T09:00:00+08:00",
			"item": unitItem(19, evilScript),
		}},
		"active": map[string]any{
			"tasks": []any{map[string]any{
				"project": "example/app",
				"item":    map[string]any{"id": 9, "kind": "task", "title": evilImg, "issue": "example/app#9", "status": "进行中"},
				"owner":   evilScript, "summary": quoted,
				"units": []any{map[string]any{
					"project": "example/app", "item": unitItem(12, evilScript),
					"session": "engineer-1", "session_role": "assignee",
					"status_at":     "2026-12-17T09:00:00+08:00",
					"usual_seconds": 3600, "usual_count": 5,
					"blocked": []any{map[string]any{"kind": "dependency", "text": evilImg}},
				}},
			}},
			"units": []any{},
		},
		"anomalies": []any{map[string]any{
			"project": "example/app", "id": 1, "kind": "overdue", "item": nil,
			"text": evilScript, "since": "2026-12-17T09:00:00+08:00",
			"recipients": []any{evilImg},
		}},
		"stats":    []any{},
		"finished": []any{},
		"decisions": []any{map[string]any{
			"project": "example/app", "id": 9, "question": evilScript,
			"options": []any{evilImg}, "choice": quoted, "reason": evilScript,
			"undo": evilImg, "by": evilScript, "at": "2026-12-17T08:00:00+08:00",
			"item": unitItem(17, evilScript),
		}},
		"sessions": []any{map[string]any{
			"name": evilScript, "owner_units": []any{},
			"assignee_units": []any{map[string]any{"project": "example/app", "item": unitItem(21, evilImg)}},
			"last_recorded":  nil, "registered_at": "2026-12-16T09:00:00+08:00",
		}},
	}
	renderValue(t, ctx, data, "example/app")

	if executed := evalValue[bool](t, ctx, `typeof window.__xss !== "undefined"`); executed {
		t.Error("数据中的脚本被执行了")
	}
	if n := countNodes(t, ctx, "main script, main img, main b"); n != 0 {
		t.Errorf("数据中的 HTML 被插入成了元素，共 %d 个", n)
	}
	text := queryText(t, ctx, "main")
	for _, want := range []string{evilScript, evilImg, quoted, "第二行"} {
		assertContains(t, text, want, "页面文字")
	}
	if got := queryText(t, ctx, "#waiting .question"); got != evilScript {
		t.Errorf("问题原样显示 = %q，应为 %q", got, evilScript)
	}
	if got := queryText(t, ctx, "#waiting .context"); got != evilImg+"\n第二行" {
		t.Errorf("背景原样显示 = %q，应为 %q", got, evilImg+"\n第二行")
	}
}

type detailState struct {
	Open    bool    `json:"open"`
	ScrollY float64 `json:"scrollY"`
	Focus   string  `json:"focus"`
}

// TestRenderPreservesOpenDetailsFocusAndScroll checks that an expanded group,
// keyboard focus and scroll position survive a render with new data.
func TestRenderPreservesOpenDetailsFocusAndScroll(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(600, 250)); err != nil {
		t.Fatalf("设置视口失败：%v", err)
	}
	renderSample(t, ctx, "walkthrough", "example/app")

	before := evalValue[detailState](t, ctx, `(() => {
		const d = Array.from(document.querySelectorAll('#sessions details[data-key]'))
			.find(el => el.dataset.key === 'session:engineer-1:assignee');
		if (!d) return { open: false, scrollY: 0, focus: '' };
		const summary = d.querySelector('summary');
		summary.click();
		summary.focus();
		window.scrollTo(0, 120);
		return {
			open: d.open,
			scrollY: window.scrollY,
			focus: document.activeElement && document.activeElement.dataset ? (document.activeElement.dataset.focusKey || '') : '',
		};
	})()`)
	if !before.Open {
		t.Fatal("没有展开会话下的单元列表")
	}
	if before.Focus != "session:engineer-1:assignee" {
		t.Fatalf("焦点 = %q，应为 %q", before.Focus, "session:engineer-1:assignee")
	}
	if before.ScrollY <= 0 {
		t.Fatalf("页面没有滚动，scrollY = %v", before.ScrollY)
	}

	var data map[string]any
	if err := json.Unmarshal(sample(t, "walkthrough"), &data); err != nil {
		t.Fatalf("解析走查样本失败：%v", err)
	}
	active := data["active"].(map[string]any)
	tasks := active["tasks"].([]any)
	tasks[0].(map[string]any)["summary"] = "7 个单元，2 个已落地"
	renderValue(t, ctx, data, "example/app")

	after := evalValue[detailState](t, ctx, `(() => {
		const d = Array.from(document.querySelectorAll('#sessions details[data-key]'))
			.find(el => el.dataset.key === 'session:engineer-1:assignee');
		return {
			open: Boolean(d && d.open),
			scrollY: window.scrollY,
			focus: document.activeElement && document.activeElement.dataset ? (document.activeElement.dataset.focusKey || '') : '',
		};
	})()`)
	if !after.Open {
		t.Error("重新渲染后展开的内容折叠了")
	}
	if after.Focus != before.Focus {
		t.Errorf("重新渲染后焦点 = %q，应为 %q", after.Focus, before.Focus)
	}
	if after.ScrollY != before.ScrollY {
		t.Errorf("重新渲染后 scrollY = %v，应为 %v", after.ScrollY, before.ScrollY)
	}
	if summary := queryText(t, ctx, `#active [data-id="9"] .summary`); summary != "7 个单元，2 个已落地" {
		t.Errorf("重新渲染后的汇总 = %q，应为新数据", summary)
	}
}

// TestRenderDurationTiers checks every duration tier, its boundaries and
// elapsed time across different RFC 3339 offsets.
func TestRenderDurationTiers(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	const nowText = "2026-12-17T10:00:00+08:00"
	now, err := time.Parse(time.RFC3339, nowText)
	if err != nil {
		t.Fatalf("解析 now 失败：%v", err)
	}
	cases := []struct {
		seconds int64
		want    string
	}{
		{0, "不到 1 分钟"},
		{59, "不到 1 分钟"},
		{60, "1 分钟"},
		{61, "1 分钟"},
		{119, "1 分钟"},
		{3599, "59 分钟"},
		{3600, "1 小时"},
		{3601, "1 小时"},
		{3659, "1 小时"},
		{3660, "1 小时 1 分"},
		{5400, "1 小时 30 分"},
		{86399, "23 小时 59 分"},
		{86400, "1 天"},
		{86460, "1 天"},
		{90000, "1 天 1 小时"},
		{172800, "2 天"},
		{190800, "2 天 5 小时"},
		{259199, "2 天 23 小时"},
	}
	anomalies := make([]any, 0, len(cases)+2)
	for i, tc := range cases {
		anomalies = append(anomalies, map[string]any{
			"project": "example/app", "id": i + 1, "kind": "overdue", "item": nil,
			"text":       fmt.Sprintf("case %d", i+1),
			"since":      now.Add(-time.Duration(tc.seconds) * time.Second).Format(time.RFC3339),
			"recipients": []any{},
		})
	}
	offsetCases := []struct {
		since string
		want  string
	}{
		{"2026-12-16T21:00:00-05:00", "不到 1 分钟前发现"},
		{"2026-12-16T20:00:00-05:00", "1 小时前发现"},
	}
	for i, tc := range offsetCases {
		anomalies = append(anomalies, map[string]any{
			"project": "example/app", "id": len(cases) + i + 1, "kind": "overdue", "item": nil,
			"text": "offset", "since": tc.since, "recipients": []any{},
		})
	}
	renderValue(t, ctx, map[string]any{
		"now": nowText, "projects": []any{"example/app"},
		"waiting":   []any{},
		"active":    map[string]any{"tasks": []any{}, "units": []any{}},
		"anomalies": anomalies, "stats": []any{}, "finished": []any{},
		"decisions": []any{}, "sessions": []any{},
	}, "example/app")

	for i, tc := range cases {
		selector := fmt.Sprintf(`#anomalies [data-id="%d"] .since`, i+1)
		got := queryText(t, ctx, selector)
		if want := tc.want + "前发现"; got != want {
			t.Errorf("时长 %d 秒：显示 %q，应为 %q", tc.seconds, got, want)
		}
	}
	for i, tc := range offsetCases {
		selector := fmt.Sprintf(`#anomalies [data-id="%d"] .since`, len(cases)+i+1)
		if got := queryText(t, ctx, selector); got != tc.want {
			t.Errorf("异时区时刻 %s：显示 %q，应为 %q", tc.since, got, tc.want)
		}
	}
}

// TestRenderLiteralTimes checks that timestamps are displayed from their
// literal RFC 3339 date and time without timezone conversion.
func TestRenderLiteralTimes(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	data := map[string]any{
		"now":       "2026-12-17T10:00:00+08:00",
		"projects":  []any{"example/app"},
		"waiting":   []any{},
		"active":    map[string]any{"tasks": []any{}, "units": []any{}},
		"anomalies": []any{},
		"stats":     []any{},
		"finished": []any{map[string]any{
			"project":  "example/app",
			"item":     map[string]any{"id": 13, "kind": "unit", "title": "单元", "issue": nil, "status": "已落地"},
			"ended_at": "2026-12-16T15:45:00+08:00",
		}},
		"decisions": []any{map[string]any{
			"project": "example/app", "id": 9, "question": "时间", "options": []any{},
			"choice": "选择", "reason": "理由", "undo": "撤销", "by": "architect",
			"at": "2026-12-17T08:00:00-05:00", "item": nil,
		}},
		"sessions": []any{map[string]any{
			"name": "engineer-1", "owner_units": []any{}, "assignee_units": []any{},
			"last_recorded": "2026-12-17T09:55:00+08:00",
			"registered_at": "2026-12-16T09:00:00+08:00",
		}},
	}
	renderValue(t, ctx, data, "example/app")

	if got := queryText(t, ctx, `#decisions [data-id="9"] .at`); got != "2026-12-17 08:00:00" {
		t.Errorf("决策时间 = %q，应为字面日期和时间", got)
	}
	if got := queryText(t, ctx, `#finished [data-id="13"] .time`); got != "2026-12-16 15:45:00" {
		t.Errorf("结束时间 = %q，应为字面日期和时间", got)
	}
	if got := queryText(t, ctx, `#finished [data-id="13"] .elapsed`); got != "18 小时 15 分前" {
		t.Errorf("结束多久 = %q", got)
	}
	if got := queryText(t, ctx, `#sessions [data-name="engineer-1"] .last-recorded`); got != "2026-12-17 09:55:00" {
		t.Errorf("最近一次登记 = %q", got)
	}
	if got := queryText(t, ctx, `#sessions [data-name="engineer-1"] .registered`); got != "2026-12-16 09:00:00" {
		t.Errorf("登记名字时间 = %q", got)
	}
}

type viewportMetrics struct {
	ScrollWidth     int `json:"scrollWidth"`
	BodyScrollWidth int `json:"bodyScrollWidth"`
	InnerWidth      int `json:"innerWidth"`
}

// TestRenderLongTextAt360 checks that long unbroken text does not make the page
// wider than a 360 pixel viewport.
func TestRenderLongTextAt360(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(360, 800)); err != nil {
		t.Fatalf("设置视口失败：%v", err)
	}
	long := strings.Repeat("a", 400)
	longURL := "https://example.com/" + strings.Repeat("b", 300)
	unitItem := func(id int, title string) map[string]any {
		return map[string]any{"id": id, "kind": "unit", "title": title, "issue": longURL, "status": "进行中"}
	}
	data := map[string]any{
		"now":      "2026-12-17T10:00:00+08:00",
		"projects": []any{"example/app"},
		"waiting": []any{map[string]any{
			"project": "example/app", "id": 1, "kind": "decision",
			"question": long, "context": longURL, "options": []any{long, longURL},
			"recommendation": longURL, "raised_by": long,
			"raised_at": "2026-12-17T09:00:00+08:00",
			"item":      unitItem(19, long),
		}},
		"active": map[string]any{
			"tasks": []any{map[string]any{
				"project": "example/app",
				"item":    map[string]any{"id": 9, "kind": "task", "title": long, "issue": longURL, "status": "进行中"},
				"owner":   long, "summary": longURL,
				"units": []any{map[string]any{
					"project": "example/app", "item": unitItem(12, long),
					"session": long, "session_role": "assignee",
					"status_at":     "2026-12-17T09:00:00+08:00",
					"usual_seconds": 3600, "usual_count": 5, "blocked": []any{},
				}},
			}},
			"units": []any{},
		},
		"anomalies": []any{map[string]any{
			"project": "example/app", "id": 1, "kind": "overdue", "item": nil,
			"text": longURL, "since": "2026-12-17T09:00:00+08:00", "recipients": []any{long},
		}},
		"stats": []any{map[string]any{
			"project": "example/app", "phases": []any{},
			"returned": map[string]any{"count": 0, "trend": []any{}},
			"ci":       map[string]any{"median_seconds": nil, "count": 0, "trend": []any{}},
			"tokens":   map[string]any{"sum": 0, "trend": []any{}},
		}},
		"finished": []any{map[string]any{
			"project": "example/app", "item": unitItem(13, long),
			"ended_at": "2026-12-16T15:45:00+08:00",
		}},
		"decisions": []any{map[string]any{
			"project": "example/app", "id": 9, "question": long,
			"options": []any{longURL}, "choice": long, "reason": longURL,
			"undo": long, "by": long, "at": "2026-12-17T08:00:00+08:00",
			"item": unitItem(17, long),
		}},
		"sessions": []any{map[string]any{
			"name": "session-" + long, "owner_units": []any{},
			"assignee_units": []any{map[string]any{"project": "example/app", "item": unitItem(21, long)}},
			"last_recorded":  nil, "registered_at": "2026-12-16T09:00:00+08:00",
		}},
	}
	renderValue(t, ctx, data, "example/app")

	metrics := evalValue[viewportMetrics](t, ctx, `(() => ({
		scrollWidth: document.documentElement.scrollWidth,
		bodyScrollWidth: document.body.scrollWidth,
		innerWidth: window.innerWidth,
	}))()`)
	if metrics.InnerWidth != 360 {
		t.Errorf("视口宽 = %d，应为 360", metrics.InnerWidth)
	}
	if metrics.ScrollWidth > metrics.InnerWidth {
		t.Errorf("页面 scrollWidth = %d，大于视口宽 %d", metrics.ScrollWidth, metrics.InnerWidth)
	}
	if metrics.BodyScrollWidth > metrics.InnerWidth {
		t.Errorf("body scrollWidth = %d，大于视口宽 %d", metrics.BodyScrollWidth, metrics.InnerWidth)
	}
	if got := queryText(t, ctx, "#waiting .question"); got != long {
		t.Errorf("长标题没有原样显示")
	}
}

// TestRenderKeepsJSONOrder checks that sections and entries are displayed in
// the order the JSON gives without re-sorting.
func TestRenderKeepsJSONOrder(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	waiting := func(id int) map[string]any {
		return map[string]any{
			"project": "example/app", "id": id, "kind": "decision",
			"question": fmt.Sprintf("q%d", id), "context": "", "options": []any{},
			"recommendation": "", "raised_by": "architect",
			"raised_at": "2026-12-17T09:00:00+08:00", "item": nil,
		}
	}
	task := func(id int) map[string]any {
		return map[string]any{
			"project": "example/app",
			"item":    map[string]any{"id": id, "kind": "task", "title": "任务", "issue": nil, "status": "进行中"},
			"owner":   "architect", "summary": "", "units": []any{},
		}
	}
	unit := func(id int) map[string]any {
		return map[string]any{
			"project": "example/app",
			"item":    map[string]any{"id": id, "kind": "unit", "title": "单元", "issue": nil, "status": "进行中"},
			"session": "engineer-1", "session_role": "assignee",
			"status_at": "2026-12-17T09:00:00+08:00", "usual_seconds": 3600,
			"usual_count": 5, "blocked": []any{},
		}
	}
	anomaly := func(id int) map[string]any {
		return map[string]any{
			"project": "example/app", "id": id, "kind": "overdue", "item": nil,
			"text": fmt.Sprintf("a%d", id), "since": "2026-12-17T09:00:00+08:00", "recipients": []any{},
		}
	}
	stats := func(project string) map[string]any {
		return map[string]any{"project": project, "phases": []any{}}
	}
	finished := func(id int) map[string]any {
		return map[string]any{
			"project":  "example/app",
			"item":     map[string]any{"id": id, "kind": "unit", "title": "单元", "issue": nil, "status": "已落地"},
			"ended_at": "2026-12-16T09:00:00+08:00",
		}
	}
	decision := func(id int) map[string]any {
		return map[string]any{
			"project": "example/app", "id": id, "question": "问题",
			"options": []any{}, "choice": "", "reason": "", "undo": "",
			"by": "architect", "at": "2026-12-17T09:00:00+08:00", "item": nil,
		}
	}
	session := func(name string) map[string]any {
		return map[string]any{
			"name": name, "owner_units": []any{}, "assignee_units": []any{},
			"last_recorded": nil, "registered_at": "2026-12-16T09:00:00+08:00",
		}
	}
	data := map[string]any{
		"now":       "2026-12-17T10:00:00+08:00",
		"projects":  []any{"example/app"},
		"waiting":   []any{waiting(5), waiting(2), waiting(9)},
		"active":    map[string]any{"tasks": []any{task(8), task(3)}, "units": []any{unit(7), unit(1)}},
		"anomalies": []any{anomaly(9), anomaly(4), anomaly(6)},
		"stats":     []any{stats("z/proj"), stats("a/proj")},
		"finished":  []any{finished(10), finished(2), finished(5)},
		"decisions": []any{decision(4), decision(1)},
		"sessions":  []any{session("zeta"), session("alpha"), session("mike")},
	}
	renderValue(t, ctx, data, "example/app")

	check := func(name, selector, attr string, want []string) {
		t.Helper()
		if got := attrValues(t, ctx, selector, attr); !slices.Equal(got, want) {
			t.Errorf("%s 顺序 = %v，应为 %v", name, got, want)
		}
	}
	check("等人处理", "#waiting [data-id]", "id", []string{"5", "2", "9"})
	check("正在进行", "#active [data-id]", "id", []string{"8", "3", "7", "1"})
	check("异常", "#anomalies [data-id]", "id", []string{"9", "4", "6"})
	check("统计", "#stats [data-project]", "project", []string{"z/proj", "a/proj"})
	check("最近完成", "#finished [data-id]", "id", []string{"10", "2", "5"})
	check("最近决策", "#decisions [data-id]", "id", []string{"4", "1"})
	check("会话", "#sessions [data-name]", "name", []string{"zeta", "alpha", "mike"})

	gotSections := evalValue[[]string](t, ctx, `Array.from(document.querySelectorAll("main section")).map(el => el.id)`)
	wantSections := []string{"waiting", "active", "anomalies", "stats", "finished", "decisions", "sessions"}
	if !slices.Equal(gotSections, wantSections) {
		t.Errorf("区块次序 = %v，应为 %v", gotSections, wantSections)
	}
}

type projectItemText struct {
	Project string  `json:"project"`
	Text    *string `json:"text"`
}

func assertOwnProject(t *testing.T, context string, items []projectItemText) {
	t.Helper()
	if len(items) == 0 {
		t.Fatalf("%s：没有找到任何区块项", context)
	}
	for _, item := range items {
		if item.Project == "" {
			t.Errorf("%s：有一项没有 data-project", context)
			continue
		}
		if item.Text == nil {
			t.Errorf("%s：项目 %q 的项没有自己的 .project 元素", context, item.Project)
			continue
		}
		if *item.Text != item.Project {
			t.Errorf("%s：自身的 .project 文字 = %q，应为 %q", context, *item.Text, item.Project)
		}
	}
}

// TestRenderWritesProjectOnEveryItem checks that every block item shows its
// own project element with its project name even when only one project is displayed.
func TestRenderWritesProjectOnEveryItem(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "example/app")

	items := evalValue[[]projectItemText](t, ctx, `Array.from(document.querySelectorAll(
		'#waiting [data-id], #active [data-id], #anomalies [data-id], #finished [data-id], #decisions [data-id]'
	)).map(el => {
		const project = el.querySelector(':scope > .meta > .project');
		return { project: el.dataset.project || '', text: project ? project.textContent : null };
	})`)
	assertOwnProject(t, "各区块项", items)

	stats := evalValue[[]projectItemText](t, ctx, `Array.from(document.querySelectorAll('#stats [data-project]')).map(el => {
		const project = el.querySelector('.stats-project');
		return { project: el.dataset.project || '', text: project ? project.textContent : null };
	})`)
	assertOwnProject(t, "统计", stats)

	refs := evalValue[[]projectItemText](t, ctx, `Array.from(document.querySelectorAll('#sessions .unit-ref')).map(el => {
		const project = el.querySelector(':scope > .project');
		return { project: el.dataset.project || '', text: project ? project.textContent : null };
	})`)
	assertOwnProject(t, "会话下的单元", refs)
}

// TestRenderWaitingAndDecisionsShowRequiredFields checks that the fields
// required for waiting items and decisions are visible without expanding and
// compare by field class against the sample values.
func TestRenderWaitingAndDecisionsShowRequiredFields(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "example/app")

	fold := evalValue[map[string]int](t, ctx, `(() => {
		const hidden = Array.from(document.querySelectorAll('#waiting [data-id], #decisions [data-id]'))
			.filter(el => el.getClientRects().length === 0).length;
		const details = document.querySelectorAll('#waiting details, #decisions details').length;
		return { hidden: hidden, details: details };
	})()`)
	if fold["hidden"] != 0 {
		t.Errorf("%d 个等人处理或决策的条目不可见", fold["hidden"])
	}
	if fold["details"] != 0 {
		t.Errorf("等人处理或决策里有 %d 个折叠元素", fold["details"])
	}

	waitingLabels := attrTexts(t, ctx, `#waiting [data-id="1"] dt`)
	wantWaitingLabels := []string{"背景", "选项", "建议", "提出的会话", "所属条目", "等待"}
	if !slices.Equal(waitingLabels, wantWaitingLabels) {
		t.Errorf("等人处理的字段标签 = %v，应为 %v", waitingLabels, wantWaitingLabels)
	}
	waitingFields := map[string]string{
		".context":        "单元 19 已经通过本地核对，还剩测试环境。\n部署要占用测试环境约 10 分钟，之后由工程师再核对一次接口。",
		".recommendation": "部署到测试环境",
		".raised-by":      "architect",
		".waited":         "已等 3 小时",
	}
	for selector, want := range waitingFields {
		if got := queryText(t, ctx, `#waiting [data-id="1"] `+selector); got != want {
			t.Errorf("等人处理 %s = %q，应为 %q", selector, got, want)
		}
	}
	if got := attrTexts(t, ctx, `#waiting [data-id="1"] .options li`); !slices.Equal(got, []string{"部署到测试环境", "只在本地核对"}) {
		t.Errorf("等人处理的选项 = %v，应为 [部署到测试环境 只在本地核对]", got)
	}
	assertContains(t, queryText(t, ctx, `#waiting [data-id="1"] .item-field`), "单元 19", "等人处理的所属条目")

	decisionLabels := attrTexts(t, ctx, `#decisions [data-id="9"] dt`)
	wantDecisionLabels := []string{"选项", "选择", "理由", "撤销的办法", "登记的会话", "时间", "所属条目"}
	if !slices.Equal(decisionLabels, wantDecisionLabels) {
		t.Errorf("最近决策的字段标签 = %v，应为 %v", decisionLabels, wantDecisionLabels)
	}
	decisionFields := map[string]string{
		".choice": "用 SVG 内联生成",
		".reason": "走势点少，SVG 便于加文字替代和跟随深浅色。\n也不需要额外的依赖。",
		".undo":   "改回 Canvas 绘制，重写 trend.js。",
		".by":     "architect",
		".at":     "2026-12-17 08:00:00",
	}
	for selector, want := range decisionFields {
		if got := queryText(t, ctx, `#decisions [data-id="9"] `+selector); got != want {
			t.Errorf("最近决策 %s = %q，应为 %q", selector, got, want)
		}
	}
	if got := attrTexts(t, ctx, `#decisions [data-id="9"] .options li`); !slices.Equal(got, []string{"用 SVG 内联生成", "用 Canvas 绘制"}) {
		t.Errorf("最近决策的选项 = %v，应为 [用 SVG 内联生成 用 Canvas 绘制]", got)
	}
	assertContains(t, queryText(t, ctx, `#decisions [data-id="9"] .item-field`), "单元 17", "最近决策的所属条目")

	recipients := queryText(t, ctx, `#anomalies [data-id="3"] .recipients`)
	if recipients != "architect" {
		t.Errorf("异常的接收者 = %q，应为 %q", recipients, "architect")
	}
}

type sectionHeadingState struct {
	Section  string `json:"section"`
	Labelled string `json:"labelledBy"`
	Found    bool   `json:"found"`
	Direct   bool   `json:"direct"`
	Tag      string `json:"tag"`
	Text     string `json:"text"`
	Same     bool   `json:"same"`
	Content  string `json:"content"`
}

func indexHeadings(t *testing.T) map[string]string {
	t.Helper()
	headings := map[string]string{}
	for _, match := range h2RE.FindAllSubmatch(readIndex(t), -1) {
		attrs := tagAttrs("<h2" + string(match[1]) + ">")
		id, _ := attrValue(attrs, "id")
		headings[id] = strings.TrimSpace(string(match[2]))
	}
	return headings
}

// TestRenderSectionHeadingsAndNotes checks that rendering keeps the h2 headings
// from index.html, that aria-labelledby still resolves, and that the range notes
// stay present.
func TestRenderSectionHeadingsAndNotes(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	if !evalValue[bool](t, ctx, `(() => {
		window.__headings = Array.from(document.querySelectorAll("main > section"))
			.map((section) => section.querySelector(":scope > h2"));
		return true;
	})()`) {
		t.Fatal("无法记录标题元素")
	}
	wantHeadings := indexHeadings(t)
	if len(wantHeadings) != 7 {
		t.Fatalf("index.html 里有 %d 个标题，应为 7", len(wantHeadings))
	}
	check := func(sampleName string) {
		t.Helper()
		states := evalValue[[]sectionHeadingState](t, ctx, `Array.from(document.querySelectorAll("main > section")).map((section, index) => {
			const labelledBy = section.getAttribute("aria-labelledby") || "";
			const heading = labelledBy === "" ? null : document.getElementById(labelledBy);
			return {
				section: section.id,
				labelledBy: labelledBy,
				found: heading !== null,
				direct: heading !== null && heading.parentElement === section,
				tag: heading ? heading.tagName : "",
				text: heading ? heading.textContent : "",
				same: window.__headings[index] === section.querySelector(":scope > h2"),
				content: section.textContent,
			};
		})`)
		if len(states) != 7 {
			t.Errorf("%s：区块数 = %d，应为 7", sampleName, len(states))
		}
		for _, state := range states {
			want, ok := wantHeadings[state.Labelled]
			if !ok {
				t.Errorf("%s：区块 %s 的 aria-labelledby = %q 在 index.html 中没有对应标题", sampleName, state.Section, state.Labelled)
				continue
			}
			if !state.Found {
				t.Errorf("%s：区块 %s 的 aria-labelledby 指向的 %s 找不到", sampleName, state.Section, state.Labelled)
			}
			if !state.Direct || state.Tag != "H2" {
				t.Errorf("%s：区块 %s 的标题不是本区块内的 h2（direct=%v tag=%q）", sampleName, state.Section, state.Direct, state.Tag)
			}
			if !state.Same {
				t.Errorf("%s：区块 %s 的 h2 被替换了", sampleName, state.Section)
			}
			if state.Text != want {
				t.Errorf("%s：区块 %s 标题 = %q，应为 index.html 的 %q", sampleName, state.Section, state.Text, want)
			}
			switch state.Section {
			case "stats":
				assertContains(t, state.Content, "近 30 天", sampleName+" 统计")
			case "finished":
				assertContains(t, state.Content, "7 天以内", sampleName+" 最近完成")
			case "decisions":
				assertContains(t, state.Content, "7 天以内", sampleName+" 最近决策")
			}
		}
	}
	renderSample(t, ctx, "walkthrough", "example/app")
	check("walkthrough")
	renderSample(t, ctx, "empty", "")
	check("empty")
}

// TestRenderPreservesScrollWhenRefreshingBelowStats checks that refreshing
// with the same data keeps the scroll position for sections below the statistics.
func TestRenderPreservesScrollWhenRefreshingBelowStats(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	cases := []struct {
		width, height int64
		sections      []string
	}{
		{1280, 800, []string{"finished", "decisions", "sessions"}},
		{360, 800, []string{"finished", "decisions", "sessions"}},
		{600, 250, []string{"finished", "decisions", "sessions"}},
	}
	for _, tc := range cases {
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(tc.width, tc.height)); err != nil {
			t.Fatalf("设置视口 %dx%d 失败：%v", tc.width, tc.height, err)
		}
		renderSample(t, ctx, "walkthrough", "example/app")
		for _, id := range tc.sections {
			before := evalValue[float64](t, ctx, fmt.Sprintf(`(async () => {
				const el = document.getElementById(%s);
				if (!el) return -1;
				window.scrollTo(0, el.getBoundingClientRect().top + window.scrollY);
				await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
				return window.scrollY;
			})()`, jsLiteral(id)))
			if before < 0 {
				t.Fatalf("找不到区块 %s", id)
			}
			renderSample(t, ctx, "walkthrough", "example/app")
			after := evalValue[float64](t, ctx, `(async () => {
				await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
				return window.scrollY;
			})()`)
			if math.Abs(after-before) > 1 {
				t.Errorf("视口 %dx%d 区块 %s：刷新后 scrollY 从 %v 变成 %v", tc.width, tc.height, id, before, after)
			}
		}
	}
}

type selectionState struct {
	Selected       string `json:"selected"`
	SameContext    bool   `json:"sameContext"`
	SameBodies     bool   `json:"sameBodies"`
	SameFirstNodes bool   `json:"sameFirstNodes"`
}

// TestRenderPreservesSelectionWhenContentUnchanged checks that a section whose
// displayed content is unchanged keeps its elements and the user's selection.
func TestRenderPreservesSelectionWhenContentUnchanged(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "example/app")
	before := evalValue[selectionState](t, ctx, `(() => {
		const el = document.querySelector('#waiting .context');
		window.__waitingContext = el;
		const bodies = Array.from(document.querySelectorAll('main > section'))
			.map((section) => section.querySelector('[data-section-body]') || section);
		window.__bodies = bodies;
		window.__firstNodes = bodies.map((body) => body.firstElementChild);
		const range = document.createRange();
		range.setStart(el.firstChild, 0);
		range.setEnd(el.firstChild, 12);
		const selection = window.getSelection();
		selection.removeAllRanges();
		selection.addRange(range);
		return { selected: selection.toString() };
	})()`)
	if before.Selected == "" {
		t.Fatal("没有选中任何文字")
	}

	var data map[string]any
	if err := json.Unmarshal(sample(t, "walkthrough"), &data); err != nil {
		t.Fatalf("解析走查样本失败：%v", err)
	}
	data["now"] = "2026-12-17T10:00:01+08:00"
	renderValue(t, ctx, data, "example/app")

	after := evalValue[selectionState](t, ctx, `(() => {
		const el = document.querySelector('#waiting .context');
		const bodies = Array.from(document.querySelectorAll('main > section'))
			.map((section) => section.querySelector('[data-section-body]') || section);
		const firstNodes = bodies.map((body) => body.firstElementChild);
		return {
			selected: window.getSelection().toString(),
			sameContext: el === window.__waitingContext,
			sameBodies: bodies.every((body, index) => body === window.__bodies[index]),
			sameFirstNodes: firstNodes.every((node, index) => node === window.__firstNodes[index]),
		};
	})()`)
	if after.Selected != before.Selected {
		t.Errorf("刷新后选中的文字 = %q，应为 %q", after.Selected, before.Selected)
	}
	if !after.SameContext {
		t.Error("内容没变时 #waiting .context 元素被替换了")
	}
	if !after.SameBodies {
		t.Error("内容没变时区块容器被替换了")
	}
	if !after.SameFirstNodes {
		t.Error("内容没变时区块里的元素被替换了")
	}
}

type walkthroughStats struct {
	Stats []struct {
		Project string `json:"project"`
		Phases  []struct {
			Kind          string  `json:"kind"`
			From          string  `json:"from"`
			FromLabel     string  `json:"from_label"`
			MedianSeconds float64 `json:"median_seconds"`
			Trend         []struct {
				Date          string  `json:"date"`
				MedianSeconds float64 `json:"median_seconds"`
			} `json:"trend"`
		} `json:"phases"`
		Returned struct {
			Trend []struct {
				Date  string  `json:"date"`
				Count float64 `json:"count"`
			} `json:"trend"`
		} `json:"returned"`
		CI struct {
			Trend []struct {
				Date          string  `json:"date"`
				MedianSeconds float64 `json:"median_seconds"`
			} `json:"trend"`
		} `json:"ci"`
		Tokens struct {
			Trend []struct {
				Date string  `json:"date"`
				Sum  float64 `json:"sum"`
			} `json:"trend"`
		} `json:"tokens"`
	} `json:"stats"`
}

type renderedChart struct {
	Aria   string   `json:"aria"`
	Max    string   `json:"max"`
	Dates  []string `json:"dates"`
	Values []string `json:"values"`
	Titles []string `json:"titles"`
}

type expectedChart struct {
	label    string
	duration bool
	dates    []string
	raw      []float64
	display  []string
}

func formatPageDuration(seconds int64) string {
	if seconds < 60 {
		return "不到 1 分钟"
	}
	if seconds < 3600 {
		return fmt.Sprintf("%d 分钟", seconds/60)
	}
	if seconds < 86400 {
		hours := seconds / 3600
		minutes := (seconds % 3600) / 60
		if minutes == 0 {
			return fmt.Sprintf("%d 小时", hours)
		}
		return fmt.Sprintf("%d 小时 %d 分", hours, minutes)
	}
	days := seconds / 86400
	hours := (seconds % 86400) / 3600
	if hours == 0 {
		return fmt.Sprintf("%d 天", days)
	}
	return fmt.Sprintf("%d 天 %d 小时", days, hours)
}

func rawNumber(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64)
}

// TestRenderStatsTrends checks the data and formatting of every statistics
// chart against the walkthrough sample.
func TestRenderStatsTrends(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "example/app")

	var sampleData walkthroughStats
	if err := json.Unmarshal(sample(t, "walkthrough"), &sampleData); err != nil {
		t.Fatalf("解析走查样本失败：%v", err)
	}
	if len(sampleData.Stats) != 1 {
		t.Fatalf("走查样本有 %d 组统计，应为 1", len(sampleData.Stats))
	}
	stat := sampleData.Stats[0]
	kindNames := map[string]string{"task": "任务", "unit": "单元", "work-item": "工作项"}
	var expected []expectedChart
	for _, phase := range stat.Phases {
		label := fmt.Sprintf("%s，%s", kindNames[phase.Kind], phase.FromLabel)
		chart := expectedChart{label: label + "的用时", duration: true}
		for _, point := range phase.Trend {
			chart.dates = append(chart.dates, point.Date)
			chart.raw = append(chart.raw, point.MedianSeconds)
			chart.display = append(chart.display, formatPageDuration(int64(point.MedianSeconds)))
		}
		expected = append(expected, chart)
	}
	returned := expectedChart{label: "退回次数"}
	for _, point := range stat.Returned.Trend {
		returned.dates = append(returned.dates, point.Date)
		returned.raw = append(returned.raw, point.Count)
		returned.display = append(returned.display, rawNumber(point.Count))
	}
	expected = append(expected, returned)
	ci := expectedChart{label: "CI 耗时", duration: true}
	for _, point := range stat.CI.Trend {
		ci.dates = append(ci.dates, point.Date)
		ci.raw = append(ci.raw, point.MedianSeconds)
		ci.display = append(ci.display, formatPageDuration(int64(point.MedianSeconds)))
	}
	expected = append(expected, ci)
	tokens := expectedChart{label: "token 用量"}
	for _, point := range stat.Tokens.Trend {
		tokens.dates = append(tokens.dates, point.Date)
		tokens.raw = append(tokens.raw, point.Sum)
		tokens.display = append(tokens.display, rawNumber(point.Sum))
	}
	expected = append(expected, tokens)

	charts := evalValue[[]renderedChart](t, ctx, `Array.from(document.querySelectorAll('#stats .chart')).map((chart) => {
		const svg = chart.querySelector('svg');
		if (!svg) return { aria: '', max: '', dates: [], values: [], titles: [] };
		const max = svg.querySelector('.trend-max-label');
		return {
			aria: svg.getAttribute('aria-label') || '',
			max: max ? max.textContent : '',
			dates: Array.from(svg.querySelectorAll('circle')).map((c) => c.getAttribute('data-date') || ''),
			values: Array.from(svg.querySelectorAll('circle')).map((c) => c.getAttribute('data-value') || ''),
			titles: Array.from(svg.querySelectorAll('circle title')).map((t) => t.textContent),
		};
	})`)
	if len(charts) != len(expected) {
		t.Fatalf("统计里有 %d 张图，应为 %d", len(charts), len(expected))
	}
	for i, want := range expected {
		got := charts[i]
		if !strings.Contains(got.Aria, want.label) {
			t.Errorf("第 %d 张图的 aria-label = %q，应包含 %q", i, got.Aria, want.label)
		}
		if strings.Contains(got.Aria, "进行中之后") {
			t.Errorf("第 %d 张图的 aria-label 含有“进行中之后”：%q", i, got.Aria)
		}
		if strings.Count(got.Aria, "：") != 1 {
			t.Errorf("第 %d 张图的 aria-label 有 %d 个冒号：%q", i, strings.Count(got.Aria, "："), got.Aria)
		}
		if !slices.Equal(got.Dates, want.dates) {
			t.Errorf("第 %d 张图（%s）的日期 = %v，应为 %v", i, want.label, got.Dates, want.dates)
		}
		wantRaw := make([]string, len(want.raw))
		for j, value := range want.raw {
			wantRaw[j] = rawNumber(value)
		}
		if !slices.Equal(got.Values, wantRaw) {
			t.Errorf("第 %d 张图（%s）的数据值 = %v，应为 %v", i, want.label, got.Values, wantRaw)
		}
		wantTitles := make([]string, len(want.dates))
		for j := range want.dates {
			wantTitles[j] = want.dates[j] + "：" + want.display[j]
		}
		if !slices.Equal(got.Titles, wantTitles) {
			t.Errorf("第 %d 张图（%s）的点提示 = %v，应为 %v", i, want.label, got.Titles, wantTitles)
		}
		if len(want.dates) == 0 {
			if !strings.Contains(got.Aria, "暂无数据") {
				t.Errorf("第 %d 张图（%s）空数据的 aria-label = %q，应写明暂无数据", i, want.label, got.Aria)
			}
			continue
		}
		maxValue := want.raw[0]
		for _, value := range want.raw[1:] {
			if value > maxValue {
				maxValue = value
			}
		}
		wantMax := rawNumber(maxValue)
		if want.duration {
			wantMax = formatPageDuration(int64(maxValue))
		}
		if got.Max != wantMax {
			t.Errorf("第 %d 张图（%s）的最大值 = %q，应为 %q", i, want.label, got.Max, wantMax)
		}
		last := want.display[len(want.display)-1]
		if !strings.Contains(got.Aria, "最近一个值 "+last) {
			t.Errorf("第 %d 张图（%s）的 aria-label = %q，应写明最近一个值 %q", i, want.label, got.Aria, last)
		}
		if want.duration {
			for _, raw := range wantRaw {
				for _, text := range append(append([]string{}, got.Titles...), got.Max, got.Aria) {
					if strings.Contains(text, raw) {
						t.Errorf("第 %d 张图（%s）的显示文字 %q 出现裸秒数 %q", i, want.label, text, raw)
					}
				}
			}
		}
	}
}

// TestRenderStatsWithoutCI checks that a missing CI median shows 暂无.
func TestRenderStatsWithoutCI(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	data := map[string]any{
		"now":       "2026-12-17T10:00:00+08:00",
		"projects":  []any{"example/app"},
		"waiting":   []any{},
		"active":    map[string]any{"tasks": []any{}, "units": []any{}},
		"anomalies": []any{},
		"stats": []any{map[string]any{
			"project":  "example/app",
			"phases":   []any{},
			"returned": map[string]any{"count": 0, "trend": []any{}},
			"ci":       map[string]any{"median_seconds": nil, "count": 0, "trend": []any{}},
			"tokens":   map[string]any{"sum": 0, "trend": []any{}},
		}},
		"finished":  []any{},
		"decisions": []any{},
		"sessions":  []any{},
	}
	renderValue(t, ctx, data, "example/app")
	ciValue := evalValue[string](t, ctx, `(() => {
		const group = Array.from(document.querySelectorAll('#stats .stat-group'))
			.find((el) => el.querySelector('h4')?.textContent === 'CI 耗时');
		const value = group ? group.querySelector('.stat-value') : null;
		return value ? value.textContent : '';
	})()`)
	if ciValue != "暂无" {
		t.Errorf("没有记录时 CI 的数值 = %q，应为 暂无", ciValue)
	}
	aria := evalValue[string](t, ctx, `(() => {
		const svg = Array.from(document.querySelectorAll('#stats .chart svg'))
			.find((node) => (node.getAttribute('aria-label') || '').includes('CI 耗时'));
		return svg ? (svg.getAttribute('aria-label') || '') : '';
	})()`)
	if !strings.Contains(aria, "CI 耗时") || !strings.Contains(aria, "暂无数据") {
		t.Errorf("没有记录时 CI 图的 aria-label = %q，应写明 CI 耗时和暂无数据", aria)
	}
}

type chartDetailsState struct {
	Present  bool       `json:"present"`
	Open     bool       `json:"open"`
	FocusKey string     `json:"focusKey"`
	Rows     [][]string `json:"rows"`
	Replaced bool       `json:"replaced"`
	TokenSum string     `json:"tokenSum"`
}

// TestRenderChartDetailsAccessibleAndPreserved checks that each chart has a
// collapsed details list that keyboard and touch users can open, and that its
// open state and focus survive a refresh.
func TestRenderChartDetailsAccessibleAndPreserved(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "example/app")

	before := evalValue[chartDetailsState](t, ctx, `(() => {
		const details = document.querySelector('#stats .chart details');
		if (!details) return { present: false };
		window.__chartDetails = details;
		const summary = details.querySelector('summary');
		if (!summary) return { present: true };
		summary.click();
		summary.focus();
		return {
			present: true,
			open: details.open,
			focusKey: summary.dataset.focusKey || '',
			rows: Array.from(details.querySelectorAll('tbody tr')).map((tr) =>
				Array.from(tr.children).map((td) => td.textContent)),
		};
	})()`)
	if !before.Present {
		t.Fatal("统计图下没有可展开的明细")
	}
	if !before.Open {
		t.Error("展开明细后 details.open 为 false")
	}
	if before.FocusKey == "" {
		t.Error("明细的摘要没有 data-focus-key，刷新后无法恢复焦点")
	}
	wantRows := [][]string{{"2026-12-15", "55 分钟"}, {"2026-12-16", "1 小时"}}
	if !slices.EqualFunc(before.Rows, wantRows, slices.Equal) {
		t.Errorf("明细行 = %v，应为 %v", before.Rows, wantRows)
	}

	var data map[string]any
	if err := json.Unmarshal(sample(t, "walkthrough"), &data); err != nil {
		t.Fatalf("解析走查样本失败：%v", err)
	}
	stats := data["stats"].([]any)
	entry := stats[0].(map[string]any)
	tokens := entry["tokens"].(map[string]any)
	tokens["sum"] = float64(120001)
	renderValue(t, ctx, data, "example/app")

	after := evalValue[chartDetailsState](t, ctx, `(() => {
		const current = document.querySelector('#stats .chart details');
		const summary = current ? current.querySelector('summary') : null;
		const group = Array.from(document.querySelectorAll('#stats .stat-group'))
			.find((el) => el.querySelector('h4')?.textContent === 'token 用量');
		const value = group ? group.querySelector('.stat-value') : null;
		return {
			present: Boolean(current),
			open: Boolean(current && current.open),
			focusKey: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || '') : '',
			replaced: current !== window.__chartDetails,
			tokenSum: value ? value.textContent : '',
		};
	})()`)
	if !after.Present {
		t.Fatal("刷新后找不到统计图的明细")
	}
	if after.TokenSum != "120001" {
		t.Errorf("刷新后 token 用量 = %q，应为 120001", after.TokenSum)
	}
	if !after.Replaced {
		t.Error("统计内容变化后明细元素没有重建，测试没有验证恢复")
	}
	if !after.Open {
		t.Error("刷新后展开的明细折叠了")
	}
	if after.FocusKey != before.FocusKey {
		t.Errorf("刷新后焦点在 %q，应为 %q", after.FocusKey, before.FocusKey)
	}
}

type cardStyleState struct {
	WaitingBorder      string       `json:"waitingBorder"`
	AnomalyBorder      string       `json:"anomalyBorder"`
	AnomalyBg          string       `json:"anomalyBg"`
	FinishedBg         string       `json:"finishedBg"`
	FieldGroups        []fieldGroup `json:"fieldGroups"`
	NavDistinct        bool         `json:"navDistinct"`
	ChartHeights       []float64    `json:"chartHeights"`
	ChartTops          []float64    `json:"chartTops"`
	StatsTitleSpans    bool         `json:"statsTitleSpans"`
	StatsFirstGroupRow bool         `json:"statsFirstGroupRow"`
}

type fieldGroup struct {
	Section string    `json:"section"`
	Lefts   []float64 `json:"lefts"`
}

// TestRenderCardStylesAndFieldAlignment checks highlight styles, field column
// alignment, current-project link styling and the narrow single-column layout.
func TestRenderCardStylesAndFieldAlignment(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1280, 800)); err != nil {
		t.Fatalf("设置视口失败：%v", err)
	}
	renderSample(t, ctx, "walkthrough", "example/app")
	styles := evalValue[cardStyleState](t, ctx, `(() => {
		const waiting = document.querySelector('#waiting .waiting-item');
		const anomaly = document.querySelector('#anomalies .anomaly');
		const finished = document.querySelector('#finished .finished-item');
		const w = getComputedStyle(waiting), a = getComputedStyle(anomaly), f = getComputedStyle(finished);
		const groups = Array.from(document.querySelectorAll('.fields')).map((fields) => ({
			section: fields.closest('section').id,
			lefts: Array.from(fields.querySelectorAll('dd')).map((dd) => dd.getBoundingClientRect().left),
		}));
		const nav = document.getElementById('projects');
		const other = document.createElement('a');
		other.href = '/?project=a/b';
		other.textContent = 'a/b';
		const current = document.createElement('a');
		current.href = '/?project=c/d';
		current.textContent = 'c/d';
		current.setAttribute('aria-current', 'page');
		nav.append(other, current);
		const so = getComputedStyle(other), sc = getComputedStyle(current);
		const navDistinct = so.fontWeight !== sc.fontWeight ||
			so.textDecorationLine !== sc.textDecorationLine ||
			so.borderBottomWidth !== sc.borderBottomWidth ||
			so.borderBottomStyle !== sc.borderBottomStyle;
		const statsArticle = document.querySelector('#stats article.stats');
		const statsStyle = getComputedStyle(statsArticle);
		const statsRect = statsArticle.getBoundingClientRect();
		const statsInnerLeft = statsRect.left + parseFloat(statsStyle.paddingLeft) + parseFloat(statsStyle.borderLeftWidth);
		const statsInnerRight = statsRect.right - parseFloat(statsStyle.paddingRight) - parseFloat(statsStyle.borderRightWidth);
		const spansFull = (element) => {
			if (!element) return false;
			const rect = element.getBoundingClientRect();
			return Math.abs(rect.left - statsInnerLeft) <= 1 && Math.abs(rect.right - statsInnerRight) <= 1;
		};
		return {
			waitingBorder: w.borderLeftWidth,
			anomalyBorder: a.borderLeftWidth,
			anomalyBg: a.backgroundColor,
			finishedBg: f.backgroundColor,
			fieldGroups: groups,
			navDistinct: navDistinct,
			chartHeights: Array.from(document.querySelectorAll('#stats .chart'))
				.map((chart) => chart.getBoundingClientRect().height),
			chartTops: Array.from(document.querySelectorAll('#stats .chart'))
				.map((chart) => chart.getBoundingClientRect().top),
			statsTitleSpans: spansFull(statsArticle.querySelector(':scope > h3')),
			statsFirstGroupRow: spansFull(statsArticle.querySelector(':scope > .stat-group')),
		};
	})()`)
	if styles.WaitingBorder != "4px" {
		t.Errorf("等人处理卡片的左边线 = %q，应为 4px", styles.WaitingBorder)
	}
	if styles.AnomalyBorder != "4px" {
		t.Errorf("异常卡片的左边线 = %q，应为 4px", styles.AnomalyBorder)
	}
	if styles.AnomalyBg == styles.FinishedBg {
		t.Errorf("异常卡片的背景 = %q，与最近完成卡片相同", styles.AnomalyBg)
	}
	if !styles.NavDistinct {
		t.Error("aria-current=page 的链接与其他链接外观相同")
	}
	if len(styles.ChartHeights) == 0 {
		t.Fatal("统计里没有图表")
	}
	for i, height := range styles.ChartHeights {
		if height > 120 {
			t.Errorf("1280 宽时第 %d 张走势图高 %.1fpx，应不大于 120px", i, height)
		}
	}
	maxChartRow := 0
	for _, top := range styles.ChartTops {
		row := 0
		for _, other := range styles.ChartTops {
			if math.Abs(top-other) <= 12 {
				row++
			}
		}
		if row > maxChartRow {
			maxChartRow = row
		}
	}
	if maxChartRow < 2 {
		t.Errorf("1280 宽时每行最多 %d 张走势图，应至少两张：tops=%v", maxChartRow, styles.ChartTops)
	}
	if !styles.StatsTitleSpans {
		t.Error("1280 宽时统计的项目标题没有占满整行")
	}
	if !styles.StatsFirstGroupRow {
		t.Error("1280 宽时统计的第一组（各阶段用时）没有占满整行")
	}
	for _, group := range styles.FieldGroups {
		if len(group.Lefts) < 2 {
			continue
		}
		minLeft, maxLeft := group.Lefts[0], group.Lefts[0]
		for _, left := range group.Lefts[1:] {
			minLeft = math.Min(minLeft, left)
			maxLeft = math.Max(maxLeft, left)
		}
		if maxLeft-minLeft > 0.5 {
			t.Errorf("%s 区块同一组字段的内容左边位置不一致：%v", group.Section, group.Lefts)
		}
	}

	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(360, 800)); err != nil {
		t.Fatalf("设置视口失败：%v", err)
	}
	narrow := evalValue[struct {
		ScrollWidth int  `json:"scrollWidth"`
		InnerWidth  int  `json:"innerWidth"`
		Stacked     bool `json:"stacked"`
		SameLeft    bool `json:"sameLeft"`
	}](t, ctx, `(() => {
		const fields = document.querySelector('#decisions .fields');
		const dt = fields.querySelector('dt');
		const dd = fields.querySelector('dd');
		return {
			scrollWidth: document.documentElement.scrollWidth,
			innerWidth: window.innerWidth,
			stacked: dd.getBoundingClientRect().top >= dt.getBoundingClientRect().bottom - 1,
			sameLeft: Math.abs(dd.getBoundingClientRect().left - dt.getBoundingClientRect().left) <= 1,
		};
	})()`)
	if narrow.ScrollWidth > narrow.InnerWidth {
		t.Errorf("360 宽时 scrollWidth = %d，大于视口 %d", narrow.ScrollWidth, narrow.InnerWidth)
	}
	if !narrow.Stacked || !narrow.SameLeft {
		t.Errorf("360 宽时字段没有排成单列：stacked=%v sameLeft=%v", narrow.Stacked, narrow.SameLeft)
	}
}

// TestRenderStatusTimeOutsideLiveRegion checks that the status bar keeps the
// updating time outside the live region element.
func TestRenderStatusTimeOutsideLiveRegion(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	got := evalValue[struct {
		Role    string `json:"role"`
		HasTime bool   `json:"hasTime"`
		Sibling bool   `json:"sibling"`
	}](t, ctx, `(() => {
		const live = document.getElementById('status');
		const time = document.getElementById('status-time');
		return {
			role: live ? (live.getAttribute('role') || '') : '',
			hasTime: time !== null,
			sibling: Boolean(live && time && !live.contains(time) && live.nextElementSibling === time),
		};
	})()`)
	if got.Role != "status" {
		t.Errorf("#status role = %q，应为 status", got.Role)
	}
	if !got.HasTime || !got.Sibling {
		t.Errorf("#status-time 应是 #status 之外的同级元素：hasTime=%v sibling=%v", got.HasTime, got.Sibling)
	}
}
