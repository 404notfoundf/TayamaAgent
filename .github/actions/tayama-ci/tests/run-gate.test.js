"use strict";

const assert = require("node:assert/strict");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const test = require("node:test");

const {
    findAdmissionRun,
    parseRunnerArgs,
    readAdmissionResult,
    resolveReleaseDraftPath,
    safeArtifactName,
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

function admissionFixtureIn(root, runID) {
    const runDir = path.join(root, "runs", runID);
    fs.mkdirSync(runDir, { recursive: true });
    fs.writeFileSync(path.join(runDir, "input.json"), JSON.stringify({
        run_id: runID,
        mode: "admission",
    }));
}
