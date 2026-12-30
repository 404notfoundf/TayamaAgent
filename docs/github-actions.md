# GitHub Actions 接入

仓库内的 `.github/actions/tayama-ci` 是 GitHub Actions 适配层，支持四个操作：

| 操作 | 入口 | 作用 |
|---|---|---|
| `admission` | `pull_request` | 校验并安装 Tayama Agent，运行 `tayama-workflow ci`，保存准入证据 |
| `review` | 受保护的 `workflow_run` | 对原准入运行执行真实模型与 Gate Skill，提交最终审查并上传更新后的证据 |
| `quality` | 受保护的手动 `workflow_dispatch` | 在程序隔离副本中执行可信 `harness-quality`，生成绑定提交与审查证据的 Release Draft |
| `release` | 受保护的手动 `workflow_dispatch` | 校验指定准入运行和当前提交，执行最终准出并记录 Release Gate 运行 |

业务发布链路与唯一的模型密钥隔离在四个模板中：
[`tayama-ci.yml`](../platform/templates/github-actions/tayama-ci.yml)、
[`tayama-review.yml`](../platform/templates/github-actions/tayama-review.yml)、
[`tayama-quality.yml`](../platform/templates/github-actions/tayama-quality.yml) 和
[`tayama-release.yml`](../platform/templates/github-actions/tayama-release.yml)。
把 `<owner>/<repository>` 改成发布 Tayama Agent 的仓库。

四个模板统一指向本次通用 Runner 能力对应的 `v0.1.4`（`version: "0.1.4"`）。`v0.1.4` 尚未发布时这些模板不能直接运行；先完成该版本发布与回归校验，再把模板中的 Action ref、`version` 和所需仓库变量同步到实际已发布版本。不要退回 `v0.1.3`，该版本不包含 `operation=quality`、通用 Runner 凭据、`skill-home` 或 Codex 适配器。

公共 Action 的模型输入与供应商无关：`agent-runner` 选择随包 `codex`、`cursor` 适配器或受信可执行文件，`agent-runner-args` 传入 JSON 参数数组，`skill-home` 指向仓库外 `<home>/skills/<name>/SKILL.md` 布局，`runner-api-key` 只映射为 `TAYAMA_RUNNER_API_KEY`，由所选适配器映射到自身需要的认证变量。`cursor-home` 和 `cursor-api-key` 保留为旧调用的兼容别名。调用模板通过仓库变量 `TAYAMA_AGENT_RUNNER` 选择 Runner，未设置时使用 `codex`。

```text
pull_request
  -> 无密钥准入
  -> 上传 admission Artifact
  -> 同仓 PR + 受保护 workflow_run
  -> 受信 Runner 与配置的模型完成最终审查
  -> 回写提交状态 tayama/gate
  -> 上传 review Artifact
  -> 人工触发质量报告
  -> 隔离 Adapter + 受信 Runner 执行 harness-quality
  -> 校验真实遥测并上传绑定证据与 release-draft Artifact

人工触发发布
  -> 受保护 Environment 审批
  -> 下载并核对精确 review Artifact、质量证据与遥测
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

Artifact 名固定为 `tayama-admission-<run_id>-<run_attempt>`，供后续最终审查工作流精确下载。准入结果同时记录 `admission_actions_run_id=github.run_id`，把内部时间戳运行 ID 与产生该 Artifact 的原始 GitHub Actions 运行绑定。
上传时多个目录的共同父目录会被 Artifact 裁掉，最终审查必须把下载目录设为 `runs`，恢复 Gate 所需的 `runs/<gate-run-id>` 布局。

支持 Linux X64、Linux ARM64 和 Windows X64。macOS 没有受支持的 Gate 隔离执行器，Action 会直接拒绝。私有发布仓可传只读 `github-token`；离线 Runner 可用采用同名 `.sha256` 的 `archive-path`。

依赖准备命令在断网隔离副本中运行。需要构建依赖的仓库可通过仓库变量 `TAYAMA_DEPENDENCY_CACHE_DIR` 指定可选依赖缓存目录，模板会把它映射到 Action 的 `dependency-cache-dir` 输入，再由准入进程设置 `TAYAMA_DEPENDENCY_CACHE_DIR`。该值必须是仓库外的绝对清理路径，且不能经过符号链接；目录应由可信预置或独立、受信步骤提前恢复，不能在 `commands.prepare` 的隔离步骤内联网填充。目录按 `npm`、`pip`、`uv`、`maven` 和 `gradle` 子目录组织；Gate 会验证缓存树与边界后暂存副本，Gradle 仅以只读依赖缓存挂载。未配置该变量时保持原有断网行为，缓存缺失不应被当作准备成功。

## 最终 Agent 门禁检查

复制 [`tayama-review.yml`](../platform/templates/github-actions/tayama-review.yml)。它由 admission 工作流完成后触发，并满足以下条件才运行：

- 上游事件是 `pull_request_target`，工作流路径为 `.github/workflows/tayama-ci.yml`，结论成功；
- PR 位于同一个 GitHub 仓库；
- `tayama-agent-review` Environment 审批通过。

工作流先下载精确的 admission Artifact，从其中唯一准入运行的 `scope.head` 解析被审查提交，并校验它与 `workflow_run.pull_requests[0].head.sha` 一致，同时要求结果中的 `admission_actions_run_id` 等于触发审查的 `workflow_run.id`；随后检出该完整 SHA，把 Artifact 中的准入运行恢复到 `runs/<admission_run_id>`，再执行 `tayama-ci` Action 的 `review` 操作。它不使用 GitHub Actions run API 的 `head_sha` 决定业务提交。Action 运行同一个 `tayama-gate review-agent` 入口，外部执行器读取原 `review-request.json`、diff 和源码，把模型结论交给现有 `SubmitReview` 校验，并更新原准入运行。最终结果继续保留同一个原始 Actions run ID。程序继续校验：

- 当前代码指纹与准入时一致；
- `review-submitted.json` 和模型元数据来自真实执行器；
- `expert-reviewer` 的版本与当前 `SKILL.md` 哈希一致；
- finding、源码位置、diff hunk、Harness 产物和最终状态符合 Gate 契约。

配置仓库变量：

| 变量 | 含义 |
|---|---|
| `TAYAMA_HARNESS_REPOSITORY` | 提供可信 Harness Skill 的仓库，格式为 `<owner>/<repository>` |
| `TAYAMA_HARNESS_REF` | Harness 仓库的 40 位提交 SHA |
| `TAYAMA_HARNESS_SKILL_ROOT` | 仓库内 Skill 根目录，例如 `.agents/skills`；工作流从该目录固定检出 `expert-reviewer`、`arch-review`、`security-audit`、`diagnosing-bugs`、`performance-toolkit`、`research` 和 `harness-quality` |
| `TAYAMA_AGENT_RUNNER` | 可选，`codex`、`cursor` 或用户自行准备的可执行命令；模板默认使用 `codex` 适配器 |
| `TAYAMA_CODEX_CLI_VERSION` | 使用随包 Codex 适配器时必填，指定精确的 `@openai/codex` 版本；模板只安装该固定版本并核对 `codex --version` |
| `TAYAMA_AGENT_MODEL` | 固定的模型名；最终审查、隔离质量报告和发布回测会显式传给 Runner，并从受信遥测核验实际使用模型 |
| `TAYAMA_ADVISOR_MODEL` | 可选，独立 Advisor 使用的固定模型名；未设置时沿用主模型。Action 的 `advisor-model` 输入可显式覆盖，非空值必须符合模型名格式 |
| `TAYAMA_ARTIFACT_RETENTION_DAYS` | 可选，准入与最终审查 Artifact 保留天数，模板默认 30 |
| `TAYAMA_DEPENDENCY_CACHE_DIR` | 可选，仓库外绝对清理路径；供准入依赖准备读取受信预置或已恢复缓存，不能由隔离步骤联网填充 |

模板按固定 Harness 提交稀疏检出每个所需 Skill 的完整目录，并校验检出根位于临时仓库路径内、目录链没有符号链接、树内只包含普通文件和目录。校验通过后复制整套 Skill 到 Runner 临时目录中的 `TAYAMA_SKILL_HOME`，并再次校验目标树，随后删除仓库内的临时检出目录，避免 Harness 文件改变待审查提交的代码指纹。模型只能看到平台暂存的受信 Skill，业务仓内的 `.cursor/skills` 和 `.agents/skills` 不会进入模型运行环境。独立 Advisor 继续由平台单独启动隔离 Runner，并在 `TAYAMA_ADVISOR_MODEL` 合法时使用该固定模型。`TAYAMA_RUNNER_API_KEY` 只传给最终 Agent 执行器；Gate 的业务脚本沙箱仍按原白名单过滤环境变量。随包 Codex Runner 只使用该显式凭据在临时 `CODEX_HOME` 登录，随后删除宿主凭据环境变量，不隐式读取 `~/.codex`；选择 `codex` 时模板安装 `TAYAMA_CODEX_CLI_VERSION` 固定的 Codex CLI。选择 `cursor` 时仍按固定版本和 SHA-256 安装 Cursor CLI。自定义 Runner 可接收显式 `TAYAMA_RUNNER_*` 配置，并通过 `TAYAMA_RUNNER_BIN` 或 `CODEX_AGENT_BIN` 指定由隔离器只读挂载的 CLI 可执行文件；Codex 和 Cursor 都是可选适配器。

审查完成后，工作流向 PR head SHA 回写固定提交状态：

| 门禁结果 | 提交状态 |
|---|---|
| `PASS`、`SKIPPED` | `success` |
| `BLOCKED`、`PARTIAL`、`NOT_RUN`、`NEEDS_HUMAN` 或执行失败 | `failure` |

分支保护可以把 `tayama/gate` 设为必需检查。`PARTIAL` 不再被视为最终通过。最终审查上传 `tayama-review-<run_id>-<run_attempt>` Artifact，其中包含同一 Gate run 的更新结果、模型响应、runner 日志、Harness 证据和完整性清单。
该 Artifact 只上传一个 Gate 运行目录，因此下载到发布工作流时必须恢复到 `runs/<admission_run_id>` 才能执行准出校验。

Fork PR 不满足 head repository 条件，因此不会获得模型密钥，也不会伪造最终通过状态。它仍可经过维护者审批后在受信任分支复现审查。

## 质量报告和 Release Draft

复制 [`tayama-quality.yml`](../platform/templates/github-actions/tayama-quality.yml)。该工作流只能手动触发，并选择精确审查提交、内部准入运行 ID、原始准入 Actions run ID、最终审查运行及对应 Artifact。它只拥有 `actions: read` 和 `contents: read` 权限，模型密钥位于受保护 Environment 后。

工作流先确认指定运行来自 `.github/workflows/tayama-review.yml` 且成功完成，再查询目标提交的 `tayama/gate` Commit Status，要求该状态成功且 `target_url` 精确指回指定 review run。这里用目标提交上的状态反向绑定最终审查运行，不依赖 Actions run API 返回的 `head_sha`。工作流同时查询 `admission_actions_run_id` 对应的原始准入工作流运行及 `tayama-admission-<run_id>-<attempt>` Artifact，确认其来自 `tayama-ci.yml` 的 `pull_request_target` 成功运行。随后按 `tayama-review-<run_id>-<attempt>` 校验 Artifact 名称并恢复最终审查证据到 Runner 临时目录的 `runs/<admission_run_id>`，并要求结果中的 `admission_actions_run_id` 与输入一致。

工作流从 `TAYAMA_HARNESS_REPOSITORY`、`TAYAMA_HARNESS_REF` 和 `TAYAMA_HARNESS_SKILL_ROOT` 指向的可信 Harness 版本临时检出完整的 `harness-quality` 目录，校验检出根、文件类型与无符号链接后复制到仓库外独立 `TAYAMA_SKILL_HOME`，随后删除仓库内临时检出目录，因此不会改变已审查提交的代码指纹，也不会从业务仓的 `.cursor/skills` 或 `.agents/skills` 读取 Skill。

`tayama-workflow quality` 使用与最终审查相同的 `evaluation.RunAgentAdapter` 隔离边界，把业务仓复制到独立工作副本，剔除 `.git`、`.cursor`、`.agents`、`.codex` 和 `AGENTS.md`，只注入受信 Skill 与本次准入证据。调用模型前，程序重新打开指定准入运行，确认其完整性、`PASS` 状态、提交、当前 Git HEAD 和代码指纹均与绑定值一致。程序随后校验：

- 模型原始输出是严格 JSON，顶层只有 `harness_calls`；
- 平台补齐 `schema_version`、`commit_sha`、`admission_run_id`、`admission_actions_run_id`、最终审查 run/attempt 和精确 Artifact 名，形成绑定具体提交、原始准入 Actions 运行与证据来源的 Release Draft；
- 只有一个 `harness-quality` 调用；
- Skill 名称和 `sha256` 版本与本次可信检出完全一致；
- 产物不超过 64 KiB，并依次包含非空的 `## 真实检查` 和 `## 人工签字`；
- `evidence_refs` 只能指向恢复后的 `evidence/` 内真实普通文件，禁止绝对路径、反斜杠、路径穿越与符号链接，并且至少包含 `evidence/diff.patch`；
- 模型身份和 Token 用量来自通用 `tayama-runner/v1` 封包或兼容的 Cursor `stream-json` 遥测；输入或输出 Token 必须为正，美元成本在无法可信计价时保持 `known=false`；
- 缺少模型认证、无效 JSON、字段偏差、版本偏差或内容缺口都会使工作流失败，且不会上传通过验证的 Artifact。

成功后上传同一 Artifact 目录中的四个文件：`release-draft.json`、`quality-evidence.json`、`quality-response.json` 和 `runner-telemetry.json`。`quality-evidence.json` 记录精确提交、准入运行、最终审查 run/attempt/Artifact、可信 Skill 哈希、模型与成本、Token 总量、证据引用及标准化响应、Runner 遥测和准入结果的 SHA-256。旧运行仍保留 `cursor-telemetry.json` 与 `cursor_telemetry_sha256` 的兼容读取。发布工作流通过平台证据绑定提交与准入运行，不要求手动质量运行 API 的 `head_sha` 等于目标提交；它仍要求保存 `release_draft_run_id` 和 `release_draft_artifact`，并让 Gate 的 R5 再次核对真实 Skill、完整产物和人工签字，因此质量工作流成功本身不构成发布授权。

## 受保护发布

复制 [`tayama-release.yml`](../platform/templates/github-actions/tayama-release.yml)。该工作流只能手动触发，并通过 `tayama-release` Environment 审批。它要求调用者明确选择：

- 完整、小写的 `commit_sha`；
- 已通过最终 Agent 审查的 `admission_run_id` 与对应的原始准入 `admission_actions_run_id`；
- 保存最终 Artifact 的 `evidence_run_id` 和 `evidence_artifact`；
- 保存实际 `harness-quality` 产物的 `release_draft_run_id` 和 `release_draft_artifact`；
- `release_tag`、`release_title`、`signoff_by`；
- `release_draft_path`，固定为 `release-draft.json`。

发布 Job 检出精确提交、下载 Artifact，再运行：

```text
tayama-gate release
  --admission-run-id <exact run>
  --signoff-by <explicit human>
  --file <release-draft.json>
  --json
```

R1 只检查指定的准入运行，并重新校验其完整性清单和当前代码指纹。R5 必须包含实际 `harness-quality` 调用及双节产物，不能由审批按钮代替。Release Draft 放在独立 Artifact 中并下载到 Runner 临时目录，因此不会作为未跟踪文件改变发布提交的代码指纹。R2 重跑测试，R3 检查未关闭 HIGH，R6 按注册表执行知识同步策略。

发布 Job 先核对原始准入 Actions 运行、目标审查与质量 Draft 的来源工作流、事件、精确运行和 Artifact，再核对最终审查结果中的提交、指纹与 `admission_actions_run_id`、`quality-evidence.json` 中的提交、准入运行和原始 Actions run ID、`release-draft.json` 中的绑定字段，以及 Skill、响应、遥测和最终结果的 SHA-256。证据引用会回到恢复后的审查运行中逐个检查文件类型和边界。`signoff_by` 必须同时出现在 `TAYAMA_RELEASE_SIGNOFF_USERS` 白名单和当前运行对 `tayama-release` Environment 的实际 `approved` 审批记录中；触发者不能再仅凭填写一个名字通过 R4。

完成准入绑定校验的 `release` 结果会同时保留 `admission_run_id` 与 `admission_actions_run_id`，Action 解析 JSON 后还会核对两者与调用参数一致。只有 `release` 返回 `PASS` 后，模板才调用 `gh release create --target <commit_sha>`。失败时仍上传本次 Release Gate 运行记录，但不会创建 GitHub Release。

这里的业务仓发布与 `tayama-gate publish` 不同。后者发布的是 **Gate Agent 自身的二进制、Skill 与质量回测记录**，不属于业务仓发布工作流。

## 安全边界

- admission 使用 `pull_request_target`，工作流定义来自受保护基线，权限只有 `contents: read`，不持有模型密钥、发布 token 或 `statuses: write`；检出的是 PR head，并在隔离副本中检查。
- 最终审查使用 `workflow_run`，运行默认分支上的可信 Action 代码，并要求 PR head 与 base 都属于同一仓库。
- 质量报告在程序隔离副本中使用独立 `TAYAMA_SKILL_HOME` 和可信 `harness-quality` Skill；候选业务仓无法提供或覆盖模型要执行的 Skill。
- Runner 密钥和发布权限都受 GitHub Environment 审批保护；环境应限制可部署分支、标签和审批人。平台自身不依赖 Cursor，`codex`、`cursor` 和自定义可执行文件都是可选 Runner。
- `pull_request_target` 只出现在 admission 模板中，且该工作流没有写权限或模型密钥；最终审查与发布仍在受保护 Environment 中运行，业务仓代码先进入隔离副本。
- 发布绑定完整提交 SHA、内部准入运行、产生准入 Artifact 的原始 GitHub Actions 运行和显式人工签字；Artifact 数量或审批通过本身不能代替 Gate 规则。
- 下载的归档必须通过 Release 附带的 SHA-256 校验；模型响应、日志和 Harness 产物继续经过脱敏与运行完整性清单校验。
- GitHub Release 仓库、固定 Action 标签、受保护 Environment 和人工审批共同构成授权链。SHA-256 与运行完整性清单用于发现损坏或篡改，不单独证明产物来自某个发布者。
- 准入从固定的基线提交读取 `gates/registry.yml`，校验注册表提交位于基线历史中，并把可信原始字节写入回放和结果证据。候选工作区注册表只有在语义完全一致时才可继续，任何 Gate、命令、超时或策略变化都会在业务脚本运行前阻断。首次接入和后续策略升级由维护者通过受保护基线路径完成，普通 PR 不提供自授权 bootstrap。
- 准出读取并重新校验准入回放中固化的注册表摘要和来源，不采用发布工作区的新策略。旧准入如果缺少 `registry_source`、`registry_commit`、`registry_blob` 或 `registry_sha256`，R1 保持 `NOT_RUN`。

Linux Gate 仍需 Runner 提供并允许运行 `bwrap`。环境不满足时返回 `NOT_RUN`，不会降级为未隔离执行。
