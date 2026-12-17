package backup

import (
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func gz(s string) *bytes.Reader {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	w.Write([]byte(s))
	w.Close()
	return bytes.NewReader(b.Bytes())
}

func TestReadHeader(t *testing.T) {
	if _, err := ReadHeader(strings.NewReader("not gzip")); err == nil {
		t.Fatal("不是 gzip 应报错")
	}
	if _, err := ReadHeader(gz(`{"format":"other"}` + "\n")); err == nil {
		t.Fatal("别的格式应报错")
	}
	if _, err := ReadHeader(gz(`{"format":"dapeng-agent-backup","version":99}` + "\n")); err == nil || !strings.Contains(err.Error(), "升级") {
		t.Fatalf("新版本格式应提示升级：%v", err)
	}
	if _, err := ReadHeader(gz(`{"format":"dapeng-agent-backup","version":1,"tables":["pg_authid"]}` + "\n")); err == nil {
		t.Fatal("不认识的表名应报错")
	}
	h, err := ReadHeader(gz(`{"format":"dapeng-agent-backup","version":1,"tables":["app_records","kb_documents_512","kb_chunks_512"]}` + "\n"))
	if err != nil || len(h.Tables) != 3 {
		t.Fatalf("合法的文件头：%+v %v", h, err)
	}
}

func TestDimensionAndRank(t *testing.T) {
	for in, want := range map[string]int{"kb_chunks_1536": 1536, "kb_documents_512": 512, "app_records": 0} {
		if got := Dimension(in); got != want {
			t.Errorf("Dimension(%s)=%d", in, got)
		}
	}
	if !(rank("app_records") < rank("kb_documents_8") && rank("kb_documents_8") < rank("kb_chunks_8")) {
		t.Fatal("文档表要排在分块表前面")
	}
}

func TestList(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"dapeng-20261201-020000.jsonl.gz", "dapeng-20261203-020000.jsonl.gz", "other.txt", ".backup-123"} {
		os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o600)
	}
	files, err := List(dir)
	if err != nil || len(files) != 2 || files[0].Name != "dapeng-20261203-020000.jsonl.gz" || files[0].CreatedAt.Day() != 3 {
		t.Fatalf("只列出备份文件，新的在前：%+v %v", files, err)
	}
	if files, err := List(filepath.Join(dir, "missing")); err != nil || files != nil {
		t.Fatal("目录不存在时返回空")
	}
}
