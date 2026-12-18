package backup

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// AWS 文档里的签名示例（GET Object，带 Range 头），用来确认签名算法和官方一致。
func TestS3SignMatchesAWSExample(t *testing.T) {
	s := &S3{
		Endpoint: "https://s3.amazonaws.com", Bucket: "examplebucket", VirtualHost: true, Region: "us-east-1",
		AccessKey: "AKIAIOSFODNN7EXAMPLE", SecretKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		now: func() time.Time { return time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC) },
	}
	u, err := s.objectURL("test.txt")
	if err != nil {
		t.Fatal(err)
	}
	if u.String() != "https://examplebucket.s3.amazonaws.com/test.txt" {
		t.Fatalf("url = %s", u)
	}
	req, _ := http.NewRequest(http.MethodGet, u.String(), nil)
	req.Header.Set("Range", "bytes=0-9")
	s.sign(req, emptySHA256)
	want := "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, " +
		"SignedHeaders=host;range;x-amz-content-sha256;x-amz-date, " +
		"Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"
	if got := req.Header.Get("Authorization"); got != want {
		t.Fatalf("Authorization =\n%s\nwant\n%s", got, want)
	}
}

// fakeS3 是一个最简单的 path-style 对象存储，只检查请求带了签名。
type fakeS3 struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=ak/") || r.Header.Get("X-Amz-Content-Sha256") == "" {
		w.WriteHeader(403)
		fmt.Fprint(w, "<Error><Code>AccessDenied</Code><Message>bad signature</Message></Error>")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	key := strings.TrimPrefix(r.URL.Path, "/bkt/")
	switch {
	case r.Method == http.MethodPut:
		b, _ := io.ReadAll(r.Body)
		f.objects[key] = b
	case r.Method == http.MethodDelete:
		delete(f.objects, key)
		w.WriteHeader(204)
	case r.Method == http.MethodGet && r.URL.Path == "/bkt/":
		prefix := r.URL.Query().Get("prefix")
		var keys []string
		for k := range f.objects {
			if strings.HasPrefix(k, prefix) {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		fmt.Fprint(w, "<ListBucketResult>")
		for _, k := range keys {
			fmt.Fprintf(w, "<Contents><Key>%s</Key><Size>%d</Size><LastModified>2026-12-18T00:00:00.000Z</LastModified></Contents>", k, len(f.objects[k]))
		}
		fmt.Fprint(w, "<IsTruncated>false</IsTruncated></ListBucketResult>")
	default:
		w.WriteHeader(404)
	}
}

func TestS3UploadListPrune(t *testing.T) {
	fs := &fakeS3{objects: map[string][]byte{"other/unrelated.txt": []byte("x")}}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	s := &S3{Endpoint: srv.URL, Bucket: "bkt", Prefix: "/dapeng/", AccessKey: "ak", SecretKey: "sk"}
	if !s.Enabled() {
		t.Fatal("配置完整时应该启用")
	}
	dir := t.TempDir()
	ctx := context.Background()
	for i, ts := range []string{"20261216-010000", "20261217-010000", "20261218-010000"} {
		p := filepath.Join(dir, filePrefix+ts+fileSuffix)
		if err := os.WriteFile(p, []byte(strings.Repeat("b", i+1)), 0o600); err != nil {
			t.Fatal(err)
		}
		key, err := s.Upload(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		if key != "dapeng/"+filePrefix+ts+fileSuffix {
			t.Fatalf("key = %s", key)
		}
	}
	files, err := s.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 3 || files[0].Name != filePrefix+"20261218-010000"+fileSuffix || files[0].Bytes != 3 {
		t.Fatalf("list = %+v", files)
	}
	n, err := s.Prune(ctx, 2)
	if err != nil || n != 1 {
		t.Fatalf("prune = %d, %v", n, err)
	}
	if _, ok := fs.objects["dapeng/"+filePrefix+"20261216-010000"+fileSuffix]; ok {
		t.Fatal("最旧的备份应该被删掉")
	}
	if _, ok := fs.objects["other/unrelated.txt"]; !ok {
		t.Fatal("前缀以外的对象不能动")
	}

	bad := &S3{Endpoint: srv.URL, Bucket: "bkt", AccessKey: "wrong", SecretKey: "sk"}
	if _, err := bad.List(ctx); err == nil || !strings.Contains(err.Error(), "AccessDenied") {
		t.Fatalf("签名不对时应该带上对象存储的错误：%v", err)
	}
	if _, err := (&S3{Endpoint: "obs.example.com", Bucket: "b", AccessKey: "a", SecretKey: "s"}).List(ctx); err == nil || !strings.Contains(err.Error(), "地址") {
		t.Fatalf("地址不带 https:// 时应该提示：%v", err)
	}
}
