"use strict";

const assert = require("node:assert/strict");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const test = require("node:test");

const parseHandoff = require("../scripts/parse-handoff.js");

function fixture(relativeHandoff) {
    const root = fs.mkdtempSync(path.join(os.tmpdir(), "tayama-handoff-"));
    const workflowDir = path.join(root, "runs", "workflows", "workflow-1");
    const gateDir = path.join(root, "runs", "gate-1");
    fs.mkdirSync(workflowDir, { recursive: true });
    fs.mkdirSync(gateDir, { recursive: true });
    const outputPath = path.join(root, "ci-output.json");
    fs.writeFileSync(outputPath, JSON.stringify({
        workflow: { workflow_id: "workflow-1" },
        gate_run_id: "gate-1",
        gate_status: "PARTIAL",
        ready_for_agent: true,
        handoff: relativeHandoff || "runs/workflows/workflow-1/ci-handoff.json",
        gate_result: "runs/gate-1/result.json",
    }));
    fs.writeFileSync(path.join(workflowDir, "ci-handoff.json"), "{}");
    fs.writeFileSync(path.join(gateDir, "result.json"), "{}");
    process.env.GITHUB_WORKSPACE = root;
    process.env.TAYAMA_REPO_ROOT = ".";
    process.env.TAYAMA_OUTPUT_WINDOWS = outputPath;
    process.env.TAYAMA_OUTCOME_WINDOWS = "success";
    process.env.TAYAMA_ARTIFACT_NAME = "";
    process.env.TAYAMA_RETENTION_DAYS = "7";
    process.env.RUNNER_OS = "Windows";
    return { root, outputPath };
}

test("maps a valid handoff to Action outputs", async () => {
    const { root } = fixture();
    const outputs = {};
    const failures = [];
    await parseHandoff({
        context: { runId: 7, runAttempt: 2, job: "admission" },
        core: {
            setOutput(name, value) { outputs[name] = value; },
            setFailed(message) { failures.push(message); },
            warning() {},
        },
    });
    assert.deepEqual(failures, []);
    assert.equal(outputs.workflow_id, "workflow-1");
    assert.equal(outputs.gate_run_id, "gate-1");
    assert.equal(outputs.ready_for_agent, "true");
    assert.equal(outputs.artifact_name, "tayama-ci-7-2-admission");
    assert.equal(outputs.workflow_dir, path.join(root, "runs", "workflows", "workflow-1"));
    assert.equal(outputs.gate_run_dir, path.join(root, "runs", "gate-1"));
});

test("rejects handoff paths outside the repository", async () => {
    fixture("../../outside.json");
    const outputs = {};
    const failures = [];
    await parseHandoff({
        context: { runId: 7, runAttempt: 2, job: "admission" },
        core: {
            setOutput(name, value) { outputs[name] = value; },
            setFailed(message) { failures.push(message); },
            warning() {},
        },
    });
    assert.equal(failures.length, 1);
    assert.match(failures[0], /越出业务仓/);
    assert.equal(outputs.artifact_ready, undefined);
});

test("rejects an unrelated path inside the repository", async () => {
    fixture("README.md");
    fs.writeFileSync(path.join(process.env.GITHUB_WORKSPACE, "README.md"), "{}");
    const failures = [];
    await parseHandoff({
        context: { runId: 7, runAttempt: 2, job: "admission" },
        core: {
            setOutput() {},
            setFailed(message) { failures.push(message); },
            warning() {},
        },
    });
    assert.equal(failures.length, 1);
    assert.match(failures[0], /workflow_id 不一致/);
});
