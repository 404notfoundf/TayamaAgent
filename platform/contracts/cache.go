package contracts

import (
	"os"
	"path/filepath"
	"strings"
)

const CacheDirEnv = "TAYAMA_CACHE_DIR"

// CacheRoot returns the shared cache root for locks and regenerated tool
// copies. TAYAMA_CACHE_DIR must be absolute so processes in different working
// directories resolve the same cache.
func CacheRoot() (string, error) {
	override := strings.TrimSpace(os.Getenv(CacheDirEnv))
	if override != "" {
		if !filepath.IsAbs(override) {
			return "", Errorf("%s 必须是绝对路径：%s", CacheDirEnv, override)
		}
		return filepath.Clean(override), nil
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", Errorf("无法定位用户缓存目录：%v", err)
	}
	return filepath.Join(cache, "TayamaAgent"), nil
}
