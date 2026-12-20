"""纯 Python 单元测试：不依赖 langchain/llama-index，可在任意本地环境校验 Backend 客户端与配置。"""

from __future__ import annotations

import json

import httpx

from dapeng_py.backend import Backend, BackendError, Credentials


def test_backend_search_dedupe_confirm_and_llm_config():
    seen: list[httpx.Request] = []

    def handler(req: httpx.Request) -> httpx.Response:
        seen.append(req)
        path = req.url.path
        if path == "/api/kb/search":
            body = json.loads(req.content)
            assert body["topics"] == ["finance"]
            assert body["rewrite"] == "rules"
            assert body["contextWindow"] == 1
            return httpx.Response(200, json={"hits": [{"chunkId": "c1", "text": "500 元"}]})
        if path == "/api/tools/biz_ticket_create/dedupe":
            return httpx.Response(200, json={"similar": [{"id": "T-1", "title": "VPN"}]})
        if path == "/api/tools/biz_ticket_create/confirm-execute":
            assert req.headers.get("X-Dapeng-Confirm") == "approved"
            assert req.headers.get("X-Service-Token") == "svc-tok"
            return httpx.Response(200, json={"result": {"id": "T-99"}})
        if path == "/api/internal/llm-config":
            assert req.headers.get("X-Service-Token") == "svc-tok"
            return httpx.Response(200, json={"mode": "openai", "chat": {"model": "gpt-4o-mini"}})
        return httpx.Response(404, json={"error": "not found"})

    creds = Credentials(authorization="Bearer k1", workspace="ws-1", service_token="svc-tok")
    with Backend("http://go.test", creds, transport=httpx.MockTransport(handler)) as b:
        hits = b.search("住宿费", top_k=3, topics=["finance"], rewrite="rules", context_window=1)
        assert len(hits) == 1 and hits[0]["chunkId"] == "c1"
        sim = b.dedupe_tool("biz_ticket_create", {"title": "VPN"})
        assert len(sim) == 1 and sim[0]["id"] == "T-1"
        res = b.confirm_execute_tool("biz_ticket_create", {"title": "VPN"})
        assert res["id"] == "T-99"
        cfg = b.llm_config()
        assert cfg and cfg["chat"]["model"] == "gpt-4o-mini"
        try:
            b.call_tool("missing", {})
            assert False, "expected BackendError"
        except BackendError as e:
            assert e.status == 404
    assert len(seen) == 5
