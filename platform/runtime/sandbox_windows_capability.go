//go:build windows

package runtime

import (
	"fmt"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const toolCapabilityName = "TayamaAgent.Gate.Tools.v1"

var internetCapabilitySIDs = []string{
	"S-1-15-3-1", // internetClient
	"S-1-15-3-2", // internetClientServer
}

var (
	kernelbaseDLL            = windows.NewLazySystemDLL("kernelbase.dll")
	procDeriveCapabilitySIDs = kernelbaseDLL.NewProc("DeriveCapabilitySidsFromName")
	toolCapability           capabilityCache
	networkCapabilities      capabilityListCache
)

type capabilityCache struct {
	once    sync.Once
	sid     *windows.SID
	sidText string
	storage []byte
	err     error
}

type capabilityListCache struct {
	once sync.Once
	sids []*windows.SID
	err  error
}

func gateToolCapability() (*windows.SID, string, error) {
	toolCapability.once.Do(func() {
		toolCapability.sid, toolCapability.sidText, toolCapability.storage, toolCapability.err = deriveToolCapability()
	})
	return toolCapability.sid, toolCapability.sidText, toolCapability.err
}

func appContainerNetworkCapabilities() ([]*windows.SID, error) {
	networkCapabilities.once.Do(func() {
		for _, value := range internetCapabilitySIDs {
			sid, err := windows.StringToSid(value)
			if err != nil {
				networkCapabilities.err = fmt.Errorf("无法生成网络 capability %s：%w", value, err)
				networkCapabilities.sids = nil
				return
			}
			networkCapabilities.sids = append(networkCapabilities.sids, sid)
		}
	})
	return networkCapabilities.sids, networkCapabilities.err
}

func deriveToolCapability() (*windows.SID, string, []byte, error) {
	if err := procDeriveCapabilitySIDs.Find(); err != nil {
		return nil, "", nil, fmt.Errorf("文件 capability API 不可用：%w", err)
	}
	name, err := windows.UTF16PtrFromString(toolCapabilityName)
	if err != nil {
		return nil, "", nil, err
	}
	var groupSIDs, capabilitySIDs **windows.SID
	var groupCount, capabilityCount uint32
	result, _, callErr := procDeriveCapabilitySIDs.Call(
		uintptr(unsafe.Pointer(name)),
		uintptr(unsafe.Pointer(&groupSIDs)),
		uintptr(unsafe.Pointer(&groupCount)),
		uintptr(unsafe.Pointer(&capabilitySIDs)),
		uintptr(unsafe.Pointer(&capabilityCount)),
	)
	defer freeSIDPointers(groupSIDs, groupCount)
	defer freeSIDPointers(capabilitySIDs, capabilityCount)
	if result == 0 {
		if callErr == syscall.Errno(0) {
			callErr = fmt.Errorf("未知错误")
		}
		return nil, "", nil, fmt.Errorf("无法生成工具 capability：%v", callErr)
	}
	if capabilitySIDs == nil || capabilityCount == 0 {
		return nil, "", nil, fmt.Errorf("系统没有为工具 capability 生成 SID")
	}
	items := unsafe.Slice(capabilitySIDs, int(capabilityCount))
	source := items[0]
	sid, storage, err := copyWindowsSID(source)
	if err != nil {
		return nil, "", nil, err
	}
	return sid, sid.String(), storage, nil
}

func copyWindowsSID(source *windows.SID) (*windows.SID, []byte, error) {
	length := windows.GetLengthSid(source)
	if length == 0 {
		return nil, nil, fmt.Errorf("系统返回了无效 SID")
	}
	storage := make([]byte, length)
	target := (*windows.SID)(unsafe.Pointer(&storage[0]))
	if err := windows.CopySid(length, target, source); err != nil {
		return nil, nil, fmt.Errorf("无法复制工具 capability SID：%w", err)
	}
	return target, storage, nil
}

func freeSIDPointers(pointer **windows.SID, count uint32) {
	if pointer == nil {
		return
	}
	items := unsafe.Slice(pointer, int(count))
	for _, item := range items {
		if item != nil {
			_, _ = windows.LocalFree(windows.Handle(unsafe.Pointer(item)))
		}
	}
	_, _ = windows.LocalFree(windows.Handle(unsafe.Pointer(pointer)))
}
