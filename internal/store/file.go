package store

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"time"
)

// FileStore 把每个 (workspace, kind) 存成一个 JSON 文件，适合演示和单机试用。
// Limits 可以限制某类记录最多保留多少条（超出时删除最旧的），避免运行记录无限增长。
type FileStore struct {
	dir    string
	Limits map[string]int

	mu    sync.Mutex
	cache map[string]map[string]*Doc // 文件名 -> id -> 记录
}

// NewFileStore 创建文件存储。
func NewFileStore(dir string) (*FileStore, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &FileStore{dir: dir, cache: map[string]map[string]*Doc{}}, nil
}

func (s *FileStore) Name() string { return "file" }
func (s *FileStore) Close() error { return nil }

var reSafe = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

func (s *FileStore) file(kind, ws string) string {
	return filepath.Join(s.dir, reSafe.ReplaceAllString(ws, "_"), reSafe.ReplaceAllString(kind, "_")+".json")
}

func (s *FileStore) loadLocked(path string) (map[string]*Doc, error) {
	if m, ok := s.cache[path]; ok {
		return m, nil
	}
	m := map[string]*Doc{}
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if len(data) > 0 {
		var list []*Doc
		if err := json.Unmarshal(data, &list); err != nil {
			return nil, err
		}
		for _, d := range list {
			m[d.ID] = d
		}
	}
	s.cache[path] = m
	return m, nil
}

func sorted(m map[string]*Doc) []*Doc {
	list := make([]*Doc, 0, len(m))
	for _, d := range m {
		list = append(list, d)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].CreatedAt.Equal(list[j].CreatedAt) {
			return list[i].ID > list[j].ID
		}
		return list[i].CreatedAt.After(list[j].CreatedAt)
	})
	return list
}

func (s *FileStore) saveLocked(path, kind string, m map[string]*Doc) error {
	list := sorted(m)
	if n := s.Limits[kind]; n > 0 && len(list) > n {
		for _, old := range list[n:] {
			delete(m, old.ID)
		}
		list = list[:n]
	}
	data, err := json.Marshal(list)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (s *FileStore) Put(_ context.Context, kind, ws, id string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	path := s.file(kind, ws)
	m, err := s.loadLocked(path)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	if d, ok := m[id]; ok {
		d.Data, d.UpdatedAt = data, now
	} else {
		m[id] = &Doc{ID: id, Data: data, CreatedAt: now, UpdatedAt: now}
	}
	return s.saveLocked(path, kind, m)
}

func (s *FileStore) Get(_ context.Context, kind, ws, id string, v any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.loadLocked(s.file(kind, ws))
	if err != nil {
		return err
	}
	d, ok := m[id]
	if !ok {
		return ErrNotFound
	}
	return json.Unmarshal(d.Data, v)
}

func (s *FileStore) List(_ context.Context, kind, ws string, limit int) ([]Doc, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.loadLocked(s.file(kind, ws))
	if err != nil {
		return nil, err
	}
	list := sorted(m)
	if limit > 0 && len(list) > limit {
		list = list[:limit]
	}
	out := make([]Doc, len(list))
	for i, d := range list {
		out[i] = *d
	}
	return out, nil
}

// Find 按条件查询（新的在前）。
func (s *FileStore) Find(_ context.Context, kind, ws string, f Find) ([]Doc, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.loadLocked(s.file(kind, ws))
	if err != nil {
		return nil, err
	}
	var out []Doc
	for _, d := range sorted(m) {
		if matchDoc(d, f) {
			out = append(out, *d)
			if f.Limit > 0 && len(out) >= f.Limit {
				break
			}
		}
	}
	return out, nil
}

func (s *FileStore) Delete(_ context.Context, kind, ws, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := s.file(kind, ws)
	m, err := s.loadLocked(path)
	if err != nil {
		return err
	}
	if _, ok := m[id]; !ok {
		return nil
	}
	delete(m, id)
	return s.saveLocked(path, kind, m)
}

func (s *FileStore) DeleteWorkspace(_ context.Context, ws string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := filepath.Join(s.dir, reSafe.ReplaceAllString(ws, "_"))
	for path := range s.cache {
		if filepath.Dir(path) == dir {
			delete(s.cache, path)
		}
	}
	return os.RemoveAll(dir)
}

// DeleteBefore 删除所有工作空间里某类创建时间早于 before 的记录，返回删除条数（数据保留策略用）。
func (s *FileStore) DeleteBefore(_ context.Context, kind string, before time.Time) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	dirs, err := os.ReadDir(s.dir)
	if err != nil {
		return 0, err
	}
	var n int64
	name := reSafe.ReplaceAllString(kind, "_") + ".json"
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		path := filepath.Join(s.dir, d.Name(), name)
		if _, err := os.Stat(path); err != nil {
			continue
		}
		m, err := s.loadLocked(path)
		if err != nil {
			return n, err
		}
		removed := 0
		for id, doc := range m {
			if doc.CreatedAt.Before(before) {
				delete(m, id)
				removed++
			}
		}
		if removed > 0 {
			if err := s.saveLocked(path, kind, m); err != nil {
				return n, err
			}
			n += int64(removed)
		}
	}
	return n, nil
}
