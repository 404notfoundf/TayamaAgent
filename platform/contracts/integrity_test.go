package contracts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIntegrityManifestDetectsMissingAndChangedFiles(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "result.json"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteIntegrityManifest(root, "trace.jsonl"); err != nil {
		t.Fatal(err)
	}
	if err := VerifyIntegrityManifest(root); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "result.json"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := VerifyIntegrityManifest(root); err == nil || !strings.Contains(err.Error(), "已变化") {
		t.Fatalf("内容变化未被发现：%v", err)
	}
	if err := os.Remove(filepath.Join(root, "result.json")); err != nil {
		t.Fatal(err)
	}
	if err := VerifyIntegrityManifest(root); err == nil || !strings.Contains(err.Error(), "缺失") {
		t.Fatalf("证据缺失未被发现：%v", err)
	}
}

func TestIntegrityManifestRejectsUnregisteredFiles(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "result.json"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteIntegrityManifest(root); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "extra.txt"), []byte("extra"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := VerifyIntegrityManifest(root); err == nil || !strings.Contains(err.Error(), "未登记") {
		t.Fatalf("未登记文件未被发现：%v", err)
	}
}

func TestIntegrityManifestIgnoresAtomicTemporaryFiles(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "result.json"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".tayama-pending"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteIntegrityManifest(root); err != nil {
		t.Fatal(err)
	}
	if err := VerifyIntegrityManifest(root); err != nil {
		t.Fatalf("原子写入临时文件不应破坏完整性校验：%v", err)
	}
}

func TestIntegrityManifestRejectsSymlinkParent(t *testing.T) {
	root := t.TempDir()
	realDirectory := filepath.Join(root, "real")
	if err := os.Mkdir(realDirectory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realDirectory, "result.json"), []byte("result"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteIntegrityManifest(root); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "result.json"), []byte("result"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(realDirectory); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, realDirectory); err != nil {
		t.Skipf("当前环境不能创建目录符号链接：%v", err)
	}
	if err := VerifyIntegrityManifest(root); err == nil ||
		!strings.Contains(err.Error(), "符号链接") {
		t.Fatalf("完整性校验必须拒绝符号链接父目录：%v", err)
	}
}

func TestIntegrityManifestRejectsSymlinkedManifestAndRoot(t *testing.T) {
	t.Run("manifest", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "result.json"), []byte("result"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := WriteIntegrityManifest(root); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(root, IntegrityFileName))
		if err != nil {
			t.Fatal(err)
		}
		outside := filepath.Join(t.TempDir(), IntegrityFileName)
		if err := os.WriteFile(outside, data, 0o644); err != nil {
			t.Fatal(err)
		}
		manifest := filepath.Join(root, IntegrityFileName)
		if err := os.Remove(manifest); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, manifest); err != nil {
			t.Skipf("当前环境不能创建符号链接：%v", err)
		}
		if err := VerifyIntegrityManifest(root); err == nil ||
			!strings.Contains(err.Error(), "符号链接") {
			t.Fatalf("完整性校验必须拒绝链接清单：%v", err)
		}
	})

	t.Run("root", func(t *testing.T) {
		outside := t.TempDir()
		if err := os.WriteFile(filepath.Join(outside, "result.json"), []byte("result"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := WriteIntegrityManifest(outside); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(t.TempDir(), "root")
		if err := os.Symlink(outside, link); err != nil {
			t.Skipf("当前环境不能创建目录符号链接：%v", err)
		}
		if err := VerifyIntegrityManifest(link); err == nil {
			t.Fatal("完整性校验接受了链接根目录")
		}
		if err := WriteIntegrityManifest(link); err == nil {
			t.Fatal("完整性清单写入接受了链接根目录")
		}
	})
}

func TestContainsCredential(t *testing.T) {
	for _, text := range []string{
		"api_key=secret",
		"OPENAI_API_KEY=plainvalue",
		"AWS_SECRET_ACCESS_KEY=plainvalue",
		"database_password=plainvalue",
		`rememberToken = "plainvalue"`,
		"Authorization: Bearer abc.def",
		"token=abcdefghijklmnop",
		"-----BEGIN PRIVATE KEY-----\nabc\n-----END PRIVATE KEY-----",
	} {
		if !ContainsCredential(text) {
			t.Fatalf("未识别凭据：%s", text)
		}
	}
	if ContainsCredential(`password = os.getenv("PASSWORD")`) {
		t.Fatal("环境变量引用不应被当作明文凭据")
	}
	for _, text := range []string{
		"Bearer test-llm-token",
		`apiKey: "test-llm-token"`,
		`client_secret = "example-secret"`,
		`payload = {"password": "ci-smoke-password-1234"}`,
		`apiKey := strings.TrimSpace(os.Getenv("ETHERSCAN_API_KEY"))`,
		`if apiKey == "" {`,
		`&accountapi.LoginRequest{Login: login, Password: password}`,
		`"apikey":  {apiKey},`,
		`Credentials: clientCredentials,`,
		`remote.Auth.AccessSecret = local.Auth.AccessSecret`,
		`message RegisterRequest { string login = 1; string password = 2; }`,
		`AccessTokenIssuer: issuer, GlobalSecret: fositeSecret, HMACHasher: sha256.New,`,
		`const testSigningSecret = "0123456789abcdef0123456789abcdef"`,
		`CUSTODY_API_TOKEN=replace-with-local-api-token`,
		"受保护调用使用 Bearer Token",
		"Protected Resource Metadata 使用 Bearer header",
		"| `Authorization: Bearer` | 前端显式设置 |",
		`bad.Header.Set("Authorization", "Bearer invalid")`,
		`request.Header.Set("Authorization", "Bearer employee-login-token")`,
		`w.Header().Set("WWW-Authenticate", fmt.Sprintf("Bearer error=\"insufficient_scope\""))`,
		`Config{StorefrontURL: "https://user:password@shop.example.com"}`,
		`$headers = @{ Authorization = "Bearer $env:CUSTODY_API_TOKEN" }`,
		"const showToken = !state.showToken;\nshowToken: false",
		"rememberToken: false\nrememberToken = true",
		`case "toggle-token": {`,
		`{"showToken":false,"hasToken":false,"rememberToken":false}`,
		"permissions:\n  id-token: write",
		"JWT_SECRET=dev-secret-change-me",
		"from fastapi.security import HTTPBearer\r\nfrom app.models import User",
		"# oauth | bearer\r\naccess_token_encrypted: Mapped[str]",
		"bearer_token: str = \"\"\nhas_token: boolean\naccess_token: string",
		`headers={"Authorization": f"Bearer {access_token}"}`,
		`return { access_token: DEMO_TOKEN, user: DEMO_USER }`,
		"DEEPSEEK_API_KEY=sk-your-key",
		`DEMO_TOKEN = "demo.eyJzdWIiOiIxIn0.demo"`,
	} {
		if ContainsCredential(text) {
			t.Fatalf("测试占位值不应阻断回放：%s", text)
		}
	}
}

func TestRedactionCoversPrefixedCredentialFields(t *testing.T) {
	text := strings.Join([]string{
		"OPENAI_API_KEY=plainvalue",
		"AWS_SECRET_ACCESS_KEY=plainvalue",
		"database_password=plainvalue",
		`{"openai_api_key":"plainvalue","aws_secret_access_key":"plainvalue","db_password":"plainvalue","max_tokens":42}`,
		"const showToken = !state.showToken;\nshowToken: false",
		"rememberToken: false\nrememberToken = true",
		`case "toggle-token": {`,
		"permissions:\n  id-token: write",
		"JWT_SECRET=dev-secret-change-me",
		`DEMO_TOKEN = "demo.eyJzdWIiOiIxIn0.demo"`,
	}, "\n")
	redacted := RedactText(text)
	for _, secret := range []string{"plainvalue"} {
		if strings.Contains(redacted, secret) {
			t.Fatalf("前缀凭据字段仍含明文：%s", redacted)
		}
	}
	if !strings.Contains(redacted, `"max_tokens":42`) {
		t.Fatalf("非凭据字段被误脱敏：%s", redacted)
	}
	if !strings.Contains(redacted, "const showToken = !state.showToken;\nshowToken: false") {
		t.Fatalf("界面 Token 状态被误脱敏：%s", redacted)
	}
	if !strings.Contains(redacted, "rememberToken: false\nrememberToken = true") {
		t.Fatalf("Token 记住开关被误脱敏：%s", redacted)
	}
	if !strings.Contains(redacted, `case "toggle-token": {`) {
		t.Fatalf("Token 分支标签被误脱敏：%s", redacted)
	}
	if !strings.Contains(redacted, "permissions:\n  id-token: write") {
		t.Fatalf("GitHub OIDC 权限被误脱敏：%s", redacted)
	}
	if !strings.Contains(redacted, "JWT_SECRET=dev-secret-change-me") {
		t.Fatalf("显式 change-me 占位值被误脱敏：%s", redacted)
	}
	if !strings.Contains(redacted, `DEMO_TOKEN = "demo.eyJzdWIiOiIxIn0.demo"`) {
		t.Fatalf("显式 demo 占位值被误脱敏：%s", redacted)
	}
	sensitive := RedactText(`rememberToken = "plainvalue"`)
	if strings.Contains(sensitive, "plainvalue") || !strings.Contains(sensitive, "[REDACTED]") {
		t.Fatalf("凭据字段中的字符串值未脱敏：%s", sensitive)
	}

	value := RedactObject(map[string]any{
		"openai_api_key":        "plainvalue",
		"aws_secret_access_key": "plainvalue",
		"db_password":           "plainvalue",
		"max_tokens":            42,
		"showToken":             false,
		"rememberToken":         false,
	}).(map[string]any)
	for _, key := range []string{"openai_api_key", "aws_secret_access_key", "db_password"} {
		if value[key] != "[REDACTED]" {
			t.Fatalf("嵌套字段 %s 未脱敏：%v", key, value)
		}
	}
	if value["max_tokens"] != 42 {
		t.Fatalf("嵌套非凭据字段被误脱敏：%v", value)
	}
	if value["showToken"] != false {
		t.Fatalf("嵌套 Token 状态字段被误脱敏：%v", value)
	}
	if value["rememberToken"] != false {
		t.Fatalf("嵌套 Token 开关被误脱敏：%v", value)
	}
}
