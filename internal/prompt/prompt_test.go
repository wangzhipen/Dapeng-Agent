package prompt

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	if _, err := s.Get("assistant", "v99"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("不存在的版本应返回 ErrNotFound：%v", err)
	}
	if err := s.AddVersion("assistant", Version{Version: "v9", System: "你是{{agent_name}}。", Note: "测试"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetActive("assistant", "v9"); err != nil {
		t.Fatal(err)
	}
	v, _ := s.Get("assistant", "")
	if v.Version != "v9" {
		t.Fatalf("生效版本应切到 v9：%s", v.Version)
	}
	// 覆盖写入后重新加载仍然生效
	fs2, _ := store.NewFileStore(dir)
	s2, err := Load("../../prompts", store.Of(fs2, "prompt", "default"))
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := s2.Get("assistant", ""); v.Version != "v9" {
		t.Fatalf("重新加载后生效版本应是 v9：%s", v.Version)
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

// 升级后仓库里新增的内置版本和用户以前自己建的版本同名时，用户的版本改名保留，生效版本跟着走。
func TestLoadRenamesClashingCustomVersion(t *testing.T) {
	dir := t.TempDir()
	fs, err := store.NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	col := store.Of(fs, "prompt", "default")
	o := overrides{
		Active:   map[string]string{"assistant": "v2"},
		Versions: map[string][]Version{"assistant": {{Version: "v2", System: "用户自己写的", Note: "旧"}}},
	}
	o.Versions["assistant"][0].CreatedAt = time.Now().UTC()
	if err := col.Put(context.Background(), "overrides", o); err != nil {
		t.Fatal(err)
	}
	s, err := Load("../../prompts", col)
	if err != nil {
		t.Fatal(err)
	}
	v, err := s.Get("assistant", "")
	if err != nil || v.Version != "v2-custom" || v.System != "用户自己写的" {
		t.Fatalf("同名的自定义版本应改名保留并保持生效：%+v %v", v, err)
	}
	if b, _ := s.Get("assistant", "v2"); b.System == "用户自己写的" {
		t.Fatal("内置 v2 被覆盖了")
	}
}

func TestBuiltinAndRecommended(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.yaml"), []byte("id: a\nactive: v2\nversions:\n  - {version: v1, system: one}\n  - {version: v2, system: two}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Load(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddVersion("a", Version{Version: "v3", System: "three", Builtin: true}); err != nil {
		t.Fatal(err)
	}
	_ = s.SetActive("a", "v1")
	tpl := s.List()[0]
	if tpl.Recommended != "v2" || tpl.Active != "v1" || !tpl.Versions[0].Builtin || !tpl.Versions[1].Builtin || tpl.Versions[2].Builtin {
		t.Fatalf("内置版本和推荐版本：%+v", tpl)
	}
}
