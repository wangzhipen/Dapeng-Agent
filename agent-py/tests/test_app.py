import dataclasses
from typing import Any

import httpx
from fastapi.testclient import TestClient

from dapeng_py.app import create_app

from .conftest import FakeGo

AUTH = {"Authorization": "Bearer good-token"}


def client(settings, fake_go: FakeGo, **over) -> TestClient:
    s = dataclasses.replace(settings, **over)
    return TestClient(create_app(s, transport=httpx.MockTransport(fake_go)))


def test_healthz_reports_frameworks_without_secrets(settings, fake_go):
    c = client(settings, fake_go, llm_api_key="sk-secret-value", llm_mode="mock")
    body = c.get("/healthz").json()
    assert body["status"] == "ok"
    assert body["frameworks"]["langchain"] and body["frameworks"]["llama-index-core"]
    assert body["models"]["mode"] == "mock"
    assert "sk-secret" not in str(body)


def test_requests_need_go_credentials(settings, fake_go):
    c = client(settings, fake_go)
    r = c.post("/v1/rag/query", json={"question": "上海住宿", "engine": "local"})
    assert r.status_code == 401 and "Authorization" in r.json()["error"]
    r = c.post("/v1/rag/query", json={"question": "上海住宿", "engine": "local"},
               headers={"Authorization": "Bearer wrong"})
    assert r.status_code == 401


def test_service_token(settings, fake_go):
    c = client(settings, fake_go, service_token="svc-123")
    assert c.post("/v1/rag/retrieve", json={"question": "VPN"}, headers=AUTH).status_code == 401
    r = c.post("/v1/rag/retrieve", json={"question": "VPN"}, headers={**AUTH, "X-Service-Token": "svc-123"})
    assert r.status_code == 200


def test_cookie_credentials_are_forwarded_with_client_header(settings, fake_go):
    c = client(settings, fake_go)
    r = c.post("/v1/rag/retrieve", json={"question": "VPN 认证失败"},
               headers={"Cookie": "session=abc", "X-Dapeng-Client": "console", "X-Workspace": "team-a"})
    assert r.status_code == 200 and r.json()["hits"][0]["source"] == "it/vpn-guide.md"
    last = fake_go.requests[-1]
    assert last.headers["X-Workspace"] == "team-a" and last.headers["X-Dapeng-Client"] == "console"


def test_langchain_agent_answers_with_citations(settings, fake_go):
    c = client(settings, fake_go)
    r = c.post("/v1/agent/chat", json={"question": "去上海出差住酒店一晚最多能报多少"}, headers=AUTH)
    assert r.status_code == 200, r.text
    body = r.json()
    assert body["framework"] == "langchain" and body["agent"] == "helpdesk"
    assert body["promptVersion"] == "v2"
    assert "500 元" in body["answer"] and "[1]" in body["answer"]
    assert body["steps"][0]["tool"] == "knowledge_search"
    assert body["citations"][0]["n"] == 1 and body["citations"][0]["source"] == "finance/expense-policy.md"
    # 写工具不交给模型
    assert body["skippedTools"] == ["biz_ticket_create"]


def test_langchain_agent_uses_backend_tools(settings, fake_go):
    c = client(settings, fake_go)
    body = c.post("/v1/agent/chat", json={"question": "工单 T-1003 进度", "agent": "helpdesk"}, headers=AUTH).json()
    step = body["steps"][0]
    assert step["tool"] == "biz_ticket_get" and "处理中" in step["result"]
    calls = [r.url.path for r in fake_go.requests]
    assert "/api/tools/biz_ticket_get/call" in calls
    body = c.post("/v1/agent/chat", json={"question": "12*3"}, headers=AUTH).json()
    assert "36" in body["answer"]


def test_langchain_agent_errors(settings, fake_go):
    c = client(settings, fake_go)
    r = c.post("/v1/agent/chat", json={"question": "你好", "agent": "nope"}, headers=AUTH)
    assert r.status_code == 400 and "nope" in r.json()["error"]
    r = c.post("/v1/agent/chat", json={"question": "你好", "promptVersion": "v9"}, headers=AUTH)
    assert r.status_code == 400 and "v9" in r.json()["error"]
    assert c.post("/v1/agent/chat", json={"question": ""}, headers=AUTH).status_code == 422


def test_llamaindex_query_both_engines(settings, fake_go):
    c = client(settings, fake_go)
    for engine in ("backend", "local"):
        r = c.post("/v1/rag/query", json={"question": "出差去上海住酒店一晚最多能报多少", "engine": engine, "topK": 3},
                   headers=AUTH)
        assert r.status_code == 200, r.text
        body = r.json()
        assert body["framework"] == "llamaindex" and "500 元" in body["answer"]
        assert body["citations"][0]["source"] == "finance/expense-policy.md"
    r = c.post("/v1/rag/query", json={"question": "x", "engine": "local", "splitter": "bad"}, headers=AUTH)
    assert r.status_code == 400


def test_eval_compares_backend_and_local(settings, fake_go):
    c = client(settings, fake_go)
    r = c.post("/v1/rag/eval", json={"k": 3, "configs": [
        {"engine": "backend", "mode": "hybrid"}, {"engine": "local", "splitter": "markdown"}]}, headers=AUTH)
    assert r.status_code == 200, r.text
    body = r.json()
    assert [x["label"] for x in body["results"]][0] == "Go 后端 hybrid"
    assert body["results"][1]["recallAtK"] >= 0.85
    assert "| 检索器 |" in body["markdown"] and body["embedding"].startswith("local-hash")
    assert c.post("/v1/rag/eval", json={"set": "../x"}, headers=AUTH).status_code == 400


def test_reindex_needs_admin(settings):
    member = FakeGo(role="member")
    c = client(settings, member)
    r = c.post("/v1/rag/local/reindex", json={"engine": "local"}, headers=AUTH)
    assert r.status_code == 403
    admin = client(settings, FakeGo())
    r = admin.post("/v1/rag/local/reindex", json={"engine": "local", "splitter": "markdown"}, headers=AUTH)
    assert r.status_code == 200 and r.json()["loadedFrom"] == "built"
    assert admin.post("/v1/rag/local/reindex", json={"engine": "backend"}, headers=AUTH).status_code == 400
    docs = admin.get("/v1/rag/local/documents?splitter=markdown", headers=AUTH).json()
    assert len(docs["documents"]) == 7


def _parse_sse(raw: str) -> list[tuple[str, str, Any]]:
    import json

    events: list[tuple[str, str, Any]] = []
    for line in raw.splitlines():
        if line.startswith("data:"):
            obj = json.loads(line.split(":", 1)[1].strip())
            events.append((obj.get("type", ""), obj.get("runId", ""), obj.get("data")))
    return events


def test_langchain_stream_and_hitl_write_confirm(settings, fake_go):
    c = client(settings, fake_go)
    r = c.post("/v1/agent/stream", json={"question": "创建工单：VPN 登录报错", "enableWrites": True}, headers=AUTH)
    assert r.status_code == 200, r.text
    evs = _parse_sse(r.text)
    confirm_ev = next((e for e in evs if e[0] == "confirm"), None)
    assert confirm_ev is not None, evs
    run_id, confirm_data = confirm_ev[1], confirm_ev[2]
    assert run_id and confirm_data["tool"] == "biz_ticket_create"
    assert len(confirm_data.get("similar", [])) == 1

    # 批准执行：应通过 Go 的 confirm-execute 审计接口执行并续跑完成，同时透传联动工作流事件
    r2 = c.post("/v1/agent/confirm", json={"runId": run_id, "approve": True}, headers=AUTH)
    assert r2.status_code == 200, r2.text
    evs2 = _parse_sse(r2.text)
    tr_ev = next((e for e in evs2 if e[0] == "tool_result"), None)
    assert tr_ev is not None and tr_ev[2]["triggeredWorkflows"][0]["workflow"] == "ticket-triage"
    done_ev = next((e for e in evs2 if e[0] == "done"), None)
    assert done_ev is not None, evs2
    assert "T-9999" in done_ev[2]["answer"] and "biz_ticket_create" in done_ev[2]["tools"]
    assert any(req.url.path == "/api/tools/biz_ticket_create/confirm-execute" for req in fake_go.requests)

    # 只读角色调用 confirm 应返回 403
    viewer = client(settings, FakeGo(role="viewer"))
    assert viewer.post("/v1/agent/confirm", json={"runId": "nope", "approve": True}, headers=AUTH).status_code == 403


def test_llamaindex_stream_and_local_hybrid(settings, fake_go):
    c = client(settings, fake_go)
    r = c.post("/v1/rag/query/stream", json={
        "question": "上海住酒店最多报多少", "engine": "local", "mode": "hybrid", "topK": 3,
    }, headers=AUTH)
    assert r.status_code == 200, r.text
    evs = _parse_sse(r.text)
    types = [e[0] for e in evs]
    assert "citations" in types and "delta" in types and "done" in types
    done_ev = next(e for e in evs if e[0] == "done")
    assert "500 元" in done_ev[2]["answer"]
