package rag

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"

	_ "github.com/jackc/pgx/v5/stdlib" // PostgreSQL 驱动
)

// PGStore 使用 PostgreSQL + pgvector 存储向量，HNSW 索引做近似最近邻检索，适合大规模知识库。
type PGStore struct {
	db  *sql.DB
	dim int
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
	s := &PGStore{db: db, dim: dim}
	// 表名带上向量维度：换用不同维度的向量模型时自动使用新表，避免维度不一致（需要重新导入文档）
	stmts := []string{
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
		`CREATE INDEX IF NOT EXISTS kb_chunks_doc ON kb_chunks (doc_id)`,
		`CREATE INDEX IF NOT EXISTS kb_chunks_hnsw ON kb_chunks USING hnsw (embedding vector_cosine_ops)`,
	}
	for _, q := range stmts {
		if _, err := db.ExecContext(ctx, s.q(q)); err != nil {
			db.Close()
			return nil, fmt.Errorf("初始化 pgvector 表失败: %w", err)
		}
	}
	return s, nil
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
	if _, err := tx.ExecContext(ctx, s.q(`DELETE FROM kb_documents WHERE id=$1`), doc.ID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, s.q(`INSERT INTO kb_documents (id,title,source,tags,chunks,runes,hash,created_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`),
		doc.ID, doc.Title, doc.Source, strings.Join(doc.Tags, ","), doc.Chunks, doc.Runes, doc.Hash, doc.CreatedAt); err != nil {
		return err
	}
	for _, c := range chunks {
		if len(c.Vector) != s.dim {
			return fmt.Errorf("向量维度 %d 与表定义 %d 不一致", len(c.Vector), s.dim)
		}
		if _, err := tx.ExecContext(ctx, s.q(`INSERT INTO kb_chunks (id,doc_id,idx,heading,body,embedding) VALUES ($1,$2,$3,$4,$5,$6::vector)`),
			c.ID, c.DocID, c.Index, c.Heading, c.Text, vecLiteral(c.Vector)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *PGStore) Delete(ctx context.Context, docID string) error {
	_, err := s.db.ExecContext(ctx, s.q(`DELETE FROM kb_documents WHERE id=$1`), docID)
	return err
}

func (s *PGStore) Documents(ctx context.Context) ([]Document, error) {
	rows, err := s.db.QueryContext(ctx, s.q(`SELECT id,title,source,tags,chunks,runes,hash,created_at FROM kb_documents ORDER BY created_at DESC`))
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
	rows, err := s.db.QueryContext(ctx, s.q(`SELECT id,doc_id,idx,heading,body FROM kb_chunks ORDER BY id`))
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
	rows, err := s.db.QueryContext(ctx, s.q(`SELECT id,doc_id,idx,heading,body, 1 - (embedding <=> $1::vector) AS score
		FROM kb_chunks ORDER BY embedding <=> $1::vector LIMIT $2`), vecLiteral(vec), k)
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
