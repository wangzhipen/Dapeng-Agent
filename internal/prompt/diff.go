package prompt

import "strings"

// DiffLine 是逐行对比的一行：Op 为 " "（相同）、"-"（只在旧版本里）、"+"（只在新版本里）。
type DiffLine struct {
	Op   string `json:"op"`
	Text string `json:"text"`
}

// VersionDiff 是两个版本的对比。
type VersionDiff struct {
	From    string     `json:"from"`
	To      string     `json:"to"`
	System  []DiffLine `json:"system"`
	User    []DiffLine `json:"user"`
	Added   int        `json:"added"`
	Removed int        `json:"removed"`
}

// Diff 对比同一提示词的两个版本。
func (s *Store) Diff(id, from, to string) (VersionDiff, error) {
	a, err := s.Get(id, from)
	if err != nil {
		return VersionDiff{}, err
	}
	b, err := s.Get(id, to)
	if err != nil {
		return VersionDiff{}, err
	}
	d := VersionDiff{From: a.Version, To: b.Version, System: DiffLines(a.System, b.System), User: DiffLines(a.User, b.User)}
	for _, l := range append(append([]DiffLine{}, d.System...), d.User...) {
		switch l.Op {
		case "+":
			d.Added++
		case "-":
			d.Removed++
		}
	}
	return d, nil
}

// DiffLines 用最长公共子序列做逐行对比。
func DiffLines(a, b string) []DiffLine {
	x, y := splitLines(a), splitLines(b)
	n, m := len(x), len(y)
	lcs := make([][]int, n+1)
	for i := range lcs {
		lcs[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if x[i] == y[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	out := []DiffLine{}
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case x[i] == y[j]:
			out = append(out, DiffLine{" ", x[i]})
			i, j = i+1, j+1
		case lcs[i+1][j] >= lcs[i][j+1]:
			out = append(out, DiffLine{"-", x[i]})
			i++
		default:
			out = append(out, DiffLine{"+", y[j]})
			j++
		}
	}
	for ; i < n; i++ {
		out = append(out, DiffLine{"-", x[i]})
	}
	for ; j < m; j++ {
		out = append(out, DiffLine{"+", y[j]})
	}
	return out
}

func splitLines(s string) []string {
	s = strings.TrimRight(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}
