package gate

import (
	"strings"
	"testing"
)

func TestGateAdvisorPolicyDetectsHighRiskChanges(t *testing.T) {
	tests := []struct {
		name   string
		file   string
		patch  string
		expect string
	}{
		{name: "transaction", file: "src/order.go", patch: "+ func commitOrder()", expect: "transaction"},
		{name: "idempotency", file: "src/order.go", patch: "+ idempotencyKey := request.ID", expect: "idempotency"},
		{name: "snake case idempotency", file: "src/order.go", patch: "+ verify_idempotency_key(key)", expect: "idempotency"},
		{name: "money", file: "src/price.go", patch: "+ discount := price * percent", expect: "money"},
		{name: "authorization", file: "src/auth.go", patch: "+ permission := currentUser.CanWrite()", expect: "authorization"},
		{name: "oauth token", file: "src/auth.go", patch: "+ oauthToken := request.Header.Get(\"Authorization\")", expect: "authorization"},
		{name: "jwt token", file: "src/auth.go", patch: "+ JWTToken := issueToken()", expect: "authorization"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			patch := advisorAddedPatch(test.file, test.patch[1:])
			policy := gateAdvisorPolicy(map[string]any{"files": []string{test.file}}, patch, false)
			if !strings.Contains(strings.Join(policy.Triggers, ","), test.expect) {
				t.Fatalf("没有命中 %s：%v", test.expect, policy.Triggers)
			}
		})
	}
}

func TestGateAdvisorIgnoresUnchangedContext(t *testing.T) {
	patch := "diff --git a/src/service.go b/src/service.go\n" +
		"--- a/src/service.go\n+++ b/src/service.go\n@@ -1 +1,2 @@\n" +
		" price from an unchanged context line\n+ordinary documentation\n"
	if policy := gateAdvisorPolicy(map[string]any{"files": []string{"src/service.go"}}, patch, false); len(policy.Triggers) != 0 {
		t.Fatalf("未变更上下文不应触发 Advisor：%v", policy.Triggers)
	}
}

func TestGateAdvisorDetectsRemovedRiskCode(t *testing.T) {
	tests := []struct {
		name   string
		line   string
		expect string
	}{
		{name: "transaction", line: "return transaction.Commit()", expect: "transaction"},
		{name: "idempotency", line: "return verify_idempotency_key(key)", expect: "idempotency"},
		{name: "money", line: "return discount * price", expect: "money"},
		{name: "authorization", line: "permission := currentUser.CanWrite()", expect: "authorization"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			patch := advisorRemovedPatch("src/service.go", test.line)
			policy := gateAdvisorPolicy(
				map[string]any{"files": []string{"src/service.go"}}, patch, false,
			)
			if !strings.Contains(strings.Join(policy.Triggers, ","), test.expect) {
				t.Fatalf("删除风险代码没有命中 %s：%v", test.expect, policy.Triggers)
			}
		})
	}
	ordinary := advisorRemovedPatch("src/service.go", "return result")
	if policy := gateAdvisorPolicy(
		map[string]any{"files": []string{"src/service.go"}}, ordinary, false,
	); len(policy.Triggers) != 0 {
		t.Fatalf("普通删除不应触发 Advisor：%v", policy.Triggers)
	}
}

func TestGateAdvisorIgnoresDocumentationTerms(t *testing.T) {
	patch := advisorAddedPatch("README.md", "authorization permission price transaction")
	scope := map[string]any{"files": []string{"README.md"}}
	if policy := gateAdvisorPolicy(scope, patch, false); len(policy.Triggers) != 0 {
		t.Fatalf("文档中的风险词语不应自动触发 Advisor：%v", policy.Triggers)
	}
	policy := gateAdvisorPolicy(scope, patch, true)
	if len(policy.Triggers) != 1 || policy.Triggers[0] != "user_requested" {
		t.Fatalf("显式请求应绕过文档过滤：%v", policy.Triggers)
	}
}

func advisorAddedPatch(file, line string) string {
	return "diff --git a/" + file + " b/" + file + "\n" +
		"--- /dev/null\n+++ b/" + file + "\n@@ -0,0 +1 @@\n+" + line + "\n"
}

func advisorRemovedPatch(file, line string) string {
	return "diff --git a/" + file + " b/" + file + "\n" +
		"--- a/" + file + "\n+++ b/" + file + "\n@@ -1 +0,0 @@\n-" + line + "\n"
}
