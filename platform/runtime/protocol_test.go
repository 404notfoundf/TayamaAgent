package runtime

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tayamaagent.local/platform/contracts"
)

func TestRunProtocol(t *testing.T) {
	repo := t.TempDir()
	run, err := CreateRun(repo, "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenRun(repo, run.RunID); err != nil {
		t.Fatal(err)
	}
	input, err := run.Input()
	if err != nil {
		t.Fatal(err)
	}
	input["protocol_version"] = "0.0.0"
	if err := contracts.WriteJSON(filepath.Join(run.Path, "input.json"), input); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenRun(repo, run.RunID); err == nil {
		t.Fatal("不同协议版本应被拒绝")
	}
}

func TestCreateRunAcceptsKnowledgeAndRejectsUnknownActor(t *testing.T) {
	repo := t.TempDir()
	run, err := CreateRun(repo, "knowledge", map[string]any{"knowledge_action": "health"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenRun(repo, run.RunID); err != nil {
		t.Fatalf("知识运行应使用统一运行入口：%v", err)
	}
	if _, err := CreateRun(repo, "unknown", nil); err == nil {
		t.Fatal("未知运行类型应被拒绝")
	}
}

func TestRunDirectoryRejectsSymlinksOutsideBusinessRepository(t *testing.T) {
	repo := t.TempDir()
	outside := t.TempDir()
	outsideRun, err := CreateRun(outside, "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(repo, "runs")); err != nil {
		t.Skipf("当前环境不能创建目录符号链接：%v", err)
	}
	if _, err := CreateRun(repo, "diagnose", map[string]any{"symptom": "x"}); err == nil {
		t.Fatal("CreateRun 必须拒绝指向仓外的 runs 符号链接")
	}
	if _, err := OpenRun(repo, outsideRun.RunID); err == nil {
		t.Fatal("OpenRun 必须拒绝经 runs 符号链接访问仓外运行")
	}
	if _, err := PruneRuns(repo, "gate", 0, false); err == nil {
		t.Fatal("PruneRuns 必须拒绝扫描指向仓外的 runs 符号链接")
	}
	if _, err := os.Stat(outsideRun.Path); err != nil {
		t.Fatalf("拒绝操作后仓外运行应保留：%v", err)
	}
}

func TestOpenRunRejectsSymlinkedRunEntry(t *testing.T) {
	repo := t.TempDir()
	outside := t.TempDir()
	run, err := CreateRun(outside, "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(repo, "runs"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(repo, "runs", run.RunID)
	if err := os.Symlink(run.Path, link); err != nil {
		t.Skipf("当前环境不能创建运行目录符号链接：%v", err)
	}
	if _, err := OpenRun(repo, run.RunID); err == nil {
		t.Fatal("OpenRun 必须拒绝指向仓外的单个运行目录符号链接")
	}
}

func TestOpenRunValidatesInputDirectoryIdentity(t *testing.T) {
	for _, test := range []struct {
		name  string
		field string
		value string
	}{
		{name: "run id", field: "run_id", value: "20000101-000000-gate-99"},
		{name: "agent", field: "agent", value: "diagnose"},
	} {
		t.Run(test.name, func(t *testing.T) {
			repo := t.TempDir()
			run, err := CreateRun(repo, "gate", map[string]any{"mode": "admission"})
			if err != nil {
				t.Fatal(err)
			}
			input, err := run.Input()
			if err != nil {
				t.Fatal(err)
			}
			input[test.field] = test.value
			if err := contracts.WriteRedactedJSON(filepath.Join(run.Path, "input.json"), input); err != nil {
				t.Fatal(err)
			}
			if _, err := OpenRun(repo, run.RunID); err == nil || !contracts.IsIntegrityError(err) {
				t.Fatalf("OpenRun 必须拒绝 input.json %s 与目录不一致：%v", test.field, err)
			}
		})
	}
}

func TestRunMetadataIsFrozenInResult(t *testing.T) {
	t.Setenv("TAYAMA_APPLICATION", "offerforge")
	t.Setenv("TAYAMA_REQUIREMENT_ID", "REQ-42")
	t.Setenv("TAYAMA_TRIGGER_BY", "alice")
	t.Setenv("TAYAMA_TRIGGER_KIND", "api")
	t.Setenv("TAYAMA_BASELINE", "main")
	contracts.SetRuntimeMetadata("1.2.3", "rules-7", "skill-sha")
	defer contracts.SetRuntimeMetadata("dev", "1", "unpackaged")
	repo := t.TempDir()
	run, err := CreateRun(repo, "diagnose", map[string]any{"symptom": "x"})
	if err != nil {
		t.Fatal(err)
	}
	contracts.SetRuntimeMetadata("9.9.9", "changed", "changed")
	input, err := run.Input()
	if err != nil {
		t.Fatal(err)
	}
	if contracts.String(input, "application") != "offerforge" || contracts.String(input, "requirement_id") != "REQ-42" ||
		contracts.String(input, "trigger_by") != "alice" || contracts.String(input, "trigger") != "api" ||
		contracts.String(input, "baseline") != "main" {
		t.Fatalf("运行输入元数据不完整：%v", input)
	}
	for _, key := range []string{"repo_root", "branch", "baseline", "trigger", "runtime"} {
		if _, exists := input[key]; !exists {
			t.Fatalf("运行输入缺少 %s", key)
		}
	}
	result, err := run.Finish(map[string]any{
		"status": "PASS",
		"model": map[string]any{
			"provider": "openai", "name": "example-model", "version": "2026-12",
			"parameters": map[string]any{"temperature": 0},
		},
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	runtime, _ := result["runtime"].(map[string]any)
	model, _ := result["model"].(map[string]any)
	if contracts.String(runtime, "agent_version") != "1.2.3" || contracts.String(runtime, "rules_version") != "rules-7" ||
		contracts.String(runtime, "skill_hash") != "skill-sha" {
		t.Fatalf("结果缺少运行版本：%v", result["runtime"])
	}
	if contracts.String(model, "provider") != "openai" || contracts.String(model, "name") != "example-model" ||
		contracts.String(model, "version") != "2026-12" {
		t.Fatalf("结果缺少模型信息：%v", result["model"])
	}
}

func TestRunLifecycleFieldsCannotBeSpoofed(t *testing.T) {
	run, err := CreateRun(t.TempDir(), "gate", map[string]any{
		"run_id": "20000101-000000-gate-99", "agent": "diagnose",
		"mode": "admission",
	})
	if err != nil {
		t.Fatal(err)
	}
	input, err := run.Input()
	if err != nil {
		t.Fatal(err)
	}
	if contracts.String(input, "run_id") != run.RunID ||
		contracts.String(input, "agent") != "gate" {
		t.Fatalf("输入载荷覆盖了生命周期字段：%v", input)
	}
	if _, err := run.Finish(map[string]any{
		"run_id": "20000101-000000-gate-99",
		"status": "PASS",
	}, ""); err == nil {
		t.Fatal("结果覆盖 run_id 必须失败")
	}
	result, err := run.Finish(map[string]any{"run_id": run.RunID, "status": "PASS"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if contracts.String(result, "run_id") != run.RunID {
		t.Fatalf("同值生命周期字段没有绑定到运行：%v", result)
	}
	if err := run.VerifyIntegrity(); err != nil {
		t.Fatalf("完成后的运行完整性校验失败：%v", err)
	}
}

func TestWorkflowBindingCannotBeOverriddenByPayload(t *testing.T) {
	t.Setenv("TAYAMA_WORKFLOW_ID", "20261224-120000-workflow-01")
	run, err := CreateRun(t.TempDir(), "gate", map[string]any{
		"workflow_id": "20261224-120000-workflow-99",
	})
	if err != nil {
		t.Fatal(err)
	}
	input, err := run.Input()
	if err != nil {
		t.Fatal(err)
	}
	if contracts.String(input, "workflow_id") != "20261224-120000-workflow-01" {
		t.Fatalf("环境变量绑定被 payload 覆盖：%v", input["workflow_id"])
	}
}

func TestConcurrentTraceWritesRemainValidJSONLines(t *testing.T) {
	run, err := CreateRun(t.TempDir(), "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	var wait sync.WaitGroup
	errs := make(chan error, 32)
	for index := 0; index < 32; index++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			errs <- run.Trace("parallel", "ok", TraceOptions{Detail: "worker"})
		}()
	}
	wait.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(filepath.Join(run.Path, "trace.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("并发 Trace 写入产生损坏行：%v\n%s", err, line)
		}
	}
}

func TestTraceUsesRunLifecycleLock(t *testing.T) {
	repo := t.TempDir()
	run, err := CreateRun(repo, "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	lock, err := contracts.AcquireFileLock(runRecordLockPath(run.Path), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- run.Trace("blocked", "ok", TraceOptions{})
	}()
	select {
	case err := <-done:
		t.Fatalf("Trace 未等待运行生命周期锁：%v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestTraceAndFinishAcrossRunHandlesAreSerialized(t *testing.T) {
	repo := t.TempDir()
	run, err := CreateRun(repo, "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := OpenRun(repo, run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, 2)
	go func() {
		errs <- other.Trace("external", "ok", TraceOptions{Detail: "separate handle"})
	}()
	go func() {
		_, finishErr := run.Finish(map[string]any{"status": "PASS"}, "")
		errs <- finishErr
	}()
	for index := 0; index < 2; index++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	opened, err := OpenRun(repo, run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if err := opened.VerifyIntegrity(); err != nil {
		t.Fatalf("Trace 与 Finish 并发后完整性失败：%v", err)
	}
	data, err := os.ReadFile(filepath.Join(run.Path, "trace.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "\"step\":\"external\"") ||
		!strings.Contains(string(data), "\"step\":\"write_result\"") {
		t.Fatalf("并发操作缺少 Trace 记录：%s", data)
	}
}

func TestRunSnapshotWaitsForResultUpdate(t *testing.T) {
	repo := t.TempDir()
	run, err := CreateRun(repo, "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.Finish(map[string]any{"status": "PARTIAL"}, ""); err != nil {
		t.Fatal(err)
	}
	other, err := OpenRun(repo, run.RunID)
	if err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	updated := make(chan error, 1)
	go func() {
		updated <- run.Update(func(update *RunUpdate) error {
			close(entered)
			<-release
			_, finishErr := update.Finish(map[string]any{"status": "PASS"}, "")
			return finishErr
		})
	}()
	<-entered

	type snapshotResult struct {
		snapshot *RunSnapshot
		err      error
	}
	read := make(chan snapshotResult, 1)
	go func() {
		snapshot, snapshotErr := other.Snapshot()
		read <- snapshotResult{snapshot: snapshot, err: snapshotErr}
	}()
	select {
	case result := <-read:
		close(release)
		<-updated
		t.Fatalf("快照未等待运行生命周期锁：%+v err=%v", result.snapshot, result.err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-updated; err != nil {
		t.Fatal(err)
	}
	result := <-read
	if result.err != nil {
		t.Fatal(result.err)
	}
	if contracts.String(result.snapshot.Result, "status") != "PASS" {
		t.Fatalf("快照读到了更新前结果：%+v", result.snapshot.Result)
	}
	body, err := os.ReadFile(filepath.Join(run.Path, "result.json"))
	if err != nil {
		t.Fatal(err)
	}
	if result.snapshot.ResultSHA256 != contracts.SHA256Bytes(body) {
		t.Fatalf("快照内容与摘要不一致：snapshot=%s file=%s",
			result.snapshot.ResultSHA256, contracts.SHA256Bytes(body))
	}
}

func TestRunUpdateHoldsLifecycleLockAndRejectsStaleResult(t *testing.T) {
	t.Run("holds lock", func(t *testing.T) {
		repo := t.TempDir()
		run, err := CreateRun(repo, "gate", map[string]any{"mode": "admission"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := run.Finish(map[string]any{"status": "PARTIAL"}, ""); err != nil {
			t.Fatal(err)
		}
		other, err := OpenRun(repo, run.RunID)
		if err != nil {
			t.Fatal(err)
		}
		entered := make(chan struct{})
		release := make(chan struct{})
		first := make(chan error, 1)
		go func() {
			first <- run.Update(func(update *RunUpdate) error {
				close(entered)
				<-release
				_, finishErr := update.Finish(map[string]any{"status": "PASS"}, "")
				return finishErr
			})
		}()
		<-entered
		second := make(chan error, 1)
		go func() {
			second <- other.Update(func(*RunUpdate) error { return nil })
		}()
		select {
		case err := <-second:
			t.Fatalf("第二个更新未等待运行生命周期锁：%v", err)
		case <-time.After(100 * time.Millisecond):
		}
		close(release)
		if err := <-first; err != nil {
			t.Fatal(err)
		}
		if err := <-second; err != nil {
			t.Fatal(err)
		}
		if err := other.VerifyIntegrity(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("rejects stale result", func(t *testing.T) {
		run, err := CreateRun(t.TempDir(), "gate", map[string]any{"mode": "admission"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := run.Finish(map[string]any{"status": "PARTIAL"}, ""); err != nil {
			t.Fatal(err)
		}
		conflict := run.Update(func(update *RunUpdate) error {
			if err := os.WriteFile(filepath.Join(run.Path, "result.json"), []byte(`{"codex":"changed"}`), 0o644); err != nil {
				return err
			}
			if traceErr := update.Trace("changed", "ok", TraceOptions{}); traceErr == nil ||
				!strings.Contains(traceErr.Error(), "发生变化") {
				t.Fatalf("外部改写结果后 Trace 应拒绝封存：%v", traceErr)
			}
			_, finishErr := update.Finish(map[string]any{"status": "PASS"}, "")
			if finishErr == nil || !strings.Contains(finishErr.Error(), "发生变化") {
				t.Fatalf("外部改写结果后应拒绝提交：%v", finishErr)
			}
			return finishErr
		})
		if conflict == nil {
			t.Fatal("结果摘要冲突必须返回错误")
		}
	})

	t.Run("rejects tampered run before callback", func(t *testing.T) {
		run, err := CreateRun(t.TempDir(), "gate", map[string]any{"mode": "admission"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := run.Finish(map[string]any{"status": "PARTIAL"}, ""); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(run.Path, "result.json"), []byte(`{"tampered":true}`), 0o644); err != nil {
			t.Fatal(err)
		}
		called := false
		if err := run.Update(func(*RunUpdate) error {
			called = true
			return nil
		}); err == nil {
			t.Fatal("完整性校验失败时必须拒绝更新")
		}
		if called {
			t.Fatal("完整性校验失败时不应执行更新回调")
		}
	})
}

func TestTraceIntegrityRejectsTamperingAndTruncation(t *testing.T) {
	run, err := CreateRun(t.TempDir(), "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	if err := run.Trace("first", "ok", TraceOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := run.Trace("second", "ok", TraceOptions{}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(run.Path, "trace.jsonl")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	tampered := []byte(strings.Replace(string(original), `"step":"first"`, `"step":"changed"`, 1))
	if bytes.Equal(tampered, original) {
		t.Fatal("测试没有改动 Trace")
	}
	if err := os.WriteFile(path, tampered, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := traceHead(path); err == nil {
		t.Fatal("修改 Trace 内容后摘要校验必须失败")
	}

	lines := strings.Split(strings.TrimSpace(string(original)), "\n")
	var last map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err != nil {
		t.Fatal(err)
	}
	delete(last, "hash")
	body, err := encodeTraceValue(last)
	if err != nil {
		t.Fatal(err)
	}
	lines[len(lines)-1] = strings.TrimSuffix(string(body), "\n")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := traceHead(path); err == nil {
		t.Fatal("摘要链开始后删除 hash 必须失败")
	}
	if err := os.WriteFile(path, original[:len(original)-1], 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := traceHead(path); err == nil {
		t.Fatal("Trace 被截断成无换行残行必须失败")
	}
}

func TestRunWriteHelpersCommitEvidence(t *testing.T) {
	run, err := CreateRun(t.TempDir(), "diagnose", map[string]any{"symptom": "x"})
	if err != nil {
		t.Fatal(err)
	}
	if err := run.WriteFiles([]RunFile{
		{Path: "evidence/command.log", Data: []byte("output\n"), Mode: 0o644},
		{Path: "patch.diff", Data: []byte("diff\n"), Mode: 0o644},
	}); err != nil {
		t.Fatal(err)
	}
	if err := run.WriteJSONFile("evidence/result.json", map[string]any{"status": "ok"}); err != nil {
		t.Fatal(err)
	}
	if !run.HasEvidence("evidence/command.log") || !run.HasEvidence("evidence/result.json") {
		t.Fatal("统一写入入口没有登记证据")
	}
	if err := run.VerifyIntegrity(); err != nil {
		t.Fatalf("统一写入后的运行完整性校验失败：%v", err)
	}
}

func TestTraceRejectsSymlink(t *testing.T) {
	run, err := CreateRun(t.TempDir(), "diagnose", map[string]any{"symptom": "x"})
	if err != nil {
		t.Fatal(err)
	}
	tracePath := filepath.Join(run.Path, "trace.jsonl")
	outside := filepath.Join(t.TempDir(), "trace.jsonl")
	if err := os.WriteFile(outside, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(tracePath); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, tracePath); err != nil {
		t.Skipf("当前环境不能创建符号链接：%v", err)
	}
	if _, err := traceHead(tracePath); err == nil || !strings.Contains(err.Error(), "符号链接") {
		t.Fatalf("Trace 校验必须拒绝符号链接：%v", err)
	}
	if _, err := nextTraceData(run.Path, map[string]any{"step": "test"}); err == nil {
		t.Fatal("Trace 追加不能穿过符号链接")
	}
}

func TestTraceAppendRejectsOversizedExistingAndNewContent(t *testing.T) {
	run, err := CreateRun(t.TempDir(), "diagnose", map[string]any{"symptom": "x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := nextTraceData(run.Path, map[string]any{
		"step": "large", "detail": strings.Repeat("a", maxRunTraceLineBytes),
	}); err == nil || !strings.Contains(err.Error(), "单行") {
		t.Fatalf("超大 Trace 新记录必须被拒绝：%v", err)
	}
	path := filepath.Join(run.Path, "trace.jsonl")
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(maxRunTraceBytes + 1); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := nextTraceData(run.Path, map[string]any{"step": "next"}); err == nil ||
		!strings.Contains(err.Error(), "上限") {
		t.Fatalf("超大现有 Trace 必须拒绝整文件读取：%v", err)
	}
}

func TestResultValidationAndEvidenceBoundary(t *testing.T) {
	repo := t.TempDir()
	run, err := CreateRun(repo, "diagnose", map[string]any{"symptom": "x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.Finish(map[string]any{"status": "BROKEN"}, ""); err == nil {
		t.Fatal("非法状态应失败")
	}
	evidence := filepath.Join(run.Evidence, "log.txt")
	if err := os.WriteFile(evidence, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !run.HasEvidence("evidence/log.txt#L1") {
		t.Fatal("有效证据引用应通过")
	}
	if run.HasEvidence("../../outside.txt") || run.HasEvidence("evidence/missing.txt") {
		t.Fatal("越界或不存在的证据引用应被拒绝")
	}
}

func TestWorstStatus(t *testing.T) {
	if got := contracts.Worst([]string{"PASS", "BLOCKED", "PARTIAL"}); got != "PARTIAL" {
		t.Fatalf("优先级不正确：%s", got)
	}
	if got := contracts.Worst([]string{"SKIPPED"}); got != "PASS" {
		t.Fatalf("SKIPPED 应视为完成：%s", got)
	}
}

func TestRedactText(t *testing.T) {
	text := "Authorization: Bearer abc.def-123\napi_key=secret\nhttps://user:pass@example.com"
	redacted := contracts.RedactText(text)
	if redacted == text || !strings.Contains(redacted, "Bearer [REDACTED]") ||
		!strings.Contains(redacted, "api_key=[REDACTED]") ||
		!strings.Contains(redacted, "user:[REDACTED]@example.com") {
		t.Fatalf("日志脱敏不正确：%s", redacted)
	}
}

func TestRunPersistenceRedactsCredentials(t *testing.T) {
	repo := t.TempDir()
	run, err := CreateRun(repo, "diagnose", map[string]any{
		"symptom": "api_key=secret-value",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := run.Trace("model", "ok", TraceOptions{Detail: "token=abcdefghijklmnop"}); err != nil {
		t.Fatal(err)
	}
	finished, err := run.Finish(map[string]any{
		"status": "PASS", "summary": "password=another-secret",
	}, "card Bearer abc.def-123")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(contracts.String(finished, "summary"), "another-secret") {
		t.Fatalf("Finish 返回值仍包含凭据：%v", finished)
	}
	for _, path := range []string{
		filepath.Join(run.Path, "input.json"),
		filepath.Join(run.Path, "result.json"),
		filepath.Join(run.Path, "trace.jsonl"),
		filepath.Join(run.Path, "card.md"),
	} {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		text := string(body)
		for _, secret := range []string{"secret-value", "abcdefghijklmnop", "another-secret", "abc.def-123"} {
			if strings.Contains(text, secret) {
				t.Fatalf("运行记录 %s 中仍有明文凭据 %q：%s", path, secret, text)
			}
		}
	}
}

func TestTailBufferKeepsOnlyTheBoundedTail(t *testing.T) {
	buffer := NewTailBuffer(8)
	for _, part := range []string{"old-", "1234", "5678", "tail"} {
		if _, err := buffer.Write([]byte(part)); err != nil {
			t.Fatal(err)
		}
	}
	got := buffer.String()
	if !strings.Contains(got, "输出过长") || !strings.HasSuffix(got, "5678tail") ||
		strings.Contains(got, "old-") {
		t.Fatalf("尾部缓冲区没有限制或截断内容：%q", got)
	}
}

func TestPrefixBufferKeepsPrefixAndReportsTruncation(t *testing.T) {
	buffer := NewPrefixBuffer(8)
	for _, part := range []string{"head-", "1234", "5678", "tail"} {
		if _, err := buffer.Write([]byte(part)); err != nil {
			t.Fatal(err)
		}
	}
	if got := string(buffer.Bytes()); got != "head-123" || !buffer.Truncated() {
		t.Fatalf("前缀缓冲区未保留精确前缀或未报告截断：%q", got)
	}
	exact := NewPrefixBuffer(4)
	if _, err := exact.Write([]byte("same")); err != nil {
		t.Fatal(err)
	}
	if exact.Truncated() || string(exact.Bytes()) != "same" {
		t.Fatalf("达到上限不应误报截断：%q", exact.Bytes())
	}
}

func TestPruneRuns(t *testing.T) {
	repo := t.TempDir()
	names := []string{}
	for index := 0; index < 3; index++ {
		run, err := CreateRun(repo, "diagnose", map[string]any{"symptom": "x"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := run.Finish(map[string]any{"status": "PASS"}, ""); err != nil {
			t.Fatal(err)
		}
		names = append(names, run.RunID)
	}
	preview, err := PruneRuns(repo, "diagnose", 1, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Removed) != 2 {
		t.Fatalf("预演清理数量不正确：%+v", preview)
	}
	if _, err := os.Stat(filepath.Join(repo, "runs", names[0])); err != nil {
		t.Fatal("预演不应删除运行记录")
	}
	if _, err := PruneRuns(repo, "diagnose", 1, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repo, "runs", names[0])); !os.IsNotExist(err) {
		t.Fatal("正式清理应删除最旧运行记录")
	}
}

func TestPrunePreservesLatestAdmission(t *testing.T) {
	repo := t.TempDir()
	admission, err := CreateRun(repo, "gate", map[string]any{"mode": "admission"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admission.Finish(map[string]any{"status": "PASS"}, ""); err != nil {
		t.Fatal(err)
	}
	for index := 0; index < 2; index++ {
		run, err := CreateRun(repo, "gate", map[string]any{"mode": "release"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := run.Finish(map[string]any{"status": "PASS"}, ""); err != nil {
			t.Fatal(err)
		}
	}
	result, err := PruneRuns(repo, "gate", 1, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range result.Removed {
		if name == admission.RunID {
			t.Fatal("清理不应删除最近一次 admission")
		}
	}
}
