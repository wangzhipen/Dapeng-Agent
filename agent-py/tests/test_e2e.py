"""端到端：连真正的 Go 后端（CI 里用演示模式启动）。设置 DAPENG_E2E_URL 和 DAPENG_E2E_TOKEN 才运行。"""

import dataclasses
import os

import pytest
from fastapi.testclient import TestClient

from dapeng_py.app import create_app

URL = os.environ.get("DAPENG_E2E_URL", "")
TOKEN = os.environ.get("DAPENG_E2E_TOKEN", "")
pytestmark = pytest.mark.skipif(not URL or not TOKEN, reason="没有设置 DAPENG_E2E_URL / DAPENG_E2E_TOKEN")
AUTH = {"Authorization": f"Bearer {TOKEN}"}


@pytest.fixture
def c(settings):
    return TestClient(create_app(dataclasses.replace(settings, backend_url=URL)))


def test_e2e_langchain_agent(c):
    body = c.post("/v1/agent/chat", json={"question": "出差去上海住酒店一晚最多能报多少？"}, headers=AUTH).json()
    assert body["steps"][0]["tool"] == "knowledge_search"
    assert "500" in body["answer"] and body["citations"][0]["source"] == "finance/expense-policy.md"
    body = c.post("/v1/agent/chat", json={"question": "帮我查一下工单 T-1003 的进度"}, headers=AUTH).json()
    assert body["steps"][0]["tool"] == "biz_ticket_get" and "T-1003" in body["steps"][0]["result"]
    assert "biz_ticket_create" in body["skippedTools"]


def test_e2e_llamaindex_eval_matches_go(c):
    body = c.post("/v1/rag/eval", json={"k": 3}, headers=AUTH).json()
    by = {r["label"]: r for r in body["results"]}
    # 通过 LlamaIndex 检索器调用 Go 后端，指标应与 Go 自己的 retrieval 命令一致（演示模式：96% / 86% / 0.905）
    go = by["Go 后端 hybrid"]
    assert go["recallAtK"] >= 0.9 and go["mrr"] >= 0.85
    assert all(r["recallAtK"] >= 0.85 for r in body["results"])
    print("\n" + body["markdown"])
