// Package prompt 管理提示词模板：版本化、变量渲染、切换生效版本，
// 并与评测集配合做 A/B 对比（见 internal/eval）。
package prompt

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

// Version 是提示词的一个版本。
type Version struct {
	Version   string    `yaml:"version" json:"version"`
	Note      string    `yaml:"note" json:"note"`
	System    string    `yaml:"system" json:"system"`
	User      string    `yaml:"user,omitempty" json:"user,omitempty"`
	CreatedAt time.Time `yaml:"created_at,omitempty" json:"createdAt,omitempty"`
	// Builtin 表示仓库自带的版本（不是运行中新建的）。
	Builtin bool `yaml:"-" json:"builtin,omitempty"`
}

// Template 是一个提示词及其全部版本。
type Template struct {
	ID          string    `yaml:"id" json:"id"`
	Name        string    `yaml:"name" json:"name"`
	Description string    `yaml:"description" json:"description"`
	Active      string    `yaml:"active" json:"active"`
	Versions    []Version `yaml:"versions" json:"versions"`
	// Recommended 是仓库推荐的生效版本（YAML 里的 active）。升级后仓库带来了更新的内置版本、
	// 而这个空间还在用旧的内置版本时，界面据此提示可以评测后切换。
	Recommended string `yaml:"-" json:"recommended,omitempty"`
}

// Variables 返回模板中用到的 {{变量}}。
func (v Version) Variables() []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range reVar.FindAllStringSubmatch(v.System+"\n"+v.User, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	return out
}

var (
	reVar       = regexp.MustCompile(`\{\{\s*([a-zA-Z_][a-zA-Z0-9_]*)\s*\}\}`)
	reVersionID = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,32}$`)

	ErrNotFound = errors.New("提示词不存在")
	ErrInvalid  = errors.New("提示词内容不合法")
)

// Store 从目录加载提示词，运行中的修改（新版本、切换生效版本）写入持久化层。
// 每个工作空间有自己的 Store：仓库里的 YAML 是共同的起点，各空间的改动互不影响。
type Store struct {
	mu    sync.RWMutex
	items map[string]*Template
	col   *store.Collection
}

type overrides struct {
	Active   map[string]string    `json:"active"`
	Versions map[string][]Version `json:"versions"`
}

// Load 读取 dir 下所有 *.yaml，并合并 col 中保存的运行时修改；col 为 nil 时不持久化。
func Load(dir string, col *store.Collection) (*Store, error) {
	s := &Store{items: map[string]*Template{}, col: col}
	files, err := filepath.Glob(filepath.Join(dir, "*.yaml"))
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var t Template
		if err := yaml.Unmarshal(data, &t); err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		if t.ID == "" || len(t.Versions) == 0 {
			return nil, fmt.Errorf("%s: 缺少 id 或 versions", f)
		}
		if t.Active == "" {
			t.Active = t.Versions[len(t.Versions)-1].Version
		}
		for i := range t.Versions {
			t.Versions[i].Builtin = true
		}
		t.Recommended = t.Active
		s.items[t.ID] = &t
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var o overrides
	switch err := col.Get(ctx, "overrides", &o); {
	case err == nil:
		renamed := map[string]map[string]string{}
		for id, vs := range o.Versions {
			t := s.items[id]
			if t == nil {
				continue
			}
			for _, v := range vs {
				// 新版本自带的内置版本可能和用户之前自己建的同名：保留用户的，改名为 xxx-custom
				if t.find(v.Version) != nil {
					old := v.Version
					for i := 1; t.find(v.Version) != nil; i++ {
						v.Version = fmt.Sprintf("%s-custom", old)
						if i > 1 {
							v.Version = fmt.Sprintf("%s-custom%d", old, i)
						}
					}
					if renamed[id] == nil {
						renamed[id] = map[string]string{}
					}
					renamed[id][old] = v.Version
				}
				t.Versions = append(t.Versions, v)
			}
		}
		for id, v := range o.Active {
			if n, ok := renamed[id][v]; ok {
				v = n
			}
			if t := s.items[id]; t != nil && t.find(v) != nil {
				t.Active = v
			}
		}
	case !errors.Is(err, store.ErrNotFound):
		return nil, err
	}
	return s, nil
}

func (t *Template) find(version string) *Version {
	for i := range t.Versions {
		if t.Versions[i].Version == version {
			return &t.Versions[i]
		}
	}
	return nil
}

// List 返回全部提示词。
func (s *Store) List() []Template {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Template, 0, len(s.items))
	for _, t := range s.items {
		cp := *t
		cp.Versions = append([]Version(nil), t.Versions...)
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Get 返回指定提示词的某个版本；version 为空时取生效版本。
func (s *Store) Get(id, version string) (Version, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t := s.items[id]
	if t == nil {
		return Version{}, ErrNotFound
	}
	if version == "" {
		version = t.Active
	}
	v := t.find(version)
	if v == nil {
		return Version{}, fmt.Errorf("%w: %s@%s", ErrNotFound, id, version)
	}
	return *v, nil
}

// Render 用变量填充模板，返回 system 与 user 两段文本。缺失的变量会报错，避免把空洞的提示词发给模型。
func (s *Store) Render(id, version string, vars map[string]string) (system, user string, err error) {
	v, err := s.Get(id, version)
	if err != nil {
		return "", "", err
	}
	var missing []string
	fill := func(text string) string {
		return reVar.ReplaceAllStringFunc(text, func(m string) string {
			name := reVar.FindStringSubmatch(m)[1]
			val, ok := vars[name]
			if !ok {
				missing = append(missing, name)
			}
			return val
		})
	}
	system, user = fill(v.System), fill(v.User)
	if len(missing) > 0 {
		return "", "", fmt.Errorf("提示词 %s 缺少变量: %s", id, strings.Join(missing, ", "))
	}
	return system, user, nil
}

// AddVersion 新增一个版本（不会自动生效）。
func (s *Store) AddVersion(id string, v Version) error {
	if !reVersionID.MatchString(v.Version) || strings.TrimSpace(v.System) == "" {
		return ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.items[id]
	if t == nil {
		return ErrNotFound
	}
	if t.find(v.Version) != nil {
		return fmt.Errorf("%w: 版本 %s 已存在", ErrInvalid, v.Version)
	}
	v.CreatedAt = time.Now().UTC()
	v.Builtin = false
	t.Versions = append(t.Versions, v)
	return s.saveLocked()
}

// SetActive 切换生效版本。
func (s *Store) SetActive(id, version string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.items[id]
	if t == nil || t.find(version) == nil {
		return ErrNotFound
	}
	t.Active = version
	return s.saveLocked()
}

func (s *Store) saveLocked() error {
	if s.col == nil {
		return nil
	}
	// 只保存运行时新增的版本与生效版本；仓库里的 YAML 保持原样，便于代码评审。
	o := overrides{Active: map[string]string{}, Versions: map[string][]Version{}}
	for id, t := range s.items {
		o.Active[id] = t.Active
		for _, v := range t.Versions {
			if !v.Builtin {
				o.Versions[id] = append(o.Versions[id], v)
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return s.col.Put(ctx, "overrides", o)
}
