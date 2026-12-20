"""演示模式：不连模型服务也能把 LangChain / LlamaIndex 的完整流程跑通（CI 和离线演示用）。

- RuleChatModel：LangChain 的聊天模型，支持流式输出、只读/写工具调用与拒绝处理，供 LangGraph 在演示模式下使用；
- RuleLLM：LlamaIndex 的 LLM，支持流式与非流式输出，从提示词里的资料中挑出和问题最相关的句子作答；
- HashEmbedding：LlamaIndex 的向量模型，和 Go 后端的 local-hash 一样用特征哈希，
  只能做“字面相近”的召回，生产环境请换成真正的向量模型。

这些实现不懂语义，演示模式的评测分数不能当作真实模型的效果。
"""

from __future__ import annotations

import hashlib
import json
import math
import re
import unicodedata
from typing import Any, Iterator, Sequence

from langchain_core.callbacks import CallbackManagerForLLMRun
from langchain_core.language_models import BaseChatModel
from langchain_core.messages import AIMessage, AIMessageChunk, BaseMessage, HumanMessage, ToolMessage
from langchain_core.outputs import ChatGeneration, ChatGenerationChunk, ChatResult
from llama_index.core.base.embeddings.base import BaseEmbedding
from llama_index.core.base.llms.types import (CompletionResponse, CompletionResponseGen,
                                              LLMMetadata)
from llama_index.core.llms.callbacks import llm_completion_callback
from llama_index.core.llms.custom import CustomLLM
from pydantic import PrivateAttr

STOPWORDS = set("的 了 是 在 和 与 或 吗 呢 啊 我 你 他 她 它 们 这 那 有 也 就 都 要 把 被 请 一 个 怎 么".split()) | {
    "the", "a", "an", "of", "to", "is", "are", "and", "or", "in", "on", "for", "how", "what", "do", "i"}


def _is_cjk(ch: str) -> bool:
    try:
        name = unicodedata.name(ch)
    except ValueError:
        return False
    return name.startswith(("CJK UNIFIED", "CJK COMPATIBILITY IDEOGRAPH", "HIRAGANA", "KATAKANA", "HANGUL"))


def tokens(text: str) -> list[str]:
    """和 Go 后端 textutil.Tokens 相同的切分：中文单字 + 二元组，英文数字按词。"""
    out: list[str] = []
    word: list[str] = []
    han: list[str] = []

    def flush_word() -> None:
        if word:
            w = "".join(word).lower()
            if w not in STOPWORDS:
                out.append(w)
            word.clear()

    def flush_han() -> None:
        for i, ch in enumerate(han):
            if ch not in STOPWORDS:
                out.append(ch)
            if i + 1 < len(han):
                out.append(han[i] + han[i + 1])
        han.clear()

    for ch in text:
        if _is_cjk(ch):
            flush_word()
            han.append(ch)
        elif ch.isalnum() or ch == "_":
            flush_han()
            word.append(ch)
        else:
            flush_word()
            flush_han()
    flush_word()
    flush_han()
    return out


def overlap(question: str, text: str) -> float:
    """问题的词元在文本里出现的比例（两字词权重更高）。"""
    q = set(tokens(question))
    if not q:
        return 0.0
    t = set(tokens(text))
    total = sum(1.5 if len(x) > 1 else 1.0 for x in q)
    got = sum(1.5 if len(x) > 1 else 1.0 for x in q if x in t)
    return got / total


_SENT = re.compile(r"[^。！？!?\n；;]+[。！？!?；;]?")


_ASKS_NUMBER = ("多少", "几", "多久", "多长", "多大", "上限", "标准")


def keep_close(scored: list[tuple[float, int, str]], n: int = 2) -> list[str]:
    """scored 按检索排名排列（分数, 编号, 句子）。检索排名比词重合更可靠：
    先取排名最靠前、有相关句子的那段资料里最好的一句；后面的句子要和它差不多相关才加上，避免凑数。"""
    if not scored:
        return []
    first = scored[0]
    rest = sorted(scored[1:], key=lambda x: x[0], reverse=True)
    picked = [first] + [x for x in rest if x[0] >= max(first[0] * 0.8, 0.3)][: n - 1]
    return [f"{s} [{i}]" for _, i, s in picked]


def sentence_score(question: str, sent: str) -> float:
    """词元重合度；问数量时含数字的句子加分。"""
    score = overlap(question, sent)
    if score > 0 and any(k in question for k in _ASKS_NUMBER) and re.search(r"\d", sent):
        score += 0.2
    return score


# 几乎每个问题都会有的词，只靠它们重合不算相关
_GENERIC = {"怎么", "什么", "公司", "多少", "如何", "可以", "需要", "一下", "帮我", "我们", "哪些", "为什么", "是否", "么办", "做什", "要做"}


def key_match(question: str, sent: str) -> bool:
    """句子里至少出现问题中的一个实词（两个字以上、不是泛用词）。"""
    t = set(tokens(sent))
    return any(len(x) > 1 and x not in _GENERIC and not any(c in x for c in "的了吗么呢吧啊怎") and x in t
               for x in tokens(question))


def best_sentences(question: str, text: str, n: int = 2, min_score: float = 0.15) -> list[str]:
    # 标题行只是目录，不当作回答内容
    body = "\n".join(line for line in text.splitlines() if not line.lstrip().startswith("#"))
    sents = [s.strip(" -*#>\t") for s in _SENT.findall(body)]
    sents = [s for s in sents if len(s) >= 6 and key_match(question, s)]
    scored = sorted(sents, key=lambda s: sentence_score(question, s), reverse=True)
    return [s for s in scored[:n] if sentence_score(question, s) > min_score]


# ---------------- LangChain ----------------

_ARITH = re.compile(r"^[\d\s+\-*/().×÷]+$")


def _msg_text(m: BaseMessage) -> str:
    txt = getattr(m, "text", None)
    if isinstance(txt, str):
        return txt
    if isinstance(m.content, str):
        return m.content
    return ""


class RuleChatModel(BaseChatModel):
    """规则版聊天模型，支持工具调用与流式输出，供 LangGraph 在演示模式下使用。"""

    tool_names: list[str] = []

    @property
    def _llm_type(self) -> str:
        return "dapeng-rule"

    def bind_tools(self, tools: Sequence[Any], **kwargs: Any) -> "RuleChatModel":
        names = []
        for t in tools:
            name = getattr(t, "name", None) or (t.get("name") if isinstance(t, dict) else None)
            if name:
                names.append(name)
        return self.model_copy(update={"tool_names": names})

    def _generate(self, messages: list[BaseMessage], stop: list[str] | None = None,
                  run_manager: CallbackManagerForLLMRun | None = None, **kwargs: Any) -> ChatResult:
        msg = self._decide(messages)
        return ChatResult(generations=[ChatGeneration(message=msg)])

    def _stream(self, messages: list[BaseMessage], stop: list[str] | None = None,
                run_manager: CallbackManagerForLLMRun | None = None, **kwargs: Any) -> Iterator[ChatGenerationChunk]:
        msg = self._decide(messages)
        if msg.tool_calls:
            chunk = AIMessageChunk(content="", tool_calls=msg.tool_calls)
            yield ChatGenerationChunk(message=chunk)
            return
        text = _msg_text(msg)
        step = 12
        for i in range(0, len(text), step):
            part = text[i:i + step]
            if run_manager:
                run_manager.on_llm_new_token(part)
            yield ChatGenerationChunk(message=AIMessageChunk(content=part))
        if not text:
            yield ChatGenerationChunk(message=AIMessageChunk(content=""))

    def _decide(self, messages: list[BaseMessage]) -> AIMessage:
        question = next((_msg_text(m) for m in reversed(messages) if isinstance(m, HumanMessage)), "")
        # 找到最后一个用户问题之后的工具结果
        last_human = max(i for i, m in enumerate(messages) if isinstance(m, HumanMessage)) if any(
            isinstance(m, HumanMessage) for m in messages) else -1
        results = [m for m in messages[last_human + 1:] if isinstance(m, ToolMessage)]
        if not results:
            call = self._pick_tool(question)
            if call:
                n = sum(1 for m in messages if isinstance(m, AIMessage) and m.tool_calls)
                return AIMessage(content="", tool_calls=[{**call, "id": f"call_{n + 1}", "type": "tool_call"}])
            return AIMessage(content="这个问题我没有可用的工具来查，请换个问法或联系管理员。")
        return AIMessage(content=self._answer(question, results))

    def _pick_tool(self, question: str) -> dict | None:
        if any(k in question for k in ("创建工单", "新建工单", "提工单", "报修")) and "biz_ticket_create" in self.tool_names:
            desc = question
            for sep in ("：", ":", "，", ","):
                if sep in question:
                    desc = question.split(sep, 1)[1].strip() or question
                    break
            title = desc[:20]
            return {"name": "biz_ticket_create", "args": {"title": title, "description": desc, "priority": "medium"}}
        expr = question.replace("等于多少", "").replace("是多少", "").replace("帮我算一下", "").strip(" ?？=")
        if "calculator" in self.tool_names and _ARITH.match(expr) and re.search(r"\d", expr):
            return {"name": "calculator", "args": {"expression": expr.replace("×", "*").replace("÷", "/")}}
        if any(k in question for k in ("几点", "今天几号", "星期几", "现在时间")) and "current_time" in self.tool_names:
            return {"name": "current_time", "args": {}}
        m = re.search(r"\bT-\d+\b", question, re.I)
        if m and "biz_ticket_get" in self.tool_names:
            return {"name": "biz_ticket_get", "args": {"id": m.group(0).upper()}}
        om = re.search(r"\bSO-\d+\b", question, re.I)
        if om and "biz_order_get" in self.tool_names:
            return {"name": "biz_order_get", "args": {"id": om.group(0).upper()}}
        if any(k in question for k in ("未关闭工单", "工单列表", "有哪些工单")) and "biz_ticket_list" in self.tool_names:
            return {"name": "biz_ticket_list", "args": {"status": "open"}}
        if "告警" in question and "panel_alerts" in self.tool_names:
            return {"name": "panel_alerts", "args": {}}
        if any(k in question for k in ("主机", "服务器状态", "离线")) and "panel_list_hosts" in self.tool_names:
            return {"name": "panel_list_hosts", "args": {}}
        if "knowledge_search" in self.tool_names:
            return {"name": "knowledge_search", "args": {"query": question}}
        return None

    def _answer(self, question: str, results: list[ToolMessage]) -> str:
        parts: list[str] = []
        for r in results:
            raw = _msg_text(r)
            try:
                data = json.loads(raw)
            except (ValueError, TypeError):
                data = raw
            if r.name == "knowledge_search" and isinstance(data, dict):
                hits = data.get("hits") or []
                # 排第一的资料最可信，只要有一点相关就从里面挑句子
                scored = [(sentence_score(question, s), h.get("n"), s)
                          for i, h in enumerate(hits)
                          for s in best_sentences(question, h.get("text", ""), 1, 0.0 if i == 0 else 0.15)]
                parts.extend(keep_close(scored))
                if not parts:
                    return "知识库中没有找到相关资料，我不确定。建议咨询对应部门确认。"
            elif isinstance(data, dict) and data.get("status") == "rejected":
                parts.append(f"已取消执行 {r.name}（用户拒绝了该写操作）。")
            elif isinstance(data, dict) and "error" in data:
                parts.append(f"工具 {r.name} 执行失败：{data['error']}")
            elif r.name == "biz_ticket_create" and isinstance(data, dict):
                tid = data.get("id") or data.get("ticket", {}).get("id") or ""
                parts.append(f"工单已创建成功{f'（编号 {tid}）' if tid else ''}。")
            else:
                text = data if isinstance(data, str) else json.dumps(data, ensure_ascii=False)
                parts.append(f"{r.name} 的结果：{text[:300]}")
        return "\n".join(parts)


# ---------------- LlamaIndex ----------------


class RuleLLM(CustomLLM):
    """规则版 LLM：从提示词的资料部分挑出和问题最相关的句子。"""

    @property
    def metadata(self) -> LLMMetadata:
        return LLMMetadata(model_name="dapeng-rule", context_window=32000, num_output=512)

    @llm_completion_callback()
    def complete(self, prompt: str, formatted: bool = False, **kwargs: Any) -> CompletionResponse:
        return CompletionResponse(text=self._answer(prompt))

    @llm_completion_callback()
    def stream_complete(self, prompt: str, formatted: bool = False, **kwargs: Any) -> CompletionResponseGen:
        text = self._answer(prompt)

        def gen() -> Iterator[CompletionResponse]:
            acc = ""
            for i in range(0, len(text), 12):
                delta = text[i:i + 12]
                acc += delta
                yield CompletionResponse(text=acc, delta=delta)
            if not text:
                yield CompletionResponse(text="", delta="")

        return gen()

    @staticmethod
    def _answer(prompt: str) -> str:
        # 问题在提示词末尾的 Query: 后面；资料在两条 ----- 分隔线之间，每段以 [编号] 开头
        q = prompt.rsplit("Query:", 1)[-1].split("Answer:", 1)[0].strip() if "Query:" in prompt else prompt[-200:]
        parts = re.split(r"-{5,}", prompt)
        context = parts[1] if len(parts) >= 3 else prompt
        scored: list[tuple[float, int, str]] = []
        for rank, b in enumerate(x for x in re.split(r"\n(?=\[\d+\])", context) if re.match(r"\s*\[\d+\]", x)):
            m = re.match(r"\s*\[(\d+)\]", b)
            if not m:
                continue
            # [编号] 后面同一行是《标题》和小节名，只是出处，不参与挑句子
            body = b[m.end():].split("\n", 1)[1] if "\n" in b[m.end():] else ""
            # 排第一的资料最可信，只要有一点相关就从里面挑句子
            for s in best_sentences(q, body, 1, 0.0 if rank == 0 else 0.15):
                scored.append((sentence_score(q, s), int(m.group(1)), s))
        return "\n".join(keep_close(scored)) or "知识库中没有找到相关资料，我不确定。"


class HashEmbedding(BaseEmbedding):
    """特征哈希向量（与 Go 后端 local-hash 同一思路），离线可用，不懂语义。"""

    dim: int = 512
    model_name: str = "local-hash"
    _cache: dict = PrivateAttr(default_factory=dict)

    @classmethod
    def class_name(cls) -> str:
        return "HashEmbedding"

    def _vec(self, text: str) -> list[float]:
        v = [0.0] * self.dim
        for tok in tokens(text):
            h = int.from_bytes(hashlib.blake2b(tok.encode(), digest_size=8).digest(), "big")
            sign = -1.0 if h & 1 else 1.0
            v[(h >> 1) % self.dim] += sign * (1.5 if len(tok) > 1 else 1.0)
        n = math.sqrt(sum(x * x for x in v))
        return [x / n for x in v] if n else v

    def _get_query_embedding(self, query: str) -> list[float]:
        return self._vec(query)

    def _get_text_embedding(self, text: str) -> list[float]:
        return self._vec(text)

    async def _aget_query_embedding(self, query: str) -> list[float]:
        return self._vec(query)
