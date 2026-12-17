from langchain_core.messages import AIMessage, HumanMessage, ToolMessage

from dapeng_py import mock
from dapeng_py.mock import HashEmbedding, RuleChatModel, RuleLLM, best_sentences, tokens


def dot(a, b):
    return sum(x * y for x, y in zip(a, b))


def test_tokens_match_go_tokenizer():
    # 和 Go 后端 textutil.Tokens 一致：中文单字 + 二元组（去停用词），英文转小写
    assert tokens("去上海 VPN") == ["去", "去上", "上", "上海", "海", "vpn"]
    assert "的" not in tokens("公司的制度")


def test_hash_embedding_prefers_similar_text():
    e = HashEmbedding()
    q = e.get_query_embedding("上海酒店住宿标准")
    near = e.get_text_embedding("上海出差酒店住宿标准每晚 500 元")
    far = e.get_text_embedding("VPN 认证失败会锁定账号")
    assert dot(q, near) > dot(q, far)
    assert abs(dot(near, near) - 1) < 1e-6
    assert e.model_name == "local-hash"


def test_rule_chat_model_picks_tools():
    m = RuleChatModel().bind_tools([{"name": n} for n in ("knowledge_search", "calculator", "biz_ticket_get")])
    assert m.invoke([HumanMessage("12*3 等于多少")]).tool_calls[0]["name"] == "calculator"
    assert m.invoke([HumanMessage("工单 T-1003 怎么样了")]).tool_calls[0]["args"] == {"id": "T-1003"}
    assert m.invoke([HumanMessage("上海住宿标准")]).tool_calls[0]["name"] == "knowledge_search"
    # 没有可用工具时直接说明，不编造
    bare = RuleChatModel().bind_tools([])
    assert not bare.invoke([HumanMessage("上海住宿标准")]).tool_calls


def test_rule_chat_model_answers_from_results_with_citation():
    m = RuleChatModel().bind_tools([{"name": "knowledge_search"}])
    msgs = [HumanMessage("上海住酒店最多报多少"),
            AIMessage("", tool_calls=[{"name": "knowledge_search", "args": {}, "id": "c1"}]),
            ToolMessage('{"hits":[{"n":1,"text":"一线城市（北京、上海）住宿费每晚不超过 500 元。"}]}',
                        tool_call_id="c1", name="knowledge_search")]
    out = m.invoke(msgs)
    assert not out.tool_calls and "500 元" in out.text and "[1]" in out.text
    empty = [msgs[0], msgs[1], ToolMessage('{"hits":[]}', tool_call_id="c1", name="knowledge_search")]
    assert "没有找到" in m.invoke(empty).text


def test_rule_llm_reads_only_the_context():
    prompt = ("资料\n---------------------\n[1] 《制度》\n火车票可报销二等座。\n[2] 《VPN》\nVPN 锁定 30 分钟。\n"
              "---------------------\n要求\nQuery: 火车票能报几等座\nAnswer: ")
    text = RuleLLM().complete(prompt).text
    assert "二等座" in text and "[1]" in text and "Query" not in text


def test_best_sentences_prefers_numbers_for_how_much():
    s = best_sentences("住宿一晚最多多少钱", "住宿按城市分级。一线城市住宿费每晚不超过 500 元。", 1)
    assert s == ["一线城市住宿费每晚不超过 500 元。"]


def test_best_sentences_skips_headings_and_keep_close_trusts_rank():
    text = "## 住宿标准\n\n出差住宿按城市分级报销。一线城市住宿费每晚不超过 500 元。"
    assert all(not s.startswith("住宿标准") for s in mock.best_sentences("住宿标准是多少", text, 3))
    # 排名第一的资料优先；后面的句子分数不够高就不凑数
    picked = mock.keep_close([(0.2, 1, "第一段"), (0.25, 2, "第二段"), (0.5, 3, "第三段")])
    assert picked == ["第一段 [1]", "第三段 [3]"]
    assert mock.keep_close([]) == []


def test_local_hash_embed_model_keeps_hash_embedding():
    from dapeng_py.config import Settings

    s = Settings(llm_mode="openai", llm_api_key="k", embed_api_key="k", embed_model="local-hash")
    assert s.real_llm and not s.real_embed
    assert Settings(llm_mode="openai", llm_api_key="k", embed_api_key="k").real_embed


def test_key_match_ignores_generic_words():
    assert mock.key_match("VPN 连不上怎么办？", "VPN 只用于访问内网系统")
    assert not mock.key_match("公司的股票期权怎么行权？", "本文是示例公司的差旅与费用报销制度")
