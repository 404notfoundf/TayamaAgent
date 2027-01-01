package gate

import (
	"context"
	"sync"
	"time"

	agentruntime "tayamaagent.local/platform/runtime"
)

type scriptGateJob struct {
	ID             string
	Command        string
	Prepare        string
	Ranges         any
	SkipReason     string
	TimeoutSeconds float64
	Required       bool
	Areas          []string
	Custom         bool
	ObservedArea   string
	Materialize    func(context.Context) (*agentruntime.CacheDirectoryLease, error)
	Check          func(workspace string) string
}

type gateCheckMetadata struct {
	Required     bool
	Areas        []string
	Custom       bool
	ObservedArea string
}

func (job scriptGateJob) metadata() gateCheckMetadata {
	return gateCheckMetadata{
		Required: job.Required, Areas: append([]string(nil), job.Areas...),
		Custom: job.Custom, ObservedArea: job.ObservedArea,
	}
}

func remainingSeconds(deadline time.Time) float64 {
	return time.Until(deadline).Seconds()
}

func gateJobDeadline(now time.Time, limit float64, overall time.Time) time.Time {
	deadline := now.Add(time.Duration(limit * float64(time.Second)))
	if deadline.After(overall) {
		return overall
	}
	return deadline
}

func runScriptGateJobs(record *agentruntime.Run, jobs []scriptGateJob, gateSeconds float64, overall time.Time) ([]map[string]any, error) {
	results := make([]map[string]any, len(jobs))
	errs := make([]error, len(jobs))
	var wait sync.WaitGroup
	for index, job := range jobs {
		wait.Add(1)
		go func(index int, job scriptGateJob) {
			defer wait.Done()
			limit := gateSeconds
			if job.TimeoutSeconds > 0 {
				limit = job.TimeoutSeconds
			}
			gateDeadline := gateJobDeadline(time.Now(), limit, overall)
			timeout := remainingSeconds(gateDeadline)
			if job.SkipReason != "" || job.Command == "" || timeout <= 0 {
				results[index], errs[index] = RunCheck(
					"", record, job.ID, job.Command, timeout, job.Ranges,
					job.SkipReason, "", "", job.metadata(),
				)
				return
			}
			workspace := ""
			unavailable := ""
			if job.Materialize == nil {
				unavailable = "没有可用的隔离副本，拒绝执行业务仓命令"
			} else {
				materializeCtx, materializeCancel := context.WithDeadline(
					context.Background(), gateDeadline,
				)
				created, err := job.Materialize(materializeCtx)
				materializeCancel()
				if err != nil {
					unavailable = "无法创建隔离副本：" + err.Error()
				} else {
					workspace = created.Path
					defer created.Close()
					if err := record.Trace("command_isolation", "ok", agentruntime.TraceOptions{
						Tool: job.Command, InputRef: "evidence/replay/manifest.json",
						Detail: "Gate " + job.ID + " 在独立临时副本中执行",
					}); err != nil {
						errs[index] = err
						return
					}
				}
			}
			if unavailable != "" {
				if err := record.Trace("command_isolation", "NOT_RUN", agentruntime.TraceOptions{
					Tool: job.Command, Detail: unavailable,
				}); err != nil {
					errs[index] = err
					return
				}
			}
			if unavailable == "" && job.Check != nil {
				if partial := job.Check(workspace); partial != "" {
					results[index], errs[index] = RunCheck(
						workspace, record, job.ID, job.Command, remainingSeconds(gateDeadline),
						job.Ranges, "", partial, "", job.metadata(),
					)
					return
				}
			}
			if unavailable == "" {
				var err error
				unavailable, err = PrepareWorkspace(
					workspace, record, job.ID, job.Prepare, remainingSeconds(gateDeadline),
				)
				if err != nil {
					errs[index] = err
					return
				}
			}
			results[index], errs[index] = RunCheck(
				workspace, record, job.ID, job.Command, remainingSeconds(gateDeadline),
				job.Ranges, "", "", unavailable, job.metadata(),
			)
		}(index, job)
	}
	wait.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return results, nil
}
