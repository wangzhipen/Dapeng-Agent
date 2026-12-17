package prompt

import (
	"errors"
	"strings"
	"testing"

	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

func TestRenderAndVersions(t *testing.T) {
	dir := t.TempDir()
	fs, _ := store.NewFileStore(dir)
	s, err := Load("../../prompts", store.Of(fs, "prompt", "default"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Render("ticket-reply", "", map[string]string{"ticket": "x"}); err == nil {
		t.Fatal("缺少变量时应报错")
	}
	sys, user, err := s.Render("order-reminder", "", map[string]string{"order": "SO-1", "knowledge": "规则"})
	if err != nil {
		t.Fatal(err)
	}
	if sys == "" || !strings.Contains(user, "SO-1") || strings.Contains(user, "{{") {
		t.Fatalf("渲染结果不对：%q", user)
	}
	if _, err := s.Get("assistant", "v9"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("不存在的版本应返回 ErrNotFound：%v", err)
	}
	if err := s.AddVersion("assistant", Version{Version: "v4", System: "你是{{agent_name}}。", Note: "测试"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetActive("assistant", "v4"); err != nil {
		t.Fatal(err)
	}
	v, _ := s.Get("assistant", "")
	if v.Version != "v4" {
		t.Fatalf("生效版本应切到 v4：%s", v.Version)
	}
	// 覆盖写入后重新加载仍然生效
	fs2, _ := store.NewFileStore(dir)
	s2, err := Load("../../prompts", store.Of(fs2, "prompt", "default"))
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := s2.Get("assistant", ""); v.Version != "v4" {
		t.Fatalf("重新加载后生效版本应是 v4：%s", v.Version)
	}
}

func TestDiffLines(t *testing.T) {
	d := DiffLines("a\nb\nc", "a\nB\nc\nd")
	var ops string
	for _, l := range d {
		ops += l.Op
	}
	if ops != " -+ +" && ops != " +- +" {
		t.Fatalf("对比结果不对：%q %+v", ops, d)
	}
	if len(DiffLines("", "")) != 0 {
		t.Fatal("两个空文本应没有差异行")
	}
}
