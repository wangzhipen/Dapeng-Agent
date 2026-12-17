package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"
)

type rec struct {
	Name string `json:"name"`
	N    int    `json:"n"`
}

// conformance 对每种实现跑同一组行为测试。
func conformance(t *testing.T, s Store, ws string) {
	ctx := context.Background()
	if err := s.Get(ctx, "thing", ws, "missing", &rec{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("不存在的记录应返回 ErrNotFound，得到 %v", err)
	}
	for i := 1; i <= 3; i++ {
		if err := s.Put(ctx, "thing", ws, fmt.Sprintf("r%d", i), rec{Name: fmt.Sprintf("第%d条", i), N: i}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	// 覆盖写不改变创建时间
	if err := s.Put(ctx, "thing", ws, "r1", rec{Name: "改过", N: 10}); err != nil {
		t.Fatal(err)
	}
	var got rec
	if err := s.Get(ctx, "thing", ws, "r1", &got); err != nil || got.N != 10 || got.Name != "改过" {
		t.Fatalf("读取 r1：%+v %v", got, err)
	}
	docs, err := s.List(ctx, "thing", ws, 0)
	if err != nil || len(docs) != 3 {
		t.Fatalf("列表应有 3 条：%d %v", len(docs), err)
	}
	if docs[0].ID != "r3" || docs[2].ID != "r1" {
		t.Fatalf("应按创建时间倒序：%s %s %s", docs[0].ID, docs[1].ID, docs[2].ID)
	}
	if docs, _ := s.List(ctx, "thing", ws, 2); len(docs) != 2 || docs[0].ID != "r3" {
		t.Fatalf("limit=2 应返回最新 2 条：%+v", docs)
	}
	recs, err := Load[rec](ctx, Of(s, "thing", ws), 0)
	if err != nil || len(recs) != 3 || recs[0].N != 3 {
		t.Fatalf("Load：%+v %v", recs, err)
	}
	// 不同空间、不同 kind 互不可见
	other := ws + "-other"
	if err := s.Put(ctx, "thing", other, "r1", rec{N: 99}); err != nil {
		t.Fatal(err)
	}
	if docs, _ := s.List(ctx, "thing", other, 0); len(docs) != 1 {
		t.Fatalf("另一个空间应只有 1 条，得到 %d", len(docs))
	}
	if docs, _ := s.List(ctx, "other-kind", ws, 0); len(docs) != 0 {
		t.Fatalf("另一种记录应为空，得到 %d", len(docs))
	}
	if err := s.Delete(ctx, "thing", ws, "r2"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "thing", ws, "r2"); err != nil {
		t.Fatalf("重复删除不应报错：%v", err)
	}
	if docs, _ := s.List(ctx, "thing", ws, 0); len(docs) != 2 {
		t.Fatalf("删除后应剩 2 条，得到 %d", len(docs))
	}
	if err := s.DeleteWorkspace(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if docs, _ := s.List(ctx, "thing", ws, 0); len(docs) != 0 {
		t.Fatalf("删除空间后应为空，得到 %d", len(docs))
	}
	if docs, _ := s.List(ctx, "thing", other, 0); len(docs) != 1 {
		t.Fatalf("删除一个空间不应影响别的空间")
	}
	_ = s.DeleteWorkspace(ctx, other)
}

func TestFileStore(t *testing.T) {
	dir := t.TempDir()
	s, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	conformance(t, s, "ws1")

	// 重新打开能读到数据；超过上限时丢掉最旧的
	s.Limits = map[string]int{"log": 3}
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		if err := s.Put(ctx, "log", "ws2", fmt.Sprintf("l%d", i), rec{N: i}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	s2, _ := NewFileStore(dir)
	docs, err := s2.List(ctx, "log", "ws2", 0)
	if err != nil || len(docs) != 3 || docs[0].ID != "l4" || docs[2].ID != "l2" {
		t.Fatalf("重新打开后应保留最新 3 条：%+v %v", docs, err)
	}
	// 路径穿越的空间名不能写到目录外
	if err := s.Put(ctx, "log", "..", "x", rec{}); err == nil {
		if _, err := os.Stat(dir + "/../log.json"); err == nil {
			t.Fatal("空间名不应能写到数据目录外")
		}
	}
}

func TestPGStore(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("设置 TEST_DATABASE_URL 后运行 PostgreSQL 测试")
	}
	s, err := OpenPG(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	conformance(t, s, fmt.Sprintf("test-%d", time.Now().UnixNano()))

	ctx := context.Background()
	ws := fmt.Sprintf("trim-%d", time.Now().UnixNano())
	defer s.DeleteWorkspace(ctx, ws)
	for i := 0; i < 5; i++ {
		_ = s.Put(ctx, "log", ws, fmt.Sprintf("l%d", i), rec{N: i})
		time.Sleep(2 * time.Millisecond)
	}
	if err := s.Trim(ctx, "log", ws, 2); err != nil {
		t.Fatal(err)
	}
	if docs, _ := s.List(ctx, "log", ws, 0); len(docs) != 2 || docs[0].ID != "l4" {
		t.Fatalf("Trim 后应保留最新 2 条：%+v", docs)
	}
}
