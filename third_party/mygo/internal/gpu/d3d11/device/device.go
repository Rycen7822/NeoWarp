//go:build windows

// Package device creates Direct3D 11 devices: the device of package d3d11's
// renderer, and that of the Windows backend, which shows the controls of
// windows with a material through DirectComposition without the renderer.
// It depends on nothing of MyGo, so apps that draw no native UI link none
// of the renderer.
package device

import (
	"fmt"
	"os"
	"strings"
	"syscall"
	"unsafe"
)

var (
	procD3D11CreateDevice  = syscall.NewLazyDLL(SystemDir() + `\d3d11.dll`).NewProc("D3D11CreateDevice")
	procCreateDXGIFactory1 = syscall.NewLazyDLL(SystemDir() + `\dxgi.dll`).NewProc("CreateDXGIFactory1")
)

// SystemDir returns the system directory, which system DLLs load from,
// never from the application directory or the search path.
func SystemDir() string {
	buf := make([]uint16, 260)
	n, _, _ := syscall.NewLazyDLL("kernel32.dll").NewProc("GetSystemDirectoryW").Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 || int(n) > len(buf) {
		return `C:\Windows\System32`
	}
	return syscall.UTF16ToString(buf[:n])
}

// New creates a Direct3D 11 device and its immediate context, on the GPU
// or, when there is none, with Windows' software rasterizer (WARP), which
// software reports. The caller releases the device and the context.
func New() (device, context uintptr, software bool, err error) {
	if d3d11Mode() == "warp" {
		return create(0, warp)
	}
	return create(0, hardware, warp)
}

// NewOnGPU is New for a device on the GPU only: it fails where New would
// make one with WARP or when MYGO_D3D11_MODE=warp forces WARP rendering.
func NewOnGPU() (device, context uintptr, err error) {
	if d3d11Mode() == "warp" {
		return 0, 0, fmt.Errorf("d3d11: WARP mode explicitly selected")
	}
	device, context, _, err = create(0, hardware)
	return device, context, err
}

func d3d11Mode() string {
	return strings.ToLower(strings.TrimSpace(os.Getenv("MYGO_D3D11_MODE")))
}

// NewForVideo is New for a device that decodes and converts video, as
// Media Foundation's: one that supports Direct3D's video API where the
// GPU has it, else as New.
func NewForVideo() (device, context uintptr, software bool, err error) {
	const videoSupport = 0x800
	if d, c, sw, err := create(videoSupport, hardware, warp); err == nil {
		return d, c, sw, nil
	}
	return create(0, hardware, warp)
}

// The drivers create tries, in order. A device on a given adapter takes
// the driver unknown.
const unknown, hardware, warp = 0, 1, 5

func create(flags uintptr, drivers ...uintptr) (device, context uintptr, software bool, err error) {
	if err := procD3D11CreateDevice.Find(); err != nil {
		return 0, 0, false, err
	}
	levels := []uint32{0xb000, 0xa100, 0xa000} // 11_0, 10_1, 10_0
	const bgraSupport = 0x20
	var hr uintptr
	try := func(adapter, driver uintptr) bool {
		var level uint32
		hr, _, _ = procD3D11CreateDevice.Call(adapter, driver, 0, bgraSupport|flags,
			uintptr(unsafe.Pointer(&levels[0])), uintptr(len(levels)), 7,
			uintptr(unsafe.Pointer(&device)), uintptr(unsafe.Pointer(&level)), uintptr(unsafe.Pointer(&context)))
		return int32(uint32(hr)) >= 0
	}
	for _, driver := range drivers {
		if driver == hardware {
			if adapter := preferredAdapter(); adapter != 0 {
				ok := try(adapter, unknown)
				deviceCall(adapter, release)
				if ok {
					return device, context, false, nil
				}
			}
		}
		if try(0, driver) {
			return device, context, driver == warp, nil
		}
	}
	return 0, 0, false, fmt.Errorf("d3d11: cannot create a device: %#x", uint32(hr))
}

const release = 2 // IUnknown

func preferredAdapter() uintptr {
	if d3d11Mode() == "low_power" {
		if adapter := lowPowerAdapter(); adapter != 0 {
			return adapter
		}
	}
	return displayAdapter()
}

// lowPowerAdapter picks the DXGI minimum-power hardware adapter via
// IDXGIFactory6::EnumAdapterByGpuPreference (matching Rust 0.2.0's
// DXGI_GPU_PREFERENCE_MINIMUM_POWER), skipping software adapters.
func lowPowerAdapter() uintptr {
	if userChoseGPU() || procCreateDXGIFactory1.Find() != nil {
		return 0
	}
	// IID_IDXGIFactory6: c1b6694f-ff09-44a9-b03c-77900a0a1d17
	iidFactory6 := [16]byte{0x4f, 0x69, 0xb6, 0xc1, 0x09, 0xff, 0xa9, 0x44, 0xb0, 0x3c, 0x77, 0x90, 0x0a, 0x0a, 0x1d, 0x17}
	// IID_IDXGIAdapter1: 29038f61-3839-4626-91fd-086879011a05
	iidAdapter1 := [16]byte{0x61, 0x8f, 0x03, 0x29, 0x39, 0x38, 0x26, 0x46, 0x91, 0xfd, 0x08, 0x68, 0x79, 0x01, 0x1a, 0x05}
	var factory uintptr
	if hr, _, _ := procCreateDXGIFactory1.Call(uintptr(unsafe.Pointer(&iidFactory6)), uintptr(unsafe.Pointer(&factory))); int32(uint32(hr)) < 0 {
		return 0
	}
	defer deviceCall(factory, release)
	const enumByPref, getDesc1, gpuPrefMinPower, flagSoftware = 29, 10, 1, 2
	for i := uintptr(0); ; i++ {
		var adapter uintptr
		hr := deviceCall(factory, enumByPref, i, gpuPrefMinPower, uintptr(unsafe.Pointer(&iidAdapter1)), uintptr(unsafe.Pointer(&adapter)))
		if int32(uint32(hr)) < 0 || adapter == 0 {
			return 0
		}
		var desc struct { // DXGI_ADAPTER_DESC1
			description                 [128]uint16
			vendor, device, subSys, rev uint32
			video, system, shared       uintptr
			luid                        uint64
			flags                       uint32
		}
		ok := int32(uint32(deviceCall(adapter, getDesc1, uintptr(unsafe.Pointer(&desc))))) >= 0
		if ok && desc.flags&flagSoftware == 0 {
			return adapter
		}
		deviceCall(adapter, release)
	}
}

// displayAdapter returns the adapter that shows the primary display, which
// the caller releases, or 0 to let Windows choose as it would.
//
// Windows' choice may not be the GPU the monitors are on: a desktop with
// both an integrated GPU and a discrete one the monitors plug into can
// get the integrated GPU, whose frames DWM then copies to the other, and
// some drivers show the copies in garbled colors. Drawing on the GPU of
// the display needs no copy. On a laptop whose display is on the
// integrated GPU, that is the GPU Windows picks anyway. Where the user
// chose a GPU for the app in Windows' graphics settings, it is theirs.
func displayAdapter() uintptr {
	if userChoseGPU() || procCreateDXGIFactory1.Find() != nil {
		return 0
	}
	iid := [16]byte{0x78, 0xae, 0x0a, 0x77, 0x6f, 0xf2, 0xba, 0x4d, 0xa8, 0x29, 0x25, 0x3c, 0x83, 0xd1, 0xb3, 0x87} // IID_IDXGIFactory1
	var factory uintptr
	if hr, _, _ := procCreateDXGIFactory1.Call(uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&factory))); int32(uint32(hr)) < 0 {
		return 0
	}
	defer deviceCall(factory, release)
	const enumAdapters1, enumOutputs, outputGetDesc = 12, 7, 7 // IDXGIFactory1, IDXGIAdapter, IDXGIOutput
	for i := uintptr(0); ; i++ {
		var adapter uintptr
		if int32(uint32(deviceCall(factory, enumAdapters1, i, uintptr(unsafe.Pointer(&adapter))))) < 0 {
			return 0
		}
		for j := uintptr(0); ; j++ {
			var output uintptr
			if int32(uint32(deviceCall(adapter, enumOutputs, j, uintptr(unsafe.Pointer(&output))))) < 0 {
				break
			}
			var desc struct { // DXGI_OUTPUT_DESC
				deviceName               [32]uint16
				left, top, right, bottom int32
				attachedToDesktop        int32
				rotation                 uint32
				monitor                  uintptr
			}
			ok := int32(uint32(deviceCall(output, outputGetDesc, uintptr(unsafe.Pointer(&desc))))) >= 0
			deviceCall(output, release)
			// The primary display's top left corner is the desktop's origin.
			if ok && desc.attachedToDesktop != 0 && desc.left == 0 && desc.top == 0 {
				return adapter
			}
		}
		deviceCall(adapter, release)
	}
}

// userChoseGPU reports that the user chose the app's GPU in Windows'
// graphics settings: power saving, high performance or a given GPU, any
// GpuPreference but 0, "let Windows decide".
func userChoseGPU() bool {
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	var key syscall.Handle
	if syscall.RegOpenKeyEx(syscall.HKEY_CURRENT_USER, syscall.StringToUTF16Ptr(`Software\Microsoft\DirectX\UserGpuPreferences`), 0, syscall.KEY_QUERY_VALUE, &key) != nil {
		return false
	}
	defer syscall.RegCloseKey(key)
	buf := make([]uint16, 1024)
	n := uint32(len(buf) * 2)
	if syscall.RegQueryValueEx(key, syscall.StringToUTF16Ptr(exe), nil, nil, (*byte)(unsafe.Pointer(&buf[0])), &n) != nil {
		return false
	}
	return gpuPreferenceSet(syscall.UTF16ToString(buf[:n/2]))
}

// gpuPreferenceSet reports whether a value of UserGpuPreferences, such as
// "SwapEffectUpgradeEnable=1;GpuPreference=2;", names a GPU preference other
// than 0.
func gpuPreferenceSet(v string) bool {
	for _, setting := range strings.Split(v, ";") {
		if p, ok := strings.CutPrefix(strings.TrimSpace(setting), "GpuPreference="); ok {
			return p != "" && p != "0"
		}
	}
	return false
}
