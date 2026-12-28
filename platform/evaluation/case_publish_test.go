package evaluation

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tayamaagent.local/platform/contracts"
)

func TestPublishCaseDirectoryFailureIsInvisibleAndRetryable(t *testing.T) {
	root := filepath.Join(t.TempDir(), "cases")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	before, err := DatasetHash(root)
	if err != nil {
		t.Fatal(err)
	}
	target, err := PublishCaseDirectory(root, "retry-case", func(stage string) error {
		if err := os.WriteFile(filepath.Join(stage, "partial.txt"), []byte("partial"), 0o644); err != nil {
			return err
		}
		return errors.New("模拟构建失败")
	})
	if err == nil || target != "" {
		t.Fatalf("构建失败不应发布 Case：target=%q err=%v", target, err)
	}
	if _, err := os.Lstat(filepath.Join(root, "retry-case")); !os.IsNotExist(err) {
		t.Fatalf("失败构建留下了最终目录：%v", err)
	}
	after, err := DatasetHash(root)
	if err != nil {
		t.Fatal(err)
	}
	if before != after {
		t.Fatalf("暂存目录改变了数据集哈希：%s != %s", before, after)
	}

	target, err = PublishCaseDirectory(root, "retry-case", publishTestCase("complete"))
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(target, "value.txt"))
	if err != nil || string(body) != "complete" {
		t.Fatalf("重试没有发布完整 Case：body=%q err=%v", body, err)
	}
	if err := contracts.VerifyIntegrityManifest(target); err != nil {
		t.Fatal(err)
	}
}

func TestPublishCaseDirectorySerializesSameName(t *testing.T) {
	root := filepath.Join(t.TempDir(), "cases")
	entered := make(chan struct{})
	release := make(chan struct{})
	first := make(chan error, 1)
	go func() {
		_, err := PublishCaseDirectory(root, "same-case", func(stage string) error {
			close(entered)
			<-release
			return publishTestCase("first")(stage)
		})
		first <- err
	}()
	<-entered

	secondBuilt := make(chan struct{}, 1)
	second := make(chan error, 1)
	go func() {
		_, err := PublishCaseDirectory(root, "same-case", func(stage string) error {
			secondBuilt <- struct{}{}
			return publishTestCase("second")(stage)
		})
		second <- err
	}()
	select {
	case err := <-second:
		t.Fatalf("同名的第二个发布未等待锁：%v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if err := <-second; err == nil || !strings.Contains(err.Error(), "已存在") {
		t.Fatalf("同名并发发布应被拒绝：%v", err)
	}
	select {
	case <-secondBuilt:
		t.Fatal("已存在 Case 不应进入构建阶段")
	default:
	}
}

func publishTestCase(value string) func(string) error {
	return func(stage string) error {
		if err := os.WriteFile(filepath.Join(stage, "value.txt"), []byte(value), 0o644); err != nil {
			return err
		}
		return contracts.WriteIntegrityManifest(stage)
	}
}
