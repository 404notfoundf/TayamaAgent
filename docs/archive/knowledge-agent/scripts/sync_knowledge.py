from __future__ import annotations

import argparse
import json
import subprocess
from pathlib import Path

from bootstrap import PROTOCOL_ROOT  # noqa: F401
from agent_protocol.paths import business_repo_root
from agent_protocol.run import create_run, make_run_id, now_iso, write_result


def changed_files(repo_root: Path) -> list[str]:
    diff = subprocess.run(
        ["git", "diff", "--name-only", "HEAD"],
        cwd=repo_root,
        text=True,
        capture_output=True,
        check=False,
    )
    untracked = subprocess.run(
        ["git", "ls-files", "--others", "--exclude-standard"],
        cwd=repo_root,
        text=True,
        capture_output=True,
        check=False,
    )
    files = [line for line in diff.stdout.splitlines() if line]
    files.extend([line for line in untracked.stdout.splitlines() if line])
    return sorted(set(files))


def parse_map(map_file: Path) -> list[dict]:
    mappings: list[dict] = []
    current: dict | None = None
    for raw in map_file.read_text(encoding="utf-8").splitlines():
        line = raw.strip()
        if line.startswith("- paths:"):
            current = {"paths": [], "docs": []}
            mappings.append(current)
            value = line.split(":", 1)[1].strip()
            if value.startswith("[") and value.endswith("]"):
                current["paths"] = [item.strip().strip('"') for item in value[1:-1].split(",") if item.strip()]
        elif line.startswith("docs:") and current is not None:
            value = line.split(":", 1)[1].strip()
            if value.startswith("[") and value.endswith("]"):
                current["docs"] = [item.strip().strip('"') for item in value[1:-1].split(",") if item.strip()]
        elif line.startswith("- ") and current is not None and not current["paths"]:
            current["paths"].append(line[2:].strip().strip('"'))
    return mappings


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--repo-root")
    parser.add_argument("--prev-run-id")
    args = parser.parse_args()

    repo_root = business_repo_root(args.repo_root)
    run_id = make_run_id("knowledge")
    started = now_iso()
    path = create_run(
        repo_root,
        {
            "run_id": run_id,
            "prev_run_id": args.prev_run_id,
            "agent": "knowledge",
            "action": "sync",
            "repo_root": str(repo_root),
            "trigger": "cli",
        },
    )

    map_file = repo_root / "knowledge" / "map.yml"
    files = changed_files(repo_root)
    if not map_file.exists():
        write_result(
            path,
            {
                "run_id": run_id,
                "agent": "knowledge",
                "action": "sync",
                "status": "NEEDS_HUMAN",
                "decision": "needs_human",
                "changed_files": files,
                "affected_docs": [],
                "conflicts": [],
                "started_at": started,
                "ended_at": now_iso(),
                "evidence_refs": [],
                "warnings": ["缺少 knowledge/map.yml"],
                "human_action": "add_map",
            },
        )
        print(run_id)
        return 2

    mappings = parse_map(map_file)
    affected: list[str] = []
    unmapped: list[str] = []
    for file in files:
        matched = False
        for item in mappings:
            if file in item["paths"]:
                affected.extend(item["docs"])
                matched = True
        if not matched and not file.startswith("knowledge/") and file != "AGENTS.md":
            unmapped.append(file)

    affected = sorted(set(affected))
    if unmapped:
        status = "NEEDS_HUMAN"
        decision = "needs_human"
        warnings = [f"缺少映射: {', '.join(unmapped)}"]
    elif affected:
        status = "NEEDS_HUMAN"
        decision = "needs_human"
        warnings = ["已定位受影响文档，等待结合源码判断是否更新"]
    else:
        status = "PASS"
        decision = "no_change"
        warnings = []

    write_result(
        path,
        {
            "run_id": run_id,
            "agent": "knowledge",
            "action": "sync",
            "status": status,
            "decision": decision,
            "changed_files": files,
            "affected_docs": affected,
            "conflicts": [],
            "started_at": started,
            "ended_at": now_iso(),
            "evidence_refs": ["knowledge/map.yml"],
            "warnings": warnings,
            "human_action": "review_docs" if affected or unmapped else None,
        },
    )
    print(json.dumps({"run_id": run_id, "decision": decision, "affected_docs": affected}, ensure_ascii=False))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
