# OfferForge 真实仓试跑

日期：2026-12-24  
业务仓：`D:/go/working/my/ai/TayamaOffer/OfferForge`  
基线提交：`0b4a0b6`

为了避免改变原业务仓，试跑使用本机临时克隆。克隆完成后安装该仓声明的锁定依赖，并增加只用于验证的 `gates/registry.yml`。原始 OfferForge 工作区没有改动。

## 诊断

### 依赖未安装

- 现象：干净克隆执行 `npm test` 找不到 `vitest`。
- 采集：复现命令失败，保存真实 `npm test` 输出。
- 复核：确认缺少 `package.json` 声明的 devDependencies。
- 结果：`PASS`，建议执行 `npm ci` 后复验。
- 固化 Case：`offerforge-vitest-missing`。

### 复习排期回归

- 现象：把 `ratio >= 1` 改成 `ratio > 1` 后，满分复习不再提升档位。
- 采集：`npm test` 的 36 个测试中有 1 个失败，输出给出 `level=0` 与期望的 `level=2`。
- 复核：结合测试输出和真实 diff，确认满分边界条件不可达。
- 结果：`PASS`，建议恢复 `ratio >= 1` 后复验。
- 固化 Case：`offerforge-srs-regression`。

## 门禁

### 干净准入

- 增量：README 文档补充。
- Gate：`scope PASS`、`lint SKIPPED`、`unit-test SKIPPED`、`review PASS`。
- 结果：`PASS`。
- 固化 Case：`offerforge-clean-code` 使用真实 Python 同步代码和无外部依赖的 unittest。

### HIGH 阻断

- 增量：修改 `src/core/srs.ts` 的满分边界条件。
- 结果：真实单测失败，模型审查给出 HIGH，最终 `BLOCKED`。
- HIGH 同时包含“满分复习无法推进档位”和对应单测失败。
- 固化 Case：`offerforge-status-boundary` 使用 OfferForge 的真实 `git_sync.py`、`server.py` 和 `test_git_sync.py` 验证 Python 合并逻辑边界错误。

### 准出

- 未签字：`NEEDS_HUMAN`，R1、R2、R3 通过，R4 等待人工签字。
- 明确签字后：`PASS`，R1 至 R4 全部通过。

## 自动化

两个模块的 Case 均纳入 `backtest` 和现有 Go 自动测试。当前各有四个 Case，其中两个直接来自本次 OfferForge 真实失败或真实增量。
