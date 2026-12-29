package evaluation

import (
	"os"

	"tayamaagent.local/platform/contracts"
)

const (
	MaxBacktestMetadataBytes int64 = 1 << 20
	MaxBacktestArtifactBytes int64 = 4 << 20
	MaxBacktestAssetBytes    int64 = 16 << 20
	MaxBacktestReportBytes   int64 = 64 << 20
)

// ReadBacktestMetadataAtRoot reads a case metadata file without leaving root.
func ReadBacktestMetadataAtRoot(root *os.Root, relative string) ([]byte, error) {
	return readBacktestFileAtRoot(root, relative, MaxBacktestMetadataBytes)
}

// ReadBacktestObjectAtRoot reads a model result file without leaving root.
func ReadBacktestObjectAtRoot(root *os.Root, relative string) (map[string]any, error) {
	data, err := readBacktestFileAtRoot(root, relative, MaxBacktestArtifactBytes)
	if err != nil {
		return nil, err
	}
	return contracts.DecodeStrictObject(data)
}

func readBacktestFileAtRoot(root *os.Root, relative string, maxBytes int64) ([]byte, error) {
	data, truncated, err := contracts.ReadRegularFileAtRoot(root, relative, maxBytes)
	if err != nil {
		return nil, err
	}
	if truncated {
		return nil, contracts.Errorf("%s 超过大小上限 %d 字节", relative, maxBytes)
	}
	return data, nil
}
