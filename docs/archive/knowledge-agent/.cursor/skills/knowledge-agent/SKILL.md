---
name: knowledge-agent
description: Initializes, syncs, or distills knowledge for the current business repository and proposes patches without writing them until confirmed. Use when the user asks to initialize the knowledge base, sync knowledge after a code change, or extract reusable conclusions from a conversation.
---

# 知识 Agent

作用对象是当前业务仓的 `AGENTS.md` 和 `knowledge/`。

## 步骤

1. 确认业务仓根目录。
2. `init`：若知识基线已存在则 `SKIPPED`；否则起草 L1/L2 patch。
3. `sync`：运行 `python scripts/sync_knowledge.py`，按 `knowledge/map.yml` 找出受影响文档。
4. `distill`：只提炼有证据、可复用、无未裁决冲突的结论。
5. 需要改知识文件时只写 `patch.diff`，状态 `NEEDS_HUMAN`。
6. 向用户报告 decision、受影响文档和证据。

## 权限

- 可读业务仓和本轮对话。
- 不直接改 `knowledge/`、`AGENTS.md` 或业务代码。
