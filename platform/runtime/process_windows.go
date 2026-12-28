//go:build windows

package runtime

import (
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func configureShell(command *exec.Cmd, shell, commandLine string) {
	command.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP,
		CmdLine:       syscall.EscapeArg(shell) + ` /D /S /C "` + commandLine + `"`,
	}
}

func configureChild(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

func killTree(command *exec.Cmd) {
	if command.Process == nil {
		return
	}
	root := uint32(command.Process.Pid)
	descendants := windowsDescendantHandles(root)
	defer func() {
		for _, handle := range descendants {
			_ = windows.CloseHandle(handle)
		}
	}()
	_ = command.Process.Kill()
	for _, handle := range descendants {
		_ = windows.TerminateProcess(handle, 1)
	}
}

func windowsDescendantHandles(root uint32) []windows.Handle {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snapshot)

	children := map[uint32][]uint32{}
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	if err := windows.Process32First(snapshot, &entry); err != nil {
		return nil
	}
	for {
		children[entry.ParentProcessID] = append(children[entry.ParentProcessID], entry.ProcessID)
		if err := windows.Process32Next(snapshot, &entry); err != nil {
			break
		}
	}

	visited := map[uint32]bool{root: true}
	var pids []uint32
	var visit func(uint32)
	visit = func(parent uint32) {
		for _, child := range children[parent] {
			if visited[child] {
				continue
			}
			visited[child] = true
			visit(child)
			pids = append(pids, child)
		}
	}
	visit(root)
	result := make([]windows.Handle, 0, len(pids))
	for _, pid := range pids {
		handle, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, pid)
		if err == nil {
			result = append(result, handle)
		}
	}
	return result
}
