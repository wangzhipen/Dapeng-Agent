package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/wangzhipen/Dapeng-Agent/internal/app"
	"github.com/wangzhipen/Dapeng-Agent/internal/backup"
	"github.com/wangzhipen/Dapeng-Agent/internal/rag"
	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

func openDB(ctx context.Context) (*store.PGStore, error) {
	dsn := app.FromEnv().DatabaseURL
	if dsn == "" {
		return nil, app.ErrNoDatabase
	}
	return store.OpenPG(ctx, dsn)
}

// runMigrate 执行数据库迁移并列出已执行的版本。服务启动时也会自动执行，这个命令用于发布前单独执行和检查。
func runMigrate(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("migrate", flag.ExitOnError)
	status := fs.Bool("status", false, "只查看已执行的迁移，不执行新的")
	fs.Parse(args)
	cfg := app.FromEnv()
	if cfg.DatabaseURL == "" {
		return app.ErrNoDatabase
	}
	if !*status {
		a, err := app.New(ctx, cfg) // 会执行应用表和当前向量维度的知识库表迁移
		if err != nil {
			return err
		}
		a.Close()
	}
	st, err := openDB(ctx)
	if err != nil {
		return err
	}
	defer st.Close()
	list, err := store.MigrationStatus(ctx, st.DB())
	if err != nil {
		return err
	}
	fmt.Printf("%-12s %-4s %-28s %s\n", "组件", "版本", "执行时间", "说明")
	for _, m := range list {
		fmt.Printf("%-12s %-4d %-28s %s\n", m.Component, m.Version, m.AppliedAt.Local().Format("2006-01-02 15:04:05 -0700"), m.Name)
	}
	return nil
}

func runBackup(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("backup", flag.ExitOnError)
	out := fs.String("out", "", "写到这个文件（- 表示标准输出）；不填时写到 -dir 目录")
	dir := fs.String("dir", app.FromEnv().Ops.BackupDir, "备份目录（默认 BACKUP_DIR）")
	keep := fs.Int("keep", 0, "写到目录时只保留最新的几个，0 表示不清理")
	fs.Parse(args)
	st, err := openDB(ctx)
	if err != nil {
		return err
	}
	defer st.Close()
	if *out == "" {
		if *dir == "" {
			return errors.New("请用 -out 指定文件，或用 -dir / BACKUP_DIR 指定备份目录")
		}
		res, err := backup.ToDir(ctx, st.DB(), *dir, *keep, app.Version)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "已备份到 %s（%d 字节，用时 %s）\n", res.File, res.Bytes, res.Took.Round(1e6))
		printCounts(res.Counts)
		return nil
	}
	var w io.Writer = os.Stdout
	if *out != "-" {
		f, err := os.OpenFile(*out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		w = f
	}
	res, err := backup.Dump(ctx, st.DB(), w, app.Version)
	if err != nil {
		if *out != "-" {
			os.Remove(*out)
		}
		return err
	}
	fmt.Fprintf(os.Stderr, "备份完成，用时 %s\n", res.Took.Round(1e6))
	printCounts(res.Counts)
	return nil
}

func printCounts(c map[string]int64) {
	keys := make([]string, 0, len(c))
	for k := range c {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(os.Stderr, "  %-24s %d 行\n", k, c[k])
	}
}

// runRestore 用备份文件替换数据库里的全部业务数据。要先停掉服务，并加 -yes 确认。
func runRestore(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("restore", flag.ExitOnError)
	in := fs.String("in", "", "备份文件")
	yes := fs.Bool("yes", false, "确认用备份覆盖当前数据库里的全部数据")
	fs.Parse(args)
	if *in == "" && fs.NArg() == 1 {
		*in = fs.Arg(0)
	}
	if *in == "" {
		return errors.New("用法: dapeng-agent restore -in <备份文件> -yes")
	}
	f, err := os.Open(*in)
	if err != nil {
		return err
	}
	defer f.Close()
	h, err := backup.ReadHeader(f)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "备份时间 %s，程序版本 %s，包含 %s\n", h.CreatedAt.Local().Format("2006-01-02 15:04:05"), h.AppVersion, strings.Join(h.Tables, ", "))
	if !*yes {
		return errors.New("恢复会清空当前数据库里的全部业务数据，再写入备份内容。确认无误后先停掉服务，再加 -yes 重新执行")
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	st, err := openDB(ctx) // 同时确保 app_records 表存在
	if err != nil {
		return err
	}
	defer st.Close()
	ensure := func(ctx context.Context, table string) error {
		if d := backup.Dimension(table); d > 0 {
			return rag.EnsureTables(ctx, st.DB(), d)
		}
		return nil
	}
	res, err := backup.Restore(ctx, st.DB(), f, ensure)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "已从 %s 恢复，用时 %s。请用备份时的 SECRET_KEY 启动服务。\n", filepath.Base(*in), res.Took.Round(1e6))
	printCounts(res.Counts)
	return nil
}

func runPrune(ctx context.Context) error {
	cfg := app.FromEnv()
	if cfg.Ops.RetentionDays <= 0 && cfg.Ops.AuditRetentionDays <= 0 {
		return errors.New("没有设置 RETENTION_DAYS / AUDIT_RETENTION_DAYS，不清理任何数据")
	}
	a, err := app.New(ctx, cfg)
	if err != nil {
		return err
	}
	defer a.Close()
	res := a.Prune(ctx)
	for k, n := range res.Deleted {
		fmt.Printf("%-14s 删除 %d 条\n", k, n)
	}
	if res.Error != "" {
		return errors.New(res.Error)
	}
	return nil
}
