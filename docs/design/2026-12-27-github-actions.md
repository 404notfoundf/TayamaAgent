# GitHub Actions 接入设计

## 目标

GitHub Actions 是共享平台的适配层，需要完成准入、最终 Agent 审查、提交状态回写和受保护业务发布。`tayama-workflow`、`tayama-gate` 和固定工作流状态机继续保存平台无关协议。

## 调用路径

```text
pull_request
  -> 业务仓 checkout
  -> tayama-ci Action: admission
  -> tayama-workflow ci
  -> tayama-gate admission --json --registry-ref <PR base SHA>
  -> 上传 workflow + gate run
  -> workflow_run
  -> 同仓检查 + Environment 审批
  -> 下载精确 admission Artifact
  -> tayama-ci Action: review
  -> tayama-gate review-agent --json
  -> 解析模型输出并提交到原 Gate run
  -> 回写 tayama/gate Commit Status
  -> 上传更新后的 gate run

workflow_dispatch
  -> 选择完整 SHA、准入 run 和 review Artifact
  -> Environment 审批
  -> 从可信 Harness 版本加载 harness-quality
  -> 确认指定准入运行已完成模型审查并返回 PASS
  -> Cursor Agent 生成 release-draft.json
  -> 严格校验字段、版本和双节产物
  -> 上传 Release Draft Artifact

workflow_dispatch
  -> 选择完整 SHA、准入 run 和 review Artifact
  -> Environment 审批
  -> tayama-ci Action: release
  -> tayama-gate release --admission-run-id ... --json
  -> PASS 后 gh release create --target <SHA>
```

复合 Action 仍位于 `.github/actions/tayama-ci`，通过 `operation` 区分 `admission`、`review` 和 `release`。四个调用模板分别位于 `platform/templates/github-actions/`，不直接成为本仓库的业务发布工作流。

质量报告模板从受信任 Harness 引用加载 `harness-quality`，在仓库外临时组装 `CURSOR_HOME`。模型输出先经过严格 JSON、长度、分节和 Skill 哈希校验，通过后才上传 Release Draft。发布模板继续把精确的 `release_draft_run_id` 和 Artifact 交给 Gate R5 二次核对。

## 最终审查契约

`tayama-gate review-agent` 复用共享 `evaluation.RunAgentAdapter`，但使用普通最终准入提示词，而非回测提示词。执行器响应保持以下结构：

```json
{
  "conclusion": {
    "summary": "...",
    "findings": [],
    "previous": [],
    "harness_calls": []
  },
  "evidence_refs": [],
  "model": {},
  "cost": {}
}
```

Gate 把 `conclusion`、模型信息和成本交给现有 `SubmitReview`。执行器输出文件和日志先经过脱敏与大小限制，再由运行 Trace 纳入完整性清单。`AcceptReview` 继续验证代码指纹、finding、diff hunk、previous 闭环、Harness 版本和必需产物。

只有真实执行器返回 `PASS` 调用结果后才允许提交审查。执行器缺失、超时、输出超限、JSON 无效或 Harness 校验失败都会保持失败关闭，最终提交状态为 `failure`。

## 状态契约

| Gate 状态 | CLI 退出码 | 最终提交状态 | 发布资格 |
|---|---:|---|---|
| `PASS`、`SKIPPED` | 0 | `success` | 仍需独立 `release` |
| `BLOCKED` | 1 | `failure` | 禁止 |
| `PARTIAL` | 3 | `failure` | 禁止 |
| `NOT_RUN` | 2 | `failure` | 禁止 |
| `NEEDS_HUMAN` | 4 | `failure` | 禁止 |

Commit Status 的上下文固定为 `tayama/gate`，目标 SHA 使用上游 PR 的 `head_sha`。admission Job 成功只表示已经准备好最终 Agent 审查；最终状态只由受保护 review Job 回写。

发布 Job 只接受显式 `admission_run_id`、完整提交 SHA 和人工签字。`ReleaseRun` 不再从多个运行中择优选择最近记录。R1 校验该运行的完整性、可信注册表来源、`PASS` 状态和与发布工作区一致的代码指纹，并复用准入回放中固化的注册表。

## 权限与信任边界

1. admission 模板只有 `contents: read`，不持有模型密钥。
2. review 模板由 `workflow_run` 从默认分支启动，只接受同仓 PR，模型密钥与 `statuses: write` 放在受保护 Environment 中。
3. release 模板只能手动触发，`contents: write` 同样位于受保护 Environment 后。
4. 三个模板都禁用 `pull_request_target`。
5. PR 内容、输入和路径只通过环境变量或参数数组进入程序，不拼进 shell 命令。
6. 跨 Job 证据通过精确 Artifact 名称与运行 ID 恢复；准出前重新校验 Gate 运行完整性清单和代码指纹。
7. Cursor 业务脚本沙箱不继承 `CURSOR_API_KEY`；只有最终模型执行器进程获得该显式输入。
8. `release-draft.json` 必须来自真实 `harness-quality` 执行并包含人工签字事实，GitHub Environment 审批不能替代 R4/R5。
9. Harness Skill 在 Runner 临时目录组装，不留在业务仓工作区，因此不会改变 R1 的提交指纹。
10. PR 准入把 `baseline` 和 `registry-ref` 固定到目标提交的完整 SHA，只从该提交读取可信注册表，并校验注册表提交位于基线历史中。PR 工作区注册表只有语义与基线一致时才可运行，策略改写直接阻断；首次接入和策略升级必须先进入受保护基线。

## 安装与归档

Action 优先按版本标签下载 GitHub Release 的归档和同名 `.sha256`。支持显式版本、自定义 HTTPS 基址、私有仓只读 token 和离线本地归档。Linux 支持 X64、ARM64，Windows 支持 X64，macOS 明确拒绝。

发布包同时包含四个业务工作流模板与完整复合 Action。Gate 二进制安装包在外层 `.zip` 或 `.tar.gz` 中。

## 已知限制

1. Cursor CLI 模板从官方安装入口获取最新 CLI；需要固定软件供应链的组织应替换成内部固定版本镜像。
2. Fork PR 不会自动使用模型密钥，需要在受信任分支或人工环境完成最终审查。
3. 一致性清单和 SHA-256 发现内容损坏或篡改；发布授权仍依赖受保护的 GitHub Environment、固定 Action 标签和人工审批。
4. 最终审查的模型运行器只使用 Cursor Plan 模式，业务仓脚本 Gate 继续执行 AppContainer 或 `bwrap` 隔离。
5. 真实 GitHub 权限、Environment 审批、跨工作流 Artifact 下载和 Release 创建需要在目标仓库上线后做一次端到端验证。
