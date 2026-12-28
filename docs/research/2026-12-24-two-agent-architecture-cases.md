# 两个 Agent 优先的代码架构案例

日期：2026-12-24  
问题：诊断 Agent 和门禁 Agent 应如何划分代码、共享能力和版本发布边界。

## 结论

结合原调研复核后，推荐采用“一个仓库、两个独立 Agent 项目、一个共享平台库”的结构：

- 诊断与门禁各自拥有命令行入口、领域代码、Skill、Case 和发布制品。
- 两个 Agent 各自保留独立 Go 模块，由自己的 `go.mod` 表达边界，可以单独构建、测试、发布和回退。
- 运行契约、证据与 Trace、回测、发布和安装能力放在共享 `platform` Go 模块，只维护一份源码。
- 根目录使用 `go.work` 协调本地模块，不把三个模块合成一个发布项目。
- 后续工作流作为第三个独立程序入口，通过稳定的 Agent 命令契约调用诊断和门禁，不导入各自领域内部包。

这种结构直接表达原调研对两个不同 Agent、独立演进、单向分层和程序编排的要求。`platform` 是共享技术库，只有诊断和门禁属于 Agent。

原调研的阶段 0 曾允许 `agent_protocol/` 在两个 Agent 中各带一份。复制是当时减少跨项目依赖的起步方式。当前共享协议、运行、回测和发布代码已经明显增长，两份副本继续演进的成本超过复制带来的便利。共享源码下沉到 `platform` 是对原阶段的演进，不改变两个 Agent 的产品和权限边界。

## 一手案例

### LangGraph 官方 monorepo 示例

LangGraph 官方仓库把多个 Agent 放在独立的 `apps/agent*` 项目中，把共享代码放在 `libs/shared` 等项目里。仓库使用 workspace 成员统一解析本地依赖，每个 Agent 仍可以单独运行，并共享公共工具函数。

结构特点：

- 每个 Agent 有自己的项目配置和入口。
- 公共库是独立包，通过 workspace 依赖解析到当前源码。
- 根目录负责开发和构建协调，Agent 项目负责自己的运行逻辑。
- 多个 Agent 共处一个仓库，部署和运行边界依然清晰。

对本项目的启发：两个 Agent 各自拥有独立项目、入口、Skill、领域包、依赖配置和运行资格。公共依赖只有一份源码，独立 Agent 项目与共享库通过 workspace 协作。

来源：

- [LangGraph 官方 monorepo 示例](https://github.com/langchain-ai/python-langraph-monorepo-example)
- [LangGraph 示例根配置](https://github.com/langchain-ai/langgraph/blob/main/libs/cli/python-monorepo-example/pyproject.toml)
- [LangGraph 示例 Agent 入口](https://github.com/langchain-ai/langgraph/blob/main/libs/cli/python-monorepo-example/apps/agent/src/agent/graph.py)

### OpenAI Agents SDK

OpenAI Agents SDK 将单个 Agent 定义为一组指令、工具、handoff、guardrail、结构化输出和运行时行为。官方多 Agent 文档按专业领域和任务职责拆分 Agent，并区分由模型决定路由与由程序决定路由两种编排方式。

结构特点：

- Agent 的身份由指令、工具权限、guardrail 和输出契约共同定义。
- 不同专业领域可以拥有不同工具和审批边界。
- 固定链路可以由程序控制执行顺序，模型只处理需要判断的步骤。

对本项目的启发：诊断与门禁的权限和输出明显不同。诊断会提出 patch 并在确认后应用，门禁只读并负责阻断或放行。两者应保持独立 Agent，工作流顺序由程序状态机控制。

来源：

- [OpenAI Agents SDK：Agents](https://openai.github.io/openai-agents-python/agents/)
- [OpenAI Agents SDK：Multi-agent orchestration](https://openai.github.io/openai-agents-python/multi_agent/)
- [OpenAI Agents SDK：Guardrails](https://openai.github.io/openai-agents-python/guardrails/)

### Dapr Agents

Dapr Agents 把持久化工作流、触发、状态、人工审批、流式输出和 Trace 放在 runtime 层。Agent 负责推理、工具和业务行为。官方文档还将外部 Agent runtime 作为 Agent Executor 接入，由 Dapr 提供外层持久化和可观测能力。

结构特点：

- Agent 逻辑与运行基础设施分开。
- 状态恢复、审批、Tracing 和消息等能力由共享 runtime 提供。
- 不同 Agent 可以复用 runtime，同时保留各自运行入口。

对本项目的启发：失败状态、证据、Trace、回放包、运行锁、模型适配器、回测和发布记录属于共享平台能力。诊断规则与门禁规则留在各自 Agent。

来源：

- [Dapr Agents 简介](https://docs.dapr.io/developing-ai/dapr-agents/dapr-agents-introduction/)
- [为什么使用 Dapr Agents](https://docs.dapr.io/developing-ai/dapr-agents/dapr-agents-why/)
- [Dapr Agent Executors](https://docs.dapr.io/developing-ai/dapr-agents/dapr-agents-executors/)

### A2A 协议

A2A 用 Agent Card 描述每个 Agent 的名称、能力、Skill、通信方式和授权边界。协议允许不同技术栈的独立 Agent 通过任务和消息协作，并为 Agent 身份与协议版本提供验证入口。

结构特点：

- Agent 对外公开能力和交互契约，内部实现保持独立。
- 每个 Agent 定义自己的授权模型。
- 跨 Agent 协作依赖协议版本，不依赖共享领域代码。

对本项目的启发：诊断与门禁之间只共享运行、回测和发布契约。两个 Agent 不互相导入 `diagnosis` 或 `gates`。工作流只消费公开命令和落盘结果。

来源：

- [A2A Agent Card 规范](https://a2a-protocol.org/latest/specification/agent-card/)
- [A2A v1.0 协议说明](https://a2a-protocol.org/latest/announcing-1.0/)

## 方案比较

| 方案 | 优点 | 代价 | 结论 |
|---|---|---|---|
| 两个 Agent 模块加共享平台模块 | Agent 边界直接体现在项目、依赖、构建、发布和回退中，共享能力只有一份源码 | 需要 Go workspace、跨模块测试和依赖版本协调 | 推荐 |
| 一个 Go 模块包含两个 Agent 和共享平台包 | 构建和测试简单，共享契约只有一份源码 | Agent 的独立演进只体现在目录和包名中 | 适合单 Agent 或早期原型 |
| 两个完全独立的 Go 模块，共享源码各存一份 | 单个 Agent 可完全孤立构建 | 协议、运行和发布逻辑持续漂移 | 当前状态，应结束 |

## 推荐仓库结构

```text
TayamaAgent/
  go.work
  platform/
    go.mod
    contracts/              # 运行、回测、评分、发布的纯契约
    runtime/                # 运行目录、证据、Trace、回放包、进程
    evaluation/             # Case、真实回测、语义评分和比较
    release/                # 版本快照、激活、回滚
    workflow/               # P0-7 固定状态机
    cmd/tayama-workflow/    # 共享平台编排入口
    testutil/               # 共享测试夹具
  diagnose-agent/
    go.mod
    cmd/tayama-diagnose/
    diagnosis/              # 诊断领域规则和流程
    internal/               # 诊断私有实现
    .cursor/skills/         # 诊断 Skill
    cases/                  # 内置样例，只服务程序测试
  gate-agent/
    go.mod
    cmd/tayama-gate/
    gates/                  # 门禁领域规则和流程
    internal/               # 门禁私有实现
    templates/              # 业务仓接入模板
    .cursor/skills/         # 门禁 Skill
    cases/                  # 内置样例，只服务程序测试
```

依赖方向保持单向：

```text
tayama-workflow -> platform
诊断领域 -> platform
门禁领域 -> platform
platform 不导入诊断或门禁
诊断与门禁不互相导入领域代码
```

## 数据归属

| 数据 | 默认归属 | 原因 |
|---|---|---|
| 运行现场、证据、Trace、回放包 | 业务仓 `runs/` | 与被检查代码一同保留和清理 |
| 真实业务 Case | 可配置的独立 Case 数据集 | 包含业务源码、日志和人工期望，生命周不同于 Agent 源码 |
| 内置测试 Case | 各自 Agent 的 `cases/` | 只随代码发布，用于单元测试和演示 |
| 发布快照和活动版本 | 用户或团队运行环境 | 属于安装态，不属于某个业务仓 |

## 迁移顺序

1. 在根目录建立 `go.work`，新建 `platform` 共享 Go 模块。
2. 从 `agent_protocol` 迁移纯契约，两个 Agent 改为导入同一份平台包。
3. 迁移回测、评分、发布和回滚，删除两份源码副本和复制一致性测试。
4. 保留两个 Agent 自己的 `go.mod`、命令、Skill、领域包和独立发布快照。
5. 根目录脚本统一执行跨模块测试、打包和发布验证。
6. P0-7 工作流通过两个 Agent 的公开命令和共享结果契约协作。
