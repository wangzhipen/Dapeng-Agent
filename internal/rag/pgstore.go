package rag

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/wangzhipen/Dapeng-Agent/internal/store"
	"strconv"
	"strings"

	_ "github.com/jackc/pgx/v5/stdlib" // PostgreSQL 驱动
)

// PGStore 使用 PostgreSQL + pgvector 存储向量，HNSW 索引做近似最近邻检索，适合大规模知识库。
// 所有工作空间共用一组表，用 workspace_id 隔离；Scope 返回某个工作空间的视图。
type PGStore struct {
	db        *sql.DB
	dim       int
	ws        string
	iterative bool // pgvector 0.8+ 支持带过滤条件的迭代索引扫描
}

// Scope 返回只读写某个工作空间数据的视图，共享同一个连接池。
func (s *PGStore) Scope(ws string) *PGStore {
	c := *s
	c.ws = ws
	return &c
}

// OpenPGStore 连接数据库并建表（需要 pgvector 扩展）。
func OpenPGStore(ctx context.Context, dsn string, dim int) (*PGStore, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	if err := db.PingContext(ctx); err != nil {
		return nil, fmt.Errorf("连接 PostgreSQL 失败: %w", err)
	}
	s := &PGStore{db: db, dim: dim, ws: "default"}
	// 表名带上向量维度：换用不同维度的向量模型时自动使用新表，避免维度不一致（需要重新导入文档）
	if err := EnsureTables(ctx, db, dim); err != nil {
		db.Close()
		return nil, err
	}
	var ver string
	if err := db.QueryRowContext(ctx, `SELECT extversion FROM pg_extension WHERE extname='vector'`).Scan(&ver); err == nil {
		s.iterative = versionAtLeast(ver, 0, 8)
	}
	return s, nil
}

func versionAtLeast(v string, major, minor int) bool {
	parts := strings.SplitN(v, ".", 3)
	if len(parts) < 2 {
		return false
	}
	a, _ := strconv.Atoi(parts[0])
	b, _ := strconv.Atoi(parts[1])
	return a > major || (a == major && b >= minor)
}

func (s *PGStore) Name() string { return "pgvector" }

// q 把 SQL 里的表名换成带维度后缀的实际表名。
func (s *PGStore) q(query string) string {
	suffix := "_" + strconv.Itoa(s.dim)
	return strings.NewReplacer("kb_documents", "kb_documents"+suffix, "kb_chunks", "kb_chunks"+suffix).Replace(query)
}

// Close 关闭连接。
func (s *PGStore) Close() error { return s.db.Close() }

func vecLiteral(v []float32) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, x := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(x), 'f', 6, 32))
	}
	b.WriteByte(']')
	return b.String()
}

func (s *PGStore) Upsert(ctx context.Context, doc Document, chunks []Chunk) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, s.q(`DELETE FROM kb_documents WHERE id=$1 AND workspace_id=$2`), doc.ID, s.ws); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, s.q(`INSERT INTO kb_documents (id,title,source,tags,chunks,runes,hash,created_at,workspace_id) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`),
		doc.ID, doc.Title, doc.Source, strings.Join(doc.Tags, ","), doc.Chunks, doc.Runes, doc.Hash, doc.CreatedAt, s.ws); err != nil {
		return err
	}
	for _, c := range chunks {
		if len(c.Vector) != s.dim {
			return fmt.Errorf("向量维度 %d 与表定义 %d 不一致", len(c.Vector), s.dim)
		}
		if _, err := tx.ExecContext(ctx, s.q(`INSERT INTO kb_chunks (id,doc_id,idx,heading,body,embedding,workspace_id) VALUES ($1,$2,$3,$4,$5,$6::vector,$7)`),
			c.ID, c.DocID, c.Index, c.Heading, c.Text, vecLiteral(c.Vector), s.ws); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *PGStore) Delete(ctx context.Context, docID string) error {
	_, err := s.db.ExecContext(ctx, s.q(`DELETE FROM kb_documents WHERE id=$1 AND workspace_id=$2`), docID, s.ws)
	return err
}

// DeleteAll 删除当前工作空间的全部文档（删除工作空间时使用）。
func (s *PGStore) DeleteAll(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, s.q(`DELETE FROM kb_documents WHERE workspace_id=$1`), s.ws)
	return err
}

func (s *PGStore) Documents(ctx context.Context) ([]Document, error) {
	rows, err := s.db.QueryContext(ctx, s.q(`SELECT id,title,source,tags,chunks,runes,hash,created_at FROM kb_documents WHERE workspace_id=$1 ORDER BY created_at DESC`), s.ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Document
	for rows.Next() {
		var d Document
		var tags string
		if err := rows.Scan(&d.ID, &d.Title, &d.Source, &tags, &d.Chunks, &d.Runes, &d.Hash, &d.CreatedAt); err != nil {
			return nil, err
		}
		if tags != "" {
			d.Tags = strings.Split(tags, ",")
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *PGStore) Chunks(ctx context.Context) ([]Chunk, error) {
	rows, err := s.db.QueryContext(ctx, s.q(`SELECT id,doc_id,idx,heading,body FROM kb_chunks WHERE workspace_id=$1 ORDER BY id`), s.ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Chunk
	for rows.Next() {
		var c Chunk
		if err := rows.Scan(&c.ID, &c.DocID, &c.Index, &c.Heading, &c.Text); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *PGStore) VectorSearch(ctx context.Context, vec []float32, k int) ([]Scored, error) {
	// 带 workspace_id 过滤的 HNSW 检索：pgvector 0.8+ 打开迭代扫描，保证过滤后仍能取满 k 条
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if s.iterative {
		if _, err := tx.ExecContext(ctx, `SET LOCAL hnsw.iterative_scan = strict_order`); err != nil {
			return nil, err
		}
	}
	rows, err := tx.QueryContext(ctx, s.q(`SELECT id,doc_id,idx,heading,body, 1 - (embedding <=> $1::vector) AS score
		FROM kb_chunks WHERE workspace_id=$3 ORDER BY embedding <=> $1::vector LIMIT $2`), vecLiteral(vec), k, s.ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Scored
	for rows.Next() {
		var sc Scored
		if err := rows.Scan(&sc.Chunk.ID, &sc.Chunk.DocID, &sc.Chunk.Index, &sc.Chunk.Heading, &sc.Chunk.Text, &sc.Score); err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

// EnsureTables 建好（或升级）某个向量维度的知识库表。恢复备份时，备份里的维度可能和当前向量模型不同，也用它建表。
func EnsureTables(ctx context.Context, db *sql.DB, dim int) error {
	tmp := &PGStore{dim: dim}
	migs := ragMigrations(dim)
	for i := range migs {
		for j, q := range migs[i].SQL {
			migs[i].SQL[j] = tmp.q(q)
		}
	}
	if _, err := store.Migrate(ctx, db, RagComponent(dim), migs); err != nil {
		return fmt.Errorf("初始化 pgvector 表失败: %w", err)
	}
	return nil
}

// RagComponent 是某个向量维度的知识库表在 schema_migrations 里的组件名。
// 表名带维度后缀，换用不同维度的向量模型时会建一套新表（需要重新导入文档），迁移也分开记录。
func RagComponent(dim int) string { return "rag_" + strconv.Itoa(dim) }

// ragMigrations 是知识库表的迁移（表名在执行前换成带维度后缀的实际表名）。
// 第 1 版和早期版本启动时建的表完全一致，老库升级时直接记为已执行。
func ragMigrations(dim int) []store.Migration {
	return []store.Migration{
		{Version: 1, Name: "kb_documents / kb_chunks", SQL: []string{
			`CREATE EXTENSION IF NOT EXISTS vector`,
			`CREATE TABLE IF NOT EXISTS kb_documents (
				id TEXT PRIMARY KEY,
				title TEXT NOT NULL,
				source TEXT NOT NULL,
				tags TEXT NOT NULL DEFAULT '',
				chunks INT NOT NULL,
				runes INT NOT NULL,
				hash TEXT NOT NULL,
				created_at TIMESTAMPTZ NOT NULL)`,
			fmt.Sprintf(`CREATE TABLE IF NOT EXISTS kb_chunks (
				id TEXT PRIMARY KEY,
				doc_id TEXT NOT NULL REFERENCES kb_documents(id) ON DELETE CASCADE,
				idx INT NOT NULL,
				heading TEXT NOT NULL,
				body TEXT NOT NULL,
				embedding vector(%d) NOT NULL)`, dim),
			`ALTER TABLE kb_documents ADD COLUMN IF NOT EXISTS workspace_id TEXT NOT NULL DEFAULT 'default'`,
			`ALTER TABLE kb_chunks ADD COLUMN IF NOT EXISTS workspace_id TEXT NOT NULL DEFAULT 'default'`,
			`CREATE INDEX IF NOT EXISTS kb_documents_ws ON kb_documents (workspace_id, created_at DESC)`,
			`CREATE INDEX IF NOT EXISTS kb_chunks_ws ON kb_chunks (workspace_id)`,
			`CREATE INDEX IF NOT EXISTS kb_chunks_doc ON kb_chunks (doc_id)`,
			`CREATE INDEX IF NOT EXISTS kb_chunks_hnsw ON kb_chunks USING hnsw (embedding vector_cosine_ops)`,
		}},
	}
}
