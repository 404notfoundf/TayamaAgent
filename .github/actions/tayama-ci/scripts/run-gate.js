"use strict";

const fs = require("fs");
const os = require("os");
const path = require("path");
const { spawnSync } = require("child_process");

const maxOutputBytes = 16 * 1024 * 1024;
const maxQualityBindingBytes = 64 * 1024;
const runIDPattern = /^\d{8}-\d{6}-gate-\d{2}$/;
const agentModelPattern = /^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$/;
const actionsRunIDPattern = /^[1-9][0-9]{0,19}$/;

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

function pathInside(root, target) {
    const relative = path.relative(root, target);
    return relative === "" || (
        relative !== ".." &&
        !relative.startsWith(`..${path.sep}`) &&
        !path.isAbsolute(relative)
    );
}

function boundedSeconds(raw, fallback, label) {
    const value = (raw || "").trim() || fallback;
    if (!/^[1-9][0-9]*$/.test(value)) {
        throw new Error(`${label} 必须是正整数秒`);
    }
    const seconds = Number(value);
    if (!Number.isSafeInteger(seconds) || seconds < 1 || seconds > 3600) {
        throw new Error(`${label} 必须在 1 到 3600 秒之间`);
    }
    return String(seconds);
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

function trustedAgentModel(raw) {
    const model = (raw || "").trim();
    if (!agentModelPattern.test(model)) {
        throw new Error("TAYAMA_AGENT_MODEL 必须配置为固定的模型名");
    }
    return model;
}

function trustedAdvisorModel(raw) {
    const model = (raw || "").trim();
    if (model !== "" && !agentModelPattern.test(model)) {
        throw new Error("TAYAMA_ADVISOR_MODEL 必须配置为固定的模型名");
    }
    return model;
}

function trustedAdmissionActionsRunID(raw) {
    const value = (raw || "").trim();
    if (!actionsRunIDPattern.test(value)) {
        throw new Error("admission-actions-run-id 必须是原始准入 Actions 运行的正整数 ID");
    }
    return value;
}

function verifyAdmissionActionsRunBinding(result, expected) {
    if (!result || result.admission_actions_run_id !== expected) {
        throw new Error("准入结果没有绑定触发审查的原始 Actions admission run ID");
    }
    return result;
}

function verifyReleaseActionsRunBinding(result, expectedRunID, expectedActionsRunID) {
    if (!result ||
        result.mode !== "release" ||
        result.admission_run_id !== expectedRunID ||
        result.admission_actions_run_id !== expectedActionsRunID) {
        throw new Error("准出结果没有绑定原始准入运行与 Actions admission run ID");
    }
    return result;
}

function readQualityBinding(bindingFile, expectedActionsRunID) {
    const bindingPath = regularFile(bindingFile, "质量报告绑定文件");
    const info = fs.lstatSync(bindingPath);
    if (info.size === 0 || info.size > maxQualityBindingBytes) {
        throw new Error("质量报告绑定文件大小超出允许范围");
    }
    let binding;
    try {
        binding = JSON.parse(fs.readFileSync(bindingPath, "utf8"));
    } catch (error) {
        throw new Error(`质量报告绑定文件不是有效 JSON：${error.message}`);
    }
    if (!binding || Array.isArray(binding) || typeof binding !== "object" ||
        binding.admission_actions_run_id !== expectedActionsRunID) {
        throw new Error("质量报告绑定文件与原始准入 Actions run ID 不一致");
    }
    return binding;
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
    const requested = (runnerInput || "").trim();
    if (!requested) {
        throw new Error("agent-runner 必须显式配置为 codex、cursor 或可信可执行文件");
    }
    if (requested === "codex" || requested === "cursor") {
        const extension = process.platform === "win32" ? ".ps1" : ".sh";
        const label = requested === "codex" ? "Codex 执行器" : "Cursor 执行器";
        const script = regularFile(
            path.join(binDir, `runner-${requested}${extension}`),
            label,
        );
        return { runner: script, args };
    }
    if (path.isAbsolute(requested)) {
        return { runner: trustedRunnerExecutable(repoRoot, requested), args };
    }
    if (requested.includes("/") || requested.includes("\\") || path.dirname(requested) !== ".") {
        throw new Error("agent-runner 文件路径必须是待审查仓库外的绝对路径");
    }
    return { runner: trustedRunnerFromPath(repoRoot, requested), args };
}

function trustedRunnerExecutable(repoRoot, candidate) {
    const requested = path.resolve(candidate);
    if (candidate.split(/[\\/]/).some((segment) => segment === "." || segment === "..")) {
        throw new Error("agent-runner 必须使用不含 . 或 .. 的规范绝对路径");
    }
    let info;
    try {
        info = fs.statSync(requested);
    } catch (error) {
        throw new Error(`无法读取 Agent Runner：${error.message}`);
    }
    if (!info.isFile()) {
        throw new Error(`Agent Runner 必须是普通可执行文件：${requested}`);
    }
    try {
        fs.accessSync(requested, fs.constants.X_OK);
    } catch {
        throw new Error(`Agent Runner 不可执行：${requested}`);
    }
    const repo = fs.realpathSync.native(repoRoot);
    const executable = fs.realpathSync.native(requested);
    if (pathInside(repo, requested) || pathInside(repo, executable)) {
        throw new Error("Agent Runner 不能位于待审查仓库内，也不能解析到该仓库");
    }
    const sharedParent = path.dirname(repo);
    if (pathInside(sharedParent, requested) || pathInside(sharedParent, executable)) {
        throw new Error("Agent Runner 不能位于待审查仓库的父目录共享路径");
    }
    return executable;
}

function trustedRunnerFromPath(repoRoot, command) {
    const extensions = process.platform === "win32"
        ? (process.env.PATHEXT || ".COM;.EXE;.BAT;.CMD").split(";")
            .map((value) => value.trim().toLowerCase())
            .filter(Boolean)
        : [""];
    const names = [command];
    for (const extension of extensions) {
        if (extension && !command.toLowerCase().endsWith(extension)) {
            names.push(`${command}${extension}`);
        }
    }
    for (const directory of (process.env.PATH || "").split(path.delimiter)) {
        if (!directory || !path.isAbsolute(directory)) {
            continue;
        }
        for (const name of names) {
            const candidate = path.join(directory, name);
            try {
                return trustedRunnerExecutable(repoRoot, candidate);
            } catch {
                // Continue searching PATH for an executable outside the repository.
            }
        }
    }
    throw new Error(`PATH 中找不到待审查仓库外的 Agent Runner：${command}`);
}

function resolveQualityOutputFile(outputDir, filePath, expectedName) {
    if (typeof filePath !== "string" || filePath.trim() === "") {
        throw new Error(`quality ${expectedName} 输出路径缺失`);
    }
    const expected = within(outputDir, filePath, `quality ${expectedName}`);
    if (path.basename(expected) !== expectedName ||
        expected !== path.join(path.resolve(outputDir), expectedName)) {
        throw new Error(`quality ${expectedName} 输出路径不在允许目录`);
    }
    return regularFile(expected, `quality ${expectedName}`);
}

function resolveQualityTelemetryPath(outputDir, result) {
    if (result && typeof result.runner_telemetry_path === "string" &&
        result.runner_telemetry_path.trim() !== "") {
        return resolveQualityOutputFile(
            outputDir,
            result.runner_telemetry_path,
            "runner-telemetry.json",
        );
    }
    return resolveQualityOutputFile(
        outputDir,
        result && result.cursor_telemetry_path,
        "cursor-telemetry.json",
    );
}

function trustedSkillHome(repoRoot, explicitHome) {
    if (!explicitHome) {
        return "";
    }
    const selected = regularDirectory(explicitHome, "Skill Home");
    const home = fs.realpathSync.native(selected);
    const repo = fs.realpathSync.native(repoRoot);
    const containsRepo = path.relative(home, repo);
    if (containsRepo === "" || (
        containsRepo !== ".." &&
        !containsRepo.startsWith(`..${path.sep}`) &&
        !path.isAbsolute(containsRepo)
    )) {
        throw new Error("Skill Home 不能是待审查仓库的父目录或系统共享目录");
    }
    const insideRepo = path.relative(repo, home);
    if (insideRepo === "" || (
        insideRepo !== ".." &&
        !insideRepo.startsWith(`..${path.sep}`) &&
        !path.isAbsolute(insideRepo)
    )) {
        throw new Error("Skill Home 必须位于待审查仓库之外");
    }
    let userHome = path.resolve(os.homedir());
    try {
        userHome = fs.realpathSync.native(userHome);
    } catch {
        // Keep the resolved path when the runner account has no home directory.
    }
    if (home === path.parse(home).root ||
        home.toLowerCase() === userHome.toLowerCase()) {
        throw new Error("Skill Home 必须是独立的受信目录");
    }
    return home;
}

// Keep the old export for callers that verified the former Cursor-only home input.
function trustedCursorHome(repoRoot, explicitHome) {
    return trustedSkillHome(repoRoot, explicitHome);
}

function configureRunnerEnvironment(runner, skillHome) {
    if (skillHome) {
        process.env.TAYAMA_SKILL_HOME = skillHome;
    }
    if (runner === "cursor") {
        if (skillHome) {
            process.env.CURSOR_HOME = skillHome;
        }
        return;
    }
    delete process.env.CURSOR_HOME;
    delete process.env.CURSOR_API_KEY;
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
    if (operation !== "review" && operation !== "quality" && operation !== "release") {
        throw new Error("operation 必须是 review、quality 或 release");
    }
    const advisorModel = trustedAdvisorModel(process.env.TAYAMA_ADVISOR_MODEL || "");
    if (advisorModel === "") {
        delete process.env.TAYAMA_ADVISOR_MODEL;
    } else {
        process.env.TAYAMA_ADVISOR_MODEL = advisorModel;
    }
    const admissionActionsRunID = trustedAdmissionActionsRunID(
        required("TAYAMA_ADMISSION_ACTIONS_RUN_ID"),
    );
    process.env.TAYAMA_ADMISSION_ACTIONS_RUN_ID = admissionActionsRunID;
    const actionPath = required("TAYAMA_ACTION_PATH");
    const repoRoot = path.resolve(required("GITHUB_WORKSPACE"), required("TAYAMA_REPO_ROOT"));
    const binDir = required("TAYAMA_BIN_DIR");
    const executableName = operation === "quality"
        ? (process.platform === "win32" ? "tayama-workflow.exe" : "tayama-workflow")
        : (process.platform === "win32" ? "tayama-gate.exe" : "tayama-gate");
    const executable = regularFile(
        path.join(binDir, executableName),
        operation === "quality" ? "Tayama Workflow 二进制" : "Tayama Gate 二进制",
    );
    const artifactName = safeArtifactName(process.env.TAYAMA_ARTIFACT_NAME, operation);
    const args = [];
    let runID = (process.env.TAYAMA_GATE_RUN_ID || "").trim();
    let qualityOutputDir = "";
    let qualityRunDir = "";
    if (operation === "review") {
        if (!runID) {
            runID = findAdmissionRun(repoRoot);
        }
        if (!runIDPattern.test(runID)) {
            throw new Error("gate-run-id 格式无效");
        }
        const current = readAdmissionResult(repoRoot, runID);
        verifyAdmissionActionsRunBinding(current, admissionActionsRunID);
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
            repoRoot, binDir,
            process.env.TAYAMA_AGENT_RUNNER,
            process.env.TAYAMA_AGENT_RUNNER_ARGS,
        );
        configureRunnerEnvironment(
            (process.env.TAYAMA_AGENT_RUNNER || "").trim(),
            trustedSkillHome(
                repoRoot,
                process.env.TAYAMA_SKILL_HOME || process.env.TAYAMA_CURSOR_HOME || "",
            ),
        );
        process.env.TAYAMA_AGENT_MODEL = trustedAgentModel(process.env.TAYAMA_AGENT_MODEL);
        const skillFile = regularFile(
            path.join(binDir, "skills", "gate-agent", "SKILL.md"),
            "门禁 Skill",
        );
        args.push(
            "review-agent",
            "--repo-root", repoRoot,
            "--run-id", runID,
            "--runner", selected.runner,
            "--skill-file", skillFile,
            "--timeout", boundedSeconds(
                process.env.TAYAMA_AGENT_TIMEOUT_SECONDS,
                "300",
                "agent-timeout-seconds",
            ),
            "--json",
        );
        for (const value of selected.args) {
            args.push("--runner-arg", value);
        }
    } else if (operation === "quality") {
        qualityRunDir = fs.realpathSync.native(regularDirectory(
            required("TAYAMA_QUALITY_RUN_DIR"),
            "质量报告准入运行目录",
        ));
        const bindingFile = regularFile(
            required("TAYAMA_QUALITY_BINDING_FILE"),
            "质量报告绑定文件",
        );
        readQualityBinding(bindingFile, admissionActionsRunID);
        qualityOutputDir = fs.realpathSync.native(regularDirectory(
            required("TAYAMA_QUALITY_OUTPUT_DIR"),
            "质量报告输出目录",
        ));
        const skillHome = trustedSkillHome(repoRoot, (
            process.env.TAYAMA_SKILL_HOME ||
            process.env.TAYAMA_CURSOR_HOME ||
            ""
        ).trim());
        if (!skillHome) {
            throw new Error("质量报告必须配置独立的 Skill Home");
        }
        const selected = resolveRunner(
            repoRoot, binDir,
            process.env.TAYAMA_AGENT_RUNNER,
            process.env.TAYAMA_AGENT_RUNNER_ARGS,
        );
        configureRunnerEnvironment(
            (process.env.TAYAMA_AGENT_RUNNER || "").trim(),
            skillHome,
        );
        process.env.TAYAMA_AGENT_MODEL = trustedAgentModel(process.env.TAYAMA_AGENT_MODEL);
        const skillFile = regularFile(
            path.join(skillHome, "skills", "harness-quality", "SKILL.md"),
            "受信 harness-quality Skill",
        );
        args.push(
            "quality",
            "--repo-root", repoRoot,
            "--run-dir", qualityRunDir,
            "--binding-file", bindingFile,
            "--output-dir", qualityOutputDir,
            "--skill-file", skillFile,
            "--runner", selected.runner,
            "--timeout-seconds", boundedSeconds(
                process.env.TAYAMA_AGENT_TIMEOUT_SECONDS,
                "600",
                "agent-timeout-seconds",
            ),
        );
        for (const value of selected.args) {
            args.push("--runner-arg", value);
        }
    } else {
        if (!runID) {
            throw new Error("release 操作必须提供 gate-run-id 和 admission-actions-run-id");
        }
        if (!runIDPattern.test(runID)) {
            throw new Error("gate-run-id 格式无效");
        }
        const current = readAdmissionResult(repoRoot, runID);
        verifyAdmissionActionsRunBinding(current, admissionActionsRunID);
        const skillHome = trustedSkillHome(
            repoRoot,
            (process.env.TAYAMA_SKILL_HOME || process.env.TAYAMA_CURSOR_HOME || "").trim(),
        );
        if (skillHome) {
            process.env.TAYAMA_SKILL_HOME = skillHome;
        }
        args.push(
            "release",
            "--repo-root", repoRoot,
            "--json",
        );
        args.push("--admission-run-id", runID);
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

    const execution = spawnSync(executable, args, {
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
    if (result && operation === "review" && (
        result.run_id !== runID ||
        result.mode !== "admission" ||
        result.admission_actions_run_id !== admissionActionsRunID
    )) {
        throw new Error("最终审查结果与准入运行身份不一致");
    }
    if (operation === "release") {
        verifyReleaseActionsRunBinding(result, runID, admissionActionsRunID);
    }

    if (operation === "quality") {
        if (exitCode !== 0 || !result || result.status !== "PASS") {
            appendOutputs({
                gate_run_id: "",
                gate_status: status,
                ready_for_agent: "false",
                stdout_path: stdoutPath,
                stderr_path: stderrPath,
                exit_code: exitCode,
                run_dir: qualityRunDir,
                result_path: "",
                artifact_name: artifactName,
                artifact_ready: "false",
                review_outcome: "",
                release_draft_path: "",
                quality_evidence_path: "",
            });
            process.exitCode = exitCode === 0 ? 2 : exitCode;
            return;
        }
        if (result.admission_actions_run_id !== admissionActionsRunID) {
            throw new Error("质量报告结果与原始准入 Actions run ID 不一致");
        }
        const releaseDraftPath = resolveQualityOutputFile(
            qualityOutputDir,
            result.release_draft_path,
            "release-draft.json",
        );
        const qualityEvidencePath = resolveQualityOutputFile(
            qualityOutputDir,
            result.quality_evidence_path,
            "quality-evidence.json",
        );
        resolveQualityOutputFile(
            qualityOutputDir,
            result.quality_response_path,
            "quality-response.json",
        );
        resolveQualityTelemetryPath(qualityOutputDir, result);
        appendOutputs({
            gate_run_id: "",
            gate_status: "PASS",
            ready_for_agent: "false",
            stdout_path: stdoutPath,
            stderr_path: stderrPath,
            exit_code: exitCode,
            run_dir: qualityRunDir,
            result_path: qualityEvidencePath,
            artifact_name: artifactName,
            artifact_ready: "true",
            review_outcome: "",
            release_draft_path: releaseDraftPath,
            quality_evidence_path: qualityEvidencePath,
        });
        process.exitCode = 0;
        return;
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
}

module.exports = {
    boundedSeconds,
    findAdmissionRun,
    parseRunnerArgs,
    readAdmissionResult,
    readQualityBinding,
    resolveQualityOutputFile,
    resolveQualityTelemetryPath,
    resolveReleaseDraftPath,
    safeArtifactName,
    trustedAgentModel,
    trustedAdvisorModel,
    trustedAdmissionActionsRunID,
    trustedCursorHome,
    trustedSkillHome,
    configureRunnerEnvironment,
    resolveRunner,
    verifyAdmissionActionsRunBinding,
    verifyReleaseActionsRunBinding,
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
