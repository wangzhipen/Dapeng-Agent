package rag

import (
	"context"
	"strings"
	"testing"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
)

func TestChunkPreservesCodeFenceAndRepeatsTableHeader(t *testing.T) {
	doc := strings.Join([]string{
		"# 运维规范",
		"",
		"## 脚本示例",
		"```bash",
		"# 这不是标题，是脚本注释",
		"df -h",
		"",
		"echo done",
		"```",
		"",
		"## 报销表格",
		"| 城市级别 | 住宿上限 | 餐补 |",
		"| --- | --- | --- |",
		"| 一线城市（北京上海广州深圳） | 500 元/晚 | 100 元/天 |",
		"| 新一线城市（杭州成都武汉南京） | 450 元/晚 | 100 元/天 |",
		"| 省会城市（郑州济南合肥长沙） | 400 元/晚 | 80 元/天 |",
		"| 普通地级市（其余地区标准） | 350 元/晚 | 80 元/天 |",
	}, "\n")

	pieces := Split(doc, ChunkOptions{Strategy: StrategyHeading, MaxRunes: 120, Overlap: 20})
	foundCode := false
	tableChunks := 0
	for _, p := range pieces {
		if strings.Contains(p.Heading, "这不是标题") {
			t.Fatalf("代码块里的 # 注释不能被当成标题：%+v", p)
		}
		if strings.Contains(p.Text, "df -h") && strings.Contains(p.Text, "echo done") {
			foundCode = true
		}
		if strings.Contains(p.Heading, "报销表格") {
			tableChunks++
			if !strings.HasPrefix(p.Text, "| 城市级别 | 住宿上限 | 餐补 |\n| --- | --- | --- |") {
				t.Fatalf("拆分后的每个表格块都应保留表头：%+v", p)
			}
		}
	}
	if !foundCode {
		t.Fatalf("代码块应保持完整：%+v", pieces)
	}
	if tableChunks < 2 {
		t.Fatalf("超长表格应拆成多块并各自带表头，实际 %d 块", tableChunks)
	}
}

func TestRewriteContextWindowTitleBM25AndMaxPerDoc(t *testing.T) {
	ctx := context.Background()
	mem, _ := NewMemoryStore("")
	kb, err := NewKB(ctx, mem, llm.NewHashEmbedder(512))
	if err != nil {
		t.Fatal(err)
	}
	// 文档 1：多块同节，测上下文扩展与 MaxPerDoc
	longSec := "# 差旅制度\n\n## 住宿规定\n" +
		"第一条：一线城市（北京、上海、广州、深圳）住宿费每晚不超过 500 元。" + strings.Repeat("补充说明文字。", 18) + "\n\n" +
		"第二条：超出住宿标准的部分由员工个人承担，特殊会议需提前提交书面审批。" + strings.Repeat("审批流程细则。", 18) + "\n\n" +
		"第三条：住宿发票抬头必须是公司全称并附明细水单。"
	if _, err := kb.Ingest(ctx, "差旅报销总则", "fin/travel.md", longSec, []string{"finance"}); err != nil {
		t.Fatal(err)
	}
	if _, err := kb.Ingest(ctx, "账号安全策略", "it/sec.md", "# 账号安全\n\n密码每 90 天修改一次，忘记密码请联系 IT 重置。", []string{"it"}); err != nil {
		t.Fatal(err)
	}

	// 1. 规则查询改写：口语“密码咋改”扩展出“密码修改 重置 账号安全”并命中 it/sec.md
	hits, tr, err := kb.SearchDebug(ctx, "密码咋改", SearchOptions{TopK: 2, Mode: "hybrid", Rewrite: RewriteRules, MinScore: -1})
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.RewrittenQueries) == 0 {
		t.Fatalf("规则改写应生成扩展查询：%+v", tr)
	}
	if len(hits) == 0 || hits[0].Source != "it/sec.md" {
		t.Fatalf("口语改写后应优先命中 it/sec.md：%+v", hits)
	}

	// 2. BM25 标题索引：只查文档标题词“总则”也能被 keyword 召回
	kwHits, err := kb.Search(ctx, "总则", SearchOptions{TopK: 2, Mode: "keyword", MinScore: -1})
	if err != nil || len(kwHits) == 0 || kwHits[0].Source != "fin/travel.md" {
		t.Fatalf("BM25 应能通过文档标题召回：%+v %v", kwHits, err)
	}

	// 3. 上下文窗口扩展：命中第一条时自动拼入同章节相邻的第二条
	winHits, tr2, err := kb.SearchDebug(ctx, "一线城市 500 元", SearchOptions{TopK: 1, Mode: "hybrid", ContextWindow: 1})
	if err != nil || len(winHits) != 1 || tr2.ContextWindow != 1 {
		t.Fatalf("上下文扩展失败：%+v %+v %v", winHits, tr2, err)
	}
	if !strings.Contains(winHits[0].Text, "第一条") || !strings.Contains(winHits[0].Text, "第二条") {
		t.Fatalf("ContextWindow=1 应拼接相邻块：%s", winHits[0].Text)
	}

	// 4. MaxPerDoc 多样性限制 + Topics 显式过滤
	capHits, err := kb.Search(ctx, "制度 审批 密码", SearchOptions{TopK: 4, Mode: "hybrid", MinScore: -1, MaxPerDoc: 1})
	if err != nil {
		t.Fatal(err)
	}
	seenDoc := map[string]int{}
	for _, h := range capHits {
		seenDoc[h.DocID]++
		if seenDoc[h.DocID] > 1 {
			t.Fatalf("MaxPerDoc=1 不应同一文档返回多条：%+v", capHits)
		}
	}
	scoped, err := kb.Search(ctx, "500 元", SearchOptions{TopK: 3, Mode: "hybrid", MinScore: -1, Topics: []string{"it"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range scoped {
		if h.Source == "fin/travel.md" {
			t.Fatalf("Topics=[it] 不应召回 finance 文档：%+v", scoped)
		}
	}

	// 5. LocalReranker 英文大小写不敏感
	scores, err := LocalReranker{}.Rerank(ctx, "vpn timeout", []Candidate{{Title: "VPN", Text: "VPN TIMEOUT guide"}, {Title: "Other", Text: "nothing"}})
	if err != nil || scores[0] <= scores[1] {
		t.Fatalf("LocalReranker 应忽略英文大小写：%v %v", scores, err)
	}
}
