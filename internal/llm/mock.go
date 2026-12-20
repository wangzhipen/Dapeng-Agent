package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/textutil"
)

// Mock 是一个规则驱动的“假模型”，在没有 API Key 时让整条链路可以跑通：
// 它会按关键词选择工具、根据工具结果组织回答、在 JSON 模式下输出分类结果。
//
// Mock 会“遵守”系统提示词里的两条关键约束，以便演示提示词调优带来的指标变化：
//   - 提示词要求“引用来源”时，回答会带上 [1] [2] 这样的引用编号；
//   - 提示词要求“资料不足时明确说不知道”时，低相关度的检索结果不会被硬编成答案。
type Mock struct {
	// Delay 模拟每个流式片段的间隔，演示打字机效果。
	Delay time.Duration
}

func (m *Mock) Name() string { return "mock" }

var (
	reHostName = regexp.MustCompile(`(?i)\b(web-\d+|db-\d+|win-office)\b`)
	reTicketID = regexp.MustCompile(`(?i)\b(T-?\d{3,6})\b`)
	reOrderID  = regexp.MustCompile(`(?i)\b(SO-?\d{3,8})\b`)
	reMath     = regexp.MustCompile(`[0-9][0-9.\s]*[+\-*/][0-9.\s+\-*/()]*[0-9)]`)
)

type mockRule struct {
	tool  string
	match func(q string) (map[string]any, bool)
}

func has(q string, words ...string) bool {
	for _, w := range words {
		if strings.Contains(q, w) {
			return true
		}
	}
	return false
}

var mockRules = []mockRule{
	{"biz_ticket_create", func(q string) (map[string]any, bool) {
		if has(q, "创建工单", "新建工单", "提工单", "提一个工单", "提个工单", "建个工单", "报修", "开个工单") {
			t := ticketTitle(q)
			return map[string]any{"title": truncate(t, 40), "description": t, "priority": guessPriority(q)}, true
		}
		return nil, false
	}},
	{"biz_ticket_get", func(q string) (map[string]any, bool) {
		if id := reTicketID.FindString(q); id != "" {
			return map[string]any{"id": normalizeID(id, "T-")}, true
		}
		return nil, false
	}},
	{"biz_ticket_list", func(q string) (map[string]any, bool) {
		if has(q, "工单") && has(q, "列表", "有哪些", "未处理", "待处理", "多少", "统计") {
			return map[string]any{"status": "open"}, true
		}
		return nil, false
	}},
	{"biz_order_get", func(q string) (map[string]any, bool) {
		if id := reOrderID.FindString(q); id != "" {
			return map[string]any{"id": normalizeID(id, "SO-")}, true
		}
		return nil, false
	}},
	{"panel_host_monitor", func(q string) (map[string]any, bool) {
		if h := reHostName.FindString(q); h != "" && has(q, "监控", "CPU", "cpu", "内存", "磁盘", "负载", "状态", "怎么样") {
			return map[string]any{"hostId": h}, true
		}
		return nil, false
	}},
	{"panel_list_hosts", func(q string) (map[string]any, bool) {
		if has(q, "服务器", "主机", "机器") && has(q, "状态", "在线", "离线", "负载", "列表", "哪些", "CPU", "cpu", "内存") {
			return map[string]any{}, true
		}
		return nil, false
	}},
	{"panel_alerts", func(q string) (map[string]any, bool) {
		if has(q, "告警") && has(q, "当前", "现在", "有哪些", "列表", "最新") {
			return map[string]any{}, true
		}
		return nil, false
	}},
	{"biz_employee_find", func(q string) (map[string]any, bool) {
		if has(q, "谁负责", "找谁", "联系谁") {
			return map[string]any{"skill": guessCategory(q)}, true
		}
		return nil, false
	}},
	{"calculator", func(q string) (map[string]any, bool) {
		if expr := reMath.FindString(q); expr != "" && has(q, "算", "多少", "=", "计算") {
			return map[string]any{"expression": strings.TrimSpace(expr)}, true
		}
		return nil, false
	}},
	{"current_time", func(q string) (map[string]any, bool) {
		if has(q, "几点", "今天几号", "现在时间", "今天是") {
			return map[string]any{}, true
		}
		return nil, false
	}},
}

func normalizeID(id, prefix string) string {
	id = strings.ToUpper(id)
	if !strings.Contains(id, "-") {
		id = prefix + strings.TrimPrefix(id, strings.TrimSuffix(prefix, "-"))
	}
	return id
}

// ticketTitle 去掉“帮我创建工单：”这类开头和“优先级中”这类结尾，剩下的才是问题本身。
func ticketTitle(q string) string {
	t := strings.TrimSpace(q)
	for _, w := range []string{"创建工单", "新建工单", "提一个工单", "提个工单", "建个工单", "开个工单", "提工单"} {
		if i := strings.Index(t, w); i >= 0 && i < 12 {
			t = t[i+len(w):]
			break
		}
	}
	t = strings.TrimLeft(t, "：:，, ")
	t = rePriorityTail.ReplaceAllString(t, "")
	t = strings.TrimRight(t, "，,。 ")
	if t == "" {
		return strings.TrimSpace(q)
	}
	return t
}

var rePriorityTail = regexp.MustCompile(`[，,]?\s*优先级[是为]?\s*[高中低]\s*[。.]?$`)

func guessPriority(q string) string {
	switch {
	case strings.Contains(q, "优先级高") || strings.Contains(q, "优先级为高") || strings.Contains(q, "优先级是高"):
		return "high"
	case strings.Contains(q, "优先级低") || strings.Contains(q, "优先级为低") || strings.Contains(q, "优先级是低"):
		return "low"
	case strings.Contains(q, "优先级中") || strings.Contains(q, "优先级为中") || strings.Contains(q, "优先级是中"):
		return "medium"
	case has(q, "宕机", "全部", "无法登录", "生产", "紧急", "停机", "数据丢失", "所有人"):
		return "high"
	case has(q, "偶尔", "建议", "咨询", "优化"):
		return "low"
	}
	return "medium"
}

func guessCategory(q string) string {
	switch {
	case has(q, "VPN", "vpn", "网络", "wifi", "WiFi", "断网"):
		return "网络"
	case has(q, "报销", "发票", "差旅", "付款"):
		return "财务"
	case has(q, "请假", "年假", "入职", "离职", "考勤", "社保"):
		return "人事"
	case has(q, "服务器", "数据库", "部署", "宕机", "磁盘", "CPU", "接口", "500", "报错"):
		return "运维"
	case has(q, "电脑", "打印机", "账号", "密码", "邮箱"):
		return "IT 支持"
	}
	return "其他"
}

func lastUser(msgs []Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" {
			return msgs[i].Content
		}
	}
	return ""
}

func systemText(msgs []Message) string {
	var b strings.Builder
	for _, m := range msgs {
		if m.Role == "system" {
			b.WriteString(m.Content)
		}
	}
	return b.String()
}

func (m *Mock) Chat(ctx context.Context, req Request, onDelta func(string)) (Response, error) {
	q := lastUser(req.Messages)
	resp := Response{FinishReason: "stop", Model: "mock"}
	last := Message{}
	if n := len(req.Messages); n > 0 {
		last = req.Messages[n-1]
	}

	switch {
	case req.JSON && strings.Contains(systemText(req.Messages), "相关性评审员"):
		resp.Content = mockRerank(q)
	case req.JSON:
		resp.Content = mockJSON(q)
	case last.Role == "user" && len(req.Tools) > 0:
		if call, ok := m.pickTool(q, req.Tools); ok {
			resp.ToolCalls = []ToolCall{call}
			resp.FinishReason = "tool_calls"
		} else {
			resp.Content = "【Mock 模型】我没有找到合适的工具来回答这个问题。配置真实模型（LLM_API_KEY）后可以得到更好的回答。"
		}
	case last.Role == "tool":
		resp.Content = m.answerFromTools(q, req.Messages, systemText(req.Messages))
	default:
		resp.Content = mockFreeText(q)
	}

	if onDelta != nil && resp.Content != "" {
		for _, piece := range chunkRunes(resp.Content, 6) {
			if err := ctx.Err(); err != nil {
				return Response{}, err
			}
			onDelta(piece)
			if m.Delay > 0 {
				time.Sleep(m.Delay)
			}
		}
	}
	in := 0
	for _, msg := range req.Messages {
		in += textutil.RuneLen(msg.Content)
	}
	resp.Usage = Usage{PromptTokens: in * 2 / 3, CompletionTokens: textutil.RuneLen(resp.Content) * 2 / 3}
	resp.Usage.TotalTokens = resp.Usage.PromptTokens + resp.Usage.CompletionTokens
	return resp, nil
}

func (m *Mock) pickTool(q string, tools []ToolSpec) (ToolCall, bool) {
	avail := map[string]bool{}
	for _, t := range tools {
		avail[t.Name] = true
	}
	for _, r := range mockRules {
		if !avail[r.tool] {
			continue
		}
		if args, ok := r.match(q); ok {
			b, _ := json.Marshal(args)
			return ToolCall{ID: "call_mock_1", Name: r.tool, Arguments: string(b)}, true
		}
	}
	if avail["knowledge_search"] {
		b, _ := json.Marshal(map[string]any{"query": q, "top_k": 4})
		return ToolCall{ID: "call_mock_1", Name: "knowledge_search", Arguments: string(b)}, true
	}
	return ToolCall{}, false
}

type mockHit struct {
	N      int     `json:"n"`
	Source string  `json:"source"`
	Title  string  `json:"title"`
	Text   string  `json:"text"`
	Score  float64 `json:"score"`
}

func (m *Mock) answerFromTools(q string, msgs []Message, system string) string {
	wantCite := has(system, "引用", "来源编号", "[1]")
	wantRefuse := has(system, "不知道", "没有找到", "资料不足")
	var parts []string
	for _, msg := range msgs {
		if msg.Role != "tool" {
			continue
		}
		var hits struct {
			Hits []mockHit `json:"hits"`
		}
		if json.Unmarshal([]byte(msg.Content), &hits) == nil && (hits.Hits != nil || msg.Name == "knowledge_search") {
			parts = append(parts, answerFromHits(q, hits.Hits, wantCite, wantRefuse))
			continue
		}
		parts = append(parts, describeToolResult(msg.Name, msg.Content))
	}
	return strings.Join(parts, "\n\n")
}

// answerFromHits 从检索片段中挑出与问题重合度最高的句子拼成回答。
func answerFromHits(q string, hits []mockHit, cite, refuse bool) string {
	if len(hits) == 0 || (refuse && hits[0].Score < 0.25) {
		return "知识库中没有找到与这个问题相关的资料，我不确定答案。建议补充相关文档后再问，或联系对应部门确认。"
	}
	qTokens := map[string]bool{}
	for _, t := range textutil.Tokens(q) {
		if textutil.RuneLen(t) > 1 || !textutil.IsCJK([]rune(t)[0]) {
			qTokens[t] = true
		}
	}
	type sent struct {
		text  string
		n     int
		score float64
		order int
	}
	var sents []sent
	order := 0
	for _, h := range hits {
		if h.Score < 0.12 {
			continue
		}
		for _, s := range splitSentences(h.Text) {
			score := 0.0
			for _, t := range textutil.Tokens(s) {
				if qTokens[t] {
					score++
				}
			}
			if score > 0 {
				sents = append(sents, sent{s, h.N, score + h.Score, order})
				order++
			}
		}
	}
	if len(sents) == 0 {
		if refuse {
			return "知识库中没有找到与这个问题相关的资料，我不确定答案。"
		}
		sents = append(sents, sent{text: firstSentence(hits[0].Text), n: hits[0].N})
	}
	sort.SliceStable(sents, func(i, j int) bool { return sents[i].score > sents[j].score })
	if len(sents) > 4 {
		sents = sents[:4]
	}
	sort.SliceStable(sents, func(i, j int) bool { return sents[i].order < sents[j].order })
	var b strings.Builder
	b.WriteString("根据知识库资料：\n")
	for _, s := range sents {
		b.WriteString("- ")
		b.WriteString(strings.TrimSpace(s.text))
		if cite {
			fmt.Fprintf(&b, " [%d]", s.n)
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func splitSentences(text string) []string {
	var out []string
	var cur strings.Builder
	for _, r := range text {
		if r == '\n' {
			if s := strings.TrimSpace(cur.String()); s != "" {
				out = append(out, strings.TrimLeft(s, "#-* "))
			}
			cur.Reset()
			continue
		}
		cur.WriteRune(r)
		if r == '。' || r == '！' || r == '？' {
			if s := strings.TrimSpace(cur.String()); s != "" {
				out = append(out, strings.TrimLeft(s, "#-* "))
			}
			cur.Reset()
		}
	}
	if s := strings.TrimSpace(cur.String()); s != "" {
		out = append(out, strings.TrimLeft(s, "#-* "))
	}
	return out
}

func firstSentence(text string) string {
	if s := splitSentences(text); len(s) > 0 {
		return s[0]
	}
	return text
}

func describeToolResult(name, content string) string {
	var v any
	if json.Unmarshal([]byte(content), &v) != nil {
		return fmt.Sprintf("工具 %s 返回：%s", name, truncate(content, 300))
	}
	if obj, ok := v.(map[string]any); ok {
		if e, ok := obj["error"]; ok {
			return fmt.Sprintf("调用 %s 失败：%v", name, e)
		}
		if s, ok := obj["status"].(string); ok && s == "rejected" {
			return "这项操作已被取消，没有执行。"
		}
	}
	if obj, ok := v.(map[string]any); ok && strings.HasSuffix(name, "_create") {
		if id, ok := obj["id"].(string); ok && id != "" {
			out := "已创建 " + id
			if t, ok := obj["title"].(string); ok && t != "" {
				out += "「" + t + "」"
			}
			if p, ok := obj["priority"].(string); ok && p != "" {
				out += "，优先级：" + map[string]string{"high": "高", "medium": "中", "low": "低"}[p]
			}
			if st, ok := obj["status"].(string); ok && st != "" {
				out += "，当前状态：" + st
			}
			if tws, ok := obj["_triggeredWorkflows"].([]any); ok && len(tws) > 0 {
				var names []string
				for _, item := range tws {
					if m, ok := item.(map[string]any); ok {
						n, _ := m["workflowName"].(string)
						if n == "" {
							n, _ = m["workflow"].(string)
						}
						rid, _ := m["runId"].(string)
						if n != "" {
							if rid != "" {
								names = append(names, fmt.Sprintf("「%s」(%s)", n, rid))
							} else {
								names = append(names, "「"+n+"」")
							}
						}
					}
				}
				if len(names) > 0 {
					out += "；已自动联动触发工作流：" + strings.Join(names, "、")
				}
			}
			return out + "。"
		}
	}
	pretty, _ := json.MarshalIndent(v, "", "  ")
	return fmt.Sprintf("已通过 %s 查询到以下结果：\n```json\n%s\n```", name, truncate(string(pretty), 1200))
}

// mockRerank 模拟大模型重排：按问题里的二字词在每段候选中出现的比例打 0~10 分。
func mockRerank(prompt string) string {
	question, _, _ := strings.Cut(strings.TrimPrefix(prompt, "问题："), "\n")
	grams := map[string]bool{}
	r := []rune(question)
	for i := 0; i+1 < len(r); i++ {
		grams[string(r[i:i+2])] = true
	}
	parts := regexp.MustCompile(`(?m)^\[(\d+)\]\n`).Split(prompt, -1)
	scores := []float64{}
	for _, p := range parts[1:] {
		hit := 0
		for g := range grams {
			if strings.Contains(p, g) {
				hit++
			}
		}
		s := 0.0
		if len(grams) > 0 {
			s = math.Round(float64(hit)/float64(len(grams))*100) / 10
		}
		scores = append(scores, s)
	}
	b, _ := json.Marshal(map[string]any{"scores": scores})
	return string(b)
}

func mockJSON(q string) string {
	// 只看业务内容，不看后面附带的参考资料
	if i := strings.Index(q, "## 参考资料"); i > 0 {
		q = q[:i]
	}
	summary := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(q), "## 工单"))
	// 业务数据通常是 JSON，优先用其中的标题字段做摘要
	if i := strings.Index(summary, "{"); i >= 0 {
		var obj map[string]any
		if json.Unmarshal([]byte(summary[i:]), &obj) == nil {
			if t, ok := obj["title"].(string); ok && t != "" {
				summary = t
			}
		}
	}
	out := map[string]any{
		"category": guessCategory(q),
		"priority": guessPriority(q),
		"summary":  truncate(summary, 60),
		"model":    "mock",
	}
	b, _ := json.Marshal(out)
	return string(b)
}

// mockFreeText 为工作流里的 llm 节点生成可读的演示输出：按 "## 小节" 解析输入，
// 识别工单、订单、主机、告警等业务数据，拼出一段结构化文本。真实模型会按提示词自由生成。
func mockFreeText(q string) string {
	sec := parseSections(q)
	var b strings.Builder
	b.WriteString("【Mock 模型演示输出】\n")
	switch {
	case sec["主机"] != "" || sec["告警"] != "":
		if d := firstLine(q); strings.HasPrefix(d, "日期") {
			b.WriteString(d + " 运维与服务台日报\n")
		}
		var hosts struct {
			Hosts []struct {
				Name   string  `json:"name"`
				Online bool    `json:"online"`
				Disk   float64 `json:"disk"`
			} `json:"hosts"`
		}
		if json.Unmarshal([]byte(sec["主机"]), &hosts) == nil && len(hosts.Hosts) > 0 {
			online, offline := 0, []string{}
			for _, h := range hosts.Hosts {
				if h.Online {
					online++
				} else {
					offline = append(offline, h.Name)
				}
			}
			fmt.Fprintf(&b, "- 主机：共 %d 台，在线 %d 台", len(hosts.Hosts), online)
			if len(offline) > 0 {
				fmt.Fprintf(&b, "，离线：%s", strings.Join(offline, "、"))
			}
			b.WriteString("。\n")
		}
		var alerts struct {
			Alerts []struct {
				Host, Level, Message string
			} `json:"alerts"`
		}
		if json.Unmarshal([]byte(sec["告警"]), &alerts) == nil {
			fmt.Fprintf(&b, "- 告警：%d 条", len(alerts.Alerts))
			for _, a := range alerts.Alerts {
				fmt.Fprintf(&b, "；%s %s（%s）", a.Host, a.Message, a.Level)
			}
			b.WriteString("。\n")
		}
		var tickets struct {
			Tickets []struct {
				ID, Title, Priority, Status string
			} `json:"tickets"`
		}
		if json.Unmarshal([]byte(sec["待处理工单"]), &tickets) == nil {
			var high []string
			for _, t := range tickets.Tickets {
				if t.Priority == "high" {
					high = append(high, t.ID+" "+t.Title)
				}
			}
			fmt.Fprintf(&b, "- 工单：未关闭 %d 张", len(tickets.Tickets))
			if len(high) > 0 {
				fmt.Fprintf(&b, "，其中高优先级：%s", strings.Join(high, "、"))
			}
			b.WriteString("。\n")
		}
		if ref := firstRef(sec["参考资料"]); ref != "" {
			b.WriteString("- 建议：按运维手册处理磁盘告警，" + ref + "\n")
		}
	case sec["工单"] != "":
		var t map[string]any
		_ = json.Unmarshal([]byte(sec["工单"]), &t)
		who := strings.TrimSpace(sec["处理人"])
		fmt.Fprintf(&b, "%v 你好，你提交的工单「%v」已收到", orDefault(t["reporter"], "同事"), orDefault(t["title"], "问题"))
		if who != "" {
			fmt.Fprintf(&b, "，已安排 %s 跟进处理", who)
		}
		b.WriteString("。\n")
		if ref := firstRef(sec["参考资料"]); ref != "" {
			b.WriteString("在等待期间可以先自助尝试：" + ref + "\n")
		}
	case sec["订单"] != "":
		var o map[string]any
		_ = json.Unmarshal([]byte(sec["订单"]), &o)
		fmt.Fprintf(&b, "%v 您好，您的订单 %v（金额 %v 元）还未付款", orDefault(o["customer"], "客户"), orDefault(o["id"], ""), orDefault(o["amount"], "-"))
		if ref := firstRef(sec["参考资料"]); ref != "" {
			b.WriteString("。温馨提示：" + ref)
		}
		b.WriteString("\n")
	default:
		lines := strings.Split(strings.TrimSpace(q), "\n")
		if len(lines) > 12 {
			lines = lines[:12]
		}
		b.WriteString(strings.Join(lines, "\n"))
	}
	return strings.TrimRight(b.String(), "\n")
}

func parseSections(q string) map[string]string {
	out := map[string]string{}
	cur := ""
	var buf []string
	flush := func() {
		if cur != "" {
			out[cur] = strings.TrimSpace(strings.Join(buf, "\n"))
		}
	}
	for _, l := range strings.Split(q, "\n") {
		if strings.HasPrefix(l, "## ") {
			flush()
			cur, buf = strings.TrimSpace(l[3:]), nil
			continue
		}
		buf = append(buf, l)
	}
	flush()
	return out
}

// firstRef 取参考资料里第一条正文句子并带上编号引用。
func firstRef(ref string) string {
	for _, l := range strings.Split(ref, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "[") || strings.HasSuffix(l, "：") {
			continue
		}
		return strings.TrimSpace(l) + " [1]"
	}
	return ""
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(l)
}

func orDefault(v any, def string) any {
	if v == nil || v == "" {
		return def
	}
	return v
}

func chunkRunes(s string, n int) []string {
	r := []rune(s)
	var out []string
	for i := 0; i < len(r); i += n {
		out = append(out, string(r[i:min(i+n, len(r))]))
	}
	return out
}
