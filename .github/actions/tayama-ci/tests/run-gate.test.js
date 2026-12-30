"use strict";

const assert = require("node:assert/strict");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const test = require("node:test");

const {
    boundedSeconds,
    configureRunnerEnvironment,
    findAdmissionRun,
    parseRunnerArgs,
    readAdmissionResult,
    readQualityBinding,
    resolveReleaseDraftPath,
    resolveQualityOutputFile,
    resolveQualityTelemetryPath,
    resolveRunner,
    safeArtifactName,
    trustedAgentModel,
    trustedAdvisorModel,
    trustedAdmissionActionsRunID,
    trustedCursorHome,
    trustedSkillHome,
    verifyAdmissionActionsRunBinding,
    verifyReleaseActionsRunBinding,
    within,
} = require("../scripts/run-gate.js");

function admissionFixture(runID) {
    const root = fs.mkdtempSync(path.join(os.tmpdir(), "tayama-run-gate-"));
    const runDir = path.join(root, "runs", runID);
    fs.mkdirSync(runDir, { recursive: true });
    fs.writeFileSync(path.join(runDir, "input.json"), JSON.stringify({
        run_id: runID,
        mode: "admission",
    }));
    fs.writeFileSync(path.join(runDir, "result.json"), JSON.stringify({
        run_id: runID,
        mode: "admission",
        status: "PARTIAL",
        human_action: "submit_review",
    }));
    return { root, runDir };
}

test("discovers exactly one restored admission run", () => {
    const runID = "20261227-203000-gate-01";
    const { root } = admissionFixture(runID);
    assert.equal(findAdmissionRun(root), runID);
    assert.equal(readAdmissionResult(root, runID).human_action, "submit_review");

    const secondID = "20261227-203001-gate-01";
    admissionFixtureIn(root, secondID);
    assert.throws(() => findAdmissionRun(root), /多个准入运行/);
});

test("validates runner arguments as a string array", () => {
    assert.deepEqual(parseRunnerArgs('["--mode","plan"]'), ["--mode", "plan"]);
    assert.deepEqual(parseRunnerArgs(""), []);
    assert.throws(() => parseRunnerArgs('{"mode":"plan"}'), /字符串数组/);
    assert.throws(() => parseRunnerArgs('["ok", 1]'), /字符串数组/);
});

test("bounds Agent timeout values", () => {
    assert.equal(boundedSeconds("", "600", "agent-timeout-seconds"), "600");
    assert.equal(boundedSeconds("120", "600", "agent-timeout-seconds"), "120");
    assert.throws(() => boundedSeconds("0", "600", "agent-timeout-seconds"), /正整数/);
    assert.throws(() => boundedSeconds("3601", "600", "agent-timeout-seconds"), /1 到 3600/);
    assert.throws(() => boundedSeconds("1.5", "600", "agent-timeout-seconds"), /正整数/);
});

test("requires an explicit fixed Agent model", () => {
    assert.equal(trustedAgentModel("deepseek-v3.2"), "deepseek-v3.2");
    assert.equal(trustedAgentModel("provider/gpt-6.3"), "provider/gpt-6.3");
    assert.throws(() => trustedAgentModel(""), /TAYAMA_AGENT_MODEL/);
    assert.throws(() => trustedAgentModel("--model"), /固定的模型名/);
    assert.throws(() => trustedAgentModel("bad model"), /固定的模型名/);
});

test("validates an optional independent Advisor model", () => {
    assert.equal(trustedAdvisorModel(""), "");
    assert.equal(trustedAdvisorModel("  deepseek-advisor  "), "deepseek-advisor");
    assert.equal(trustedAdvisorModel("provider/gpt-6.3"), "provider/gpt-6.3");
    assert.throws(() => trustedAdvisorModel("--advisor-model"), /TAYAMA_ADVISOR_MODEL/);
    assert.throws(() => trustedAdvisorModel("bad model"), /固定的模型名/);
});

test("resolves bundled runners explicitly and validates custom executable paths", () => {
    const root = fs.mkdtempSync(path.join(os.tmpdir(), "tayama-runner-"));
    const repo = path.join(root, "repo");
    const bin = path.join(root, "bin");
    fs.mkdirSync(repo);
    fs.mkdirSync(bin);
    const extension = process.platform === "win32" ? ".ps1" : ".sh";
    const codex = path.join(bin, `runner-codex${extension}`);
    const cursor = path.join(bin, `runner-cursor${extension}`);
    const trustedRoot = fs.mkdtempSync(path.join(os.tmpdir(), "tayama-trusted-runner-"));
    const custom = path.join(trustedRoot, "custom-runner");
    const inside = path.join(repo, "custom-runner");
    const shared = path.join(root, "shared-runner");
    for (const file of [codex, cursor, custom, inside, shared]) {
        fs.writeFileSync(file, "runner");
    }
    if (process.platform !== "win32") {
        for (const file of [custom, inside, shared]) {
            fs.chmodSync(file, 0o755);
        }
    }

    assert.equal(resolveRunner(repo, bin, "codex", "").runner, codex);
    assert.equal(resolveRunner(repo, bin, "cursor", "").runner, cursor);
    assert.equal(resolveRunner(repo, bin, custom, "").runner, custom);
    assert.throws(
        () => resolveRunner(repo, bin, "./custom-runner", ""),
        /待审查仓库外的绝对路径/,
    );
    assert.throws(
        () => resolveRunner(repo, bin, inside, ""),
        /不能位于待审查仓库内/,
    );
    assert.throws(
        () => resolveRunner(repo, bin, shared, ""),
        /父目录共享路径/,
    );
    const linked = path.join(trustedRoot, "linked-runner");
    try {
        fs.symlinkSync(inside, linked, "file");
    } catch (error) {
        if (process.platform !== "win32" || !["EPERM", "EACCES"].includes(error.code)) {
            throw error;
        }
    }
    if (fs.existsSync(linked)) {
        assert.throws(
            () => resolveRunner(repo, bin, linked, ""),
            /不能位于待审查仓库内/,
        );
    }
    assert.throws(
        () => resolveRunner(
            repo,
            bin,
            `${repo}${path.sep}..${path.sep}custom-runner`,
            "",
        ),
        /不含 \. 或 \.\./,
    );
    assert.throws(() => resolveRunner(repo, bin, "", ""), /必须显式配置/);
    assert.throws(() => resolveRunner(repo, bin, "missing-runner", ""), /PATH 中找不到/);

    const pathBin = path.join(trustedRoot, "path-bin");
    fs.mkdirSync(pathBin);
    const command = path.join(
        pathBin,
        process.platform === "win32" ? "trusted-runner.exe" : "trusted-runner",
    );
    fs.writeFileSync(command, "runner");
    if (process.platform !== "win32") {
        fs.chmodSync(command, 0o755);
    }
    const previousPath = process.env.PATH;
    try {
        process.env.PATH = repo;
        assert.throws(
            () => resolveRunner(repo, bin, "custom-runner", ""),
            /PATH 中找不到待审查仓库外的 Agent Runner/,
        );
        process.env.PATH = pathBin;
        assert.equal(
            resolveRunner(repo, bin, "trusted-runner", "").runner,
            command,
        );
    } finally {
        if (previousPath === undefined) {
            delete process.env.PATH;
        } else {
            process.env.PATH = previousPath;
        }
    }
});

test("keeps Cursor-specific Runner environment off other runners", () => {
    const names = ["TAYAMA_SKILL_HOME", "CURSOR_HOME", "CURSOR_API_KEY"];
    const before = new Map(names.map((name) => [name, process.env[name]]));
    const restore = () => {
        for (const [name, value] of before) {
            if (value === undefined) {
                delete process.env[name];
            } else {
                process.env[name] = value;
            }
        }
    };
    try {
        process.env.CURSOR_HOME = "/old";
        process.env.CURSOR_API_KEY = "old-secret";
        configureRunnerEnvironment("cursor", "/trusted/skills");
        assert.equal(process.env.TAYAMA_SKILL_HOME, "/trusted/skills");
        assert.equal(process.env.CURSOR_HOME, "/trusted/skills");
        assert.equal(process.env.CURSOR_API_KEY, "old-secret");

        configureRunnerEnvironment("codex", "/trusted/codex-skills");
        assert.equal(process.env.TAYAMA_SKILL_HOME, "/trusted/codex-skills");
        assert.equal(process.env.CURSOR_HOME, undefined);
        assert.equal(process.env.CURSOR_API_KEY, undefined);
    } finally {
        restore();
    }
});

test("binds the original admission Actions run ID", () => {
    assert.equal(trustedAdmissionActionsRunID(" 123456789 "), "123456789");
    assert.throws(() => trustedAdmissionActionsRunID(""), /正整数 ID/);
    assert.throws(() => trustedAdmissionActionsRunID("0"), /正整数 ID/);
    assert.throws(() => trustedAdmissionActionsRunID("-123"), /正整数 ID/);
    assert.throws(() => trustedAdmissionActionsRunID("12a3"), /正整数 ID/);
    assert.equal(
        verifyAdmissionActionsRunBinding({ admission_actions_run_id: "123456789" }, "123456789")
            .admission_actions_run_id,
        "123456789",
    );
    assert.throws(
        () => verifyAdmissionActionsRunBinding({ admission_actions_run_id: "987654321" }, "123456789"),
        /原始 Actions admission run ID/,
    );
    assert.throws(() => verifyAdmissionActionsRunBinding({}, "123456789"), /原始 Actions admission run ID/);
});

test("binds release results to the admission run and original Actions run ID", () => {
    const result = {
        mode: "release",
        admission_run_id: "20261227-203000-gate-01",
        admission_actions_run_id: "123456789",
    };
    assert.equal(
        verifyReleaseActionsRunBinding(
            result,
            "20261227-203000-gate-01",
            "123456789",
        ),
        result,
    );
    assert.throws(
        () => verifyReleaseActionsRunBinding(
            { ...result, admission_run_id: "20261227-203001-gate-01" },
            "20261227-203000-gate-01",
            "123456789",
        ),
        /原始准入运行/,
    );
    assert.throws(
        () => verifyReleaseActionsRunBinding(
            { ...result, admission_actions_run_id: "987654321" },
            "20261227-203000-gate-01",
            "123456789",
        ),
        /原始准入运行/,
    );
    assert.throws(
        () => verifyReleaseActionsRunBinding(null, "20261227-203000-gate-01", "123456789"),
        /原始准入运行/,
    );
});

test("confines quality bindings to the original admission Actions run ID", () => {
    const root = fs.mkdtempSync(path.join(os.tmpdir(), "tayama-quality-binding-"));
    const binding = path.join(root, "binding.json");
    fs.writeFileSync(binding, JSON.stringify({
        admission_run_id: "20261227-203000-gate-01",
        admission_actions_run_id: "123456789",
    }));
    assert.equal(readQualityBinding(binding, "123456789").admission_actions_run_id, "123456789");
    assert.throws(() => readQualityBinding(binding, "987654321"), /Actions run ID 不一致/);
});

test("keeps artifact names and relative paths inside their boundaries", () => {
    assert.equal(safeArtifactName("tayama/review", "review"), "tayama-review");
    assert.throws(() => safeArtifactName("---", "review"), /安全字符/);
    const root = fs.mkdtempSync(path.join(os.tmpdir(), "tayama-path-"));
    assert.equal(within(root, path.join(root, "runs", "x"), "run"), path.join(root, "runs", "x"));
    assert.throws(() => within(root, path.join(root, "..", "outside"), "run"), /越出/);
});

test("confines downloaded release drafts to their artifact directory", () => {
    const root = fs.mkdtempSync(path.join(os.tmpdir(), "tayama-draft-root-"));
    const draftRoot = path.join(root, "artifact");
    fs.mkdirSync(draftRoot);
    const draft = path.join(draftRoot, "release-draft.json");
    fs.writeFileSync(draft, "{}");
    assert.equal(
        resolveReleaseDraftPath(root, draft, draftRoot),
        draft,
    );
    assert.throws(
        () => resolveReleaseDraftPath(root, path.join(root, "outside.json"), draftRoot),
        /越出允许目录/,
    );
});

test("confines isolated quality outputs to their exact file names", () => {
    const root = fs.mkdtempSync(path.join(os.tmpdir(), "tayama-quality-output-"));
    const draft = path.join(root, "release-draft.json");
    fs.writeFileSync(draft, "{}");
    assert.equal(
        resolveQualityOutputFile(root, draft, "release-draft.json"),
        draft,
    );
    assert.throws(
        () => resolveQualityOutputFile(root, draft, "quality-evidence.json"),
        /输出路径/,
    );
    assert.throws(
        () => resolveQualityOutputFile(root, path.join(root, "..", "outside.json"), "release-draft.json"),
        /越出允许目录/,
    );
});

test("accepts the generic and legacy telemetry evidence names", () => {
    const root = fs.mkdtempSync(path.join(os.tmpdir(), "tayama-quality-telemetry-"));
    const runnerTelemetry = path.join(root, "runner-telemetry.json");
    const cursorTelemetry = path.join(root, "cursor-telemetry.json");
    fs.writeFileSync(runnerTelemetry, "{}");
    fs.writeFileSync(cursorTelemetry, "{}");

    assert.equal(
        resolveQualityTelemetryPath(root, { runner_telemetry_path: runnerTelemetry }),
        runnerTelemetry,
    );
    assert.equal(
        resolveQualityTelemetryPath(root, { cursor_telemetry_path: cursorTelemetry }),
        cursorTelemetry,
    );
    assert.throws(() => resolveQualityTelemetryPath(root, {}), /cursor-telemetry\.json/);
    assert.throws(
        () => resolveQualityTelemetryPath(root, {
            runner_telemetry_path: cursorTelemetry,
        }),
        /输出路径/,
    );
});

test("accepts only an independent trusted Skill home outside the repository", () => {
    const root = fs.mkdtempSync(path.join(os.tmpdir(), "tayama-cursor-home-"));
    const repo = path.join(root, "repo");
    const child = path.join(repo, "home");
    const home = path.join(root, "cursor-home");
    fs.mkdirSync(repo, { recursive: true });
    fs.mkdirSync(child);
    fs.mkdirSync(home);

    assert.equal(trustedCursorHome(repo, home), fs.realpathSync.native(home));
    assert.equal(trustedSkillHome(repo, home), fs.realpathSync.native(home));
    assert.throws(() => trustedSkillHome(repo, child), /位于待审查仓库之外/);
    assert.throws(() => trustedSkillHome(repo, root), /父目录或系统共享目录/);
});

function admissionFixtureIn(root, runID) {
    const runDir = path.join(root, "runs", runID);
    fs.mkdirSync(runDir, { recursive: true });
    fs.writeFileSync(path.join(runDir, "input.json"), JSON.stringify({
        run_id: runID,
        mode: "admission",
    }));
}
