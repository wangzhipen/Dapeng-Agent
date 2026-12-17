from pathlib import Path

import httpx
import pytest

from dapeng_py.backend import Backend, Credentials
from dapeng_py.li_rag import BackendRetriever, LocalConfig, LocalIndex, query, retrieve
from dapeng_py.mock import HashEmbedding, RuleLLM

from .conftest import REPO


def local(tmp_path: Path) -> LocalIndex:
    return LocalIndex(REPO / "knowledge", tmp_path / "index", HashEmbedding())


def test_local_index_builds_persists_and_reloads(tmp_path):
    li = local(tmp_path)
    _, meta = li.get(LocalConfig())
    assert meta["loadedFrom"] == "built" and meta["documents"] == 7 and meta["nodes"] > 7
    assert meta["embedding"] == "local-hash"
    # 同一个进程里直接用缓存；新进程从磁盘加载，不重新向量化
    assert li.get(LocalConfig())[1]["loadedFrom"] == "built"
    assert local(tmp_path).get(LocalConfig())[1]["loadedFrom"] == "disk"
    # 强制重建
    assert local(tmp_path).get(LocalConfig(), force=True)[1]["loadedFrom"] == "built"


def test_local_index_rebuilds_when_documents_change(tmp_path):
    docs = tmp_path / "kb"
    docs.mkdir()
    (docs / "a.md").write_text("# 甲\n\n## 规定\n报销需要发票。", encoding="utf-8")
    li = LocalIndex(docs, tmp_path / "index", HashEmbedding())
    first = li.get(LocalConfig())[1]["fingerprint"]
    (docs / "b.md").write_text("# 乙\n\nVPN 锁定 30 分钟。", encoding="utf-8")
    meta = LocalIndex(docs, tmp_path / "index", HashEmbedding()).get(LocalConfig())[1]
    assert meta["fingerprint"] != first and meta["loadedFrom"] == "built" and meta["documents"] == 2


def test_markdown_splitter_keeps_headings(tmp_path):
    li = local(tmp_path)
    hits = retrieve(li.retriever(LocalConfig("markdown", 360, 60), top_k=3), "出差住宿标准一晚多少钱")
    assert hits[0]["source"] == "finance/expense-policy.md"
    assert hits[0]["heading"] == "住宿标准"
    assert [h["n"] for h in hits] == [1, 2, 3]
    docs = li.documents(LocalConfig("markdown", 360, 60))
    assert len(docs["documents"]) == 7 and all(d["nodes"] >= 1 for d in docs["documents"])


@pytest.mark.parametrize("cfg", [LocalConfig("other"), LocalConfig(chunk_size=10), LocalConfig(chunk_overlap=200)])
def test_local_config_validation(cfg):
    with pytest.raises(ValueError):
        cfg.validate()


def test_query_cites_numbered_sources(tmp_path):
    out = query(local(tmp_path).retriever(LocalConfig(), top_k=3), RuleLLM(), "出差去上海住酒店一晚最多能报多少")
    assert out["framework"] == "llamaindex"
    assert "500 元" in out["answer"] and "[1]" in out["answer"]
    # 返回给调用方的片段不带给模型看的 [编号] 抬头
    assert not out["citations"][0]["text"].startswith("[1]")
    assert out["citations"][0]["source"] == "finance/expense-policy.md"


def test_backend_retriever_calls_go_search(fake_go):
    b = Backend("http://go.test", Credentials(authorization="Bearer good-token", workspace="team-a"),
                transport=httpx.MockTransport(fake_go))
    hits = retrieve(BackendRetriever(b, top_k=2, mode="vector", rerank="local", min_score=-1), "VPN 认证失败")
    assert hits[0]["source"] == "it/vpn-guide.md" and len(hits) == 2
    req = fake_go.requests[-1]
    assert req.headers["X-Workspace"] == "team-a"
    body = req.read().decode()
    assert '"mode":"vector"' in body.replace(" ", "") and '"minScore":-1' in body.replace(" ", "")
