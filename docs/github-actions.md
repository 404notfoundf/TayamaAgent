# GitHub Actions 接入

仓库内的 `.github/actions/tayama-ci` 是 GitHub Actions 适配层，支持三个操作：

| 操作 | 入口 | 作用 |
|---|---|---|
| `admission` | `pull_request` | 校验并安装 Tayama Agent，运行 `tayama-workflow ci`，保存准入证据 |
| `review` | 受保护的 `workflow_run` | 对原准入运行执行真实模型与 Gate Skill，提交最终审查并上传更新后的证据 |
| `release` | 受保护的手动 `workflow_dispatch` | 校验指定准入运行和当前提交，执行最终准出并记录 Release Gate 运行 |

业务发布链路与唯一的模型密钥隔离在三个模板中：
[`tayama-ci.yml`](../platform/templates/github-actions/tayama-ci.yml)、
[`tayama-review.yml`](../platform/templates/github-actions/tayama-review.yml)、
[`tayama-quality.yml`](../platform/templates/github-actions/tayama-quality.yml) 和
[`tayama-release.yml`](../platform/templates/github-actions/tayama-release.yml)。
把 `<owner>/<repository>` 改成发布 Tayama Agent 的仓库。

```text
pull_request
  -> 无密钥准入
  -> 上传 admission Artifact
  -> 同仓 PR + 受保护 workflow_run
  -> 真实 Cursor Agent 完成最终审查
  -> 回写提交状态 tayama/gate
  -> 上传 review Artifact
  -> 人工触发质量报告
  -> 真实 Cursor Agent 执行 harness-quality
  -> 校验并上传 release-draft Artifact

人工触发发布
  -> 受保护 Environment 审批
  -> 下载精确 review Artifact
  -> tayama-gate release 校验指纹、R1-R6 和人工签字
  -> 创建 GitHub Release
```

## Pull Request 准入

复制 [`tayama-ci.yml`](../platform/templates/github-actions/tayama-ci.yml) 到业务仓的 `.github/workflows/`。该工作流只需 `contents: read`，不接收模型密钥。复合 Action 从对应 `v<version>` GitHub Release 下载归档和同名 `.sha256`，校验摘要后执行：

```text
tayama-workflow ci
  -> tayama-gate admission --json --baseline <base-sha> --registry-ref <base-sha>
  -> 解析 ci-handoff.json
  -> 上传 workflow 和 gate run 目录
```

调用模板把 PR 的目标提交 `github.event.pull_request.base.sha` 同时传给 `baseline` 和 `registry-ref`。准入只从该不可变提交读取 `gates/registry.yml`；PR 删除 Gate、把测试命令改为空操作或改写其他策略都会在执行脚本前得到 `BLOCKED`。Action 的 `registry-ref` 输入也可用于其他受信任调用方，并会通过两个平台的脚本原样转发；普通 PR 工作流不能把该输入改为 PR head SHA 来获得策略信任，因为 Action 自身和调用模板必须由受保护默认分支提供。

Artifact 名固定为 `tayama-admission-<run_id>-<run_attempt>`，供后续最终审查工作流精确下载。
上传时多个目录的共同父目录会被 Artifact 裁掉，最终审查必须把下载目录设为 `runs`，恢复 Gate 所需的 `runs/<gate-run-id>` 布局。

支持 Linux X64、Linux ARM64 和 Windows X64。macOS 没有受支持的 Gate 隔离执行器，Action 会直接拒绝。私有发布仓可传只读 `github-token`；离线 Runner 可用采用同名 `.sha256` 的 `archive-path`。

## 最终 Agent 门禁检查

复制 [`tayama-review.yml`](../platform/templates/github-actions/tayama-review.yml)。它由 admission 工作流完成后触发，并满足以下条件才运行：

- 上游事件是 `pull_request`，结论成功；
- PR head 位于同一个 GitHub 仓库；
- `tayama-agent-review` Environment 审批通过。

工作流下载精确的 admission Artifact、检出上游 `head_sha`，再执行 `tayama-ci` Action 的 `review` 操作。Action 运行同一个 `tayama-gate review-agent` 入口，外部执行器读取原 `review-request.json`、diff 和源码，把模型结论交给现有 `SubmitReview` 校验，并更新原准入运行。程序继续校验：

- 当前代码指纹与准入时一致；
- `review-submitted.json` 和模型元数据来自真实执行器；
- `expert-reviewer` 的版本与当前 `SKILL.md` 哈希一致；
- finding、源码位置、diff hunk、Harness 产物和最终状态符合 Gate 契约。

配置仓库变量：

| 变量 | 含义 |
|---|---|
| `TAYAMA_HARNESS_REPOSITORY` | 提供 `expert-reviewer` 的 Harness 仓库 |
| `TAYAMA_HARNESS_REF` | 可选，Harness 仓库的固定提交或标签 |
| `TAYAMA_HARNESS_SKILL_PATH` | 仓库内 `expert-reviewer/SKILL.md` 的路径，例如 `.agents/skills/expert-reviewer/SKILL.md` |
| `TAYAMA_HARNESS_QUALITY_SKILL_PATH` | 仓库内 `harness-quality/SKILL.md` 的路径；Release Gate R5 校验版本时使用 |
| `TAYAMA_ARTIFACT_RETENTION_DAYS` | 可选，准入与最终审查 Artifact 保留天数，模板默认 30 |

模板只稀疏检出所需 Skill，先复制到 Runner 临时目录中的 `CURSOR_HOME`，再删除仓库内的临时检出目录，避免 Harness 文件改变待审查提交的代码指纹。`CURSOR_API_KEY` 只传给最终 Agent 执行器；Gate 的业务脚本沙箱仍按原白名单过滤环境变量。模板从 Cursor 官方安装地址安装 CLI，正式组织可把这一步替换成固定版本的内部镜像。

审查完成后，工作流向 PR head SHA 回写固定提交状态：

| 门禁结果 | 提交状态 |
|---|---|
| `PASS`、`SKIPPED` | `success` |
| `BLOCKED`、`PARTIAL`、`NOT_RUN`、`NEEDS_HUMAN` 或执行失败 | `failure` |

分支保护可以把 `tayama/gate` 设为必需检查。`PARTIAL` 不再被视为最终通过。最终审查上传 `tayama-review-<run_id>-<run_attempt>` Artifact，其中包含同一 Gate run 的更新结果、模型响应、runner 日志、Harness 证据和完整性清单。
该 Artifact 只上传一个 Gate 运行目录，因此下载到发布工作流时必须恢复到 `runs/<admission_run_id>` 才能执行准出校验。

Fork PR 不满足 head repository 条件，因此不会获得模型密钥，也不会伪造最终通过状态。它仍可经过维护者审批后在受信任分支复现审查。

## 质量报告和 Release Draft

复制 [`tayama-quality.yml`](../platform/templates/github-actions/tayama-quality.yml)。该工作流只能手动触发，并选择精确审查提交、准入运行、最终审查运行及对应 Artifact。它只拥有 `actions: read` 和 `contents: read` 权限。

工作流把最终审查证据恢复到 Runner 临时目录的 `runs/<admission_run_id>`，并从 `TAYAMA_HARNESS_REPOSITORY`、`TAYAMA_HARNESS_REF` 和 `TAYAMA_HARNESS_QUALITY_SKILL_PATH` 指向的可信 Harness 版本临时检出 `harness-quality`。Skill 放在仓库外 `CURSOR_HOME`，因此不会改变已审查提交的代码指纹。

Cursor Agent 必须实际执行该 Skill，并从真实准入证据生成 `release-draft.json`。调用模型前，工作流先确认下载结果属于指定准入运行且已经为 `PASS`。程序随后校验：

- 文件是严格 JSON，顶层只有 `harness_calls`；
- 只有一个 `harness-quality` 调用；
- Skill 名称和 `sha256` 版本与本次可信检出完全一致；
- 产物不超过 64 KiB，并依次包含非空的 `## 真实检查` 和 `## 人工签字`；
- 缺少模型认证、无效 JSON、字段偏差、版本偏差或内容缺口都会使工作流失败，且不会上传通过验证的 Artifact。

成功后上传由调用方命名的 Release Draft Artifact。发布工作流仍要求保存 `release_draft_run_id` 和 `release_draft_artifact`，并让 Gate 的 R5 再次核对真实 Skill、完整产物和人工签字，因此质量工作流成功本身不构成发布授权。

## 受保护发布

复制 [`tayama-release.yml`](../platform/templates/github-actions/tayama-release.yml)。该工作流只能手动触发，并通过 `tayama-release` Environment 审批。它要求调用者明确选择：

- 完整、小写的 `commit_sha`；
- 已通过最终 Agent 审查的 `admission_run_id`；
- 保存最终 Artifact 的 `evidence_run_id` 和 `evidence_artifact`；
- 保存实际 `harness-quality` 产物的 `release_draft_run_id` 和 `release_draft_artifact`；
- `release_tag`、`release_title`、`signoff_by`；
- `release_draft_path`，即 release-draft Artifact 内的文件名，默认 `release-draft.json`。

发布 Job 检出精确提交、下载 Artifact，再运行：

```text
tayama-gate release
  --admission-run-id <exact run>
  --signoff-by <explicit human>
  --file <release-draft.json>
  --json
```

R1 只检查指定的准入运行，并重新校验其完整性清单和当前代码指纹。R5 必须包含实际 `harness-quality` 调用及双节产物，不能由审批按钮代替。Release Draft 放在独立 Artifact 中并下载到 Runner 临时目录，因此不会作为未跟踪文件改变发布提交的代码指纹。R2 重跑测试，R3 检查未关闭 HIGH，R6 按注册表执行知识同步策略。

只有 `release` 返回 `PASS` 后，模板才调用 `gh release create --target <commit_sha>`。失败时仍上传本次 Release Gate 运行记录，但不会创建 GitHub Release。

这里的业务仓发布与 `tayama-gate publish` 不同。后者发布的是 **Gate Agent 自身的二进制、Skill 与质量回测记录**，不属于业务仓发布工作流。

## 安全边界

- admission 使用 `pull_request`，不持有模型密钥、发布 token 或 `statuses: write`。
- 最终审查使用 `workflow_run`，运行默认分支上的可信 Action 代码，并只处理同仓 PR。
- Cursor 密钥和发布权限都受 GitHub Environment 审批保护；环境应限制可部署分支、标签和审批人。
- `pull_request_target` 不出现在模板中，Untrusted PR 代码不会被放到持有写权限的上下文中运行。
- 发布绑定完整提交 SHA、精确准入运行和显式人工签字；Artifact 数量或审批通过本身不能代替 Gate 规则。
- 下载的归档必须通过 Release 附带的 SHA-256 校验；模型响应、日志和 Harness 产物继续经过脱敏与运行完整性清单校验。
- GitHub Release 仓库、固定 Action 标签、受保护 Environment 和人工审批共同构成授权链。SHA-256 与运行完整性清单用于发现损坏或篡改，不单独证明产物来自某个发布者。
- 准入从固定的基线提交读取 `gates/registry.yml`，校验注册表提交位于基线历史中，并把可信原始字节写入回放和结果证据。候选工作区注册表只有在语义完全一致时才可继续，任何 Gate、命令、超时或策略变化都会在业务脚本运行前阻断。首次接入和后续策略升级由维护者通过受保护基线路径完成，普通 PR 不提供自授权 bootstrap。
- 准出读取并重新校验准入回放中固化的注册表摘要和来源，不采用发布工作区的新策略。旧准入如果缺少 `registry_source`、`registry_commit`、`registry_blob` 或 `registry_sha256`，R1 保持 `NOT_RUN`。

Linux Gate 仍需 Runner 提供并允许运行 `bwrap`。环境不满足时返回 `NOT_RUN`，不会降级为未隔离执行。
