"""Go 后端的 HTTP 客户端。

agent-py 不直接读数据库：检索、工具、提示词、智能体配置都通过 Go 后端的接口拿，
所以权限、审计、连接器配置只在 Go 一处维护。
"""

from __future__ import annotations

from dataclasses import dataclass, field
from typing import Any

import httpx

CLIENT_HEADER = "X-Dapeng-Client"


class BackendError(Exception):
    def __init__(self, status: int, message: str):
        super().__init__(message)
        self.status = status
        self.message = message


@dataclass
class Credentials:
    """调用者的身份：转发控制台的 Authorization / Cookie，或者用服务令牌。"""

    authorization: str = ""
    cookie: str = field(default="", repr=False)
    workspace: str = ""
    client: str = ""
    # 和 Go 后端的 PY_SERVICE_TOKEN 相同；带上它，Go 后端就知道这是框架服务代用户发起的检索，不重复计入限流
    service_token: str = field(default="", repr=False)

    def headers(self) -> dict[str, str]:
        h: dict[str, str] = {}
        if self.authorization:
            h["Authorization"] = self.authorization
        if self.cookie:
            h["Cookie"] = self.cookie
            h[CLIENT_HEADER] = self.client or "agent-py"
        if self.workspace:
            h["X-Workspace"] = self.workspace
        if self.service_token:
            h["X-Service-Token"] = self.service_token
        return h


class Backend:
    def __init__(self, base_url: str, creds: Credentials, timeout: float = 60.0,
                 transport: httpx.BaseTransport | None = None):
        self.base_url = base_url.rstrip("/")
        self.creds = creds
        self._http = httpx.Client(base_url=self.base_url, timeout=timeout,
                                  headers=creds.headers(), transport=transport)

    def close(self) -> None:
        self._http.close()

    def __enter__(self) -> "Backend":
        return self

    def __exit__(self, *exc: Any) -> None:
        self.close()

    def _do(self, method: str, path: str, json: Any = None, extra_headers: dict[str, str] | None = None) -> Any:
        try:
            resp = self._http.request(method, path, json=json, headers=extra_headers)
        except httpx.HTTPError as e:
            raise BackendError(502, f"连接不上 Go 后端：{e}") from e
        if resp.status_code >= 400:
            try:
                msg = resp.json().get("error") or resp.text
            except ValueError:
                msg = resp.text
            raise BackendError(resp.status_code, f"Go 后端返回 {resp.status_code}：{msg}")
        return resp.json()

    # 知识库
    def search(self, query: str, top_k: int = 4, mode: str = "", rerank: str = "",
               min_score: float | None = None, topics: list[str] | None = None,
               rewrite: str = "", context_window: int | None = None,
               max_per_doc: int | None = None, history: list[str] | None = None) -> list[dict]:
        body: dict[str, Any] = {"query": query, "topK": top_k}
        if min_score is not None:
            body["minScore"] = min_score
        if mode:
            body["mode"] = mode
        if rerank:
            body["rerank"] = rerank
        if topics:
            body["topics"] = topics
        if rewrite:
            body["rewrite"] = rewrite
        if context_window is not None and context_window != 0:
            body["contextWindow"] = context_window
        if max_per_doc is not None and max_per_doc > 0:
            body["maxPerDoc"] = max_per_doc
        if history:
            body["history"] = history
        return self._do("POST", "/api/kb/search", body).get("hits") or []

    # 工具
    def tools(self) -> list[dict]:
        return self._do("GET", "/api/tools")

    def call_tool(self, name: str, args: dict[str, Any]) -> Any:
        return self._do("POST", f"/api/tools/{name}/call", {"args": args}).get("result")

    def dedupe_tool(self, name: str, args: dict[str, Any]) -> list[dict]:
        """写操作确认前查重；老版本 Go 后端没有该接口或查重失败时静默返回空列表。"""
        try:
            return self._do("POST", f"/api/tools/{name}/dedupe", {"args": args}).get("similar") or []
        except BackendError:
            return []

    def confirm_execute_tool(self, name: str, args: dict[str, Any]) -> Any:
        """经人工明确确认后通过 Go 审计接口执行写操作（要求调用者至少为 member 角色）。"""
        return self.confirm_execute_tool_detail(name, args).get("result")

    def confirm_execute_tool_detail(self, name: str, args: dict[str, Any]) -> dict[str, Any]:
        """执行写操作并返回完整响应（含 result 与事件联动自动触发的 triggeredWorkflows）。"""
        return self._do(
            "POST",
            f"/api/tools/{name}/confirm-execute",
            {"args": args},
            extra_headers={"X-Dapeng-Confirm": "approved"},
        )

    # 内部模型同步（仅配置了 PY_SERVICE_TOKEN 时可用）
    def llm_config(self) -> dict[str, Any] | None:
        if not self.creds.service_token:
            return None
        try:
            return self._do("GET", "/api/internal/llm-config")
        except BackendError:
            return None

    # 智能体配置和提示词
    def agents(self) -> list[dict]:
        return self._do("GET", "/api/agents")

    def prompts(self) -> list[dict]:
        return self._do("GET", "/api/prompts")

    def info(self) -> dict:
        return self._do("GET", "/api/info")
