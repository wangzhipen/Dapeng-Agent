"""测试用的 Go 后端替身：httpx.MockTransport 实现 agent-py 用到的那几个接口。"""

from __future__ import annotations

import json
from pathlib import Path

import httpx
import pytest

from dapeng_py.config import Settings
from dapeng_py.mock import overlap

REPO = Path(__file__).resolve().parents[2]

CHUNKS = [
    {"chunkId": "c1", "docId": "d1", "title": "差旅与费用报销制度", "source": "finance/expense-policy.md",
     "heading": "住宿标准", "text": "一线城市（北京、上海、广州、深圳）住宿费每晚不超过 500 元。省会城市每晚不超过 400 元。"},
    {"chunkId": "c2", "docId": "d1", "title": "差旅与费用报销制度", "source": "finance/expense-policy.md",
     "heading": "交通与补贴", "text": "火车票可报销二等座，飞机票可报销经济舱。"},
    {"chunkId": "c3", "docId": "d2", "title": "VPN 使用指南", "source": "it/vpn-guide.md",
     "heading": "认证失败", "text": "VPN 认证失败连续 5 次会锁定账号 30 分钟，可以联系 IT 服务台解锁。"},
]

TOOLS = [
    {"name": "knowledge_search", "description": "检索知识库", "risk": "read", "connector": "builtin",
     "parameters": {"type": "object", "properties": {"query": {"type": "string"}, "top_k": {"type": "integer"}},
                    "required": ["query"]}},
    {"name": "calculator", "description": "计算", "risk": "read", "connector": "builtin",
     "parameters": {"type": "object", "properties": {"expression": {"type": "string"}}, "required": ["expression"]}},
    {"name": "biz_ticket_get", "description": "查工单", "risk": "read", "connector": "biz",
     "parameters": {"type": "object", "properties": {"id": {"type": "string"}}, "required": ["id"]}},
    {"name": "biz_ticket_create", "description": "创建工单", "risk": "write", "connector": "biz",
     "parameters": {"type": "object", "properties": {"title": {"type": "string"}}}},
    {"name": "panel_list_hosts", "description": "主机列表", "risk": "read", "connector": "panel",
     "parameters": {"type": "object", "properties": {}}},
]

AGENTS = [{"id": "helpdesk", "name": "企业服务台", "prompt": "assistant", "maxSteps": 6,
           "tools": ["knowledge_search", "calculator", "biz_ticket_get", "biz_ticket_create"]}]

PROMPTS = [{"id": "assistant", "active": "v2", "versions": [
    {"version": "v1", "system": "你是{{agent_name}}。"},
    {"version": "v2", "system": "你是{{agent_name}}，今天是 {{today}}，工具：{{tools}}。"}]}]


class FakeGo:
    """记录收到的请求，方便断言凭据有没有原样转发。"""

    def __init__(self, role: str = "admin", token: str = "good-token"):
        self.role, self.token = role, token
        self.requests: list[httpx.Request] = []

    def __call__(self, req: httpx.Request) -> httpx.Response:
        self.requests.append(req)
        cookie = "session=" in req.headers.get("Cookie", "")
        if req.headers.get("Authorization", "") != f"Bearer {self.token}" and not cookie:
            return httpx.Response(401, json={"error": "未登录"})
        if cookie and not req.headers.get("X-Dapeng-Client"):
            return httpx.Response(403, json={"error": "请求缺少 X-Dapeng-Client 头"})
        path = req.url.path
        if path == "/api/info":
            return httpx.Response(200, json={"role": self.role, "workspace": req.headers.get("X-Workspace", "default"),
                                             "timezone": "Asia/Shanghai"})
        if path == "/api/agents":
            return httpx.Response(200, json=AGENTS)
        if path == "/api/prompts":
            return httpx.Response(200, json=PROMPTS)
        if path == "/api/tools":
            return httpx.Response(200, json=TOOLS)
        if path == "/api/kb/search":
            body = json.loads(req.content)
            ranked = sorted(CHUNKS, key=lambda c: overlap(body["query"], c["heading"] + c["text"]), reverse=True)
            hits = [{**c, "n": i + 1, "score": round(overlap(body["query"], c["text"]), 3)}
                    for i, c in enumerate(ranked[: body.get("topK", 4)])]
            return httpx.Response(200, json={"hits": hits, "durationMs": 1})
        if path.startswith("/api/tools/") and path.endswith("/dedupe"):
            name = path.split("/")[3]
            spec = next((t for t in TOOLS if t["name"] == name), None)
            if spec is None:
                return httpx.Response(404, json={"error": f"工具 {name} 不存在"})
            args = json.loads(req.content).get("args", {})
            sim = []
            if name == "biz_ticket_create" and "VPN" in str(args.get("title", "")):
                sim = [{"id": "T-1001", "title": "VPN 无法连接", "score": 0.9}]
            return httpx.Response(200, json={"similar": sim})
        if path.startswith("/api/tools/") and path.endswith("/confirm-execute"):
            name = path.split("/")[3]
            if self.role not in ("member", "admin"):
                return httpx.Response(403, json={"error": "需要成员权限"})
            if req.headers.get("X-Dapeng-Confirm") != "approved":
                return httpx.Response(400, json={"error": "缺少人工确认头"})
            spec = next((t for t in TOOLS if t["name"] == name), None)
            if spec is None:
                return httpx.Response(404, json={"error": f"工具 {name} 不存在"})
            args = json.loads(req.content).get("args", {})
            out = {"result": {"id": "T-9999", "status": "open", "title": args.get("title", "")}}
            if name == "biz_ticket_create":
                out["triggeredWorkflows"] = [{"runId": "wf_auto1", "workflow": "ticket-triage", "workflowName": "工单智能分派", "status": "running"}]
            return httpx.Response(200, json=out)
        if path == "/api/internal/llm-config":
            if not req.headers.get("X-Service-Token"):
                return httpx.Response(401, json={"error": "未授权"})
            return httpx.Response(200, json={"mode": "mock", "chat": {"model": "mock"}, "embed": {"model": "local-hash"}})
        if path.startswith("/api/tools/") and path.endswith("/call"):
            name = path.split("/")[3]
            spec = next((t for t in TOOLS if t["name"] == name), None)
            if spec is None:
                return httpx.Response(404, json={"error": f"工具 {name} 不存在"})
            if spec["risk"] != "read":
                return httpx.Response(403, json={"error": f"工具 {name} 会修改数据"})
            args = json.loads(req.content)["args"]
            if name == "calculator":
                a, b = args["expression"].split("*")
                return httpx.Response(200, json={"result": {"result": int(a) * int(b)}})
            if name == "biz_ticket_get":
                return httpx.Response(200, json={"result": {"id": args["id"], "status": "处理中"}})
            return httpx.Response(200, json={"result": {}})
        return httpx.Response(404, json={"error": "接口不存在"})


@pytest.fixture
def fake_go() -> FakeGo:
    return FakeGo()


@pytest.fixture
def settings(tmp_path: Path) -> Settings:
    return Settings(backend_url="http://go.test", llm_mode="mock", knowledge_dir=REPO / "knowledge",
                    index_dir=tmp_path / "index", evals_dir=REPO / "evals")
