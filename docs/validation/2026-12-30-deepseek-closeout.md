# DeepSeek 双 Agent 闭环验收

日期：2026-12-30  
模型：`clinepass/cline-pass/deepseek-v4.1-flash-1214`  
业务仓：`D:/go/working/my/ai/TayamaOffer/OfferBuddy-fork`，PR
`404notfoundf/OfferBuddy#1`

本次验收没有使用其他模型，也没有代用户填写 `--signoff-by`。所有 GitHub
Artifact 都下载到 D 盘验证目录，最终审查和准出运行仍以业务仓的 `runs/` 作为本地事实来源。

## 补丁确认后的原命令复验

提交 `0e69da0 diagnose: verify original command after patch` 已把补丁确认后的原失败命令复验接入诊断和程序工作流。复验保存原命令、恢复后的输出和最终状态；用户拒绝补丁或复验失败时不会改写为成功。

## 真实 GitHub Runner 与业务仓

TayamaAgent 主仓 CI `52641400286` 在 Ubuntu、Windows 测试和双平台打包均通过，提交为
`8c0351056771ae5dff4d1d72b5e00cbb771dbd7d`。

OfferBuddy PR 最新提交为 `af58229`，业务应用 CI `52651113474` 的后端、前端、sandbox 和
compose 检查全部通过。Tayama 准入工作流 `52651113497` 在 GitHub 托管 Ubuntu Runner 上成功，
使用 `bwrap`，Artifact `18200146184` 中包含隐藏文件
`evidence/replay/change/.github/workflows/tayama-admission.yml`，Gate run 为
`20261230-010410-gate-01`。该准入运行执行了真实的 3 个 `unittest`。

真实执行暴露并修复了以下链路问题：

- Linux 发布脚本缺少可执行位，改为 `bash ./scripts/package.sh` 并在 Tayama 仓库补齐权限。
- GitHub Artifact 默认排除隐藏文件，复合 Action 上传步骤增加 `include-hidden-files: true`。
- candidate Artifact 在重跑工作流时会因固定名称冲突卸载失败，业务工作流增加
  `overwrite: true`，契约测试覆盖上传/下载名称、版本和路径一致性。
- 准出注册表最初缺少 `unit-test`/`human-signoff`，补齐后 R2 运行真实契约测试，不再复用
  `compileall` 冒充单测。

## 最终 Agent 审查与准出

同一运行分别验证了不同结果语义：

- `20261230-001122-gate-01`：DeepSeek 将 `compileall` 当作单测识别为 HIGH，最终 `BLOCKED`。
- `20261230-001642-gate-01`：DeepSeek 将 candidate Artifact 重跑冲突识别为 HIGH，最终 `BLOCKED`。
- `20261230-010410-gate-01`：DeepSeek 与 `security-audit` Advisor 将“准入直接信任 PR
  工作区的 `gates/registry.yml`”识别为 HIGH，最终 `BLOCKED`。模型和
  `expert-reviewer` 版本分别为
  `clinepass/cline-pass/deepseek-v4.1-flash-1214` 与
  `sha256:5f40a271fb98f12ea648ffcff963132bff15bb93ef2907ef94d5387e675ed399`。
- 包装器输出无效 JSON 或超时时，门禁返回 `NOT_RUN`，没有写入模型通过结论。

对当前 `BLOCKED` 准入执行无签字准出得到 release run `20261230-092627-gate-01`：
R1、R3 为 `BLOCKED`，R2 真实测试为 `PASS`，R4 为 `NEEDS_HUMAN`，R5 为 `PARTIAL`，
整体未获准出，也没有创建 GitHub Release。

GitHub 托管的最终审查和受保护发布仍保留为待办。用户明确暂不配置
`tayama-agent-review`、`tayama-release` Environment、Cursor/DeepSeek 凭据和发布权限，
因此本次只验证本地真实 DeepSeek 审查与失败关闭语义，没有把 `PARTIAL`、`BLOCKED` 或
`NEEDS_HUMAN` 写成发布成功。

当前剩余安全边界问题是：准入阶段会在 PR 工作区加载并执行被审查提交中的
`gates/registry.yml`。完整部署中的受保护最终审查会拒绝缺少审查证据的运行，但恶意 PR
仍能削弱自己的准入检查。闭合该项需要在 Gate 或受保护工作流中引入可信基线注册表，并
补充“删除 review/unit-test 或把命令改为 no-op”必须拒绝的回归测试。

## 高风险 Advisor 前后回测

Case：`offerforge-status-boundary`，固定提交 `20da3b9`，`mode=real`，
`quality_eligible=true`，`git_modified=false`。

- 基线报告 `bt-f838eaa4d75cf91ebbcb`：Advisor `not_triggered`，五档分 1，
  `BLOCKED`，无漏报和误报，耗时 103202 ms。
- 显式 `--advisor` 报告 `bt-2aab0338b9cd7f0c8906`：实际调用 `arch-review`，
  `advisor.status=completed`、`calls=1`、触发原因 `user_requested`，Skill 版本
  `sha256:70f411588067879a888488deebff389fc2b6719bdc2c34845c726bc2f9ff90bf`；
  五档分仍为 1，状态仍为 `BLOCKED`，无漏报和误报，耗时 134756 ms。
- Advisor 的作用明确记录为 `recorded_only_does_not_change_verdict`。本 Case 没有测出
  评分或结论收益，因此继续保持默认关闭。

## 知识策略、Trace 与会话洞察

临时真实仓完成 `knowledge init`、`knowledge apply`、显式同意的 `insights archive`
和只读 `insights report`。未同意归档返回码为 2，归档可被报告回指，来源运行受统一引用保护。

本地 OTLP Collector 收到真实 OTLP/HTTP JSON 请求，HTTP 200，共 3 个 Span，
`trace_id=45a8762d14308dc5a408a56d9d501421`。`evidence/trace-export.json`
记录 `status=ok`，导出内容使用白名单投影并再次脱敏。
