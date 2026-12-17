package rag

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
)

// 命令行批量导入和界面上传走同一套解析：Word、HTML 也能导入，不支持的格式跳过。
func TestIngestDirFormats(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	docx, err := os.ReadFile("../docparse/testdata/policy.docx")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{
		"制度/差旅.docx": docx,
		"faq.md":     []byte("# 常见问题\n\n打印机坏了找行政部。"),
		"wifi.html":  []byte("<html><head><title>无线网络</title></head><body><p>访客网络密码每周一更换。</p></body></html>"),
		"logo.png":   []byte("not a doc"),
	}
	for name, data := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mem, _ := NewMemoryStore("")
	kb, err := NewKB(ctx, mem, llm.NewHashEmbedder(256))
	if err != nil {
		t.Fatal(err)
	}
	docs, err := kb.IngestDir(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	titles := map[string]string{}
	for _, d := range docs {
		titles[d.Source] = d.Title
	}
	if len(docs) != 3 || titles["wifi.html"] != "无线网络" || titles["faq.md"] != "常见问题" || titles["制度/差旅.docx"] == "" {
		t.Fatalf("导入结果不对：%v", titles)
	}
}
