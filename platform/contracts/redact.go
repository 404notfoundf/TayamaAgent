package contracts

import (
	"regexp"
	"strings"
)

var (
	urlCredentialPattern    = regexp.MustCompile(`(?i)(https?://[^/\s:@]+:)[^@\s/]+@`)
	bearerCredentialPattern = regexp.MustCompile(`(?i)(\bBearer[ \t]+)[A-Za-z0-9._~+/-]+=*`)
	basicCredentialPattern  = regexp.MustCompile(`(?i)(\bBasic[ \t]+)[A-Za-z0-9+/]{8,}=*`)
	knownTokenPattern       = regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{16,}|gh[pousr]_[A-Za-z0-9]{20,}|AKIA[0-9A-Z]{16})\b`)
	privateKeyPattern       = regexp.MustCompile(`(?s)-----BEGIN (?:[A-Z0-9 ]+ )?PRIVATE KEY-----.*?-----END (?:[A-Z0-9 ]+ )?PRIVATE KEY-----`)
)

var secretPatterns = []struct {
	pattern *regexp.Regexp
	replace string
}{
	{urlCredentialPattern, "${1}[REDACTED]@"},
	{bearerCredentialPattern, "${1}[REDACTED]"},
	{basicCredentialPattern, "${1}[REDACTED]"},
	{knownTokenPattern, "[REDACTED]"},
	{privateKeyPattern, "[REDACTED PRIVATE KEY]"},
}

var credentialAssignmentPattern = regexp.MustCompile(
	`(?i)((?:^|[^A-Za-z0-9_])["']?)([A-Za-z_][A-Za-z0-9_.-]*)(["']?[ \t]*[:=][ \t]*)(([fFrRbBuU]{0,2}"[^"\r\n]*")|([fFrRbBuU]{0,2}'[^'\r\n]*')|([^\s"',;}\]]+))`,
)

func RedactText(text string) string {
	for _, item := range secretPatterns {
		text = item.pattern.ReplaceAllString(text, item.replace)
	}
	return redactAssignments(text)
}

func ContainsCredential(text string) bool {
	if ContainsUnambiguousCredential(text) {
		return true
	}
	for _, parts := range credentialAssignmentPattern.FindAllStringSubmatch(text, -1) {
		if len(parts) < 8 || !credentialFieldName(parts[2]) {
			continue
		}
		if credentialNonLiteralValue(parts[4]) || credentialTypeValue(parts[3], parts[4]) ||
			credentialPlaceholderName(parts[2]) ||
			credentialVariableReference(parts[2], parts[4]) ||
			credentialPermissionValue(parts[2], parts[4]) {
			continue
		}
		value := strings.Trim(parts[4], `"'`)
		if len(value) >= credentialMinimum(parts[2]) &&
			!credentialReference(value) && !credentialPlaceholder(value) &&
			!authorizationSchemeValue(parts[2], value) {
			return true
		}
	}
	return false
}

func ContainsUnambiguousCredential(text string) bool {
	if knownTokenPattern.MatchString(text) || privateKeyPattern.MatchString(text) {
		return true
	}
	for _, pattern := range []*regexp.Regexp{urlCredentialPattern, bearerCredentialPattern, basicCredentialPattern} {
		for _, match := range pattern.FindAllString(text, -1) {
			value := credentialValue(match)
			if value != "" && !credentialReference(value) && !credentialTokenPlaceholder(value) {
				return true
			}
		}
	}
	return false
}

func redactAssignments(text string) string {
	return credentialAssignmentPattern.ReplaceAllStringFunc(text, func(match string) string {
		parts := credentialAssignmentPattern.FindStringSubmatch(match)
		if len(parts) < 8 || !credentialFieldName(parts[2]) {
			return match
		}
		value := parts[4]
		if credentialNonLiteralValue(value) || credentialTypeValue(parts[3], value) ||
			credentialPlaceholderName(parts[2]) ||
			credentialVariableReference(parts[2], value) ||
			credentialPermissionValue(parts[2], value) {
			return match
		}
		quote := ""
		inner := value
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			quote = value[:1]
			inner = value[1 : len(value)-1]
		}
		if len(inner) < credentialMinimum(parts[2]) ||
			credentialReference(inner) || credentialPlaceholder(inner) ||
			authorizationSchemeValue(parts[2], inner) {
			return match
		}
		prefix := match[:len(match)-len(value)]
		return prefix + quote + "[REDACTED]" + quote
	})
}

func credentialFieldName(name string) bool {
	return credentialFieldSuffix(name) != ""
}

func credentialFieldSuffix(name string) string {
	compact := strings.ToLower(strings.TrimSpace(name))
	compact = strings.NewReplacer("_", "", "-", "", ".", "", ":", "").Replace(compact)
	if compact == "" {
		return ""
	}
	if strings.Contains(compact, "mustchange") {
		return ""
	}
	for _, suffix := range []string{
		"secretaccesskey", "accesskeyid", "accesskey", "apikey",
		"privatekey", "secretkey", "accesstoken", "refreshtoken",
		"clientsecret", "password", "passwd", "setcookie",
		"authorization", "credential", "credentials", "cookie",
		"secret",
	} {
		if strings.HasSuffix(compact, suffix) {
			return suffix
		}
	}
	if !strings.HasSuffix(compact, "token") {
		return ""
	}
	return "token"
}

func credentialNonLiteralValue(value string) bool {
	trimmed := strings.TrimSpace(value)
	if strings.HasPrefix(trimmed, "=") || strings.HasPrefix(trimmed, "<") ||
		strings.HasPrefix(trimmed, ">") || strings.HasPrefix(trimmed, "{") ||
		strings.HasPrefix(trimmed, "[") {
		return true
	}
	if len(trimmed) <= 3 && strings.Trim(trimmed, "0123456789") == "" {
		return true
	}
	switch strings.ToLower(trimmed) {
	case "true", "false", "null", "undefined":
		return true
	}
	return strings.HasPrefix(trimmed, "!")
}

func credentialPermissionValue(name, value string) bool {
	if !strings.EqualFold(strings.TrimSpace(strings.Trim(name, `"'`)), "id-token") {
		return false
	}
	switch strings.ToLower(strings.Trim(strings.TrimSpace(value), `"'`)) {
	case "read", "write", "none":
		return true
	default:
		return false
	}
}

func credentialTypeValue(separator, value string) bool {
	trimmed := strings.TrimSpace(value)
	if strings.ContainsAny(trimmed, `"'`) {
		return false
	}
	operator := strings.Trim(strings.TrimSpace(separator), `"'`)
	if strings.Contains(operator, "=") || !strings.HasPrefix(operator, ":") {
		return false
	}
	trimmed = strings.ToLower(strings.TrimRight(trimmed, `),;[]`))
	switch trimmed {
	case "str", "string", "bool", "boolean", "int", "integer", "float", "number",
		"any", "unknown", "none", "null":
		return true
	default:
		return false
	}
}

func credentialPlaceholderName(name string) bool {
	lower := strings.ToLower(name)
	for _, marker := range []string{
		"test", "mock", "fake", "dummy", "fixture", "example", "demo",
	} {
		if strings.HasPrefix(lower, marker) {
			return true
		}
	}
	runes := []rune(name)
	for index := 1; index < len(runes); index++ {
		if runes[index-1] >= 'a' && runes[index-1] <= 'z' &&
			runes[index] >= 'A' && runes[index] <= 'Z' {
			word := strings.ToLower(string(runes[index:]))
			for _, marker := range []string{"test", "mock", "fake", "dummy", "fixture", "example", "demo"} {
				if strings.HasPrefix(word, marker) {
					return true
				}
			}
		}
	}
	return false
}

func credentialVariableReference(name, value string) bool {
	compact := func(text string) string {
		text = strings.ToLower(strings.Trim(strings.TrimSpace(text), `"'`))
		return strings.NewReplacer("_", "", "-", "", ".", "", ":", "").Replace(text)
	}
	suffix := credentialFieldSuffix(name)
	candidate := compact(value)
	if suffix != "" && strings.HasSuffix(candidate, suffix) {
		return true
	}
	return strings.HasSuffix(compact(name), "token") && strings.HasSuffix(candidate, "token")
}

func credentialMinimum(name string) int {
	compact := strings.NewReplacer("_", "", "-", "", ".", "", ":", "").
		Replace(strings.ToLower(strings.TrimSpace(name)))
	if compact == "token" {
		return 16
	}
	return 1
}

func authorizationSchemeValue(name, value string) bool {
	if !strings.HasSuffix(strings.ToLower(name), "authorization") {
		return false
	}
	scheme := strings.ToLower(strings.TrimSpace(value))
	if scheme == "bearer" || scheme == "basic" {
		return true
	}
	scheme, rest, found := strings.Cut(scheme, " ")
	if !found || (scheme != "bearer" && scheme != "basic") {
		return false
	}
	return credentialReference(rest) || credentialTokenPlaceholder(rest)
}

func credentialReference(value string) bool {
	lower := strings.ToLower(strings.TrimSpace(value))
	for _, prefix := range []string{
		"$", "%", "{{", "os.getenv", "os.environ", "process.env", "config.", "secrets.", "getenv",
	} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return strings.ContainsAny(lower, "()[]{}")
}

func credentialValue(match string) string {
	lower := strings.ToLower(match)
	if strings.HasPrefix(lower, "bearer") || strings.HasPrefix(lower, "basic") {
		parts := strings.Fields(match)
		if len(parts) == 2 {
			return parts[1]
		}
		return ""
	}
	at := strings.LastIndex(match, "@")
	if at < 0 {
		return ""
	}
	colon := strings.LastIndex(match[:at], ":")
	if colon < 0 {
		return ""
	}
	return match[colon+1 : at]
}

func credentialPlaceholder(value string) bool {
	lower := strings.ToLower(strings.Trim(strings.TrimSpace(value), "`\"'"))
	if strings.Contains(strings.ReplaceAll(lower, "_", "-"), "change-me") || lower == "changeme" {
		return true
	}
	for _, character := range lower {
		if character > 127 {
			return true
		}
	}
	switch lower {
	case "", "[redacted]", "redacted", "token", "bearer", "header", "access",
		"credential", "credentials", "input", "output", "request", "response":
		return true
	}
	for _, prefix := range []string{
		"example-", "example_", "dummy-", "dummy_", "fake-", "fake_",
		"mock-", "mock_", "placeholder-", "placeholder_", "not-a-real-",
		"replace-with-", "replace_with_", "your-", "your_", "sk-your-", "sk-your_",
		"ci-smoke-", "smoke-test-",
	} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	if strings.HasPrefix(lower, "test-") &&
		(strings.Contains(lower, "token") || strings.Contains(lower, "secret") || strings.Contains(lower, "key")) {
		return true
	}
	return strings.Contains(lower, "not-a-real-") ||
		strings.HasSuffix(lower, "_session") || strings.HasSuffix(lower, "-session")
}

func credentialTokenPlaceholder(value string) bool {
	lower := strings.ToLower(strings.Trim(strings.TrimSpace(value), "`\"'"))
	normalized := strings.TrimRight(lower, "=")
	switch normalized {
	case "password", "passwd", "pass", "secret", "invalid", "wrong", "missing",
		"none", "error":
		return true
	}
	if strings.HasSuffix(normalized, "-token") || strings.HasSuffix(normalized, "_token") ||
		strings.HasSuffix(normalized, "-key") || strings.HasSuffix(normalized, "_key") {
		return true
	}
	return credentialPlaceholder(value)
}
