"use strict";

const fs = require("fs");
const os = require("os");
const path = require("path");
const { spawnSync } = require("child_process");

const maxOutputBytes = 16 * 1024 * 1024;
const runIDPattern = /^\d{8}-\d{6}-gate-\d{2}$/;

function required(name) {
    const value = process.env[name] || "";
    if (value.trim() === "") {
        throw new Error(`缺少 ${name}`);
    }
    return value;
}

function regularFile(filePath, label) {
    const absolute = path.resolve(filePath);
    const info = fs.lstatSync(absolute);
    if (info.isSymbolicLink() || !info.isFile()) {
        throw new Error(`${label} 必须是普通文件：${absolute}`);
    }
    return absolute;
}

function regularDirectory(directory, label) {
    const absolute = path.resolve(directory);
    const info = fs.lstatSync(absolute);
    if (info.isSymbolicLink() || !info.isDirectory()) {
        throw new Error(`${label} 必须是普通目录：${absolute}`);
    }
    return absolute;
}

function within(root, target, label) {
    const relative = path.relative(path.resolve(root), path.resolve(target));
    if (relative === "" || relative === ".." || relative.startsWith(`..${path.sep}`) || path.isAbsolute(relative)) {
        throw new Error(`${label} 越出允许目录`);
    }
    return path.resolve(target);
}

function safeArtifactName(explicit, operation) {
    const fallback = `tayama-${operation}-${process.env.GITHUB_RUN_ID || "local"}-${process.env.GITHUB_RUN_ATTEMPT || "1"}`;
    const value = (explicit || fallback).replace(/[^A-Za-z0-9._-]+/g, "-").replace(/^-+|-+$/g, "");
    if (!value || value.length > 128) {
        throw new Error("artifact-name 必须为 1 至 128 个安全字符");
    }
    return value;
}

function parseRunnerArgs(raw) {
    if (!raw || raw.trim() === "") {
        return [];
    }
    let values;
    try {
        values = JSON.parse(raw);
    } catch (error) {
        throw new Error(`agent-runner-args 不是有效 JSON：${error.message}`);
    }
    if (!Array.isArray(values) || values.length > 64 ||
        values.some((value) => typeof value !== "string" || value.length > 32768)) {
        throw new Error("agent-runner-args 必须是最多 64 项的字符串数组");
    }
    return values;
}

function findAdmissionRun(repoRoot) {
    const runsDir = path.join(repoRoot, "runs");
    let entries;
    try {
        entries = fs.readdirSync(runsDir, { withFileTypes: true });
    } catch (error) {
        throw new Error(`无法读取门禁证据目录：${error.message}`);
    }
    const found = [];
    for (const entry of entries) {
        if (!entry.isDirectory() || entry.isSymbolicLink() || !runIDPattern.test(entry.name)) {
            continue;
        }
        const runDir = path.join(runsDir, entry.name);
        const inputPath = path.join(runDir, "input.json");
        let info;
        try {
            info = fs.lstatSync(inputPath);
        } catch {
            continue;
        }
        if (info.isSymbolicLink() || !info.isFile()) {
            continue;
        }
        let input;
        try {
            input = JSON.parse(fs.readFileSync(inputPath, "utf8"));
        } catch {
            continue;
        }
        if (input && input.mode === "admission" && input.run_id === entry.name) {
            found.push(entry.name);
        }
    }
    if (found.length === 1) {
        return found[0];
    }
    if (found.length === 0) {
        throw new Error("证据中找不到准入运行");
    }
    throw new Error("证据中包含多个准入运行，请显式传入 gate-run-id");
}

function readAdmissionResult(repoRoot, runID) {
    const resultPath = regularFile(
        path.join(repoRoot, "runs", runID, "result.json"),
        "准入结果",
    );
    let result;
    try {
        result = JSON.parse(fs.readFileSync(resultPath, "utf8"));
    } catch (error) {
        throw new Error(`准入结果 JSON 无效：${error.message}`);
    }
    if (!result || result.run_id !== runID || result.mode !== "admission") {
        throw new Error("准入结果与 gate-run-id 不一致");
    }
    return result;
}

function resolveReleaseDraftPath(repoRoot, draft, rootInput) {
    const draftRoot = (rootInput || "").trim() ? path.resolve(rootInput) : "";
    if (draftRoot) {
        const info = fs.lstatSync(draftRoot);
        if (info.isSymbolicLink() || !info.isDirectory()) {
            throw new Error(`release-draft-root 必须是普通目录：${draftRoot}`);
        }
    }
    const requested = path.isAbsolute(draft)
        ? draft
        : path.resolve(draftRoot || repoRoot, draft);
    let draftPath = requested;
    if (draftRoot) {
        draftPath = within(draftRoot, draftPath, "release-draft");
    } else if (!path.isAbsolute(draft)) {
        draftPath = within(repoRoot, draftPath, "release-draft");
    }
    return regularFile(draftPath, "release-draft");
}

function resolveRunner(repoRoot, binDir, runnerInput, rawArgs) {
    const args = parseRunnerArgs(rawArgs);
    const requested = (runnerInput || "cursor").trim();
    if (requested !== "cursor") {
        return { runner: requested, args };
    }
    if (process.platform === "win32") {
        const script = regularFile(path.join(binDir, "runner-cursor.ps1"), "Cursor 执行器");
        return { runner: "powershell", args: ["-NoProfile", "-File", script, ...args] };
    }
    const script = regularFile(path.join(binDir, "runner-cursor.sh"), "Cursor 执行器");
    return { runner: script, args };
}

function prepareCursorHome(repoRoot, explicitHome, harnessSkillFile) {
    if (!harnessSkillFile) {
        return explicitHome ? regularDirectory(explicitHome, "Cursor Home") : "";
    }
    const source = regularFile(path.resolve(repoRoot, harnessSkillFile), "Harness Skill");
    within(repoRoot, source, "Harness Skill");
    const tempBase = process.env.RUNNER_TEMP || os.tmpdir();
    const root = fs.mkdtempSync(path.join(tempBase, "tayama-cursor-home-"));
    const target = path.join(root, "skills", "expert-reviewer", "SKILL.md");
    fs.mkdirSync(path.dirname(target), { recursive: true });
    fs.copyFileSync(source, target, fs.constants.COPYFILE_EXCL);
    return root;
}

function writeOutputFile(name, value) {
    const directory = process.env.RUNNER_TEMP || os.tmpdir();
    const filePath = path.join(directory, name);
    const encoding = new TextEncoder();
    const bytes = encoding.encode(value);
    if (bytes.length > maxOutputBytes) {
        throw new Error("门禁输出超过 16 MiB 上限");
    }
    fs.writeFileSync(filePath, bytes);
    return filePath;
}

function appendOutputs(values) {
    const outputPath = required("GITHUB_OUTPUT");
    let body = "";
    for (const [name, value] of Object.entries(values)) {
        const text = String(value ?? "").replace(/[\r\n]+/g, " ");
        body += `${name}=${text}\n`;
    }
    fs.appendFileSync(outputPath, body, "utf8");
}

function exitStatus(exitCode) {
    switch (exitCode) {
    case 0:
        return "PASS";
    case 1:
        return "BLOCKED";
    case 3:
        return "PARTIAL";
    case 4:
        return "NEEDS_HUMAN";
    default:
        return "NOT_RUN";
    }
}

function main() {
    const operation = required("TAYAMA_OPERATION");
    if (operation !== "review" && operation !== "release") {
        throw new Error("operation 必须是 review 或 release");
    }
    const actionPath = required("TAYAMA_ACTION_PATH");
    const repoRoot = path.resolve(required("GITHUB_WORKSPACE"), required("TAYAMA_REPO_ROOT"));
    const gate = regularFile(
        path.join(required("TAYAMA_BIN_DIR"), process.platform === "win32" ? "tayama-gate.exe" : "tayama-gate"),
        "Tayama Gate 二进制",
    );
    const artifactName = safeArtifactName(process.env.TAYAMA_ARTIFACT_NAME, operation);
    const args = [];
    let runID = (process.env.TAYAMA_GATE_RUN_ID || "").trim();
    let temporaryCursorHome = "";

    if (operation === "review") {
        if (!runID) {
            runID = findAdmissionRun(repoRoot);
        }
        if (!runIDPattern.test(runID)) {
            throw new Error("gate-run-id 格式无效");
        }
        const current = readAdmissionResult(repoRoot, runID);
        if (current.status === "PASS" || current.status === "SKIPPED") {
            appendOutputs({
                gate_run_id: runID,
                gate_status: current.status,
                ready_for_agent: "false",
                run_dir: path.join(repoRoot, "runs", runID),
                result_path: path.join(repoRoot, "runs", runID, "result.json"),
                artifact_name: artifactName,
                artifact_ready: "false",
                review_outcome: current.status,
            });
            return;
        }
        if (current.status !== "PARTIAL" || current.human_action !== "submit_review") {
            throw new Error(`准入运行 ${runID} 当前为 ${current.status || "未知"}，没有等待最终 Agent 审查`);
        }
        const selected = resolveRunner(
            repoRoot,
            process.env.TAYAMA_BIN_DIR,
            process.env.TAYAMA_AGENT_RUNNER,
            process.env.TAYAMA_AGENT_RUNNER_ARGS,
        );
        const skillFile = regularFile(
            process.env.TAYAMA_AGENT_SKILL_FILE ||
                path.join(process.env.TAYAMA_BIN_DIR, "skills", "gate-agent", "SKILL.md"),
            "门禁 Skill",
        );
        const cursorHome = prepareCursorHome(
            repoRoot,
            process.env.TAYAMA_CURSOR_HOME || "",
            process.env.TAYAMA_HARNESS_SKILL_FILE || "",
        );
        if (process.env.TAYAMA_HARNESS_SKILL_FILE) {
            temporaryCursorHome = cursorHome;
        }
        args.push(
            "review-agent",
            "--repo-root", repoRoot,
            "--run-id", runID,
            "--runner", selected.runner,
            "--skill-file", skillFile,
            "--timeout", process.env.TAYAMA_AGENT_TIMEOUT_SECONDS || "300",
            "--json",
        );
        for (const value of selected.args) {
            args.push("--runner-arg", value);
        }
        if (cursorHome) {
            process.env.CURSOR_HOME = cursorHome;
        }
    } else {
        const cursorHome = (process.env.TAYAMA_CURSOR_HOME || "").trim();
        if (cursorHome) {
            process.env.CURSOR_HOME = regularDirectory(cursorHome, "Cursor Home");
        }
        args.push(
            "release",
            "--repo-root", repoRoot,
            "--json",
        );
        if (runID) {
            if (!runIDPattern.test(runID)) {
                throw new Error("gate-run-id 格式无效");
            }
            args.push("--admission-run-id", runID);
        }
        const signer = (process.env.TAYAMA_SIGNOFF_BY || "").trim();
        if (signer) {
            args.push("--signoff-by", signer);
        }
        const draft = (process.env.TAYAMA_RELEASE_DRAFT_PATH || "").trim();
        if (draft) {
            args.push("--file", resolveReleaseDraftPath(
                repoRoot,
                draft,
                process.env.TAYAMA_RELEASE_DRAFT_ROOT || "",
            ));
        }
    }

    const execution = spawnSync(gate, args, {
        cwd: repoRoot,
        env: process.env,
        encoding: "utf8",
        maxBuffer: maxOutputBytes,
    });
    const stdout = execution.stdout || "";
    const stderr = execution.stderr || execution.error?.message || "";
    const exitCode = execution.error ? 2 : (execution.status ?? 2);
    const stdoutPath = writeOutputFile(`${operation}-output.json`, stdout);
    const stderrPath = writeOutputFile(`${operation}-stderr.log`, stderr);
    if (stdout) {
        process.stdout.write(stdout);
    }
    if (stderr) {
        process.stderr.write(stderr.endsWith("\n") ? stderr : `${stderr}\n`);
    }

    let result = null;
    if (stdout.trim() !== "") {
        try {
            result = JSON.parse(stdout);
        } catch (error) {
            throw new Error(`门禁 JSON 无效：${error.message}`);
        }
    }
    let status = result && typeof result.status === "string" ? result.status : exitStatus(exitCode);
    let actualRunID = result && typeof result.run_id === "string" ? result.run_id : runID;
    let runDir = "";
    if (result && typeof result.run_path === "string") {
        runDir = path.resolve(result.run_path);
        if (path.dirname(runDir) !== path.join(repoRoot, "runs")) {
            throw new Error("门禁结果中的 run_path 不在业务仓 runs 目录内");
        }
    } else if (operation === "review" && actualRunID && runIDPattern.test(actualRunID)) {
        runDir = path.join(repoRoot, "runs", actualRunID);
    }
    if (result && operation === "review" && (result.run_id !== runID || result.mode !== "admission")) {
        throw new Error("最终审查结果与准入运行身份不一致");
    }

    appendOutputs({
        gate_run_id: actualRunID || "",
        gate_status: status,
        ready_for_agent: operation === "review" && status === "PARTIAL" ? "true" : "false",
        stdout_path: stdoutPath,
        stderr_path: stderrPath,
        exit_code: exitCode,
        run_dir: runDir,
        result_path: runDir ? path.join(runDir, "result.json") : "",
        artifact_name: artifactName,
        artifact_ready: runDir ? "true" : "false",
        review_outcome: operation === "review" ? status : "",
    });
    process.exitCode = exitCode;
    if (temporaryCursorHome) {
        process.on("exit", () => {
            try {
                fs.rmSync(temporaryCursorHome, { recursive: true, force: true });
            } catch {
                // The downloaded Skill is outside the repository; cleanup is best effort.
            }
        });
    }
}

module.exports = {
    findAdmissionRun,
    parseRunnerArgs,
    readAdmissionResult,
    resolveReleaseDraftPath,
    safeArtifactName,
    within,
};

if (require.main === module) {
    try {
        main();
    } catch (error) {
        console.error(`Tayama Actions: ${error.message}`);
        try {
            appendOutputs({
                gate_status: "NOT_RUN",
                ready_for_agent: "false",
                artifact_ready: "false",
                review_outcome: "NOT_RUN",
            });
        } catch {
            // GitHub output may be unavailable before the action starts.
        }
        process.exitCode = 2;
    }
}
