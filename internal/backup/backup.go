// Package backup 把 PostgreSQL 里的全部业务数据（应用记录、知识库文档和向量分块）导出成一个 gzip 压缩的
// JSON Lines 文件，并能从这个文件完整恢复。
//
// 文件格式：第一行是文件头，之后每行是某张表的一批记录，最后一行是结束标记和各表行数。
// 恢复时没有结束标记、行数对不上或者格式不认识都会拒绝，并且整个恢复在一个事务里完成，失败不会留下半截数据。
//
// 备份里有用户的密码哈希和加密保存的 API Key：文件按 0600 权限写出，请和 SECRET_KEY 分开妥善保管；
// 恢复到另一台机器时需要同一个 SECRET_KEY 才能解开界面里保存的密钥。
package backup

import (
	"bufio"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Format 是备份文件头里的格式名。
const Format = "dapeng-agent-backup"

// FormatVersion 是当前格式版本。
const FormatVersion = 1

const batchSize = 500

// Header 是备份文件的第一行。
type Header struct {
	Format     string    `json:"format"`
	Version    int       `json:"version"`
	CreatedAt  time.Time `json:"createdAt"`
	AppVersion string    `json:"appVersion,omitempty"`
	Tables     []string  `json:"tables"`
}

type batch struct {
	Table string            `json:"table"`
	Rows  []json.RawMessage `json:"rows"`
}

type footer struct {
	End    bool             `json:"end"`
	Counts map[string]int64 `json:"counts"`
}

// Stats 是一次备份或恢复的结果。
type Stats struct {
	File   string           `json:"file,omitempty"`
	Bytes  int64            `json:"bytes,omitempty"`
	Counts map[string]int64 `json:"counts"`
	Took   time.Duration    `json:"took"`
}

var reTable = regexp.MustCompile(`^(app_records|kb_documents_[0-9]+|kb_chunks_[0-9]+)$`)

// tables 返回要备份的表，知识库文档表排在分块表前面（分块表有外键指向文档表）。
func tables(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT table_name FROM information_schema.tables
		WHERE table_schema = current_schema() AND table_type = 'BASE TABLE'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		if reTable.MatchString(t) {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return rank(out[i]) < rank(out[j]) || rank(out[i]) == rank(out[j]) && out[i] < out[j]
	})
	return out, rows.Err()
}

func rank(t string) int {
	switch {
	case t == "app_records":
		return 0
	case strings.HasPrefix(t, "kb_documents_"):
		return 1
	}
	return 2
}

// Dimension 从知识库表名里取出向量维度（kb_chunks_1536 → 1536），不是知识库表时返回 0。
func Dimension(table string) int {
	i := strings.LastIndexByte(table, '_')
	if i < 0 || !strings.HasPrefix(table, "kb_") {
		return 0
	}
	n, _ := strconv.Atoi(table[i+1:])
	return n
}

func quote(t string) string { return `"` + t + `"` }

// Dump 把数据导出到 w。导出在一个可重复读的只读事务里完成，得到的是同一时刻的一致快照。
func Dump(ctx context.Context, db *sql.DB, w io.Writer, appVersion string) (Stats, error) {
	start := time.Now()
	st := Stats{Counts: map[string]int64{}}
	list, err := tables(ctx, db)
	if err != nil {
		return st, err
	}
	if len(list) == 0 {
		return st, errors.New("数据库里没有可备份的表，请确认 DATABASE_URL 指向的是 Dapeng-Agent 的数据库")
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return st, err
	}
	defer tx.Rollback()

	gz := gzip.NewWriter(w)
	enc := json.NewEncoder(gz)
	if err := enc.Encode(Header{Format: Format, Version: FormatVersion, CreatedAt: time.Now().UTC(), AppVersion: appVersion, Tables: list}); err != nil {
		return st, err
	}
	for _, t := range list {
		rows, err := tx.QueryContext(ctx, `SELECT row_to_json(t)::text FROM `+quote(t)+` t`)
		if err != nil {
			return st, fmt.Errorf("读取 %s 失败: %w", t, err)
		}
		b := batch{Table: t}
		flush := func() error {
			if len(b.Rows) == 0 {
				return nil
			}
			err := enc.Encode(b)
			b.Rows = b.Rows[:0]
			return err
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				rows.Close()
				return st, err
			}
			b.Rows = append(b.Rows, json.RawMessage(s))
			st.Counts[t]++
			if len(b.Rows) >= batchSize {
				if err := flush(); err != nil {
					rows.Close()
					return st, err
				}
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return st, err
		}
		if err := flush(); err != nil {
			return st, err
		}
	}
	if err := enc.Encode(footer{End: true, Counts: st.Counts}); err != nil {
		return st, err
	}
	if err := gz.Close(); err != nil {
		return st, err
	}
	st.Took = time.Since(start)
	return st, nil
}

// ReadHeader 读取备份文件头并检查格式，用于恢复前确认和列出备份。
func ReadHeader(r io.Reader) (Header, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return Header{}, fmt.Errorf("不是有效的备份文件: %w", err)
	}
	defer gz.Close()
	line, err := bufio.NewReader(gz).ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return Header{}, fmt.Errorf("备份文件是空的: %w", err)
	}
	return parseHeader(line)
}

func parseHeader(line []byte) (Header, error) {
	var h Header
	if err := json.Unmarshal(line, &h); err != nil || h.Format != Format {
		return h, errors.New("不是 Dapeng-Agent 的备份文件")
	}
	if h.Version > FormatVersion {
		return h, fmt.Errorf("备份文件格式版本 %d 比当前程序支持的 %d 新，请先升级程序", h.Version, FormatVersion)
	}
	for _, t := range h.Tables {
		if !reTable.MatchString(t) {
			return h, fmt.Errorf("备份文件里有不认识的表 %q", t)
		}
	}
	return h, nil
}

// EnsureTable 在恢复前确保某张表存在（例如备份里的知识库表维度和当前向量模型不同），由调用方提供。
type EnsureTable func(ctx context.Context, table string) error

// Restore 用备份替换数据库里的全部业务数据：先清空备份里出现的表和现有的知识库表，再写入备份内容。
// 整个过程在一个事务里，任何一步失败都会回滚，原有数据保持不变。恢复前请先停掉正在运行的服务。
func Restore(ctx context.Context, db *sql.DB, r io.Reader, ensure EnsureTable) (st Stats, err error) {
	start := time.Now()
	st = Stats{Counts: map[string]int64{}}
	gz, err := gzip.NewReader(r)
	if err != nil {
		return st, fmt.Errorf("不是有效的备份文件: %w", err)
	}
	defer gz.Close()
	br := bufio.NewReaderSize(gz, 1<<20)
	line, err := br.ReadBytes('\n')
	if err != nil {
		return st, fmt.Errorf("读取备份文件头失败: %w", err)
	}
	h, err := parseHeader(line)
	if err != nil {
		return st, err
	}
	for _, t := range h.Tables {
		if ensure != nil {
			if err := ensure(ctx, t); err != nil {
				return st, fmt.Errorf("准备表 %s 失败: %w", t, err)
			}
		}
	}
	existing, err := tables(ctx, db)
	if err != nil {
		return st, err
	}
	clear := map[string]bool{}
	for _, t := range append(existing, h.Tables...) {
		clear[t] = true
	}
	names := make([]string, 0, len(clear))
	for t := range clear {
		names = append(names, quote(t))
	}
	sort.Strings(names)

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return st, err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
			err = fmt.Errorf("%w（已回滚，数据库没有任何改动）", err)
		}
	}()
	if _, err := tx.ExecContext(ctx, `TRUNCATE `+strings.Join(names, ", ")+` CASCADE`); err != nil {
		return st, fmt.Errorf("清空现有数据失败: %w", err)
	}
	allowed := map[string]bool{}
	for _, t := range h.Tables {
		allowed[t] = true
	}
	var end *footer
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			if end != nil {
				return st, errors.New("备份文件在结束标记之后还有内容，文件可能被改动过")
			}
			var probe struct {
				End   bool   `json:"end"`
				Table string `json:"table"`
			}
			if err := json.Unmarshal(line, &probe); err != nil {
				return st, fmt.Errorf("备份文件内容损坏: %w", err)
			}
			if probe.End {
				var f footer
				if err := json.Unmarshal(line, &f); err != nil {
					return st, err
				}
				end = &f
			} else {
				var b batch
				if err := json.Unmarshal(line, &b); err != nil {
					return st, fmt.Errorf("备份文件内容损坏: %w", err)
				}
				if !allowed[b.Table] {
					return st, fmt.Errorf("备份文件里出现了文件头没有列出的表 %q", b.Table)
				}
				rows, _ := json.Marshal(b.Rows)
				t := quote(b.Table)
				if _, err := tx.ExecContext(ctx, `INSERT INTO `+t+` SELECT * FROM json_populate_recordset(NULL::`+t+`, $1::json)`, string(rows)); err != nil {
					return st, fmt.Errorf("写入 %s 失败: %w", b.Table, err)
				}
				st.Counts[b.Table] += int64(len(b.Rows))
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return st, fmt.Errorf("读取备份文件失败（文件可能不完整）: %w", err)
		}
	}
	if end == nil {
		return st, errors.New("备份文件不完整（没有结束标记）")
	}
	for _, t := range h.Tables {
		if end.Counts[t] != st.Counts[t] {
			return st, fmt.Errorf("表 %s 的行数对不上（文件记录 %d 行，实际读到 %d 行）", t, end.Counts[t], st.Counts[t])
		}
	}
	if err := tx.Commit(); err != nil {
		return st, err
	}
	st.Took = time.Since(start)
	return st, nil
}

// File 是备份目录里的一个备份文件。
type File struct {
	Name      string    `json:"name"`
	Bytes     int64     `json:"bytes"`
	CreatedAt time.Time `json:"createdAt"`
}

const filePrefix, fileSuffix = "dapeng-", ".jsonl.gz"

// ToDir 在目录里写一个新的备份文件（先写临时文件，完成后再改名，不会留下半截的备份），并只保留最新的 keep 个。
func ToDir(ctx context.Context, db *sql.DB, dir string, keep int, appVersion string) (Stats, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Stats{}, err
	}
	name := filePrefix + time.Now().UTC().Format("20060102-150405") + fileSuffix
	path := filepath.Join(dir, name)
	tmp, err := os.CreateTemp(dir, ".backup-*")
	if err != nil {
		return Stats{}, err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return Stats{}, err
	}
	st, err := Dump(ctx, db, tmp, appVersion)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return st, err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return st, err
	}
	if fi, err := os.Stat(path); err == nil {
		st.Bytes = fi.Size()
	}
	st.File = path
	if keep > 0 {
		files, _ := List(dir)
		for _, f := range files[min(keep, len(files)):] {
			_ = os.Remove(filepath.Join(dir, f.Name))
		}
	}
	return st, nil
}

// List 返回目录里的备份文件，新的在前。
func List(dir string) ([]File, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []File
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !strings.HasPrefix(n, filePrefix) || !strings.HasSuffix(n, fileSuffix) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		t, err := time.Parse("20060102-150405", strings.TrimSuffix(strings.TrimPrefix(n, filePrefix), fileSuffix))
		if err != nil {
			t = info.ModTime().UTC()
		}
		out = append(out, File{Name: n, Bytes: info.Size(), CreatedAt: t})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name > out[j].Name })
	return out, nil
}
