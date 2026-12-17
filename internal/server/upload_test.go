package server

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func upload(t *testing.T, url, token, name string, data []byte, title string) (int, string) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if title != "" {
		mw.WriteField("title", title)
	}
	fw, _ := mw.CreateFormFile("file", name)
	fw.Write(data)
	mw.Close()
	req, _ := http.NewRequest("POST", url+"/api/kb/upload", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestUploadWordAndPDF(t *testing.T) {
	ts := newTestServer(t, "tok", "")
	docx, err := os.ReadFile("../docparse/testdata/policy.docx")
	if err != nil {
		t.Fatal(err)
	}
	code, body := upload(t, ts.URL, "tok", "差旅报销制度.docx", docx, "")
	if code != 201 || !strings.Contains(body, `"title":"差旅报销制度"`) {
		t.Fatalf("上传 Word：%d %s", code, body)
	}
	// 表格里的内容也要能检索到，且来源是 Word 的章节
	code, body = do(t, "POST", ts.URL+"/api/kb/search", "tok", `{"query":"P6 坐火车什么座位","k":3}`)
	var res struct {
		Hits []struct {
			Text    string `json:"text"`
			Source  string `json:"source"`
			Heading string `json:"heading"`
		} `json:"hits"`
	}
	json.Unmarshal([]byte(body), &res)
	found := false
	for _, h := range res.Hits {
		if strings.Contains(h.Text, "一等座") && h.Source == "upload/差旅报销制度.docx" {
			found = true
		}
	}
	if code != 200 || !found {
		t.Fatalf("检索不到 Word 表格内容：%s", body)
	}

	if _, err := exec.LookPath("pdftotext"); err == nil {
		pdf, _ := os.ReadFile("../docparse/testdata/policy.pdf")
		code, body = upload(t, ts.URL, "tok", "policy.pdf", pdf, "差旅制度（PDF 版）")
		if code != 201 || !strings.Contains(body, "差旅制度（PDF 版）") {
			t.Fatalf("上传 PDF：%d %s", code, body)
		}
	}

	code, body = upload(t, ts.URL, "tok", "old.doc", []byte("x"), "")
	if code != 400 || !strings.Contains(body, ".docx") {
		t.Fatalf("旧版 .doc 应拒绝并说明支持的格式：%d %s", code, body)
	}
	code, body = upload(t, ts.URL, "tok", "scan.pdf", []byte("not a pdf"), "")
	if code != 400 || !strings.Contains(body, "PDF") {
		t.Fatalf("坏 PDF：%d %s", code, body)
	}
}
