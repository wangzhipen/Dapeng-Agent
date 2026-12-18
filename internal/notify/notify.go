// Package notify 把平台里的事件（工作流等待审批、运行失败、运行完成）推送到企业微信、钉钉、飞书群机器人或通用 Webhook。
//
// 每个工作空间单独配置自己的通知渠道。机器人地址里带着令牌，和签名密钥一起用平台主密钥加密保存，页面上只显示末尾几位。
package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/wangzhipen/Dapeng-Agent/internal/secret"
	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

// 渠道类型。
const (
	WeCom    = "wecom"
	DingTalk = "dingtalk"
	Feishu   = "feishu"
	Webhook  = "webhook"
)

// 事件。
const (
	EventApproval  = "approval"  // 工作流等待审批
	EventFailed    = "failed"    // 工作流运行失败
	EventSucceeded = "succeeded" // 工作流运行完成（带结果，适合日报这类定时流程）
)

// Events 是可以订阅的事件和说明。
var Events = map[string]string{
	EventApproval:  "工作流等待审批",
	EventFailed:    "工作流运行失败",
	EventSucceeded: "工作流运行完成",
}

var (
	ErrNotFound = errors.New("通知渠道不存在")
	ErrInvalid  = errors.New("通知渠道配置不对")
)

// Channel 是一个通知渠道（一个群机器人或一个 Webhook 地址）。
type Channel struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	Enabled bool   `json:"enabled"`
	// Events 是订阅的事件；Workflows 不为空时只推送这些流程的事件。
	Events    []string `json:"events"`
	Workflows []string `json:"workflows,omitempty"`

	URLSealed    string `json:"urlSealed,omitempty"`
	URLHint      string `json:"urlHint,omitempty"`
	SecretSealed string `json:"secretSealed,omitempty"`
	HasSecret    bool   `json:"hasSecret"`

	UpdatedBy string     `json:"updatedBy,omitempty"`
	UpdatedAt time.Time  `json:"updatedAt"`
	LastAt    *time.Time `json:"lastAt,omitempty"`
	LastError string     `json:"lastError,omitempty"`
}

// View 是给页面看的渠道：不含加密后的地址和密钥。
func (c Channel) View() Channel {
	c.URLSealed, c.SecretSealed = "", ""
	return c
}

// Wants 判断渠道是否订阅了某个流程的某个事件。
func (c Channel) Wants(event, workflow string) bool {
	return c.Enabled && slices.Contains(c.Events, event) && (len(c.Workflows) == 0 || slices.Contains(c.Workflows, workflow))
}

// Input 是新建或修改渠道的请求。URL / Secret 为空表示保留原值；ClearSecret 为 true 时去掉签名密钥。
type Input struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	Enabled     *bool    `json:"enabled"`
	Events      []string `json:"events"`
	Workflows   []string `json:"workflows"`
	URL         string   `json:"url"`
	Secret      string   `json:"secret"`
	ClearSecret bool     `json:"clearSecret"`
}

// Message 是一条通知。Text 是 Markdown（钉钉、企业微信、飞书都支持常用语法）。
type Message struct {
	Title string `json:"title"`
	Text  string `json:"text"`
	Link  string `json:"link,omitempty"`
	// 下面几项只放进通用 Webhook 的请求里，方便对方系统处理。
	Event     string `json:"event,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	Workflow  string `json:"workflow,omitempty"`
	RunID     string `json:"runId,omitempty"`
}

// Service 管理一个工作空间的通知渠道并负责发送。
type Service struct {
	WS     string
	col    *store.Collection
	box    *secret.Box
	Client *http.Client

	mu       sync.Mutex
	channels map[string]*Channel
	wg       sync.WaitGroup
}

// New 创建服务并读出已保存的渠道。
func New(ctx context.Context, ws string, col *store.Collection, box *secret.Box) (*Service, error) {
	s := &Service{WS: ws, col: col, box: box, Client: &http.Client{Timeout: 10 * time.Second}, channels: map[string]*Channel{}}
	chs, err := store.Load[*Channel](ctx, col, 0)
	if err != nil {
		return nil, err
	}
	for _, c := range chs {
		s.channels[c.ID] = c
	}
	return s, nil
}

func (s *Service) label(id, what string) string { return "ws." + s.WS + ".notify." + id + "." + what }

// List 返回全部渠道（按名称排序，不含密文）。
func (s *Service) List() []Channel {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Channel, 0, len(s.channels))
	for _, c := range s.channels {
		out = append(out, c.View())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Get 返回一个渠道（不含密文）。
func (s *Service) Get(id string) (Channel, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.channels[id]
	if !ok {
		return Channel{}, false
	}
	return c.View(), true
}

// Save 新建（id 为空）或修改渠道。
func (s *Service) Save(ctx context.Context, id string, in Input, by string) (Channel, error) {
	bad := func(msg string) (Channel, error) { return Channel{}, fmt.Errorf("%w：%s", ErrInvalid, msg) }
	s.mu.Lock()
	defer s.mu.Unlock()
	var c Channel
	if id != "" {
		old, ok := s.channels[id]
		if !ok {
			return Channel{}, ErrNotFound
		}
		c = *old
	} else {
		c = Channel{ID: newID(), Enabled: true}
	}
	if in.Type != "" {
		if id != "" && in.Type != c.Type && strings.TrimSpace(in.URL) == "" {
			return bad("换渠道类型时请重新填写地址")
		}
		c.Type = in.Type
	}
	switch c.Type {
	case WeCom, DingTalk, Feishu, Webhook:
	default:
		return bad("类型只能是 wecom、dingtalk、feishu、webhook")
	}
	c.Name = strings.TrimSpace(in.Name)
	if c.Name == "" {
		return bad("请填写名称，例如：运维值班群")
	}
	if in.Enabled != nil {
		c.Enabled = *in.Enabled
	}
	c.Events = nil
	for _, e := range in.Events {
		if _, ok := Events[e]; !ok {
			return bad("不认识的事件 " + e)
		}
		if !slices.Contains(c.Events, e) {
			c.Events = append(c.Events, e)
		}
	}
	c.Workflows = nil
	for _, w := range in.Workflows {
		if w = strings.TrimSpace(w); w != "" && !slices.Contains(c.Workflows, w) {
			c.Workflows = append(c.Workflows, w)
		}
	}
	if u := strings.TrimSpace(in.URL); u != "" {
		if err := checkURL(c.Type, u); err != nil {
			return bad(err.Error())
		}
		sealed, err := s.box.Seal(s.label(c.ID, "url"), u)
		if err != nil {
			return Channel{}, err
		}
		c.URLSealed, c.URLHint = sealed, secret.Hint(u)
	}
	if c.URLSealed == "" {
		return bad("请填写机器人的 Webhook 地址")
	}
	switch {
	case in.ClearSecret:
		c.SecretSealed, c.HasSecret = "", false
	case strings.TrimSpace(in.Secret) != "":
		sealed, err := s.box.Seal(s.label(c.ID, "secret"), strings.TrimSpace(in.Secret))
		if err != nil {
			return Channel{}, err
		}
		c.SecretSealed, c.HasSecret = sealed, true
	}
	c.UpdatedBy, c.UpdatedAt = by, time.Now().UTC()
	if err := s.col.Put(ctx, c.ID, &c); err != nil {
		return Channel{}, err
	}
	s.channels[c.ID] = &c
	return c.View(), nil
}

// Delete 删除渠道。
func (s *Service) Delete(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.channels[id]; !ok {
		return ErrNotFound
	}
	if err := s.col.Delete(ctx, id); err != nil {
		return err
	}
	delete(s.channels, id)
	return nil
}

// checkURL 检查地址：必须是 https（通用 Webhook 也允许 http，方便接内网系统），机器人类型要是对应平台的地址。
func checkURL(typ, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return errors.New("地址不对，请从群机器人设置里复制完整的 Webhook 地址")
	}
	want := map[string]string{WeCom: "qyapi.weixin.qq.com", DingTalk: "oapi.dingtalk.com", Feishu: ""}[typ]
	switch typ {
	case Webhook:
		if u.Scheme != "https" && u.Scheme != "http" {
			return errors.New("地址要以 http:// 或 https:// 开头")
		}
		if h := strings.ToLower(u.Hostname()); h == "169.254.169.254" || h == "metadata.google.internal" || h == "100.100.100.200" {
			return errors.New("不能发到云服务器的元数据地址")
		}
		return nil
	case Feishu:
		if u.Scheme != "https" || (u.Hostname() != "open.feishu.cn" && u.Hostname() != "open.larksuite.com") {
			return errors.New("飞书机器人地址应以 https://open.feishu.cn/ 开头")
		}
		return nil
	}
	if u.Scheme != "https" || u.Hostname() != want {
		return fmt.Errorf("地址应以 https://%s/ 开头", want)
	}
	return nil
}

func newID() string {
	b := make([]byte, 5)
	_, _ = rand.Read(b)
	return "nc_" + hex.EncodeToString(b)
}

// Dispatch 把事件推送到所有订阅了它的渠道，在后台发送，不阻塞调用方。
func (s *Service) Dispatch(event string, m Message) {
	if s == nil {
		return
	}
	s.mu.Lock()
	var targets []string
	for id, c := range s.channels {
		if c.Wants(event, m.Workflow) {
			targets = append(targets, id)
		}
	}
	s.mu.Unlock()
	m.Event, m.Workspace = event, s.WS
	for _, id := range targets {
		s.wg.Add(1)
		go func(id string) {
			defer s.wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err := s.SendTo(ctx, id, m); err != nil {
				slog.Warn("发送通知失败", "workspace", s.WS, "channel", id, "event", event, "err", err)
			}
		}(id)
	}
}

// Wait 等后台发送完成（测试和退出时用）。
func (s *Service) Wait() { s.wg.Wait() }

// SendTo 立即发送到一个渠道，并记录结果（最近一次发送时间和错误）。
func (s *Service) SendTo(ctx context.Context, id string, m Message) error {
	s.mu.Lock()
	c, ok := s.channels[id]
	var ch Channel
	if ok {
		ch = *c
	}
	s.mu.Unlock()
	if !ok {
		return ErrNotFound
	}
	if m.Workspace == "" {
		m.Workspace = s.WS
	}
	u, err := s.box.Unseal(s.label(ch.ID, "url"), ch.URLSealed)
	if err != nil {
		return fmt.Errorf("解不开保存的地址（SECRET_KEY 变了？），请重新填写：%w", err)
	}
	sec := ""
	if ch.SecretSealed != "" {
		if sec, err = s.box.Unseal(s.label(ch.ID, "secret"), ch.SecretSealed); err != nil {
			return fmt.Errorf("解不开保存的签名密钥，请重新填写：%w", err)
		}
	}
	err = send(ctx, s.Client, ch.Type, u, sec, m, time.Now())
	now := time.Now().UTC()
	s.mu.Lock()
	if c, ok := s.channels[id]; ok {
		c.LastAt, c.LastError = &now, ""
		if err != nil {
			c.LastError = err.Error()
		}
		cp := *c
		s.mu.Unlock()
		pctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = s.col.Put(pctx, cp.ID, &cp)
		cancel()
	} else {
		s.mu.Unlock()
	}
	return err
}

// 各平台对消息长度有限制（企业微信 markdown 4096 字节），留些余量。
const maxText = 3500

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "\n…（内容过长，已截断）"
}

// body 按渠道类型组装请求体，并返回签名后的地址。
func body(typ, rawURL, sec string, m Message, now time.Time) (string, []byte, http.Header, error) {
	text := clip(strings.TrimSpace(m.Text), maxText)
	link := ""
	if m.Link != "" {
		link = "\n\n[打开平台查看](" + m.Link + ")"
	}
	h := http.Header{"Content-Type": {"application/json"}}
	var v any
	switch typ {
	case WeCom:
		v = map[string]any{"msgtype": "markdown", "markdown": map[string]string{"content": "**" + m.Title + "**\n" + text + link}}
	case DingTalk:
		v = map[string]any{"msgtype": "markdown", "markdown": map[string]string{"title": m.Title, "text": "### " + m.Title + "\n" + text + link}}
		if sec != "" {
			ts := strconv.FormatInt(now.UnixMilli(), 10)
			mac := hmac.New(sha256.New, []byte(sec))
			mac.Write([]byte(ts + "\n" + sec))
			sign := url.QueryEscape(base64.StdEncoding.EncodeToString(mac.Sum(nil)))
			sep := "&"
			if !strings.Contains(rawURL, "?") {
				sep = "?"
			}
			rawURL += sep + "timestamp=" + ts + "&sign=" + sign
		}
	case Feishu:
		card := map[string]any{
			"header":   map[string]any{"title": map[string]string{"tag": "plain_text", "content": m.Title}},
			"elements": []any{map[string]string{"tag": "markdown", "content": text + link}},
		}
		req := map[string]any{"msg_type": "interactive", "card": card}
		if sec != "" {
			ts := strconv.FormatInt(now.Unix(), 10)
			mac := hmac.New(sha256.New, []byte(ts+"\n"+sec))
			req["timestamp"], req["sign"] = ts, base64.StdEncoding.EncodeToString(mac.Sum(nil))
		}
		v = req
	case Webhook:
		m.Text = text
		v = m
	default:
		return "", nil, nil, fmt.Errorf("不支持的渠道类型 %s", typ)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "", nil, nil, err
	}
	if typ == Webhook && sec != "" {
		mac := hmac.New(sha256.New, []byte(sec))
		mac.Write(b)
		h.Set("X-Dapeng-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	return rawURL, b, h, nil
}

func send(ctx context.Context, client *http.Client, typ, rawURL, sec string, m Message, now time.Time) error {
	u, b, h, err := body(typ, rawURL, sec, m, now)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header = h
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("连不上：%w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("对方返回 %d：%s", resp.StatusCode, clip(strings.TrimSpace(string(data)), 200))
	}
	if typ == Webhook {
		return nil
	}
	// 机器人接口出错时 HTTP 状态仍是 200，要看返回的错误码
	var r struct {
		ErrCode *int   `json:"errcode"`
		ErrMsg  string `json:"errmsg"`
		Code    *int   `json:"code"`
		Msg     string `json:"msg"`
	}
	_ = json.Unmarshal(data, &r)
	switch {
	case r.ErrCode != nil && *r.ErrCode != 0:
		return fmt.Errorf("机器人返回错误 %d：%s", *r.ErrCode, r.ErrMsg)
	case r.Code != nil && *r.Code != 0:
		return fmt.Errorf("机器人返回错误 %d：%s", *r.Code, r.Msg)
	}
	return nil
}
