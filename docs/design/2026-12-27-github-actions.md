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
  -> 校验提交状态 tayama/gate 指向该 review run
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
  -> 在隔离副本中通过受信 Adapter 调用配置的模型 Runner
  -> 校验真实模型、Token 与工具调用遥测
  -> 严格校验字段、版本、证据边界和双节产物
  -> 上传 Release Draft、平台证据、标准化响应和遥测 Artifact

workflow_dispatch
  -> 选择完整 SHA、准入 run、review Artifact 和 quality Artifact
  -> Environment 审批
  -> 校验平台证据绑定的提交、准入运行、审查来源和摘要
  -> tayama-ci Action: release
  -> tayama-gate release --admission-run-id ... --json
  -> PASS 后 gh release create --target <SHA>
```

复合 Action 仍位于 `.github/actions/tayama-ci`，通过 `operation` 区分 `admission`、`review`、`quality` 和 `release`。四个调用模板分别位于 `platform/templates/github-actions/`，不直接成为本仓库的业务发布工作流。

质量报告模板从受信任 Harness 引用加载 `harness-quality`，在仓库外临时组装中性的 `TAYAMA_SKILL_HOME`。`tayama-workflow quality` 把业务仓复制到程序隔离副本，剔除控制目录并只注入受信 Skill 与准入证据，再通过 `evaluation.RunAgentAdapter` 执行模型。平台校验真实 `tayama-runner/v1` 或兼容 Cursor `stream-json` 遥测、严格 JSON、长度、分节、Skill 哈希、证据引用和摘要，随后生成并上传 Release Draft、平台证据、标准化响应和遥测。发布模板继续把精确的 `release_draft_run_id` 和 Artifact 交给 Gate R5 二次核对。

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

Commit Status 的上下文固定为 `tayama/gate`。review Job 从精确 admission Artifact 的 `scope.head` 解析并校验 PR 提交，再检出该提交、完成最终审查并把状态写到同一 SHA。admission 工作流运行对象上的 `head_sha` 不用于决定业务提交。admission Job 成功只表示已经准备好最终 Agent 审查；最终状态只由受保护 review Job 回写。

质量报告不假设 Actions run API 的 `head_sha` 能代表目标提交。它通过目标提交上的 `tayama/gate` success status 及其 `target_url` 反查指定 review run，把 Artifact 恢复后由平台证据绑定提交、准入运行和审查运行。手动 quality dispatch 的 API `head_sha` 不参与该绑定。

发布 Job 只接受显式 `admission_run_id`、完整提交 SHA 和人工签字。`ReleaseRun` 不再从多个运行中择优选择最近记录。R1 校验该运行的完整性、可信注册表来源、`PASS` 状态和与发布工作区一致的代码指纹，并复用准入回放中固化的注册表。

## 权限与信任边界

1. admission 模板由受保护的 `pull_request_target` 工作流定义启动，只有 `contents: read`，不持有模型密钥；PR head 只在隔离证据环境中执行。
2. review 模板由 `workflow_run` 从默认分支启动，只接受 head 与 base 均在本仓的 PR，模型密钥与 `statuses: write` 放在受保护 Environment 中。
3. release 模板只能手动触发，`contents: write` 同样位于受保护 Environment 后。
4. 只有无写权限、无密钥的 admission 模板使用 `pull_request_target`；最终审查、质量和发布模板不使用它。
5. PR 内容、输入和路径只通过环境变量或参数数组进入程序，不拼进 shell 命令。
6. 跨 Job 证据通过精确 Artifact 名称与运行 ID 恢复；准出前重新校验 Gate 运行完整性清单和代码指纹。
7. 业务脚本沙箱不继承模型 Runner 凭据；只有模型适配器在被隔离的运行目录中启动执行器，业务仓控制目录与仓库内 Skill 不进入模型上下文。
8. `release-draft.json` 必须来自真实 `harness-quality` 执行并包含人工签字事实，GitHub Environment 审批不能替代 R4/R5。
9. Harness Skill 在 Runner 临时目录组装，不留在业务仓工作区，因此不会改变 R1 的提交指纹。
10. PR 准入把 `baseline` 和 `registry-ref` 固定到目标提交的完整 SHA，只从该提交读取可信注册表，并校验注册表提交位于基线历史中。PR 工作区注册表只有语义与基线一致时才可运行，策略改写直接阻断；首次接入和策略升级必须先进入受保护基线。

## 安装与归档

Action 优先按版本标签下载 GitHub Release 的归档和同名 `.sha256`。支持显式版本、自定义 HTTPS 基址、私有仓只读 token 和离线本地归档。Linux 支持 X64、ARM64，Windows 支持 X64，macOS 明确拒绝。

发布包同时包含四个业务工作流模板与完整复合 Action。Gate 二进制安装包在外层 `.zip` 或 `.tar.gz` 中。

## 已知限制

1. 模板默认使用 Codex 适配器，并安装 `TAYAMA_CODEX_CLI_VERSION` 固定版本；也可选择 Cursor 适配器或受信自定义 Runner。升级任一适配器都需要执行完整回归。
2. Fork PR 不会自动使用模型密钥，需要在受信任分支或人工环境完成最终审查。
3. 一致性清单和 SHA-256 发现内容损坏或篡改；发布授权仍依赖受保护的 GitHub Environment、固定 Action 标签和人工审批。
4. 最终审查与质量报告的模型运行器都使用平台隔离副本；模型执行需要网络，可写范围限于当次隔离目录。业务仓脚本 Gate 继续使用无网络的 AppContainer 或 `bwrap` 隔离。
5. 真实 GitHub 权限、Environment 审批、跨工作流 Artifact 下载和 Release 创建需要在目标仓库上线后做一次端到端验证。
