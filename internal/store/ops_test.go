package store

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"
)

func TestFileDeleteBefore(t *testing.T) {
	ctx := context.Background()
	s, _ := NewFileStore(t.TempDir())
	for _, ws := range []string{"a", "b"} {
		for i := 0; i < 3; i++ {
			_ = s.Put(ctx, "trace", ws, fmt.Sprintf("t%d", i), rec{N: i})
		}
	}
	_ = s.Put(ctx, "audit", "a", "x", rec{})
	// 把每个空间的 t0、t1 改成 40 天前创建
	s.mu.Lock()
	for path, m := range s.cache {
		for id, d := range m {
			if id == "t0" || id == "t1" {
				d.CreatedAt = time.Now().Add(-40 * 24 * time.Hour)
			}
		}
		_ = path
	}
	s.mu.Unlock()
	n, err := s.DeleteBefore(ctx, "trace", time.Now().Add(-30*24*time.Hour))
	if err != nil || n != 4 {
		t.Fatalf("应删除 4 条：%d %v", n, err)
	}
	for _, ws := range []string{"a", "b"} {
		if docs, _ := s.List(ctx, "trace", ws, 0); len(docs) != 1 || docs[0].ID != "t2" {
			t.Fatalf("%s 应只剩 t2：%+v", ws, docs)
		}
	}
	if docs, _ := s.List(ctx, "audit", "a", 0); len(docs) != 1 {
		t.Fatal("其他类型的记录不应受影响")
	}
	// 重新打开后也是清理后的结果
	s2, _ := NewFileStore(s.dir)
	if docs, _ := s2.List(ctx, "trace", "b", 0); len(docs) != 1 {
		t.Fatalf("清理结果应写回文件：%+v", docs)
	}
}

func pgOrSkip(t *testing.T) *PGStore {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("设置 TEST_DATABASE_URL 后运行 PostgreSQL 测试")
	}
	s, err := OpenPG(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestPGDeleteBefore(t *testing.T) {
	s := pgOrSkip(t)
	ctx := context.Background()
	kind := fmt.Sprintf("prune-%d", time.Now().UnixNano())
	for i := 0; i < 4; i++ {
		_ = s.Put(ctx, kind, "w1", fmt.Sprintf("r%d", i), rec{N: i})
	}
	_ = s.Put(ctx, kind, "w2", "r9", rec{})
	if _, err := s.DB().Exec(`UPDATE app_records SET created_at = now() - interval '40 days' WHERE kind=$1 AND id IN ('r0','r1','r9')`, kind); err != nil {
		t.Fatal(err)
	}
	n, err := s.DeleteBefore(ctx, kind, time.Now().Add(-30*24*time.Hour))
	if err != nil || n != 3 {
		t.Fatalf("应跨空间删除 3 条：%d %v", n, err)
	}
	if docs, _ := s.List(ctx, kind, "w1", 0); len(docs) != 2 {
		t.Fatalf("w1 应剩 2 条：%+v", docs)
	}
	_ = s.DeleteWorkspace(ctx, "w1")
}

func TestPGMigrate(t *testing.T) {
	s := pgOrSkip(t)
	ctx := context.Background()
	comp := fmt.Sprintf("test_%d", time.Now().UnixNano())
	table := comp + "_t"
	defer s.DB().Exec(`DROP TABLE IF EXISTS ` + table)
	defer s.DB().Exec(`DELETE FROM schema_migrations WHERE component=$1`, comp)
	migs := []Migration{
		{1, "建表", []string{`CREATE TABLE ` + table + ` (id int)`}},
		{2, "加列", []string{`ALTER TABLE ` + table + ` ADD COLUMN name text`}},
	}
	// 多个实例同时启动：只有一个执行，其他的看到已执行就跳过
	var wg sync.WaitGroup
	errs := make([]error, 4)
	ran := make([][]int, 4)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ran[i], errs[i] = Migrate(ctx, s.DB(), comp, migs)
		}(i)
	}
	wg.Wait()
	total := 0
	for i, err := range errs {
		if err != nil {
			t.Fatalf("并发迁移失败：%v", err)
		}
		total += len(ran[i])
	}
	if total != 2 {
		t.Fatalf("两个版本合计只应执行一次，实际执行 %d 次", total)
	}
	// 追加新版本只执行新的
	migs = append(migs, Migration{3, "加索引", []string{`CREATE INDEX ON ` + table + ` (name)`}})
	if r, err := Migrate(ctx, s.DB(), comp, migs); err != nil || len(r) != 1 || r[0] != 3 {
		t.Fatalf("只应执行第 3 版：%v %v", r, err)
	}
	// 失败的迁移整体回滚，不记为已执行
	bad := append(migs, Migration{4, "坏的", []string{`ALTER TABLE ` + table + ` ADD COLUMN ok int`, `SELECT * FROM no_such_table`}})
	if _, err := Migrate(ctx, s.DB(), comp, bad); err == nil {
		t.Fatal("坏的迁移应该报错")
	}
	var cols int
	_ = s.DB().QueryRow(`SELECT count(*) FROM information_schema.columns WHERE table_name=$1 AND column_name='ok'`, table).Scan(&cols)
	if cols != 0 {
		t.Fatal("失败的迁移应整体回滚")
	}
	list, err := MigrationStatus(ctx, s.DB())
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, a := range list {
		if a.Component == comp {
			n++
		}
		if a.Component == "app" && a.Version == 1 && a.Name == "" {
			t.Fatal("迁移应有说明")
		}
	}
	if n != 3 {
		t.Fatalf("应记录 3 个版本，实际 %d", n)
	}
	if _, err := Migrate(ctx, s.DB(), comp, []Migration{{1, "a", nil}, {1, "b", nil}}); err == nil {
		t.Fatal("重复的版本号应报错")
	}
}
