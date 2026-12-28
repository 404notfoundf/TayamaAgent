# 研发 Agent 入口

- 新任务先执行 `tayama-workflow start --task "<任务>"`，后续每一步通过 `status` 或 `resume` 获取下一步；运行诊断或门禁时设置返回的 `TAYAMA_WORKFLOW_ID`，Agent 完成或更新结果后会自动关联 run，只有自动关联失败时才执行 `attach` 补关联。
- 诊断失败：说“诊断这次失败”，使用已安装的 Cursor Skill `diagnose-agent`，命令行入口为 `tayama-diagnose`
- 准入 / 准出：说“跑门禁”或“能不能放行”，使用已安装的 Cursor Skill `gate-agent`，命令行入口为 `tayama-gate`
- 诊断和门禁必须实际使用运行结果要求的 Harness Skill，并随结论提交 `harness_calls`；不能只写 Skill 名称冒充调用。
- 门禁未通过时，先修复再复跑。
- 分支落后且结果为 `sync_branch` 时，先向用户说明；只有用户明确确认后才可运行 `tayama-gate sync-branch --strategy merge|rebase`。
- 诊断给出的 patch 必须等人确认后才能应用。
- 运行记录在 `runs/`，应加入 `.gitignore`。
