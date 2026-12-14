//go:build windows

// Windows 实现：只用 setupapi / hid / kernel32 三个系统 DLL，不依赖 cgo、不依赖第三方库。
package hid

import (
	"fmt"
	"syscall"
	"unsafe"
)

var (
	modsetupapi = syscall.NewLazyDLL("setupapi.dll")
	modhid      = syscall.NewLazyDLL("hid.dll")
	modkernel32 = syscall.NewLazyDLL("kernel32")
)

var (
	procSetupDiGetClassDevsW             = modsetupapi.NewProc("SetupDiGetClassDevsW")
	procSetupDiEnumDeviceInterfaces      = modsetupapi.NewProc("SetupDiEnumDeviceInterfaces")
	procSetupDiGetDeviceInterfaceDetailW = modsetupapi.NewProc("SetupDiGetDeviceInterfaceDetailW")
	procSetupDiDestroyDeviceInfoList     = modsetupapi.NewProc("SetupDiDestroyDeviceInfoList")
	procHidDGetHidGuid                   = modhid.NewProc("HidD_GetHidGuid")
	procHidDGetAttributes                = modhid.NewProc("HidD_GetAttributes")
	procHidDGetPreparsedData             = modhid.NewProc("HidD_GetPreparsedData")
	procHidDFreePreparsedData            = modhid.NewProc("HidD_FreePreparsedData")
	procHidPGetCaps                      = modhid.NewProc("HidP_GetCaps")
	procHidDSetNumInputBuffers           = modhid.NewProc("HidD_SetNumInputBuffers")
	procHidDGetProductString             = modhid.NewProc("HidD_GetProductString")
	procCreateFileW                      = modkernel32.NewProc("CreateFileW")
	procCancelIoEx                       = modkernel32.NewProc("CancelIoEx")
)

const (
	digcfPresent         = 0x02
	digcfDeviceInterface = 0x10

	genericRead        = 0x80000000
	genericWrite       = 0x40000000
	fileShareRead      = 1
	fileShareWrite     = 2
	openExisting       = 3
	fileFlagOverlapped = 0x40000000
)

// GUID 对应 Windows 的 GUID 结构。
type GUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

type spDeviceInterfaceData struct {
	CBSize             uint32
	InterfaceClassGUID GUID
	Flags              uint32
	Reserved           uintptr
}

type spDevInfoData struct {
	CBSize    uint32
	ClassGUID GUID
	DevInst   uint32
	Reserved  uintptr
}

type hidAttributes struct {
	Size          uint32
	VendorID      uint16
	ProductID     uint16
	VersionNumber uint16
}

type hidpCaps struct {
	Usage                     uint16
	UsagePage                 uint16
	InputReportByteLength     uint16
	OutputReportByteLength    uint16
	FeatureReportByteLength   uint16
	Reserved                  [17]uint16
	NumberLinkCollectionNodes uint16
	NumberInputButtonCaps     uint16
	NumberInputValueCaps      uint16
	NumberInputDataIndices    uint16
	NumberOutputButtonCaps    uint16
	NumberOutputValueCaps     uint16
	NumberOutputDataIndices   uint16
	NumberFeatureButtonCaps   uint16
	NumberFeatureValueCaps    uint16
	NumberFeatureDataIndices  uint16
}

// Enumerate 列出系统里所有 HID 接口。
func Enumerate() ([]Interface, error) {
	var hidGUID GUID
	procHidDGetHidGuid.Call(uintptr(unsafe.Pointer(&hidGUID)))

	h, _, err := procSetupDiGetClassDevsW.Call(
		uintptr(unsafe.Pointer(&hidGUID)), 0, 0,
		digcfPresent|digcfDeviceInterface)
	if h == uintptr(syscall.InvalidHandle) {
		return nil, fmt.Errorf("hid: SetupDiGetClassDevs 失败: %w", err)
	}
	defer procSetupDiDestroyDeviceInfoList.Call(h)

	var out []Interface
	for index := uint32(0); ; index++ {
		var did spDeviceInterfaceData
		did.CBSize = uint32(unsafe.Sizeof(did))
		r, _, _ := procSetupDiEnumDeviceInterfaces.Call(
			h, 0, uintptr(unsafe.Pointer(&hidGUID)), uintptr(index),
			uintptr(unsafe.Pointer(&did)))
		if r == 0 {
			break // ERROR_NO_MORE_ITEMS
		}
		path, ok := interfaceDetail(h, &did)
		if !ok {
			continue
		}
		it, ok := describe(path)
		if !ok {
			continue
		}
		out = append(out, it)
	}
	return out, nil
}

// interfaceDetail 取出设备接口的路径。
//
// SP_DEVICE_INTERFACE_DETAIL_DATA_W 的 cbSize 在 32/64 位下不同（6 / 8），
// 这里按指针宽度算，别写死。
func interfaceDetail(set uintptr, did *spDeviceInterfaceData) (string, bool) {
	var detailSize uint32 = 4 + 2
	if unsafe.Sizeof(uintptr(0)) == 8 {
		detailSize = 8
	}
	// 先问需要多大
	var required uint32
	procSetupDiGetDeviceInterfaceDetailW.Call(
		set, uintptr(unsafe.Pointer(did)), 0, 0,
		uintptr(unsafe.Pointer(&required)), 0)
	if required == 0 {
		return "", false
	}

	buf := make([]byte, required)
	*(*uint32)(unsafe.Pointer(&buf[0])) = detailSize
	r, _, _ := procSetupDiGetDeviceInterfaceDetailW.Call(
		set, uintptr(unsafe.Pointer(did)),
		uintptr(unsafe.Pointer(&buf[0])), uintptr(required),
		uintptr(unsafe.Pointer(&required)), 0)
	if r == 0 {
		return "", false
	}
	if len(buf) < 6 {
		return "", false
	}
	// 路径从偏移 4 开始，UTF-16LE 且以 NUL 结尾。
	// 容量必须贴着 buf 的真实长度：拍一个 [4096] 的假容量
	// 在 -race 下会被 checkptr 判成 "straddles multiple allocations"。
	u16s := unsafe.Slice((*uint16)(unsafe.Pointer(&buf[4])), (len(buf)-4)/2)
	return syscall.UTF16ToString(u16s), true
}

// describe 打开一个口读出属性，然后立刻关掉。
// 打不开的接口（被独占、权限不足）会被跳过 —— 枚举阶段不该因为一个口失败就全盘失败。
func describe(path string) (Interface, bool) {
	var it Interface
	it.Path = path

	h, err := openHandle(path, 0) // 属性查询不需要读写权限
	if err != nil {
		return it, false
	}
	defer syscall.CloseHandle(h)

	var attr hidAttributes
	attr.Size = uint32(unsafe.Sizeof(attr))
	if r, _, _ := procHidDGetAttributes.Call(uintptr(h),
		uintptr(unsafe.Pointer(&attr))); r == 0 {
		return it, false
	}
	it.VID, it.PID = attr.VendorID, attr.ProductID

	var pp unsafe.Pointer
	if r, _, _ := procHidDGetPreparsedData.Call(uintptr(h),
		uintptr(unsafe.Pointer(&pp))); r == 0 {
		return it, false
	}
	defer procHidDFreePreparsedData.Call(uintptr(pp))

	var caps hidpCaps
	if r, _, _ := procHidPGetCaps.Call(uintptr(pp),
		uintptr(unsafe.Pointer(&caps))); r == 0 {
		return it, false
	}
	it.UsagePage, it.Usage = caps.UsagePage, caps.Usage
	it.RxLen = int(caps.InputReportByteLength)
	it.TxLen = int(caps.OutputReportByteLength)

	// 产品名：用来分 2.4G 接收器 / 有线直连
	var nameBuf [128]uint16
	if r, _, _ := procHidDGetProductString.Call(uintptr(h),
		uintptr(unsafe.Pointer(&nameBuf[0])), 256); r != 0 {
		it.Product = syscall.UTF16ToString(nameBuf[:])
	}
	return it, true
}

// openHandle 打开一个设备路径。
//
// access 为 0 时只查属性；读写要传 genericRead|genericWrite。
func openHandle(path string, access uint32) (syscall.Handle, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return syscall.InvalidHandle, err
	}
	r, _, callErr := procCreateFileW.Call(
		uintptr(unsafe.Pointer(p)),
		uintptr(access),
		uintptr(fileShareRead|fileShareWrite),
		0,
		uintptr(openExisting),
		uintptr(fileFlagOverlapped),
		0)
	h := syscall.Handle(r)
	if h == syscall.InvalidHandle {
		return h, fmt.Errorf("hid: 打开 %s 失败: %w", path, callErr)
	}
	return h, nil
}
