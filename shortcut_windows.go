//go:build windows

package main

import (
	"fmt"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"
)

var (
	ole32            = syscall.NewLazyDLL("ole32.dll")
	coInitializeEx   = ole32.NewProc("CoInitializeEx")
	coUninitialize   = ole32.NewProc("CoUninitialize")
	coCreateInstance = ole32.NewProc("CoCreateInstance")

	clsidShellLink  = comID(0x00021401)
	iidShellLinkW   = comID(0x000214f9)
	iidPersistFile  = comID(0x0000010b)
	minimizedWindow = uintptr(7) // SW_SHOWMINNOACTIVE
)

// comID is one of Windows' own interface ids, which share their end.
func comID(first uint32) *syscall.GUID {
	return &syscall.GUID{Data1: first, Data4: [8]byte{0xc0, 0, 0, 0, 0, 0, 0, 0x46}}
}

// comObject is a COM object: a pointer to its list of methods.
type comObject struct{ methods *[21]uintptr }

// The methods used here, by their place in that list.
const (
	queryInterface      = 0
	release             = 2
	setDescription      = 7  // IShellLinkW
	setWorkingDirectory = 9  // IShellLinkW
	setArguments        = 11 // IShellLinkW
	setShowCmd          = 15 // IShellLinkW
	setPath             = 20 // IShellLinkW
	save                = 6  // IPersistFile
)

// call runs one method. The directive keeps what the arguments point at
// alive, and in one place, until it returns.
//
//go:uintptrescapes
func (o *comObject) call(method int, args ...uintptr) error {
	hr, _, _ := syscall.SyscallN(o.methods[method], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	return comError(hr)
}

// comError is the error in a COM result, whose high bit marks one.
func comError(hr uintptr) error {
	if int32(hr) < 0 {
		return fmt.Errorf("Windows answered 0x%08x", uint32(hr))
	}
	return nil
}

// saveShortcut makes a shortcut that runs target with args in a
// minimized window. Windows' script object for this can't write a name
// outside the system's own alphabet, so this asks the shell itself.
func saveShortcut(link, target, args string) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	const apartmentThreaded, inProcess = 2, 1
	if hr, _, _ := coInitializeEx.Call(0, apartmentThreaded); comError(hr) == nil {
		defer coUninitialize.Call()
	}
	var shell, file *comObject
	hr, _, _ := coCreateInstance.Call(uintptr(unsafe.Pointer(clsidShellLink)), 0, inProcess,
		uintptr(unsafe.Pointer(iidShellLinkW)), uintptr(unsafe.Pointer(&shell)))
	if err := comError(hr); err != nil {
		return err
	}
	defer shell.call(release)
	for _, set := range []struct {
		method int
		value  string
	}{
		{setPath, target},
		{setArguments, args},
		{setWorkingDirectory, filepath.Dir(target)},
		{setDescription, "Starts EveSynapse and opens it in the browser"},
	} {
		value, err := syscall.UTF16PtrFromString(set.value)
		if err != nil {
			return err
		}
		if err := shell.call(set.method, uintptr(unsafe.Pointer(value))); err != nil {
			return err
		}
	}
	if err := shell.call(setShowCmd, minimizedWindow); err != nil {
		return err
	}
	if err := shell.call(queryInterface, uintptr(unsafe.Pointer(iidPersistFile)), uintptr(unsafe.Pointer(&file))); err != nil {
		return err
	}
	defer file.call(release)
	name, err := syscall.UTF16PtrFromString(link)
	if err != nil {
		return err
	}
	return file.call(save, uintptr(unsafe.Pointer(name)), 1)
}
