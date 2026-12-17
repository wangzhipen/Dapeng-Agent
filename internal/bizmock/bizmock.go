// Package bizmock 是一个内置的“模拟业务系统”，让项目开箱即可演示对接业务系统：
//   - /mock/biz：工单系统（查询、创建、更新工单）、订单系统、员工通讯录；
//   - /mock/panel：模拟 Server-Planel 面板的主机与告警接口（与面板 /api/v8 路径一致）。
//
// 实际部署时，把 connectors.yaml 里的 base_url 换成真实系统地址即可，智能体代码不用改。
package bizmock

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// Ticket 是一张工单。
type Ticket struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Category    string    `json:"category"`
	Priority    string    `json:"priority"`
	Status      string    `json:"status"`
	Assignee    string    `json:"assignee"`
	Reporter    string    `json:"reporter"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// Server 保存模拟数据。
type Server struct {
	mu      sync.Mutex
	tickets map[string]*Ticket
	next    int
	now     func() time.Time
}

// New 创建带种子数据的模拟系统。
func New() *Server {
	s := &Server{tickets: map[string]*Ticket{}, next: 1004, now: time.Now}
	base := time.Date(2026, 12, 15, 9, 0, 0, 0, time.FixedZone("CST", 8*3600))
	seed := []Ticket{
		{ID: "T-1001", Title: "VPN 连不上", Description: "在家办公时公司 VPN 一直提示认证失败，已经重启过客户端。", Category: "网络", Priority: "medium", Status: "open", Reporter: "李娜"},
		{ID: "T-1002", Title: "报销单被退回", Description: "11 月差旅报销被财务退回，说发票抬头不对，不知道该怎么改。", Category: "财务", Priority: "low", Status: "processing", Assignee: "王芳", Reporter: "陈磊"},
		{ID: "T-1003", Title: "订单系统生产环境无法下单", Description: "生产环境下单接口全部报 500，客户无法下单，影响所有门店。", Category: "运维", Priority: "high", Status: "open", Reporter: "赵强"},
	}
	for i := range seed {
		t := seed[i]
		t.CreatedAt = base.Add(time.Duration(i) * time.Hour)
		t.UpdatedAt = t.CreatedAt
		s.tickets[t.ID] = &t
	}
	return s
}

var employees = []map[string]any{
	{"name": "王芳", "dept": "财务部", "role": "报销审核", "skills": []string{"财务", "报销"}},
	{"name": "刘洋", "dept": "IT 部", "role": "网络工程师", "skills": []string{"网络", "VPN", "IT 支持"}},
	{"name": "周敏", "dept": "运维部", "role": "SRE 值班", "skills": []string{"运维", "数据库", "部署"}},
	{"name": "孙丽", "dept": "人事部", "role": "HRBP", "skills": []string{"人事", "考勤", "入职"}},
	{"name": "陈磊", "dept": "销售部", "role": "销售经理", "skills": []string{"订单"}},
}

var orders = map[string]map[string]any{
	"SO-20261201": {"id": "SO-20261201", "customer": "华东一号门店", "amount": 12800.0, "status": "已发货", "items": 36, "logistics": "顺丰 SF1234567890", "createdAt": "2026-12-01"},
	"SO-20261208": {"id": "SO-20261208", "customer": "杭州旗舰店", "amount": 5420.5, "status": "待付款", "items": 12, "createdAt": "2026-12-08"},
	"SO-20261215": {"id": "SO-20261215", "customer": "上海体验店", "amount": 31999.0, "status": "备货中", "items": 80, "createdAt": "2026-12-15"},
}

var hosts = []map[string]any{
	{"id": "h-web-01", "name": "web-01", "os": "Ubuntu 24.04", "online": true, "cpu": 37.5, "memory": 61.2, "disk": 48.0, "agentVersion": "2.9.3"},
	{"id": "h-db-01", "name": "db-01", "os": "Debian 12", "online": true, "cpu": 82.4, "memory": 88.9, "disk": 91.3, "agentVersion": "2.9.3"},
	{"id": "h-win-01", "name": "win-office", "os": "Windows 11", "online": false, "cpu": 0.0, "memory": 0.0, "disk": 55.0, "agentVersion": "2.8.1"},
}

var alerts = []map[string]any{
	{"host": "db-01", "level": "warning", "metric": "disk", "value": 91.3, "message": "磁盘使用率超过 90%", "since": "2026-12-17 08:10"},
	{"host": "win-office", "level": "critical", "metric": "heartbeat", "message": "主机离线超过 30 分钟", "since": "2026-12-17 07:40"},
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// Handler 返回挂在 /mock 下的路由。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /mock/biz/tickets", s.listTickets)
	mux.HandleFunc("POST /mock/biz/tickets", s.createTicket)
	mux.HandleFunc("GET /mock/biz/tickets/{id}", s.getTicket)
	mux.HandleFunc("PATCH /mock/biz/tickets/{id}", s.updateTicket)
	mux.HandleFunc("GET /mock/biz/orders/{id}", func(w http.ResponseWriter, r *http.Request) {
		if o, ok := orders[strings.ToUpper(r.PathValue("id"))]; ok {
			writeJSON(w, 200, o)
			return
		}
		writeJSON(w, 404, map[string]string{"error": "订单不存在"})
	})
	mux.HandleFunc("GET /mock/biz/employees", func(w http.ResponseWriter, r *http.Request) {
		skill := r.URL.Query().Get("skill")
		var out []map[string]any
		for _, e := range employees {
			if skill == "" || containsSkill(e["skills"].([]string), skill) {
				out = append(out, e)
			}
		}
		writeJSON(w, 200, map[string]any{"employees": out})
	})
	mux.HandleFunc("GET /mock/panel/api/v8/hosts", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"hosts": hosts})
	})
	mux.HandleFunc("GET /mock/panel/api/v8/hosts/{hostId}/monitor/current", func(w http.ResponseWriter, r *http.Request) {
		for _, h := range hosts {
			if h["id"] == r.PathValue("hostId") || h["name"] == r.PathValue("hostId") {
				writeJSON(w, 200, map[string]any{"host": h["name"], "online": h["online"], "cpu": h["cpu"], "memory": h["memory"], "disk": h["disk"], "load1": 1.8, "sampledAt": "2026-12-17 09:00:00"})
				return
			}
		}
		writeJSON(w, 404, map[string]string{"error": "主机不存在"})
	})
	mux.HandleFunc("GET /mock/panel/api/v8/monitoring/alerts", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"alerts": alerts})
	})
	return mux
}

func containsSkill(skills []string, want string) bool {
	for _, s := range skills {
		if strings.EqualFold(s, want) {
			return true
		}
	}
	return false
}

func (s *Server) listTickets(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Ticket
	for _, t := range s.tickets {
		if status == "" || t.Status == status || (status == "open" && t.Status != "closed" && t.Status != "resolved") {
			out = append(out, *t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	writeJSON(w, 200, map[string]any{"tickets": out, "total": len(out)})
}

func (s *Server) getTicket(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tickets[strings.ToUpper(r.PathValue("id"))]
	if !ok {
		writeJSON(w, 404, map[string]string{"error": "工单不存在"})
		return
	}
	writeJSON(w, 200, t)
}

func (s *Server) createTicket(w http.ResponseWriter, r *http.Request) {
	var in Ticket
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil || strings.TrimSpace(in.Title) == "" {
		writeJSON(w, 400, map[string]string{"error": "需要 title"})
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	in.ID = fmt.Sprintf("T-%d", s.next)
	s.next++
	in.Status = "open"
	if in.Priority == "" {
		in.Priority = "medium"
	}
	if in.Reporter == "" {
		// 平台通过请求头告知是谁在操作，用作报修人
		if name, err := url.QueryUnescape(r.Header.Get("X-Dapeng-User-Name")); err == nil && name != "" {
			in.Reporter = name
		} else if email := r.Header.Get("X-Dapeng-User"); email != "" {
			in.Reporter = email
		} else {
			in.Reporter = "智能助手"
		}
	}
	in.CreatedAt, in.UpdatedAt = s.now(), s.now()
	s.tickets[in.ID] = &in
	writeJSON(w, 201, in)
}

func (s *Server) updateTicket(w http.ResponseWriter, r *http.Request) {
	var in map[string]string
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		writeJSON(w, 400, map[string]string{"error": "请求体不是 JSON"})
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tickets[strings.ToUpper(r.PathValue("id"))]
	if !ok {
		writeJSON(w, 404, map[string]string{"error": "工单不存在"})
		return
	}
	for k, v := range in {
		switch k {
		case "assignee":
			t.Assignee = v
		case "status":
			t.Status = v
		case "priority":
			t.Priority = v
		case "category":
			t.Category = v
		}
	}
	t.UpdatedAt = s.now()
	writeJSON(w, 200, t)
}

// Tickets 返回所有工单的副本（测试与演示用）。
func (s *Server) Tickets() []Ticket {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Ticket, 0, len(s.tickets))
	for _, t := range s.tickets {
		out = append(out, *t)
	}
	return out
}

// Ticket 返回指定工单的副本。
func (s *Server) Ticket(id string) (Ticket, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tickets[id]
	if !ok {
		return Ticket{}, false
	}
	return *t, true
}
