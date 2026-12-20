package tools

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/wangzhipen/Dapeng-Agent/internal/llm"
)

func TestHTTPConnectorPathParamNoDoubleEscape(t *testing.T) {
	var gotRawURI string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRawURI = r.RequestURI
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	reg := NewRegistry()
	c := HTTPConnector{
		Name:    "t",
		BaseURL: srv.URL,
		Tools: []HTTPToolSpec{{
			Name:   "get_item",
			Method: "GET",
			Path:   "/items/{id}",
			Params: map[string]ParamSpec{"id": {Type: "string", Required: true}},
		}},
	}
	if _, err := c.Register(reg, func(string) (string, bool) { return "", false }, srv.Client()); err != nil {
		t.Fatal(err)
	}
	tool, _ := reg.Get("get_item")
	if _, err := tool.Run(context.Background(), map[string]any{"id": "a/b 1"}); err != nil {
		t.Fatal(err)
	}
	if gotRawURI != "/items/a%2Fb%201" {
		t.Fatalf("路径参数不应被二次转义，期望 /items/a%%2Fb%%201，实际 %q", gotRawURI)
	}
	if _, err := tool.Run(context.Background(), map[string]any{"id": ".."}); err == nil {
		t.Fatal("纯 .. 路径参数应被拒绝")
	}
}

func TestDedupeMissingFieldNotFalsePositive(t *testing.T) {
	reg := NewRegistry()
	_ = reg.Register(&Tool{
		Spec: llm.ToolSpec{Name: "list_items"},
		Risk: RiskRead,
		Run: func(context.Context, map[string]any) (any, error) {
			return map[string]any{"items": []any{map[string]any{"id": "1", "description": "完全无关的描述"}}}, nil
		},
	})
	writeTool := &Tool{
		Risk:   RiskWrite,
		Dedupe: &DedupeSpec{Tool: "list_items", List: "items", Fields: []string{"title", "description"}},
	}
	sim, err := FindSimilar(context.Background(), reg, writeTool, map[string]any{"description": "报销发票抬头"})
	if err != nil || len(sim) != 0 {
		t.Fatalf("双方均缺 title 时不应因 <nil> 误报重复：%+v %v", sim, err)
	}
}
