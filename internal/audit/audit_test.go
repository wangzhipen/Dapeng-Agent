package audit

import (
	"context"
	"testing"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

func TestListFilters(t *testing.T) {
	st, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	l := New(st)
	ctx := context.Background()
	now := time.Now().UTC()
	l.Write(ctx, Entry{Workspace: "w", Time: now.Add(-48 * time.Hour), ActorID: "u1", Actor: "张三", Action: "kb.add", Target: "请假制度.md"})
	l.Write(ctx, Entry{Workspace: "w", Time: now.Add(-time.Hour), ActorID: "u2", Actor: "李四", Action: "member.add", Target: "wang@example.com"})
	l.Write(ctx, Entry{Workspace: "w", Time: now.Add(-time.Minute), ActorID: "u2", Actor: "李四", Action: "auth.login", Result: "failed", IP: "10.0.0.8"})

	count := func(q Query) int {
		t.Helper()
		q.Workspace = "w"
		es, err := l.List(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		return len(es)
	}
	if n := count(Query{}); n != 3 {
		t.Fatalf("全部 = %d", n)
	}
	if n := count(Query{Since: now.Add(-24 * time.Hour)}); n != 2 {
		t.Fatalf("近一天 = %d", n)
	}
	if n := count(Query{Until: now.Add(-24 * time.Hour)}); n != 1 {
		t.Fatalf("一天以前 = %d", n)
	}
	if n := count(Query{Result: "failed"}); n != 1 {
		t.Fatalf("失败 = %d", n)
	}
	if n := count(Query{Keyword: "请假"}); n != 1 {
		t.Fatalf("关键词对象 = %d", n)
	}
	if n := count(Query{Keyword: "李四"}); n != 2 {
		t.Fatalf("关键词操作人 = %d", n)
	}
	if n := count(Query{Keyword: "10.0.0"}); n != 1 {
		t.Fatalf("关键词 IP = %d", n)
	}
	if n := count(Query{Action: "member.", Keyword: "WANG"}); n != 1 {
		t.Fatalf("动作加关键词（不区分大小写）= %d", n)
	}
	if n := count(Query{Limit: 2}); n != 2 {
		t.Fatalf("条数限制 = %d", n)
	}
}
