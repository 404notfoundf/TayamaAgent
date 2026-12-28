"use strict";

const fs = require("fs");
const path = require("path");

function safeChild(root, relative, label) {
    if (typeof relative !== "string" || relative.trim() === "" || path.isAbsolute(relative)) {
        throw new Error(`${label} 必须是业务仓内的相对路径`);
    }
    const target = path.resolve(root, relative);
    const inside = path.relative(root, target);
    if (inside === "" || inside === ".." || inside.startsWith(`..${path.sep}`) || path.isAbsolute(inside)) {
        throw new Error(`${label} 越出业务仓`);
    }
    return target;
}

function safeComponent(value, label) {
    if (typeof value !== "string" || !/^[A-Za-z0-9][A-Za-z0-9._-]*$/.test(value)) {
        throw new Error(`${label} 格式无效`);
    }
    return value;
}

function artifactName(explicit, context) {
    const fallback = `tayama-ci-${context.runId}-${context.runAttempt}-${context.job}`;
    const value = (explicit || fallback).replace(/[^A-Za-z0-9._-]+/g, "-").replace(/^-+|-+$/g, "");
    if (!value || value.length > 128) {
        throw new Error("artifact-name 必须为 1 至 128 个安全字符");
    }
    return value;
}

module.exports = async function parseHandoff({ core, context }) {
    const isWindows = process.env.RUNNER_OS === "Windows";
    const outputPath = isWindows ? process.env.TAYAMA_OUTPUT_WINDOWS : process.env.TAYAMA_OUTPUT_LINUX;
    const outcome = isWindows ? process.env.TAYAMA_OUTCOME_WINDOWS : process.env.TAYAMA_OUTCOME_LINUX;
    if (!outputPath || !fs.existsSync(outputPath)) {
        if (outcome === "success" || outcome === "failure") {
            core.setFailed("Tayama CI 没有写出机器可读结果");
        }
        return;
    }
    const raw = fs.readFileSync(outputPath, "utf8");
    if (raw.trim() === "") {
        if (outcome !== "success") {
            core.warning("Tayama CI 未返回交接 JSON，详见本步骤日志");
            return;
        }
        core.setFailed("Tayama CI 成功退出但没有返回交接 JSON");
        return;
    }

    let handoff;
    try {
        handoff = JSON.parse(raw);
    } catch (error) {
        core.setFailed(`Tayama CI 交接 JSON 无效：${error.message}`);
        return;
    }

    try {
        const workspace = process.env.GITHUB_WORKSPACE;
        if (!workspace) {
            throw new Error("缺少 GITHUB_WORKSPACE");
        }
        const repoRoot = path.resolve(workspace, process.env.TAYAMA_REPO_ROOT || ".");
        const workflowID = safeComponent(handoff.workflow && handoff.workflow.workflow_id, "workflow_id");
        const gateRunID = safeComponent(handoff.gate_run_id, "gate_run_id");
        const handoffPath = safeChild(repoRoot, handoff.handoff, "handoff");
        const gateResultPath = safeChild(repoRoot, handoff.gate_result, "gate_result");
        const workflowDir = path.resolve(repoRoot, "runs", "workflows", workflowID);
        const gateRunDir = path.resolve(repoRoot, "runs", gateRunID);
        if (handoffPath !== path.join(workflowDir, "ci-handoff.json")) {
            throw new Error("handoff 路径与 workflow_id 不一致");
        }
        if (gateResultPath !== path.join(gateRunDir, "result.json")) {
            throw new Error("gate_result 路径与 gate_run_id 不一致");
        }
        if (!fs.existsSync(handoffPath) || !fs.existsSync(gateResultPath)) {
            throw new Error("交接文件或门禁结果不存在");
        }

        const retention = Number.parseInt(process.env.TAYAMA_RETENTION_DAYS || "7", 10);
        if (!Number.isInteger(retention) || retention < 1 || retention > 90) {
            throw new Error("retention-days 必须是 1 至 90 的整数");
        }
        const name = artifactName(process.env.TAYAMA_ARTIFACT_NAME, context);
        core.setOutput("workflow_id", workflowID);
        core.setOutput("gate_run_id", gateRunID);
        core.setOutput("gate_status", String(handoff.gate_status || ""));
        core.setOutput("ready_for_agent", String(Boolean(handoff.ready_for_agent)));
        core.setOutput("handoff_path", handoffPath);
        core.setOutput("gate_result_path", gateResultPath);
        core.setOutput("workflow_dir", workflowDir);
        core.setOutput("gate_run_dir", gateRunDir);
        core.setOutput("artifact_name", name);
        core.setOutput("artifact_ready", "true");
        core.setOutput("retention_days", String(retention));
    } catch (error) {
        core.setFailed(`Tayama CI 交接不可用：${error.message}`);
    }
};
