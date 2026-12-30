package repocontext

import (
	"context"

	contracts "tayamaagent.local/platform/contracts"
	agentruntime "tayamaagent.local/platform/runtime"
)

// BuildAndWrite builds the pack and stores the manifest and excerpts under the
// run evidence directory so the existing integrity manifest covers them.
func BuildAndWrite(
	ctx context.Context,
	root string,
	run *agentruntime.Run,
	options Options,
) (Manifest, error) {
	if run == nil {
		return Manifest{}, contracts.Errorf("上下文运行记录不能为空")
	}
	manifest, err := Build(ctx, root, options)
	if err != nil {
		return Manifest{}, err
	}
	files := []agentruntime.RunFile{}
	for _, item := range manifest.Results {
		files = append(files, agentruntime.RunFile{
			Path: item.EvidenceRef, Data: item.excerpt, Mode: 0o644,
		})
	}
	manifestBody, err := contracts.MarshalRedactedJSON(manifest)
	if err != nil {
		return Manifest{}, contracts.Errorf("无法编码上下文清单：%v", err)
	}
	files = append(files, agentruntime.RunFile{
		Path: packRef, Data: manifestBody, Mode: 0o644,
	})
	if err := run.WriteFiles(files); err != nil {
		return Manifest{}, err
	}
	return manifest, nil
}
