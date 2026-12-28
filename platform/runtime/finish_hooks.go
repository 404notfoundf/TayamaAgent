package runtime

import (
	"path/filepath"
	"sync"

	"tayamaagent.local/platform/contracts"
)

// RunFinishedFunc runs after a completed result has released both the run
// lifecycle lock and the shared run-reference lock.
type RunFinishedFunc func(repoRoot, runID string) error

type runFinishedHook struct {
	id int
	fn RunFinishedFunc
}

var (
	runFinishedHooksMu sync.Mutex
	runFinishedHooks   []runFinishedHook
	nextRunFinishedID  int
)

func AddRunFinishedHook(hook RunFinishedFunc) func() {
	if hook == nil {
		return func() {}
	}
	runFinishedHooksMu.Lock()
	nextRunFinishedID++
	id := nextRunFinishedID
	runFinishedHooks = append(runFinishedHooks, runFinishedHook{id: id, fn: hook})
	runFinishedHooksMu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			runFinishedHooksMu.Lock()
			defer runFinishedHooksMu.Unlock()
			for index, item := range runFinishedHooks {
				if item.id == id {
					runFinishedHooks = append(runFinishedHooks[:index], runFinishedHooks[index+1:]...)
					return
				}
			}
		})
	}
}

func notifyRunFinished(run *Run) error {
	runFinishedHooksMu.Lock()
	hooks := append([]runFinishedHook(nil), runFinishedHooks...)
	runFinishedHooksMu.Unlock()

	repoRoot := filepath.Dir(filepath.Dir(run.Path))
	for _, hook := range hooks {
		if err := hook.fn(repoRoot, run.RunID); err != nil {
			return contracts.Errorf("运行结果已写入，但完成后的关联处理失败：%v", err)
		}
	}
	return nil
}
