package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzhipen/Dapeng-Agent/internal/secret"
	"github.com/wangzhipen/Dapeng-Agent/internal/store"
)

func TestBodyFormatsAndSignatures(t *testing.T) {
	now := time.UnixMilli(1700000000123)
	m := Message{Title: "待审批：工单分派", Text: "步骤「建工单」将调用写操作", Link: "http://x/#/workflows"}

	u, b, _, err := body(WeCom, "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=k", "", m, now)
	if err != nil || !strings.Contains(string(b), `"msgtype":"markdown"`) || !strings.Contains(string(b), "打开平台查看") || !strings.HasSuffix(u, "key=k") {
		t.Fatalf("企业微信：%s %s %v", u, b, err)
	}

	u, _, _, err = body(DingTalk, "https://oapi.dingtalk.com/robot/send?access_token=t", "SECxyz", m, now)
	if err != nil {
		t.Fatal(err)
	}
	q, _ := url.Parse(u)
	mac := hmac.New(sha256.New, []byte("SECxyz"))
	mac.Write([]byte("1700000000123\nSECxyz"))
	if q.Query().Get("timestamp") != "1700000000123" || q.Query().Get("sign") != base64.StdEncoding.EncodeToString(mac.Sum(nil)) || q.Query().Get("access_token") != "t" {
		t.Fatalf("钉钉加签不对：%s", u)
	}

	_, b, _, err = body(Feishu, "https://open.feishu.cn/open-apis/bot/v2/hook/x", "fs", m, now)
	if err != nil {
		t.Fatal(err)
	}
	var fs struct {
		Timestamp string `json:"timestamp"`
		Sign      string `json:"sign"`
		MsgType   string `json:"msg_type"`
	}
	_ = json.Unmarshal(b, &fs)
	fmac := hmac.New(sha256.New, []byte("1700000000\nfs")) // 飞书：以 timestamp+"\n"+密钥 为 key，对空内容签名
	if fs.MsgType != "interactive" || fs.Timestamp != "1700000000" || fs.Sign != base64.StdEncoding.EncodeToString(fmac.Sum(nil)) {
		t.Fatalf("飞书签名不对：%s", b)
	}

	_, b, h, err := body(Webhook, "https://example.com/hook", "whsec", Message{Title: "t", Text: strings.Repeat("长", 3000), Event: "failed"}, now)
	if err != nil {
		t.Fatal(err)
	}
	wmac := hmac.New(sha256.New, []byte("whsec"))
	wmac.Write(b)
	if h.Get("X-Dapeng-Signature") != "sha256="+hex.EncodeToString(wmac.Sum(nil)) {
		t.Fatal("通用 Webhook 应带 HMAC 签名")
	}
	var wm Message
	_ = json.Unmarshal(b, &wm)
	if wm.Event != "failed" || len(wm.Text) > maxText+100 || !strings.Contains(wm.Text, "已截断") {
		t.Fatalf("过长的内容应截断：%d", len(wm.Text))
	}
}

func newService(t *testing.T) *Service {
	t.Helper()
	fs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	box, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(context.Background(), "ws", store.Of(fs, "notify_channel", "ws"), box)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestServiceSaveDispatchAndErrors(t *testing.T) {
	var mu sync.Mutex
	var got []Message
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m Message
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &m)
		mu.Lock()
		got = append(got, m)
		mu.Unlock()
	}))
	defer srv.Close()

	s := newService(t)
	ctx := context.Background()
	for _, bad := range []Input{
		{Name: "x", Type: "slack", URL: "https://hooks.slack.com/x"},
		{Name: "x", Type: WeCom, URL: "https://evil.example.com/cgi-bin/webhook/send?key=1"},
		{Name: "x", Type: DingTalk, URL: "http://oapi.dingtalk.com/robot/send"},
		{Name: "x", Type: Webhook, URL: "http://169.254.169.254/latest"},
		{Name: "", Type: Webhook, URL: srv.URL},
		{Name: "x", Type: Webhook},
		{Name: "x", Type: Webhook, URL: srv.URL, Events: []string{"nope"}},
	} {
		if _, err := s.Save(ctx, "", bad, "admin"); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v 应被拒绝：%v", bad, err)
		}
	}
	ch, err := s.Save(ctx, "", Input{Name: "值班群", Type: Webhook, URL: srv.URL + "/hook?token=abcdef123456", Events: []string{EventFailed, EventApproval}, Workflows: []string{"ticket-triage"}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if ch.URLSealed != "" || ch.URLHint == "" || strings.Contains(ch.URLHint, "abcdef") {
		t.Fatalf("页面上不能看到完整地址：%+v", ch)
	}
	// 改名时不填地址，保留原地址
	if _, err := s.Save(ctx, ch.ID, Input{Name: "运维值班群", Events: []string{EventFailed, EventApproval}, Workflows: []string{"ticket-triage"}}, "admin"); err != nil {
		t.Fatal(err)
	}

	s.Dispatch(EventFailed, Message{Title: "运行失败", Workflow: "ticket-triage"})
	s.Dispatch(EventSucceeded, Message{Title: "没订阅的事件", Workflow: "ticket-triage"})
	s.Dispatch(EventFailed, Message{Title: "没订阅的流程", Workflow: "other"})
	s.Wait()
	mu.Lock()
	if len(got) != 1 || got[0].Title != "运行失败" || got[0].Event != EventFailed || got[0].Workspace != "ws" {
		t.Fatalf("应只推送订阅的事件：%+v", got)
	}
	mu.Unlock()

	// 重新打开（模拟重启）后渠道还在，地址能解开
	s2, err := New(ctx, "ws", s.col, s.box)
	if err != nil {
		t.Fatal(err)
	}
	if err := s2.SendTo(ctx, ch.ID, Message{Title: "重启后"}); err != nil {
		t.Fatal(err)
	}
	if c, _ := s2.Get(ch.ID); c.Name != "运维值班群" || c.LastAt == nil || c.LastError != "" {
		t.Fatalf("应记录最近一次发送：%+v", c)
	}
	if err := s2.Delete(ctx, ch.ID); err != nil || len(s2.List()) != 0 {
		t.Fatalf("删除失败：%v", err)
	}
}

// 机器人出错时 HTTP 状态仍是 200，要看返回里的错误码。
func TestRobotErrorCodes(t *testing.T) {
	reply := `{"errcode":310000,"errmsg":"keywords not in content"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(reply)) }))
	defer srv.Close()
	err := send(context.Background(), srv.Client(), DingTalk, srv.URL, "", Message{Title: "t", Text: "x"}, time.Now())
	if err == nil || !strings.Contains(err.Error(), "keywords not in content") {
		t.Fatalf("应带上钉钉的错误：%v", err)
	}
	reply = `{"code":19021,"msg":"sign match fail"}`
	if err := send(context.Background(), srv.Client(), Feishu, srv.URL, "", Message{Title: "t"}, time.Now()); err == nil || !strings.Contains(err.Error(), "sign match fail") {
		t.Fatalf("应带上飞书的错误：%v", err)
	}
	reply = `{"errcode":0,"errmsg":"ok"}`
	if err := send(context.Background(), srv.Client(), WeCom, srv.URL, "", Message{Title: "t"}, time.Now()); err != nil {
		t.Fatal(err)
	}
}
