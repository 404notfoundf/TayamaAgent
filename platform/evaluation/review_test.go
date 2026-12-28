package evaluation

import (
	"strings"
	"testing"
)

func TestBacktestReviewQueueAndResolution(t *testing.T) {
	root := t.TempDir()
	report := makeHistoryReport(
		"2026-12-27T10:00:00+08:00", "agent-1", "scorer:3", "model-1", "grader-1",
	)
	report.ReportID = "bt-review"
	report.Cases[0].ReviewRequired = true
	report.Cases[0].ReviewReasons = []string{"语义评分 0.50 需要人工复核"}
	if _, err := SaveBacktestReport(root, &report); err != nil {
		t.Fatal(err)
	}

	queue, err := LoadBacktestReviewQueue(root, "diagnose")
	if err != nil {
		t.Fatal(err)
	}
	if queue.Pending != 1 || queue.Resolved != 0 || len(queue.Items) != 1 {
		t.Fatalf("待复核列表不正确：%+v", queue)
	}
	item := queue.Items[0]
	if item.ReportID != "bt-review" || item.Case != "case-a" || item.Run != 1 ||
		len(item.ReviewReasons) != 1 {
		t.Fatalf("待复核项不正确：%+v", item)
	}
	if _, err := ResolveBacktestReview(root, "diagnose", BacktestReviewResolveRequest{
		ReportID: item.ReportID, Case: item.Case, Run: item.Run,
		Decision: "update-case", Comment: "人工确认期望答案需要修正，修改 Case 后重新回测。",
		Reviewer: "alice",
	}); err != nil {
		t.Fatal(err)
	}

	queue, err = LoadBacktestReviewQueue(root, "diagnose")
	if err != nil {
		t.Fatal(err)
	}
	if queue.Pending != 0 || queue.Resolved != 1 || len(queue.Items) != 1 || !queue.Items[0].Resolved {
		t.Fatalf("复核记录没有关闭待复核项：%+v", queue)
	}
	if queue.Items[0].Decision != "update-case" || queue.Items[0].Reviewer != "alice" ||
		!strings.Contains(queue.Items[0].ReviewComment, "修改 Case") {
		t.Fatalf("审结记录不完整：%+v", queue.Items[0])
	}
	history, err := LoadCaseHistory(root, "diagnose", "case-a")
	if err != nil {
		t.Fatal(err)
	}
	if history.ReportCount != 1 || len(history.Issues) != 0 {
		t.Fatalf("复核记录影响了回测历史读取：%+v", history)
	}
	if _, err := ResolveBacktestReview(root, "diagnose", BacktestReviewResolveRequest{
		ReportID: item.ReportID, Case: item.Case, Run: item.Run,
		Decision: "keep-expectation", Comment: "重复提交", Reviewer: "alice",
	}); err == nil {
		t.Fatal("同一复核项不应重复审结")
	}
}

func TestBacktestReviewRejectsIncompleteResolution(t *testing.T) {
	root := t.TempDir()
	report := makeHistoryReport(
		"2026-12-27T10:00:00+08:00", "agent-1", "scorer:3", "model-1", "grader-1",
	)
	report.ReportID = "bt-incomplete"
	report.Cases[0].ReviewRequired = true
	if _, err := SaveBacktestReport(root, &report); err != nil {
		t.Fatal(err)
	}
	request := BacktestReviewResolveRequest{
		ReportID: "bt-incomplete", Case: "case-a", Run: 1,
		Decision: "keep-expectation", Comment: "", Reviewer: "alice",
	}
	if _, err := ResolveBacktestReview(root, "diagnose", request); err == nil {
		t.Fatal("缺少复核说明时必须拒绝审结")
	}
	request.Comment = "确认当前判断"
	request.Decision = "automatic"
	if _, err := ResolveBacktestReview(root, "diagnose", request); err == nil {
		t.Fatal("未知复核结论必须拒绝")
	}
}
