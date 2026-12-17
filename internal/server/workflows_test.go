package server

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

type wfDef struct {
	ID         string           `json:"id"`
	Name       string           `json:"name"`
	Version    int              `json:"version"`
	Builtin    bool             `json:"builtin"`
	Customized bool             `json:"customized"`
	Webhook    bool             `json:"webhook"`
	Steps      []map[string]any `json:"steps"`
}

const wfBody = `{"id":"order-sync","name":"订单同步","inputs":[{"name":"names","default":"甲,乙"}],"steps":[
 {"id":"split","type":"code","code":"return inputs.names.split(',')"},
 {"id":"each","type":"loop","items":"{{steps.split}}","do":{"type":"set","vars":{"who":"{{item}}"}}},
 {"id":"fin","type":"end","output":"{{steps.each.count}}"}]}`

func TestWorkflowEditorAPI(t *testing.T) {
	ts, _ := newAccountServer(t)
	b := newBrowser(t, ts)
	b.must("POST", "/api/auth/login", `{"email":"root@corp.test","password":"rootpass1"}`, 200, nil)

	var tpls []wfDef
	b.must("GET", "/api/workflow-templates", "", 200, &tpls)
	if len(tpls) == 0 {
		t.Fatal("应有内置模板")
	}

	// 校验：不合法的定义给出原因，不报 4xx
	var v struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	b.must("POST", "/api/workflows/validate", `{"id":"x y","steps":[]}`, 200, &v)
	if v.OK || v.Error == "" {
		t.Fatalf("应校验失败：%+v", v)
	}
	b.must("POST", "/api/workflows/validate", wfBody, 200, &v)
	if !v.OK {
		t.Fatalf("应校验通过：%s", v.Error)
	}

	// 试运行草稿：不用先保存
	var run struct {
		Status string `json:"status"`
		Output any    `json:"output"`
		Test   bool   `json:"test"`
		Error  string `json:"error"`
	}
	b.must("POST", "/api/workflows/test-run", `{"definition":`+wfBody+`,"inputs":{"names":"甲,乙,丙"}}`, 200, &run)
	if run.Status != "succeeded" || !run.Test || toStr(run.Output) != "3" {
		t.Fatalf("试运行：%+v", run)
	}

	// 单步调试：用模拟的上一步输出
	var dbg struct {
		Status string `json:"status"`
		Output any    `json:"output"`
	}
	b.must("POST", "/api/workflows/debug-step", `{"definition":`+wfBody+`,"step":"each","context":{"split":["x","y"]}}`, 200, &dbg)
	if dbg.Status != "succeeded" || !strings.Contains(toStr(dbg.Output), `"count":2`) {
		t.Fatalf("单步调试：%+v", dbg)
	}

	// 新建、读取、修改、冲突
	var d wfDef
	b.must("POST", "/api/workflows", `{"definition":`+wfBody+`}`, 201, &d)
	if d.Version != 1 {
		t.Fatalf("新建版本：%+v", d)
	}
	b.must("POST", "/api/workflows", `{"definition":`+wfBody+`}`, 409, nil)
	b.must("GET", "/api/workflows/order-sync", "", 200, &d)
	edited := strings.Replace(wfBody, "订单同步", "订单同步 v2", 1)
	b.must("PUT", "/api/workflows/order-sync", `{"definition":`+edited+`,"baseVersion":1,"note":"改名"}`, 200, &d)
	if d.Version != 2 || d.Name != "订单同步 v2" {
		t.Fatalf("修改：%+v", d)
	}
	b.must("PUT", "/api/workflows/order-sync", `{"definition":`+edited+`,"baseVersion":1}`, 409, nil)

	var vs []struct {
		Version int    `json:"version"`
		Note    string `json:"note"`
	}
	b.must("GET", "/api/workflows/order-sync/versions", "", 200, &vs)
	if len(vs) != 2 || vs[0].Version != 2 || vs[0].Note != "改名" {
		t.Fatalf("版本列表：%+v", vs)
	}
	b.must("GET", "/api/workflows/order-sync/versions/1", "", 200, &d)
	if d.Name != "订单同步" {
		t.Fatalf("旧版本：%+v", d)
	}
	b.must("POST", "/api/workflows/order-sync/versions/1/restore", "", 200, &d)
	if d.Version != 3 || d.Name != "订单同步" {
		t.Fatalf("恢复：%+v", d)
	}

	// YAML 导出再导入
	var y struct {
		YAML string `json:"yaml"`
	}
	b.must("GET", "/api/workflows/order-sync/yaml", "", 200, &y)
	if !strings.Contains(y.YAML, "id: order-sync") {
		t.Fatalf("YAML：%s", y.YAML)
	}
	yb, _ := json.Marshal(map[string]string{"yaml": y.YAML})
	b.must("POST", "/api/workflows/parse-yaml", string(yb), 200, &d)
	if len(d.Steps) != 3 {
		t.Fatalf("解析 YAML：%+v", d)
	}
	b.must("POST", "/api/workflows/parse-yaml", `{"yaml":"id: [oops"}`, 400, nil)

	// 从模板新建
	b.must("POST", "/api/workflows", `{"template":"`+tpls[0].ID+`","definition":{"id":"from-tpl"}}`, 201, &d)
	if d.ID != "from-tpl" || len(d.Steps) == 0 {
		t.Fatalf("模板新建：%+v", d)
	}
	b.must("POST", "/api/workflows", `{"template":"nope","definition":{"id":"zz-tpl"}}`, 404, nil)

	// 独立 Webhook：只认这个流程的令牌
	var hook struct {
		Token string `json:"token"`
		Path  string `json:"path"`
	}
	b.must("POST", "/api/workflows/order-sync/webhook", "", 200, &hook)
	if !strings.HasPrefix(hook.Token, "whk_") || !strings.Contains(hook.Path, "/api/hooks/order-sync") {
		t.Fatalf("Webhook：%+v", hook)
	}
	if code, _ := do(t, "POST", ts.URL+hook.Path, hook.Token, `{"names":"a"}`); code != 202 {
		t.Fatalf("用流程令牌触发应 202，得到 %d", code)
	}
	if code, _ := do(t, "POST", ts.URL+"/api/hooks/from-tpl?workspace=default", hook.Token, ""); code != 401 {
		t.Fatalf("别的流程不应认这个令牌，得到 %d", code)
	}
	var list []wfDef
	b.must("GET", "/api/workflows", "", 200, &list)
	found := false
	for _, w := range list {
		if w.ID == "order-sync" {
			found = w.Webhook
		}
	}
	if !found {
		t.Fatal("列表里应标出已开 Webhook")
	}
	var runs []struct {
		Workflow string `json:"workflow"`
		Trigger  string `json:"trigger"`
	}
	b.must("GET", "/api/workflow-runs?workflow=order-sync&limit=10", "", 200, &runs)
	if len(runs) == 0 {
		t.Fatal("应能按流程查运行记录")
	}
	for _, r := range runs {
		if r.Workflow != "order-sync" {
			t.Fatalf("运行记录筛选不对：%+v", r)
		}
	}
	b.must("DELETE", "/api/workflows/order-sync/webhook", "", 200, nil)
	if code, _ := do(t, "POST", ts.URL+hook.Path, hook.Token, ""); code != 401 {
		t.Fatalf("关闭后应 401，得到 %d", code)
	}

	// 删除自建流程；内置流程不能删
	b.must("DELETE", "/api/workflows/order-sync", "", 200, nil)
	b.must("GET", "/api/workflows/order-sync", "", 404, nil)
	for _, w := range list {
		if w.Builtin && !w.Customized {
			b.must("DELETE", "/api/workflows/"+w.ID, "", 400, nil)
			break
		}
	}
}

// 定时规则写错时，保存直接被拒，不会让调度器带着坏规则跑。
func TestWorkflowScheduleChecked(t *testing.T) {
	ts, a := newAccountServer(t)
	b := newBrowser(t, ts)
	b.must("POST", "/api/auth/login", `{"email":"root@corp.test","password":"rootpass1"}`, 200, nil)
	bad := `{"definition":{"id":"cron-bad","steps":[{"id":"a","type":"end"}],"schedule":"每天早上"}}`
	b.must("POST", "/api/workflows", bad, 400, nil)
	good := `{"definition":{"id":"cron-good","steps":[{"id":"a","type":"end"}],"schedule":"@daily 09:00"}}`
	b.must("POST", "/api/workflows", good, 201, nil)
	jobs := a.Scheduler.JobsOf("default")
	ok := false
	for _, j := range jobs {
		if j.Workflow == "cron-good" {
			ok = true
		}
	}
	if !ok {
		t.Fatalf("新建的定时流程应进入调度：%d 个任务", len(jobs))
	}
}

func toStr(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	b, _ := json.Marshal(v)
	return string(b)
}
