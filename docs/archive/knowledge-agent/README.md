# knowledge-agent

> 已归档。知识基线、代码同步、对话回写和健康检查已迁入 `platform/knowledge`，命令入口为 `tayama-workflow knowledge`。独立知识 Agent 仍未实现。

知识 Agent。维护业务仓里的 `AGENTS.md` 和 `knowledge/`。本仓不存放某个业务的知识正文。

## 边界

- 本仓放知识 Skill、同步/提炼脚本和知识评测 Case。
- 业务知识、`map.yml`、运行记录都留在业务仓。
- 写回前只出 patch，等人确认。
- 不改业务代码。

## 依赖

- 兄弟目录 `../agent-protocol`，协议版本 `0.1.0`
- 环境变量 `AGENT_REPO_ROOT` 指向当前业务仓

## 启动

- 初始化知识库
- 同步知识
- 从对话提炼知识

Skill 路径：`.cursor/skills/knowledge-agent/SKILL.md`。
