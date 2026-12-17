package eval

import (
	"context"
	"testing"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
	"github.com/wangzhipen/Dapeng-Agent/internal/rag"
	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

func kbWithDocs(t *testing.T) (*rag.KB, store.Store) {
	t.Helper()
	ctx := context.Background()
	st, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mem, _ := rag.NewMemoryStore("")
	kb, err := rag.NewKB(ctx, mem, llm.NewHashEmbedder(256))
	if err != nil {
		t.Fatal(err)
	}
	if err := kb.Attach(ctx, store.Of(st, "kb_source", "w"), nil, nil); err != nil {
		t.Fatal(err)
	}
	docs := map[string]string{
		"hr/leave.md":   "# 请假制度\n\n## 年假\n工作满 1 年不满 10 年的，每年 5 天年假；满 10 年的每年 10 天。\n\n## 病假\n病假需要提供医院证明。",
		"it/vpn.md":     "# VPN 指南\n\n## 认证失败\n连续输错 5 次会锁定 30 分钟。\n\n## 连接慢\n访问外网时请断开 VPN。",
		"fin/travel.md": "# 差旅制度\n\n## 住宿\n一线城市住宿标准每晚 500 元，其他城市 350 元。",
	}
	for src, text := range docs {
		if _, err := kb.Ingest(ctx, "", src, text, nil); err != nil {
			t.Fatal(err)
		}
	}
	return kb, st
}

var cases = []Case{
	{ID: "a", Question: "VPN 输错几次会被锁", Expect: Expect{Sources: []string{"it/vpn.md"}, Evidence: []string{"连续输错 5 次会锁定 30 分钟"}}},
	{ID: "b", Question: "上海住宿每晚多少钱", Expect: Expect{Sources: []string{"fin/travel.md"}, Evidence: []string{"每晚 500 元"}}},
	{ID: "c", Question: "工作 12 年年假几天", Expect: Expect{Sources: []string{"hr/leave.md"}}},
	{ID: "d", Question: "没有来源的用例不参与检索评测"},
}

func TestRetrievalMetrics(t *testing.T) {
	kb, _ := kbWithDocs(t)
	res, err := Retrieval(context.Background(), kb, cases, 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != len(DefaultRetrievalConfigs) {
		t.Fatalf("应对比 %d 种方式：%d", len(DefaultRetrievalConfigs), len(res))
	}
	for _, r := range res {
		if r.Cases != 3 || len(r.PerCase) != 3 || r.EvidenceCases != 2 {
			t.Fatalf("%s 用例数不对：%+v", r.Label, r)
		}
		if r.Recall < r.Hit1 || r.MRR < r.Hit1 || r.MRR > r.Recall {
			t.Fatalf("%s 指标关系不对：%+v", r.Label, r)
		}
	}
	h := res[2]
	if h.Label != "hybrid" || h.Recall != 1 || h.Evidence != 1 {
		t.Fatalf("混合检索应全部召回：%+v", h)
	}
	if res[3].Label != "hybrid+local" {
		t.Fatalf("标签不对：%s", res[3].Label)
	}
	if _, err := Retrieval(context.Background(), kb, cases[3:], 2, nil); err == nil {
		t.Fatal("没有来源的评测集应报错")
	}
}

func TestScoreRetrievalEvidence(t *testing.T) {
	hits := []rag.Hit{{Source: "x.md", Text: "无关"}, {Source: "it/vpn.md", Text: "连续输错 5 次会锁定\n30 分钟"}}
	cr := scoreRetrieval(cases[0], hits)
	if cr.Rank != 2 || cr.Evidence != 1 {
		t.Fatalf("名次或原文命中不对：%+v", cr)
	}
}

func TestChunkingAndHistory(t *testing.T) {
	ctx := context.Background()
	kb, st := kbWithDocs(t)
	res, err := Chunking(ctx, kb, cases, 2, RetrievalConfig{Mode: "hybrid"}, []rag.ChunkOptions{
		{Strategy: rag.StrategyHeading, MaxRunes: 200, Overlap: 20},
		{Strategy: rag.StrategyFixed, MaxRunes: 60, Overlap: 10},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 2 || res[0].Chunks == 0 || res[1].Chunks == res[0].Chunks || res[0].AvgRunes == 0 {
		t.Fatalf("切分对比结果不对：%+v", res)
	}
	if _, err := Chunking(ctx, kb, cases, 2, RetrievalConfig{}, []rag.ChunkOptions{{Strategy: "bad"}}); err == nil {
		t.Fatal("非法切分配置应报错")
	}

	h := History{Col: store.Of(st, "experiment", "w"), Keep: 10}
	e := NewExperiment(KindChunking, "default", "tester", "mock", "对比小块")
	e.Chunking = res
	e.Finish()
	if e.Best == "" || len(e.Labels) != 2 || e.Metric != "MRR" {
		t.Fatalf("最佳项没算出来：%+v", e)
	}
	if err := h.Save(ctx, e); err != nil {
		t.Fatal(err)
	}
	list, err := h.List(ctx, 10)
	if err != nil || len(list) != 1 || list[0].Chunking != nil || list[0].Note != "对比小块" {
		t.Fatalf("列表应只有摘要：%+v %v", list, err)
	}
	got, err := h.Get(ctx, e.ID)
	if err != nil || len(got.Chunking) != 2 {
		t.Fatalf("详情应包含结果：%+v %v", got, err)
	}
	if err := h.Delete(ctx, e.ID); err != nil {
		t.Fatal(err)
	}
	if err := h.Delete(ctx, e.ID); err == nil {
		t.Fatal("重复删除应报错")
	}
}

func TestPromptExperimentBest(t *testing.T) {
	e := NewExperiment(KindPrompt, "default", "u", "mock", "")
	e.Prompts = []Summary{{PromptVersion: "v1", AvgScore: 0.6, Metrics: map[string]float64{}}, {PromptVersion: "v2", AvgScore: 0.9, Metrics: map[string]float64{}}}
	e.Finish()
	if e.Best != "v2" || e.Markdown == "" {
		t.Fatalf("应选出 v2：%+v", e)
	}
}
