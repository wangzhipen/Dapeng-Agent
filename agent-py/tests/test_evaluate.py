import httpx
import pytest

from dapeng_py import evaluate
from dapeng_py.backend import Backend, Credentials
from dapeng_py.li_rag import LocalIndex
from dapeng_py.mock import HashEmbedding

from .conftest import REPO


def test_score_case_ranks_and_evidence():
    case = {"id": "x", "question": "q", "expect": {"sources": ["a.md"], "evidence": ["每晚 500 元", "不存在的原文"]}}
    hits = [{"source": "b.md", "text": "无关"}, {"source": "a.md", "heading": "", "text": "一线城市每晚\n500 元"}]
    s = evaluate.score_case(case, hits)
    assert s["rank"] == 2 and s["got"] == ["b.md", "a.md"] and s["evidence"] == 0.5


def test_parse_rejects_bad_configs():
    for bad in ({"engine": "x"}, {"engine": "backend", "mode": "bm99"}, {"engine": "backend", "rerank": "magic"},
                {"engine": "local", "splitter": "token"}):
        with pytest.raises(ValueError):
            evaluate.RetrieverConfig.parse(bad)
    assert evaluate.RetrieverConfig.parse({"engine": "local", "splitter": "markdown"}).label.startswith("LlamaIndex")


def test_load_cases_rejects_path_tricks():
    with pytest.raises(ValueError):
        evaluate.load_cases(REPO / "evals", "../secret")
    with pytest.raises(ValueError):
        evaluate.load_cases(REPO / "evals", "missing")
    assert len(evaluate.load_cases(REPO / "evals", "retrieval")) >= 20


def test_local_retrieval_quality_gate(tmp_path):
    """演示模式下 LlamaIndex 本地索引在检索评测集上的底线，防止切分或检索改坏。"""
    li = LocalIndex(REPO / "knowledge", tmp_path / "index", HashEmbedding())
    cases = evaluate.load_cases(REPO / "evals")
    configs = [c for c in evaluate.DEFAULT_CONFIGS if c.engine == "local"]
    report = evaluate.compare(None, li, cases, configs, k=3)
    for r in report["results"]:
        assert r["recallAtK"] >= 0.85, r["label"]
        assert r["mrr"] >= 0.8, r["label"]
    assert "| LlamaIndex 本地" in evaluate.markdown(report)
    with pytest.raises(ValueError):
        evaluate.compare(None, li, cases, evaluate.DEFAULT_CONFIGS, k=3)  # backend 需要凭据
    with pytest.raises(ValueError):
        evaluate.compare(None, li, cases, configs, k=99)


def test_compare_with_backend(tmp_path, fake_go):
    b = Backend("http://go.test", Credentials(authorization="Bearer good-token"), transport=httpx.MockTransport(fake_go))
    li = LocalIndex(REPO / "knowledge", tmp_path / "index", HashEmbedding())
    cases = [{"id": "v", "question": "VPN 认证失败锁定", "expect": {"sources": ["it/vpn-guide.md"]}}]
    report = evaluate.compare(b, li, cases, [evaluate.RetrieverConfig("backend", "hybrid", "local")], k=2)
    r = report["results"][0]
    assert r["recallAtK"] == 1 and r["hitAt1"] == 1 and r["evidenceRecall"] is None
    assert report["best"] == "Go 后端 hybrid + local 重排"
