# 共享知识库迁移

`platform/knowledge` 管理业务仓的 `AGENTS.md` 和 `knowledge/`。能力放在共享平台，不增加第三个 Agent；`tayama-workflow knowledge` 是唯一入口。

## 知识层级

```text
AGENTS.md                  L1 路由入口
knowledge/
  README.md                索引入口
  docs/architecture.md     架构与模块边界
  modules/                 按模块的职责和约束
  topics/                  跨模块专题与已确认结论
  skills/                  可重复执行的任务说明
  map.yml                  代码路径到知识文档的映射
```

基线文档使用 `status: draft`。负责人确认内容后改为 `status: verified`，健康检查才会通过。

## 初始化

初始化只生成候选文件和统一 diff，不直接写入业务仓知识文件。命令会在业务仓创建标准运行记录：

```sh
tayama-workflow knowledge init \
  --repo-root . \
  --output runs/knowledge/init.json
```

检查 `changes` 和 `proposed_patch`。标准候选保存在运行的 `evidence/proposal.json`，标准输出会给出 `run_id` 和 `run_path`。`--output` 可另外保存一份带 `run_id` 的兼容候选文件。候选中的每个修改都带当前文件哈希，应用时会拒绝过期覆盖。确认后：

```sh
tayama-workflow knowledge apply \
  --repo-root . \
  --proposal runs/knowledge/init.json
```

## 代码同步

先按 `knowledge/map.yml` 找出受影响文档：

```sh
tayama-workflow knowledge sync \
  --repo-root . \
  --baseline main \
  --output runs/knowledge/sync.json
```

外部会话根据 `affected_docs`、代码 diff 和现有文档生成候选，不直接改知识文件：

```json
{
  "action": "sync",
  "changes": [
    {
      "path": "knowledge/modules/billing.md",
      "content": "# 账单模块\n\n更新后的正文。\n"
    }
  ]
}
```

再次运行 `sync --proposal <候选.json>`，平台会补全文件哈希、校验修改范围并输出可审阅的结果：

```sh
tayama-workflow knowledge sync \
  --repo-root . \
  --baseline main \
  --proposal runs/knowledge/sync-candidate.json \
  --output runs/knowledge/sync-proposal.json
tayama-workflow knowledge apply \
  --repo-root . \
  --proposal runs/knowledge/sync-proposal.json
```

没有映射的代码路径、过期目标、越界路径、经过符号链接或特殊文件的路径、非 Markdown/YAML 目标以及疑似凭据都会进入 `conflicts`，不能应用。

同步结果同时记录 `baseline_commit` 和 `code_fingerprint`。指纹覆盖相对基线的源码、配置和普通改动，排除 `AGENTS.md` 与 `knowledge/`；`apply` 写回知识后源码指纹保持不变。业务仓在 `gates/registry.yml` 设置 `knowledge_policy: block` 后，门禁准出 R6 会查找与当前源码指纹一致的完整同步：`no_change` 直接通过，`update` 必须存在来源和候选摘要匹配的成功 `apply`，且已写文件仍与候选一致。策略默认 `off`，不会改变未启用知识库仓库的准出。

## 对话回写

会话提炼步骤提供结论、证据和候选内容。证据可以引用会话行号（`session#L12`）或业务仓文件（`src/billing.py#L8`）：

```json
{
  "action": "distill",
  "conclusions": [
    {
      "topic": "billing-rounding",
      "statement": "账单金额四舍五入到两位小数。",
      "evidence": ["session#L12", "src/billing.py#L8"]
    }
  ],
  "changes": [
    {
      "path": "knowledge/topics/billing-rounding.md",
      "content": "# 账单舍入\n\n账单金额四舍五入到两位小数。\n"
    }
  ]
}
```

```sh
tayama-workflow knowledge distill \
  --repo-root . \
  --session runs/session.md \
  --proposal runs/knowledge/distill-candidate.json \
  --output runs/knowledge/distill-proposal.json
```

平台校验证据行号、重复结论、同一 topic 的冲突和不可信目标。没有可靠结论时返回 `no_change`，不会修改知识库。

## 运行记录与清理

`init`、`sync`、`distill`、`health`、`apply` 都写入业务仓 `runs/<run_id>/`。成功与失败操作共用标准文件：

```text
input.json
evidence/proposal.json    # init、sync、distill
evidence/result.json      # health
evidence/apply-result.json
evidence/error.json       # 操作失败时
result.json
card.md
trace.jsonl
tayama-integrity.json
```

`apply` 会从候选携带的 `run_id` 核对同仓知识运行，并把合法来源写入结果的 `prev_run_id`。知识运行使用与其他运行相同的完整性校验和 `PruneRunsWithOptions`。清理默认只预演，并保护仍被应用结果引用的候选来源：

```sh
tayama-workflow knowledge prune --repo-root . --keep 20
tayama-workflow knowledge prune --repo-root . --keep 20 --apply
```

也支持 `--max-age-days` 和 `--max-size-mb`。只有明确传入 `--apply` 才会删除运行目录。

## 健康检查

```sh
tayama-workflow knowledge health --repo-root . --output runs/knowledge/health.json
```

检查必需入口、映射目标、Markdown 链接、重复文档、重复标题、草案状态和疑似凭据。有问题时返回 `NEEDS_HUMAN`，不自动改写。
